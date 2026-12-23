package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
)

// Desktop sind die Funktionen, die das Betriebssystem beisteuert.
type Desktop interface {
	PickFolder(title string) (string, error)
	PickFiles() ([]string, error)
	PickJSON() (string, error)
	OpenURL(url string)
}

type hubJob struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Target      string   `json:"target"`
	Slug        string   `json:"slug"`
	Status      string   `json:"status"`
	Bytes       int64    `json:"bytes"`
	Files       int      `json:"files"`
	FilesDone   int      `json:"filesDone"`
	BytesDone   int64    `json:"bytesDone"`
	Active      []string `json:"active"`
	Created     int64    `json:"created"`
	CreatedBy   string   `json:"createdBy"`
	DoneAt      *int64   `json:"doneAt"`
	ExpireDays  *int     `json:"expireDays"`
	ExpiresAt   *int64   `json:"expiresAt"`
	HasPassword bool     `json:"hasPassword"`
	DriveLink   string   `json:"driveLink"`

	// Nur auf diesem Rechner bekannt
	Link   string      `json:"link"`
	Local  bool        `json:"local"`
	Paused bool        `json:"paused"`
	Here   *runnerView `json:"here"`
}

type hubDevice struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Created int64  `json:"created"`
	Seen    int64  `json:"seen"`
}

type hubState struct {
	Jobs    []hubJob    `json:"jobs"`
	Devices []hubDevice `json:"devices"`
	Device  string      `json:"device"`
	Google  *string     `json:"google"`
}

// preparing: Ordner wird gelesen und der Upload angelegt, noch bevor der Server ihn kennt.
type preparing struct {
	Key    int    `json:"key"`
	Name   string `json:"name"`
	Target string `json:"target"`
	Step   string `json:"step"`
	Error  string `json:"error"`
}

type App struct {
	ctx     context.Context
	hub     *Hub
	drive   *Drive
	store   *Store
	desktop Desktop
	updater *Updater

	mu        sync.Mutex
	runners   map[string]*Runner
	state     hubState
	online    string // Fehlertext, wenn der Server nicht erreichbar ist
	loaded    bool
	prep      []*preparing
	prepCount int
	lastView  time.Time
	refreshes chan struct{}
}

func newApp(ctx context.Context, dir, server, google string, desktop Desktop) (*App, error) {
	st, err := openStore(dir)
	if err != nil {
		return nil, err
	}
	hub := &Hub{base: strings.TrimRight(server, "/")}
	hub.setToken(st.token())
	a := &App{ctx: ctx, hub: hub, drive: &Drive{hub: hub, base: google}, store: st, desktop: desktop,
		runners: map[string]*Runner{}, refreshes: make(chan struct{}, 1)}
	a.updater = &Updater{app: a}
	return a, nil
}

func (a *App) start() {
	if a.loggedIn() {
		go a.resumeAll()
	}
	go a.poll()
	go a.updater.run()
}

func (a *App) loggedIn() bool {
	a.hub.mu.Lock()
	defer a.hub.mu.Unlock()
	return a.hub.bearer != ""
}

func (a *App) login(password string) error {
	name, _ := os.Hostname()
	var r struct{ Token string }
	if err := a.hub.call(a.ctx, "POST", "login", map[string]string{"password": password, "device": name}, &r); err != nil {
		return friendly(err)
	}
	if err := a.store.setToken(r.Token); err != nil {
		return err
	}
	a.hub.setToken(r.Token)
	go a.resumeAll()
	a.refresh()
	return nil
}

func (a *App) loggedOut() {
	a.hub.setToken("")
	_ = a.store.setToken("")
}

// friendly ersetzt technische Netzfehler durch einen verständlichen Satz.
func friendly(err error) error {
	var x *apiError
	var y *driveError
	var z *fileProblem
	if err == nil || errors.As(err, &x) || errors.As(err, &y) || errors.As(err, &z) {
		return err
	}
	if s := err.Error(); strings.Contains(s, "dial ") || strings.Contains(s, "http") || errors.Is(err, context.DeadlineExceeded) {
		return errors.New("Keine Verbindung zum Server. Ist das Internet da?")
	}
	return err
}

