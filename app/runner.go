package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sync"
	"sync/atomic"
	"time"
)

const (
	fileWorkers  = 6
	partsPerFile = 4
	claimWindow  = 64
	beatEvery    = 30 * time.Second
)

// slots begrenzt die gleichzeitigen Verbindungen über alle Uploads.
var slots = make(chan struct{}, 6)

type claimedFile struct {
	I        int    `json:"i"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Upload   string `json:"upload"`
	PartSize int64  `json:"partSize"`
	Parts    []int  `json:"parts"`

	sent   atomic.Int64
	ctx    context.Context
	cancel context.CancelCauseFunc
}

var (
	errLost    = errors.New("Datei übernimmt ein anderer Rechner")
	errChanged = errors.New("wurde während des Uploads geändert")
)

// fileProblem betrifft nur eine Datei. Der Rest des Uploads läuft weiter.
type fileProblem struct {
	path string
	err  error
}

func (e *fileProblem) Error() string {
	reason := e.err.Error()
	if errors.Is(e.err, fs.ErrNotExist) {
		reason = "ist nicht mehr da"
	} else if errors.Is(e.err, fs.ErrPermission) {
		reason = "darf nicht gelesen werden"
	}
	return e.path + ": " + reason
}

// Runner lädt einen Upload von diesem Rechner aus hoch.
type Runner struct {
	app    *App
	id     string
	source Source
	target string

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	folders map[string]string // Drive: Unterordner -> Ordner-ID

	mu       sync.Mutex
	held     map[int]*claimedFile
	queue    []*claimedFile
	pending  []fileEntry
	sizes    map[int]int64
	finished int64
	missing  int
	problems map[int]string
	fatal    string
	note     string
	complete bool
	listing  map[string]map[string]driveFile

	claimMu sync.Mutex
	moved   atomic.Int64
	speed   float64
}

func newRunner(app *App, id string, src Source) *Runner {
	ctx, cancel := context.WithCancel(app.ctx)
	r := &Runner{app: app, id: id, source: src, ctx: ctx, cancel: cancel, done: make(chan struct{}),
		held: map[int]*claimedFile{}, problems: map[int]string{}, listing: map[string]map[string]driveFile{}}
	go r.run()
	return r
}

// stop beendet den Upload hier und gibt die Dateien frei. Der Fortschritt bleibt auf dem Server.
func (r *Runner) stop() {
	r.cancel()
	<-r.done
}

func (r *Runner) setNote(s string) {
	r.mu.Lock()
	r.note = s
	r.mu.Unlock()
}

func (r *Runner) fail(err error) {
	r.mu.Lock()
	if r.fatal == "" {
		r.fatal = err.Error()
	}
	r.mu.Unlock()
	r.cancel()
}

func (r *Runner) run() {
	defer close(r.done)
	defer r.cancel()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = r.app.hub.call(ctx, "POST", "jobs/"+r.id+"/release", nil, nil)
	}()
	go r.beats()
	go r.measure()
	for r.ctx.Err() == nil {
		var left int
		err := r.retry(r.ctx, func() error { var e error; left, e = r.load(); return e })
		if err != nil {
			r.end(err)
			return
		}
		if left == 0 {
			return
		}
		var wg sync.WaitGroup
		for range fileWorkers {
			wg.Go(r.work)
		}
		wg.Wait()
		r.mu.Lock()
		over := r.complete
		r.mu.Unlock()
		if over {
			return
		}
		// Der Rest liegt bei anderen Rechnern oder hatte ein Problem. Später noch einmal nachsehen.
		wait(r.ctx, 30*time.Second)
	}
}

// load holt die Dateiliste und prüft, was davon auf diesem Rechner liegt. Liefert die Zahl der offenen Dateien.
func (r *Runner) load() (int, error) {
	var l struct {
		Status  string
		Target  string
		Folders map[string]string
		Files   []fileEntry
	}
	if err := r.app.hub.call(r.ctx, "GET", "jobs/"+r.id+"/files", nil, &l); err != nil {
		return 0, err
	}
	var pending []fileEntry
	var finished int64
	open, missing := 0, 0
	sizes := map[int]int64{}
	for _, f := range l.Files {
		sizes[f.I] = f.Size
		if f.State == 2 {
			finished += f.Size
			continue
		}
		open++
		if r.source.has(f) {
			pending = append(pending, f)
		} else {
			missing++
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.target, r.folders = l.Target, l.Folders
	r.pending, r.finished, r.missing, r.sizes = pending, finished, missing, sizes
	r.problems = map[int]string{}
	r.complete = open == 0
	return open, nil
}

// next liefert die nächste Datei für diesen Rechner oder nil, wenn es gerade nichts zu tun gibt.
func (r *Runner) next() (*claimedFile, error) {
	r.claimMu.Lock()
	defer r.claimMu.Unlock()
	for {
		r.mu.Lock()
		if len(r.queue) > 0 {
			f := r.queue[0]
			r.queue = r.queue[1:]
			r.mu.Unlock()
			return f, nil
		}
		window := r.pending[:min(claimWindow, len(r.pending))]
		r.mu.Unlock()
		if len(window) == 0 {
			return nil, nil
		}
		ids := make([]int, len(window))
		for k, f := range window {
			ids[k] = f.I
		}
		var c struct {
			Status string
			Files  []*claimedFile
		}
		err := r.retry(r.ctx, func() error { return r.app.hub.call(r.ctx, "POST", "jobs/"+r.id+"/claim", ids, &c) })
		if err != nil {
			return nil, err
		}
		if c.Status != "open" {
			return nil, nil
		}
		got := map[int]bool{}
		r.mu.Lock()
		for _, f := range c.Files {
			got[f.I] = true
			f.ctx, f.cancel = context.WithCancelCause(r.ctx)
			r.held[f.I] = f
		}
		r.queue = append(r.queue, c.Files...)
		// Bekommene Dateien verlassen die Liste. Kam keine, gehören alle im Fenster anderen Rechnern.
		var rest []fileEntry
		for _, f := range window {
			if len(got) > 0 && !got[f.I] {
				rest = append(rest, f)
			}
		}
		r.pending = append(rest, r.pending[len(window):]...)
		r.mu.Unlock()
	}
}

func (r *Runner) work() {
	for r.ctx.Err() == nil {
		f, err := r.next()
		if err != nil {
			r.end(err)
			return
		}
		if f == nil {
			return
		}
		err = r.retryFile(f)
		f.cancel(nil)
		r.mu.Lock()
		delete(r.held, f.I)
		if err == nil {
			r.finished += f.Size
		}
		r.mu.Unlock()
		if err == nil || r.ctx.Err() != nil {
			continue
		}
		var p *fileProblem
		switch {
		case errors.Is(err, errLost) || isStatus(err, 409):
		case errors.As(err, &p):
			r.mu.Lock()
			r.problems[f.I] = p.Error()
			r.mu.Unlock()
			_ = r.app.hub.call(r.ctx, "POST", fmt.Sprintf("jobs/%s/files/%d/release", r.id, f.I), nil, nil)
		default:
			r.end(err)
			return
		}
	}
}

// end behandelt Fehler, nach denen der ganze Upload hier nicht weitergehen kann.
func (r *Runner) end(err error) {
	switch {
	case r.ctx.Err() != nil:
	case isStatus(err, 401):
		r.cancel()
		r.app.loggedOut()
	case isStatus(err, 404):
		r.cancel()
		r.app.forget(r.id)
	default:
		r.fail(err)
	}
}

// ---------------------------------------------------------------- Wiederholen

func wait(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// retry wiederholt alles, was mit der Verbindung oder überlasteten Servern zu tun hat, ohne Ende.
func (r *Runner) retry(ctx context.Context, fn func() error) error {
	delay := 2 * time.Second
	for {
		err := fn()
		if err == nil {
			r.setNote("")
			return nil
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		var a *apiError
		var d *driveError
		var p *fileProblem
		limit := time.Minute
		switch {
		case errors.Is(err, errSessionGone) || errors.As(err, &p) || errors.Is(err, errLost):
			return err
		case errors.As(err, &a):
			if a.Status < 500 && a.Status != 429 {
				return err
			}
			r.setNote("Der Server antwortet gerade nicht. Es geht automatisch weiter.")
		case errors.As(err, &d):
			if d.permanent() {
				return err
			}
			if d.throttled() {
				delay, limit = max(delay, 15*time.Second), 15*time.Minute
				r.setNote("Google bremst gerade, vielleicht wegen des Tageslimits von 750 GB. Es geht automatisch weiter.")
			}
		default:
			r.setNote("Keine Verbindung. Es geht automatisch weiter, sobald das Internet wieder da ist.")
		}
		wait(ctx, delay)
		delay = min(delay*2, limit)
	}
}

func (r *Runner) retryFile(f *claimedFile) error {
	p := r.source.local(f.Path)
	before, err := os.Stat(p)
	if err != nil {
		return &fileProblem{f.Path, err}
	}
	for attempt := 1; ; attempt++ {
		if r.target == "drive" {
			err = r.driveFile(f, p)
		} else {
			err = r.cloudflareFile(f, p)
		}
		if err == nil {
			return nil
		}
		if !errors.Is(err, errSessionGone) && !isStatus(err, 410) {
			return err
		}
		if after, e := os.Stat(p); e != nil || !after.ModTime().Equal(before.ModTime()) || after.Size() != f.Size {
			return &fileProblem{f.Path, errChanged}
		}
		if attempt == 3 {
			return &fileProblem{f.Path, errors.New("kam dreimal nicht richtig an")}
		}
		f.Upload, f.Parts = "", nil
		f.sent.Store(0)
	}
}

// unchanged verhindert, dass eine halb alte, halb neue Datei als fertig gilt.
func unchanged(f *claimedFile, file *os.File, before os.FileInfo) error {
	now, err := os.Stat(file.Name())
	if err != nil {
		return &fileProblem{f.Path, err}
	}
	if now.Size() != f.Size || !now.ModTime().Equal(before.ModTime()) {
		return &fileProblem{f.Path, errChanged}
	}
	return nil
}

func (r *Runner) acquire(ctx context.Context) error {
	select {
	case slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (r *Runner) folderFor(f *claimedFile) (string, error) {
	dir := path.Dir(f.Path)
	if dir == "." {
		dir = ""
	}
	id, ok := r.folders[dir]
	if !ok {
		return "", &fileProblem{f.Path, errors.New("Zielordner fehlt")}
	}
	return id, nil
}

// ---------------------------------------------------------------- Lebenszeichen und Tempo

func (r *Runner) beats() {
	type entry struct {
		I    int   `json:"i"`
		Sent int64 `json:"sent"`
	}
	for {
		wait(r.ctx, beatEvery)
		if r.ctx.Err() != nil {
			return
		}
		list := []entry{}
		r.mu.Lock()
		for i, f := range r.held {
			list = append(list, entry{i, f.sent.Load()})
		}
		r.mu.Unlock()
		var res struct {
			Status string
			Held   []int
		}
		if len(list) == 0 || r.app.hub.call(r.ctx, "POST", "jobs/"+r.id+"/beat", list, &res) != nil {
			continue
		}
		if res.Status == "deleted" {
			r.cancel()
			r.app.forget(r.id)
			return
		}
		still := map[int]bool{}
		for _, i := range res.Held {
			still[i] = true
		}
		r.mu.Lock()
		for _, e := range list {
			if f := r.held[e.I]; f != nil && !still[e.I] {
				f.cancel(errLost)
			}
		}
		r.mu.Unlock()
	}
}

func (r *Runner) measure() {
	last := r.moved.Load()
	for r.ctx.Err() == nil {
		wait(r.ctx, time.Second)
		now := r.moved.Load()
		r.mu.Lock()
		r.speed = 0.85*r.speed + 0.15*float64(max(0, now-last))
		r.mu.Unlock()
		last = now
	}
}

type runnerView struct {
	Bytes    int64    `json:"bytes"`
	Speed    float64  `json:"speed"`
	Note     string   `json:"note"`
	Error    string   `json:"error"`
	Missing  int      `json:"missing"`
	Problems []string `json:"problems"`
	Running  bool     `json:"running"`
	Complete bool     `json:"complete"`
}

func (r *Runner) view() runnerView {
	r.mu.Lock()
	defer r.mu.Unlock()
	v := runnerView{Bytes: r.finished, Speed: r.speed, Note: r.note, Error: r.fatal, Missing: r.missing, Problems: []string{},
		Running: r.ctx.Err() == nil, Complete: r.complete}
	for _, f := range r.held {
		v.Bytes += f.sent.Load()
	}
	for _, p := range r.problems {
		if v.Problems = append(v.Problems, p); len(v.Problems) == 5 {
			break
		}
	}
	return v
}
