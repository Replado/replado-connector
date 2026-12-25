//go:build !windows
// +build !windows

package main

import "syscall"

var lockedError error = syscall.EAGAIN
