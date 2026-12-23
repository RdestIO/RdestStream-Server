//go:build !linux

package api

// diskUsage: non-Linux fallback (dev machines); production runs on Linux.
func diskUsage(string) (total, free int64) { return 0, 0 }
