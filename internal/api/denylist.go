package api

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// denylist keeps the set of blocked subs in memory so every request check is
// a map lookup. It refreshes periodically (other writers / replicas) and
// synchronously after every local blocked-flag write.
type denylist struct {
	st  Store
	log *slog.Logger

	mu      sync.RWMutex
	blocked map[string]bool
	loaded  bool

	every time.Duration
}

func newDenylist(st Store, log *slog.Logger) *denylist {
	return &denylist{st: st, log: log, blocked: map[string]bool{}, every: 15 * time.Second}
}

// IsBlocked reports whether sub is denylisted. resolveAccess does not ask
// for the ADMIN_TOKEN identity.
func (d *denylist) IsBlocked(sub string) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.blocked[sub]
}

// Refresh reloads the denylist from the store (called after every write and
// by the periodic loop).
func (d *denylist) Refresh(ctx context.Context) error {
	subs, err := d.st.ListBlockedSubs(ctx)
	if err != nil {
		return err
	}
	next := make(map[string]bool, len(subs))
	for _, s := range subs {
		next[s] = true
	}
	d.mu.Lock()
	d.blocked = next
	d.loaded = true
	d.mu.Unlock()
	return nil
}

// run refreshes periodically; failures are logged and retried next tick.
func (d *denylist) run(ctx context.Context) {
	t := time.NewTicker(d.every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := d.Refresh(ctx); err != nil {
				d.log.Warn("denylist refresh failed", "err", err)
			}
		}
	}
}