// ---------------------------------------------------------------- Stand vom Server

func (a *App) refresh() {
	select {
	case a.refreshes <- struct{}{}:
	default:
	}
}

func (a *App) poll() {
	for a.ctx.Err() == nil {
		if a.loggedIn() {
			a.fetchState()
		}
		for {
			t := time.NewTimer(10 * time.Second)
			select {
			case <-a.ctx.Done():
			case <-a.refreshes:
			case <-t.C:
				a.mu.Lock()
				idle := time.Since(a.lastView) > 15*time.Second
				a.mu.Unlock()
				if idle { // Fenster ist nicht zu sehen
					continue
				}
			}
			t.Stop()
			break
		}
	}
}

func (a *App) fetchState() {
	var s hubState
	err := a.hub.call(a.ctx, "GET", "state", nil, &s)
	if isStatus(err, 401) {
		a.loggedOut()
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.online = friendly(err).Error()
		return
	}
	a.state, a.online, a.loaded = s, "", true
}

type appView struct {
	LoggedIn  bool         `json:"loggedIn"`
	Loaded    bool         `json:"loaded"`
	Offline   string       `json:"offline"`
	Jobs      []hubJob     `json:"jobs"`
	Preparing []*preparing `json:"preparing"`
	Devices   []hubDevice  `json:"devices"`
	Device    string       `json:"device"`
	Google    *string      `json:"google"`
	Links     []string     `json:"links"`
	Days      int          `json:"days"`
	Version   string       `json:"version"`
	Update    string       `json:"update"`
}

func (a *App) view() appView {
	v := appView{LoggedIn: a.loggedIn(), Version: version, Update: a.updater.ready(), Jobs: []hubJob{}, Links: []string{}}
	locals := map[string]localJob{}
	a.store.read(func(d storeData) {
		for id, l := range d.Jobs {
			locals[id] = *l
		}
		v.Links = append(v.Links, d.Links...)
		v.Days = d.Days
	})
	a.mu.Lock()
	defer a.mu.Unlock()
	stale := time.Since(a.lastView) > 15*time.Second
	a.lastView = time.Now()
	if stale {
		a.refresh()
	}
	v.Loaded, v.Offline, v.Devices, v.Device, v.Google = a.loaded, a.online, a.state.Devices, a.state.Device, a.state.Google
	for _, p := range a.prep {
		c := *p
		v.Preparing = append(v.Preparing, &c)
	}
	for _, j := range a.state.Jobs {
		if j.Status == "preparing" && slices.ContainsFunc(a.prep, func(p *preparing) bool { return p.Name == j.Name }) {
			continue
		}
		if l, ok := locals[j.ID]; ok {
			j.Local, j.Paused = true, l.Paused
		}
		if r := a.runners[j.ID]; r != nil {
			rv := r.view()
			j.Here = &rv
			j.BytesDone = max(j.BytesDone, rv.Bytes)
		}
		if j.Target == "r2" {
			j.Link = a.hub.base + "/d/" + j.Slug
		} else {
			j.Link = j.DriveLink
		}
		v.Jobs = append(v.Jobs, j)
	}
	return v
}

// ---------------------------------------------------------------- Uploads auf diesem Rechner

// resumeAll setzt nach einem Neustart alles fort, was nicht pausiert ist.
func (a *App) resumeAll() {
	for a.ctx.Err() == nil {
		err := a.hub.call(a.ctx, "POST", "release", nil, nil)
		if err == nil {
			break
		}
		if isStatus(err, 401) {
			a.loggedOut()
			return
		}
		wait(a.ctx, 10*time.Second)
	}
	run := map[string]Source{}
	a.store.read(func(d storeData) {
		for id, j := range d.Jobs {
			if !j.Paused {
				run[id] = j.Source
			}
		}
	})
	for id, src := range run {
		a.launch(id, src)
	}
}

