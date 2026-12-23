package main

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"slices"
	"sync"
	"sync/atomic"
)

const driveChunk = 128 << 20 // Vielfaches von 256 KiB, wie von Google verlangt

// localReader macht Lesefehler der eigenen Platte unterscheidbar von Netzfehlern.
type localReader struct {
	r   io.Reader
	err atomic.Pointer[fileProblem]
	rel string
}

func (l *localReader) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	if err != nil && err != io.EOF {
		l.err.Store(&fileProblem{l.rel, err})
	}
	return n, err
}

func (l *localReader) wrap(err error) error {
	if p := l.err.Load(); err != nil && p != nil {
		return p
	}
	return err
}

// ---------------------------------------------------------------- Cloudflare

func (r *Runner) cloudflareFile(f *claimedFile, p string) error {
	file, err := os.Open(p)
	if err != nil {
		return &fileProblem{f.Path, err}
	}
	defer file.Close()
	before, err := file.Stat()
	if err != nil {
		return &fileProblem{f.Path, err}
	}
	base := fmt.Sprintf("jobs/%s/files/%d/", r.id, f.I)

	if f.Size <= f.PartSize {
		if err := r.acquire(f.ctx); err != nil {
			return err
		}
		defer func() { <-slots }()
		sum, err := fileMD5(p)
		if err != nil {
			return &fileProblem{f.Path, err}
		}
		return r.sendPart(f, file, base+"whole", 0, f.Size, map[string]string{"X-MD5": sum})
	}

	if f.Upload == "" {
		if err := r.retry(f.ctx, func() error { return r.app.hub.call(f.ctx, "POST", base+"start", nil, nil) }); err != nil {
			return err
		}
	}
	count := int((f.Size + f.PartSize - 1) / f.PartSize)
	length := func(n int) int64 { return min(f.PartSize, f.Size-int64(n-1)*f.PartSize) }
	var todo []int
	for n := 1; n <= count; n++ {
		if slices.Contains(f.Parts, n) {
			f.sent.Add(length(n))
		} else {
			todo = append(todo, n)
		}
	}

	ctx, cancel := context.WithCancelCause(f.ctx)
	defer cancel(nil)
	parts := make(chan int)
	go func() {
		defer close(parts)
		for _, n := range todo {
			select {
			case parts <- n:
			case <-ctx.Done():
				return
			}
		}
	}()
	var wg sync.WaitGroup
	for range partsPerFile {
		wg.Go(func() {
			for n := range parts {
				if r.acquire(ctx) != nil {
					return
				}
				err := r.sendPartCtx(ctx, f, file, fmt.Sprintf("%sparts/%d", base, n), int64(n-1)*f.PartSize, length(n), nil)
				<-slots
				if err != nil {
					cancel(err)
					return
				}
			}
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if err := unchanged(f, file, before); err != nil {
		// Die Teile gehören zu zwei Ständen der Datei. Beim nächsten Versuch von vorn.
		_ = r.app.hub.call(f.ctx, "POST", base+"start", nil, nil)
		return err
	}
	return r.retry(f.ctx, func() error { return r.app.hub.call(f.ctx, "POST", base+"complete", nil, nil) })
}

func (r *Runner) sendPart(f *claimedFile, file *os.File, url string, off, length int64, header map[string]string) error {
	return r.sendPartCtx(f.ctx, f, file, url, off, length, header)
}

func (r *Runner) sendPartCtx(ctx context.Context, f *claimedFile, file *os.File, url string, off, length int64, header map[string]string) error {
	return r.retry(ctx, func() error {
		var sent atomic.Int64
		src := &localReader{r: io.NewSectionReader(file, off, length), rel: f.Path}
		c, body, stop := newWatchBody(ctx, src, func(n int) {
			sent.Add(int64(n))
			f.sent.Add(int64(n))
			r.moved.Add(int64(n))
		})
		defer stop()
		err := src.wrap(r.app.hub.request(c, "PUT", url, body, length, header, nil))
		if err != nil {
			f.sent.Add(-sent.Load())
		}
		return err
	})
}

// ---------------------------------------------------------------- Google Drive

func (r *Runner) existing(ctx context.Context, parent, name string) (driveFile, error) {
	r.mu.Lock()
	files, ok := r.listing[parent]
	r.mu.Unlock()
	if !ok {
		list, err := r.app.drive.list(ctx, quote(parent)+" in parents")
		if err != nil {
			return driveFile{}, err
		}
		files = map[string]driveFile{}
		for _, f := range list {
			if f.MimeType != folderMime {
				files[f.Name] = f
			}
		}
		r.mu.Lock()
		r.listing[parent] = files
		r.mu.Unlock()
	}
	return files[name], nil
}

func (r *Runner) driveFile(f *claimedFile, p string) error {
	if err := r.acquire(f.ctx); err != nil {
		return err
	}
	defer func() { <-slots }()
	parent, err := r.folderFor(f)
	if err != nil {
		return err
	}
	file, err := os.Open(p)
	if err != nil {
		return &fileProblem{f.Path, err}
	}
	defer file.Close()
	before, err := file.Stat()
	if err != nil {
		return &fileProblem{f.Path, err}
	}
	drive, name := r.app.drive, path.Base(f.Path)
	base := fmt.Sprintf("jobs/%s/files/%d/", r.id, f.I)
	complete := func() error {
		return r.retry(f.ctx, func() error { return r.app.hub.call(f.ctx, "POST", base+"complete", nil, nil) })
	}

	var offset int64
	var result *driveFile
	if f.Upload != "" {
		err := r.retry(f.ctx, func() error { var e error; result, offset, e = drive.sessionState(f.ctx, f.Upload, f.Size); return e })
		if err != nil && !errors.Is(err, errSessionGone) {
			return err
		}
		if err != nil {
			f.Upload = ""
		}
	}
	if f.Upload == "" {
		var there driveFile
		if err := r.retry(f.ctx, func() error { var e error; there, e = r.existing(f.ctx, parent, name); return e }); err != nil {
			return err
		}
		if there.ID != "" && there.Size == f.Size {
			sum, err := fileMD5(p)
			if err != nil {
				return &fileProblem{f.Path, err}
			}
			if sum == there.MD5 {
				return complete()
			}
		}
		if f.Size == 0 {
			if err := r.retry(f.ctx, func() error { return drive.createEmpty(f.ctx, parent, name) }); err != nil {
				return err
			}
			return complete()
		}
		err := r.retry(f.ctx, func() error {
			var e error
			f.Upload, e = drive.startSession(f.ctx, parent, name, there.ID, f.Size)
			return e
		})
		if err != nil {
			return err
		}
		if err := r.retry(f.ctx, func() error {
			return r.app.hub.call(f.ctx, "POST", base+"session", map[string]string{"upload": f.Upload}, nil)
		}); err != nil {
			return err
		}
		offset = 0
	}

	// Die Prüfsumme entsteht beim Hochladen. Was schon oben ist, wird einmal von der Platte nachgelesen.
	sum := md5.New()
	var hashed int64
	catchUp := func(to int64) error {
		if to < hashed {
			sum, hashed = md5.New(), 0
		}
		_, err := io.CopyBuffer(sum, io.NewSectionReader(file, hashed, to-hashed), make([]byte, 1<<20))
		hashed = to
		if err != nil {
			return &fileProblem{f.Path, err}
		}
		return f.ctx.Err()
	}
	refused := 0
	for result == nil {
		f.sent.Store(offset)
		if err := catchUp(offset); err != nil {
			return err
		}
		length := min(driveChunk, f.Size-offset)
		clone, err := sum.(hash.Cloner).Clone()
		if err != nil {
			return err
		}
		src := &localReader{r: io.TeeReader(io.NewSectionReader(file, offset, length), clone), rel: f.Path}
		res, next, err := drive.sendChunk(f.ctx, f.Upload, src, offset, length, f.Size, func(n int) {
			f.sent.Add(int64(n))
			r.moved.Add(int64(n))
		})
		if err = src.wrap(err); err != nil {
			// Nach einer Unterbrechung sagt Google, wie viel schon sicher gespeichert ist.
			// Das hilft auch, wenn ein Rest des alten Versuchs verspätet ankam und die Stelle nicht mehr passt.
			var d *driveError
			first := true
			if errors.As(err, &d) && d.permanent() && refused < 3 {
				refused++
				first = false
			}
			err = r.retry(f.ctx, func() error {
				if first {
					first = false
					return err
				}
				var e error
				res, next, e = drive.sessionState(f.ctx, f.Upload, f.Size)
				return e
			})
			if err != nil {
				return err
			}
		} else if res != nil || next == offset+length {
			sum, hashed, refused = clone, offset+length, 0
		}
		result, offset = res, next
	}
	if err := catchUp(f.Size); err != nil {
		return err
	}
	if err := unchanged(f, file, before); err != nil {
		return err
	}
	if result.MD5 != hex.EncodeToString(sum.Sum(nil)) || result.Size != f.Size {
		// Beim nächsten Versuch wird diese Datei überschrieben statt doppelt angelegt.
		r.mu.Lock()
		if m := r.listing[parent]; m != nil {
			m[name] = driveFile{ID: result.ID}
		}
		r.mu.Unlock()
		return errSessionGone
	}
	return complete()
}
