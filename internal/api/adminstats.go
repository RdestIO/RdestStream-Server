package api

import (
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// --- GET /api/v1/admin/stats (requireAdmin) ---
//
// One JSON snapshot of server health for the panel's admin stats tab: disk
// capacity of the recordings volume, cumulative MediaMTX traffic counters
// (the SPA computes IN/OUT rates from consecutive samples), and host load /
// memory read from /proc. This is intentionally exporter-less for now; when
// Prometheus/Grafana monitoring lands, this endpoint can stay as the panel's
// lightweight summary.

// recSizeCache memoizes the recordings-directory walk (it can hold thousands
// of segment files) so a 3 s SPA poll doesn't rescan the tree every tick.
type recSizeCache struct {
	mu      sync.Mutex
	bytes   int64
	scanned time.Time
}

var recSize recSizeCache

func recordingsTreeSize(dir string) int64 {
	recSize.mu.Lock()
	defer recSize.mu.Unlock()
	if time.Since(recSize.scanned) < 30*time.Second {
		return recSize.bytes
	}
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil //nolint:nilerr // unreadable entries just don't count
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	recSize.bytes = total
	recSize.scanned = time.Now()
	return total
}

// procLoadAvg parses /proc/loadavg ("0.42 0.31 0.25 ..."); zeros when absent
// (non-Linux dev machines).
func procLoadAvg() (l1, l5, l15 float64) {
	raw, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0, 0, 0
	}
	f := strings.Fields(string(raw))
	if len(f) < 3 {
		return 0, 0, 0
	}
	l1, _ = strconv.ParseFloat(f[0], 64)
	l5, _ = strconv.ParseFloat(f[1], 64)
	l15, _ = strconv.ParseFloat(f[2], 64)
	return l1, l5, l15
}

// procMemInfo returns MemTotal/MemAvailable in bytes; zeros when absent.
func procMemInfo() (total, available int64) {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		kb, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil {
			continue
		}
		switch f[0] {
		case "MemTotal:":
			total = kb * 1024
		case "MemAvailable:":
			available = kb * 1024
		}
	}
	return total, available
}

// procUptime returns the host uptime in seconds; 0 when absent.
func procUptime() float64 {
	raw, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	f := strings.Fields(string(raw))
	if len(f) < 1 {
		return 0
	}
	up, _ := strconv.ParseFloat(f[0], 64)
	return up
}

func (s *server) handleAdminStats(w http.ResponseWriter, r *http.Request) {
	// Disk capacity of the volume holding recordings (statfs; zeros on
	// platforms without it) + the recordings tree's own size.
	diskTotal, diskFree := diskUsage(s.cfg.RecordingsDir)

	// MediaMTX cumulative counters. The SPA derives IN/OUT bitrates from the
	// deltas between consecutive samples, so a MediaMTX restart (counters
	// reset) at worst yields one skipped sample client-side.
	var (
		bytesIn, bytesOut int64
		online, viewers   int
		pathCount         int
	)
	// Online counts alive paths only (liveness sample; none when it fails).
	alive, aerr := s.live.alivePaths(r.Context())
	if aerr != nil {
		s.log.Warn("admin stats: mediamtx liveness sample failed", "err", aerr)
	}
	if paths, err := s.mtx.listPaths(r.Context()); err == nil {
		for name, p := range paths {
			pathCount++
			bytesIn += p.BytesReceived
			bytesOut += p.BytesSent
			if p.Ready && alive[name] {
				online++
			}
			viewers += len(p.Readers)
		}
	} else {
		s.log.Warn("admin stats: mediamtx paths list failed", "err", err)
	}

	uploadsBytes, uerr := s.st.UploadsTotalBytes(r.Context())
	if uerr != nil {
		s.log.Warn("admin stats: uploads size failed", "err", uerr)
		uploadsBytes = 0
	}

	l1, l5, l15 := procLoadAvg()
	memTotal, memAvailable := procMemInfo()

	writeJSON(w, http.StatusOK, map[string]any{
		"sampled_at": time.Now().UTC().Format(time.RFC3339Nano),
		"disk": map[string]any{
			"total_bytes":      diskTotal,
			"free_bytes":       diskFree,
			"used_bytes":       diskTotal - diskFree,
			"recordings_bytes": recordingsTreeSize(s.cfg.RecordingsDir),
			"uploads_bytes":    uploadsBytes,
			"recording_paused": s.reconcile.floor.paused(),
		},
		"streams": map[string]any{
			"paths":           pathCount,
			"online":          online,
			"viewers":         viewers,
			"bytes_in_total":  bytesIn,
			"bytes_out_total": bytesOut,
		},
		"system": map[string]any{
			"load1":               l1,
			"load5":               l5,
			"load15":              l15,
			"cpus":                runtime.NumCPU(),
			"mem_total_bytes":     memTotal,
			"mem_available_bytes": memAvailable,
			"uptime_seconds":      procUptime(),
		},
	})
}