func (a *App) launch(id string, src Source) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if old := a.runners[id]; old != nil && old.ctx.Err() == nil {
		return
	}
	r := newRunner(a, id, src)
	a.runners[id] = r
	go func() {
		<-r.done
		if r.view().Complete {
			_ = a.store.update(func(d *storeData) { delete(d.Jobs, id) })
		}
		a.keepAwake()
		a.refresh()
	}()
	go a.keepAwake()
}

// busy: läuft auf diesem Rechner gerade ein Upload oder wird einer vorbereitet?
func (a *App) busy() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, p := range a.prep {
		if p.Error == "" {
			return true
		}
	}
	for _, r := range a.runners {
		if r.ctx.Err() == nil {
			return true
		}
	}
	return false
}

func (a *App) keepAwake() { setKeepAwake(a.busy()) }

// forget entfernt einen Upload, den es auf dem Server nicht mehr gibt.
func (a *App) forget(id string) {
	_ = a.store.update(func(d *storeData) { delete(d.Jobs, id) })
	a.mu.Lock()
	delete(a.runners, id)
	a.mu.Unlock()
	a.refresh()
}

func (a *App) runner(id string) *Runner {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.runners[id]
}

func (a *App) pause(id string) error {
	err := a.store.update(func(d *storeData) {
		if j := d.Jobs[id]; j != nil {
			j.Paused = true
		}
	})
	if r := a.runner(id); r != nil {
		r.stop()
	}
	a.refresh()
	return err
}

func (a *App) resume(id string) error {
	var src *Source
	err := a.store.update(func(d *storeData) {
		if j := d.Jobs[id]; j != nil {
			j.Paused = false
			src = &j.Source
		}
	})
	if src != nil {
		a.launch(id, *src)
	}
	a.refresh()
	return err
}

// join: denselben Upload von diesem Rechner aus mitmachen oder weiterführen.
func (a *App) join(id string) error {
	dir, err := a.desktop.PickFolder("Wo liegen diese Dateien auf diesem Rechner?")
	if err != nil || dir == "" {
		return err
	}
	var l struct{ Files []fileEntry }
	if err := a.hub.call(a.ctx, "GET", "jobs/"+id+"/files", nil, &l); err != nil {
		return friendly(err)
	}
	src := Source{Dir: dir}
	if !slices.ContainsFunc(l.Files, func(f fileEntry) bool { return f.State != 2 && src.has(f) }) {
		return errors.New("In diesem Ordner liegt keine der Dateien, die noch fehlen. Wähle den Ordner mit demselben Inhalt.")
	}
	if err := a.store.update(func(d *storeData) { d.Jobs[id] = &localJob{Source: src} }); err != nil {
		return err
	}
	a.launch(id, src)
	return nil
}

func (a *App) remove(id string) error {
	if r := a.runner(id); r != nil {
		r.stop()
	}
	if err := a.hub.call(a.ctx, "DELETE", "jobs/"+id, nil, nil); err != nil {
		return friendly(err)
	}
	a.forget(id)
	return nil
}

// ---------------------------------------------------------------- Neuer Upload

type startRequest struct {
	Paths  []string `json:"paths"`
	Target string   `json:"target"`
	Link   string   `json:"link"`
	Days   int      `json:"days"`
}

func (a *App) begin(q startRequest) error {
	src, name, err := newSource(q.Paths)
	if err != nil {
		return err
	}
	if q.Target == "drive" && q.Link != "" && folderID(q.Link) == "" {
		return errors.New("Das ist kein Link zu einem Drive-Ordner.")
	}
	a.mu.Lock()
	a.prepCount++
	p := &preparing{Key: a.prepCount, Name: name, Target: q.Target, Step: "Dateien werden gelesen"}
	a.prep = append(a.prep, p)
	a.mu.Unlock()
	go func() {
		a.keepAwake()
		err := a.create(q, src, name, func(s string) {
			a.mu.Lock()
			p.Step = s
			a.mu.Unlock()
		})
		if err == nil {
			a.fetchState() // damit der Eintrag nahtlos in die Liste übergeht
		}
		a.mu.Lock()
		if err != nil {
			p.Error = friendly(err).Error()
		} else {
			a.prep = slices.DeleteFunc(a.prep, func(x *preparing) bool { return x == p })
		}
		a.mu.Unlock()
		a.keepAwake()
	}()
	return nil
}

