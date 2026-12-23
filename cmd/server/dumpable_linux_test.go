//go:build linux

package main

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// The helper process reads its parent's environment through /proc, as a
// decoder exploit in ffmpeg could.
func TestHelperReadParentEnviron(t *testing.T) {
	if os.Getenv("DUMPABLE_HELPER") != "read" {
		t.Skip("helper process only")
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(os.Getppid()) + "/environ")
	if err != nil {
		os.Exit(3)
	}
	if strings.Contains(string(b), "DUMPABLE_CANARY=canary-value") {
		os.Exit(0)
	}
	os.Exit(4)
}

// The helper process spawns the reader, after hideProcessMemory when asked.
func TestHelperSpawnReader(t *testing.T) {
	mode := os.Getenv("DUMPABLE_HELPER")
	if mode != "hide" && mode != "keep" {
		t.Skip("helper process only")
	}
	if mode == "hide" {
		if err := hideProcessMemory(); err != nil {
			os.Exit(5)
		}
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperReadParentEnviron$")
	cmd.Env = []string{"DUMPABLE_HELPER=read"}
	err := cmd.Run()
	if err == nil {
		os.Exit(0)
	}
	if ee, ok := err.(*exec.ExitError); ok {
		os.Exit(ee.ExitCode())
	}
	os.Exit(6)
}

// A child of the server cannot read the server's environment once
// hideProcessMemory ran; without it, it can.
func TestHideProcessMemoryKeepsEnvironFromChildren(t *testing.T) {
	spawn := func(mode string) int {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperSpawnReader$")
		cmd.Env = append(os.Environ(), "DUMPABLE_HELPER="+mode, "DUMPABLE_CANARY=canary-value")
		err := cmd.Run()
		if err == nil {
			return 0
		}
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		t.Fatalf("spawn %s: %v", mode, err)
		return -1
	}
	if code := spawn("keep"); code != 0 {
		t.Fatalf("control: the child could not read a dumpable parent's environ (exit %d); the test proves nothing here", code)
	}
	if code := spawn("hide"); code != 3 {
		t.Fatalf("after hideProcessMemory the child's read of the parent's environ ended with exit %d, want 3 (refused)", code)
	}
}
