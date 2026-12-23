//go:build linux

package api

import "syscall"

// diskUsage returns (total, free-for-unprivileged) bytes of the filesystem
// holding path. Zeros when the path is missing/unmounted.
func diskUsage(path string) (total, free int64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0
	}
	bsize := int64(st.Bsize)
	return int64(st.Blocks) * bsize, int64(st.Bavail) * bsize
}
