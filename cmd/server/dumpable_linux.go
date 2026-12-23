//go:build linux

package main

import "syscall"

// prSetDumpable is PR_SET_DUMPABLE of <linux/prctl.h>.
const prSetDumpable = 4

// hideProcessMemory makes the server process non-dumpable. Its
// /proc/<pid>/environ, mem and maps then belong to root and refuse other
// processes of the same user: ffmpeg and ffprobe, which decode media a
// publisher controls, run as the server's user but cannot read the
// server's environment or memory. Children get the flag reset at exec.
func hideProcessMemory() error {
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetDumpable, 0, 0); errno != 0 {
		return errno
	}
	return nil
}
