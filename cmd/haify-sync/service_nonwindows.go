//go:build !windows

package main

import "errors"

func isWindowsService() bool { return false }

func runWindowsService(string, bool) error { return errors.New("not a Windows service") }