func (a *App) dismiss(key int) {
	a.mu.Lock()
	a.prep = slices.DeleteFunc(a.prep, func(x *preparing) bool { return x.Key == key && x.Error != "" })
	a.mu.Unlock()
}

func (a *App) create(q startRequest, src Source, name string, step func(string)) (err error) {
	files, total, err := src.scan()
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return errors.New("In diesem Ordner sind keine Dateien.")
	}
	open := struct {
		Folders   map[string]string `json:"folders,omitempty"`
		DriveLink string            `json:"driveLink,omitempty"`
	}{}
	if q.Target == "drive" {
		step("Ordner in Google Drive werden angelegt")
		if open.Folders, err = a.driveFolders(q.Link, src, name, files, step); err != nil {
			return err
		}
		open.DriveLink = "https://drive.google.com/drive/folders/" + open.Folders[""]
	}
	step("Upload wird angelegt")
	var job struct{ ID string }
	if err := a.hub.call(a.ctx, "POST", "jobs", map[string]any{
		"name": name, "target": q.Target, "files": len(files), "bytes": total, "expireDays": q.Days}, &job); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = a.hub.call(a.ctx, "DELETE", "jobs/"+job.ID, nil, nil)
		}
	}()
	for part := range slices.Chunk(files, 1000) {
		if err := a.hub.call(a.ctx, "POST", "jobs/"+job.ID+"/files", part, nil); err != nil {
			return err
		}
	}
	if err := a.hub.call(a.ctx, "POST", "jobs/"+job.ID+"/open", open, nil); err != nil {
		return err
	}
	if err := a.store.update(func(d *storeData) {
		d.Jobs[job.ID] = &localJob{Source: src}
		if q.Target == "r2" {
			d.Days = q.Days
		} else if q.Link != "" {
			d.Links = append([]string{q.Link}, slices.DeleteFunc(d.Links, func(l string) bool { return l == q.Link })...)
			d.Links = d.Links[:min(8, len(d.Links))]
		}
	}); err != nil {
		return err
	}
	a.launch(job.ID, src)
	return nil
}

// driveFolders legt alle Unterordner einmal an, bevor der erste Rechner lädt. So entstehen keine doppelten Ordner.
func (a *App) driveFolders(link string, src Source, name string, files []fileEntry, step func(string)) (map[string]string, error) {
	root := folderID(link)
	var err error
	if root == "" {
		if root, err = a.drive.folder(a.ctx, "root", "Laser Upload"); err != nil {
			return nil, err
		}
	} else if err = a.drive.canWrite(a.ctx, root); err != nil {
		return nil, err
	}
	if src.Dir != "" {
		if root, err = a.drive.folder(a.ctx, root, name); err != nil {
			return nil, err
		}
	}
	ids := map[string]string{"": root}
	need := map[string]bool{}
	for _, f := range files {
		for d := path.Dir(f.Path); d != "."; d = path.Dir(d) {
			need[d] = true
		}
	}
	dirs := slices.Sorted(maps.Keys(need)) // übergeordnete Ordner stehen immer vor ihren Unterordnern
	for k, d := range dirs {
		step(fmt.Sprintf("Ordner in Google Drive werden angelegt (%d von %d)", k+1, len(dirs)))
		parent := path.Dir(d)
		if parent == "." {
			parent = ""
		}
		if ids[d], err = a.drive.folder(a.ctx, ids[parent], path.Base(d)); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// shutdown gibt beim Beenden alle Dateien frei, damit ein anderer Rechner sofort weitermachen kann.
func (a *App) shutdown() {
	a.mu.Lock()
	var all []*Runner
	for _, r := range a.runners {
		all = append(all, r)
	}
	a.mu.Unlock()
	var wg sync.WaitGroup
	for _, r := range all {
		wg.Go(r.stop)
	}
	wg.Wait()
}
