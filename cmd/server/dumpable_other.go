//go:build !linux

package main

// hideProcessMemory does nothing outside Linux (dumpable_linux.go).
func hideProcessMemory() error { return nil }
