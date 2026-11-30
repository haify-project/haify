//go:build !darwin && !linux && !windows

package main

import "errors"

var errNoService = errors.New("background sync is set up on macOS, Linux and Windows; use haify-sync run here")

func installService(string, string, string) (string, error) { return "", errNoService }

func uninstallService(string) error { return errNoService }

func queryService(string) string { return "not available on this system" }
