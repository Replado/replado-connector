package main

import (
	"io"
	"os"
	"sync"
	"time"
)

const (
	cacheLimit   = 64 << 20
	cacheFor     = 2 * time.Minute
	readAheadMin = 64 << 10
	readAheadMax = 1 << 20
)

type timeLimit struct {
	locks time.Time
	end   time.Time
}

func newTimeLimit() timeLimit {
	now := time.Now()
	return timeLimit{locks: now.Add(lockPatience), end: now.Add(callLimit)}
}

type tableData struct {
	file  *os.File
	size  int64
	limit timeLimit
	buf   []byte
	start int64
	ahead int
}

func openTableData(path string, limit timeLimit) (*tableData, error) {
	d := &tableData{limit: limit}
	err := whileBusy(limit.locks, func() (err error) {
		d.file, err = os.Open(path)
		return err
	})
	if err != nil {
		return nil, err
	}
	st, err := d.file.Stat()
	if err != nil {
		d.close()
		return nil, err
	}
	d.size = st.Size()
	content, cached, err := tableCache.get(path, st, d.all)
	if err != nil || cached {
		d.close()
	}
	if err != nil {
		return nil, err
	}
	if cached {
		d.buf, d.size = content, int64(len(content))
	}
	return d, nil
}

func (d *tableData) close() {
	if d.file != nil {
		d.file.Close()
		d.file = nil
	}
}

func (d *tableData) read(p []byte, off int64) error {
	for len(p) > 0 {
		part := p
		if len(part) > readAheadMax {
			part = part[:readAheadMax]
		}
		if time.Now().After(d.limit.end) {
			return problemSlow
		}
		err := whileBusy(d.limit.locks, func() error {
			n, err := d.file.ReadAt(part, off)
			if n == len(part) {
				return nil
			}
			return err
		})
		if err == io.EOF {
			return io.ErrUnexpectedEOF
		}
		if err != nil {
			return err
		}
		p, off = p[len(part):], off+int64(len(part))
	}
	return nil
}

func (d *tableData) all() ([]byte, error) {
	content := make([]byte, d.size)
	return content, d.read(content, 0)
}

func (d *tableData) at(off int64, n int) ([]byte, error) {
	end := d.start + int64(len(d.buf))
	if off >= d.start && off+int64(n) <= end {
		i := int(off - d.start)
		return d.buf[i : i+n], nil
	}
	if off < 0 || off+int64(n) > d.size {
		return nil, io.ErrUnexpectedEOF
	}
	want := d.readAhead(off, n, end)
	if cap(d.buf) < want {
		d.buf = make([]byte, want)
	}
	d.buf, d.start = d.buf[:want], off
	if err := d.read(d.buf, off); err != nil {
		d.buf = d.buf[:0]
		return nil, err
	}
	return d.buf[:n], nil
}

func (d *tableData) readAhead(off int64, n int, end int64) int {
	sequential := len(d.buf) > 0 && off >= d.start && off <= end
	switch {
	case !sequential:
		d.ahead = 0
	case d.ahead < readAheadMin:
		d.ahead = readAheadMin
	case d.ahead < readAheadMax:
		d.ahead *= 2
	}
	want := int64(n)
	if int64(d.ahead) > want {
		want = int64(d.ahead)
	}
	if off+want > d.size {
		want = d.size - off
	}
	return int(want)
}

type cachedFile struct {
	id      int64
	mod     time.Time
	size    int64
	ready   chan struct{}
	content []byte
	err     error
}

type fileCache struct {
	mu     sync.Mutex
	files  map[string]*cachedFile
	used   int64
	lastID int64
}

var tableCache = &fileCache{files: map[string]*cachedFile{}}

func (c *fileCache) get(path string, st os.FileInfo, load func() ([]byte, error)) ([]byte, bool, error) {
	c.mu.Lock()
	f := c.files[path]
	if f != nil && (f.size != st.Size() || !f.mod.Equal(st.ModTime())) {
		c.drop(path)
		f = nil
	}
	if f != nil {
		c.mu.Unlock()
		<-f.ready
		return f.content, true, f.err
	}
	if c.used+st.Size() > cacheLimit {
		c.mu.Unlock()
		return nil, false, nil
	}
	c.lastID++
	id := c.lastID
	f = &cachedFile{id: id, mod: st.ModTime(), size: st.Size(), ready: make(chan struct{})}
	c.files[path] = f
	c.used += f.size
	c.mu.Unlock()
	defer close(f.ready)
	f.content, f.err = load()
	if f.err != nil {
		c.expire(path, id)
	} else {
		time.AfterFunc(cacheFor, func() { c.expire(path, id) })
	}
	return f.content, true, f.err
}

func (c *fileCache) expire(path string, id int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if f := c.files[path]; f != nil && f.id == id {
		c.drop(path)
	}
}

func (c *fileCache) drop(path string) {
	c.used -= c.files[path].size
	delete(c.files, path)
}
