package main

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const (
	busyWaitMin = 10 * time.Millisecond
	busyWaitMax = 250 * time.Millisecond
)

var syncFile = (*os.File).Sync

func cause(err error) error {
	switch e := err.(type) {
	case *os.PathError:
		return e.Err
	case *os.LinkError:
		return e.Err
	case *os.SyscallError:
		return e.Err
	}
	return err
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func whileBusy(until time.Time, do func() error) error {
	for wait := busyWaitMin; ; wait *= 2 {
		if wait > busyWaitMax {
			wait = busyWaitMax
		}
		err := do()
		if err == nil || !fileBusy(err) || time.Now().Add(wait).After(until) {
			return err
		}
		time.Sleep(wait)
	}
}

func makeFolder(dir string, perm os.FileMode) error {
	if fileExists(dir) {
		return nil
	}
	if err := makeFolder(filepath.Dir(dir), perm); err != nil {
		return err
	}
	err := os.Mkdir(dir, perm)
	if os.IsExist(err) {
		return nil
	}
	if uid, gid, asRoot := ownerForRoot(filepath.Dir(dir)); err == nil && asRoot {
		os.Lchown(dir, uid, gid)
	}
	return err
}

func createFile(path string, flag int, perm os.FileMode) (*os.File, error) {
	f, err := os.OpenFile(path, flag|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return os.OpenFile(path, flag|os.O_CREATE, perm)
	}
	if uid, gid, asRoot := ownerForRoot(filepath.Dir(path)); asRoot {
		f.Chown(uid, gid)
	}
	return f, nil
}

func saveFile(path string, content []byte, perm os.FileMode) error {
	f, err := createFile(path, os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func freshPath(path string) string { return path + ".neu" }

func writeFresh(path string, content io.Reader, perm os.FileMode) error {
	if err := makeFolder(filepath.Dir(path), 0700); err != nil {
		return err
	}
	os.Remove(freshPath(path))
	f, err := createFile(freshPath(path), os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, content)
	if err == nil {
		err = syncFile(f)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(freshPath(path))
	}
	return err
}

func useFresh(path string, patience time.Duration) error {
	err := moveFile(freshPath(path), path, patience)
	if err != nil {
		os.Remove(freshPath(path))
	}
	return err
}

func moveFile(from, to string, patience time.Duration) error {
	return whileBusy(time.Now().Add(patience), func() error { return renameSynced(from, to) })
}

func lockPath(path string, patience time.Duration) (func(), error) {
	if err := makeFolder(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := createFile(path, os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := whileBusy(time.Now().Add(patience), func() error { return lockFile(f) }); fileBusy(err) {
		f.Close()
		return nil, err
	}
	return func() {
		unlockFile(f)
		f.Close()
	}, nil
}

var instanceLock *os.File

func singleInstance() bool {
	makeFolder(appDir(), 0700)
	f, err := createFile(filepath.Join(appDir(), "connector.lock"), os.O_RDWR, 0600)
	if err != nil {
		return true
	}
	if fileBusy(lockFile(f)) {
		f.Close()
		return false
	}
	instanceLock = f
	saveFile(pidPath(), []byte(strconv.Itoa(os.Getpid())), 0600)
	return true
}

func pidPath() string { return filepath.Join(appDir(), "connector.pid") }
