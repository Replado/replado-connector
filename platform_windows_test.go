//go:build windows
// +build windows

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

var lockedError error = errorSharing

func openAlone(path string) (syscall.Handle, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return syscall.InvalidHandle, err
	}
	return syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_EXISTING, 0, 0)
}

func triesUntil(t *testing.T, what string, do func() error) int {
	start := time.Now()
	for tries := 1; ; tries++ {
		err := do()
		if err == nil {
			return tries
		}
		if time.Since(start) > 5*time.Second {
			t.Fatalf("%s: nach %d Versuchen noch %v", what, tries, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestOldSoftwareGetsItsTurnWhileALargeTableIsRead(t *testing.T) {
	defer withoutCache()()
	defer slowDisk(50 * time.Millisecond)()
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "AUFTRAG.DBF")
	records, rows := bigTable(t, path, 60<<20), 0
	done := make(chan error, 1)
	go func() {
		done <- withTable(path, newTimeLimit(), func(table *Table) error {
			return table.Each(func(rec []byte) bool { rows++; return true })
		})
	}()
	time.Sleep(300 * time.Millisecond)
	for round := 0; round < 3; round++ {
		tries := triesUntil(t, "allein öffnen", func() error {
			h, err := openAlone(path)
			if err == nil {
				time.Sleep(200 * time.Millisecond)
				syscall.CloseHandle(h)
			}
			return err
		})
		t.Logf("allein geöffnet beim %d. Versuch", tries)
		tries = triesUntil(t, "umbenennen", func() error { return os.Rename(path, path+".alt") })
		triesUntil(t, "zurück umbenennen", func() error { return os.Rename(path+".alt", path) })
		t.Logf("umbenannt beim %d. Versuch", tries)
	}
	if err := <-done; err != nil || rows != records {
		t.Fatalf("%d von %d Sätzen gelesen, %v", rows, records, err)
	}
}
