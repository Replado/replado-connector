package main

import (
	"io"
	"io/ioutil"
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

func freshPath(path string) string { return path + ".neu" }

func writeFresh(path string, content io.Reader, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(freshPath(path), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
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
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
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
	os.MkdirAll(appDir(), 0700)
	f, err := os.OpenFile(filepath.Join(appDir(), "connector.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return true
	}
	if fileBusy(lockFile(f)) {
		f.Close()
		return false
	}
	instanceLock = f
	ioutil.WriteFile(pidPath(), []byte(strconv.Itoa(os.Getpid())), 0600)
	return true
}

func pidPath() string { return filepath.Join(appDir(), "connector.pid") }
