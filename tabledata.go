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
	mostHalvings = 2
	openAtMost   = 100 * time.Millisecond
	inGoodTime   = 0.8
)

var readAt = (*os.File).ReadAt

type timeLimit struct {
	locks time.Time
	end   time.Time
}

func newTimeLimit() timeLimit {
	now := time.Now()
	return timeLimit{locks: now.Add(lockPatience), end: now.Add(callLimit)}
}

func (l timeLimit) half() timeLimit {
	l.end = l.end.Add(-time.Until(l.end) / 2)
	return l
}

type tableData struct {
	path   string
	folder string
	known  os.FileInfo
	size   int64
	limit  timeLimit
	file   *os.File
	opened time.Time
	free   time.Time
	began  time.Time
	done   int64
	halved uint
	buf    []byte
	shared bool
	start  int64
	ahead  int
}

func openTableData(path string, limit timeLimit) (*tableData, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, problemLinked
	}
	d := &tableData{path: path, size: st.Size(), limit: limit, began: time.Now()}
	content, _, err := tableCache.get(path, st, d.all)
	d.close()
	if err != nil && err != problemSlow {
		return nil, err
	}
	d.buf, d.shared = content, true
	return d, nil
}

func (d *tableData) close() {
	if d.file != nil {
		d.file.Close()
		d.file = nil
	}
}

func (d *tableData) openTooLong() bool { return time.Since(d.opened) >= openAtMost }

func (d *tableData) letOthersIn() {
	if d.file == nil {
		return
	}
	d.close()
	pause := time.Since(d.opened)
	if d.late() {
		pause /= 4
	}
	if left := time.Until(d.limit.end); pause > left {
		pause = left
	}
	d.free = time.Now().Add(pause)
}

func (d *tableData) late() bool {
	used := time.Since(d.began).Seconds() / d.limit.end.Sub(d.began).Seconds()
	return float64(d.done)/float64(d.size) < used/inGoodTime
}

func (d *tableData) open() error {
	if d.file != nil && !d.openTooLong() {
		return nil
	}
	d.letOthersIn()
	time.Sleep(time.Until(d.free))
	d.opened = time.Now()
	if d.known == nil {
		folder, err := realFolder(releasedFolder(d.path))
		if err != nil {
			return err
		}
		d.folder = folder
	}
	f, err := openInside(d.path, d.folder)
	if os.IsNotExist(err) && d.known != nil {
		time.Sleep(busyWaitMax)
		f, err = openInside(d.path, d.folder)
	}
	if err != nil {
		return err
	}
	now, err := f.Stat()
	if err == nil && d.known != nil && replaced(d.known, now) {
		err = problemChanged
	}
	if err != nil {
		f.Close()
		return err
	}
	d.file, d.known = f, now
	return nil
}

func replaced(before, now os.FileInfo) bool {
	if now.Size() < before.Size() {
		return true
	}
	return !os.SameFile(before, now) && (now.Size() != before.Size() || !now.ModTime().Equal(before.ModTime()))
}

func (d *tableData) read(p []byte, off int64) error {
	for len(p) > 0 {
		part, most := p, readAheadMax>>d.halved
		if len(part) > most {
			part = part[:most]
		}
		if time.Now().After(d.limit.end) {
			return problemSlow
		}
		err := whileBusy(d.patience(), func() error { return d.readPart(part, off) })
		if err == io.EOF {
			return io.ErrUnexpectedEOF
		}
		if err != nil {
			return err
		}
		p, off = p[len(part):], off+int64(len(part))
		d.done += int64(len(part))
		if len(part) == most || off >= d.size || d.openTooLong() {
			d.adjustParts(time.Since(d.opened))
			d.letOthersIn()
		}
	}
	return nil
}

func (d *tableData) adjustParts(took time.Duration) {
	switch {
	case took > openAtMost && d.halved < mostHalvings:
		d.halved++
	case took < openAtMost/4 && d.halved > 0:
		d.halved--
	}
}

func (d *tableData) patience() time.Time {
	if d.known == nil {
		return d.limit.locks
	}
	again := time.Now().Add(lockPatience)
	if again.After(d.limit.end) {
		return d.limit.end
	}
	return again
}

func (d *tableData) readPart(part []byte, off int64) error {
	if err := d.open(); err != nil {
		return err
	}
	n, err := readAt(d.file, part, off)
	if n == len(part) {
		return nil
	}
	d.letOthersIn()
	return err
}

func (d *tableData) all() ([]byte, error) {
	content := make([]byte, d.size)
	err := d.read(content, 0)
	return content[:d.done], err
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
	if d.shared || cap(d.buf) < want {
		d.buf, d.shared = make([]byte, want), false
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
