package usage

import (
	"sync"
	"time"
)

// Activity is one app request worth recording in app_activity_daily.
type Activity struct {
	Day    time.Time // DayOf the request in STATS_TZ
	Info   AppInfo
	Paired bool   // the request carried a valid device token
	TeamID string // team of that token's stream; "" = none
}

// ActivityRow is an app_activity_daily row; a NULL column is the zero value.
type ActivityRow struct {
	Day                         time.Time
	InstallID, AppVersion       string
	AppVersionCode, AndroidSDK  int
	AndroidRelease, DeviceModel string
	Paired                      bool
	TeamID                      string
}

const (
	// ActivityEvery is the minimum gap between two writes for an installation
	// whose day, version, paired flag and team are unchanged.
	ActivityEvery = 10 * time.Minute
	// activityMaxEntries bounds the throttle's memory against forged install ids.
	activityMaxEntries = 50000
	// UnpairedActivityLimit is how many installations requests without a
	// valid device token may record per calendar day, server-wide.
	UnpairedActivityLimit = 2000
)

// ActivityThrottle decides in memory which activities reach the database.
// It is safe for concurrent use.
type ActivityThrottle struct {
	mu      sync.Mutex
	entries map[string]activityEntry // by install id
}

type activityEntry struct {
	act Activity  // effective activity of the last admitted write
	at  time.Time // when it was admitted
}

// NewActivityThrottle returns an empty throttle.
func NewActivityThrottle() *ActivityThrottle {
	return &ActivityThrottle{entries: make(map[string]activityEntry)}
}

// Admit returns the effective activity and whether to write it. Within the
// remembered day, Paired stays true once seen and a request without a device
// token keeps the remembered TeamID. The write is due when nothing is
// remembered for the installation, when the day, app version, version code,
// effective Paired or TeamID differ, or ActivityEvery has passed since the
// last admitted write; Admit then remembers the effective activity and now.
// With the map full, an unknown installation is admitted without being
// remembered.
func (t *ActivityThrottle) Admit(now time.Time, a Activity) (Activity, bool) {
	id := a.Info.InstallID
	t.mu.Lock()
	defer t.mu.Unlock()
	prev, known := t.entries[id]
	eff := a
	if known && prev.act.Day.Equal(a.Day) {
		eff.Paired = prev.act.Paired || a.Paired
		if !a.Paired {
			eff.TeamID = prev.act.TeamID
		}
		p := prev.act
		if eff.Info.AppVersion == p.Info.AppVersion &&
			eff.Info.AppVersionCode == p.Info.AppVersionCode &&
			eff.Paired == p.Paired &&
			eff.TeamID == p.TeamID &&
			now.Sub(prev.at) < ActivityEvery {
			return eff, false
		}
	}
	if !known && len(t.entries) >= activityMaxEntries {
		return eff, true
	}
	t.entries[id] = activityEntry{act: eff, at: now}
	return eff, true
}

// Forget drops what is remembered for an installation.
func (t *ActivityThrottle) Forget(installID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.entries, installID)
}

// Sweep drops entries admitted ActivityEvery or more before now.
func (t *ActivityThrottle) Sweep(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, e := range t.entries {
		if now.Sub(e.at) >= ActivityEvery {
			delete(t.entries, id)
		}
	}
}

// Len reports how many installations are remembered.
func (t *ActivityThrottle) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.entries)
}

// ActivityCap counts, in memory, the installations that requests without a
// valid device token recorded on the current day, up to a limit, so forged
// install ids cannot add rows without bound. Seed carries the day's count
// over a restart. It is safe for concurrent use.
type ActivityCap struct {
	mu      sync.Mutex
	limit   int
	day     time.Time           // the counted day
	ids     map[string]struct{} // installations recorded that day
	refused bool                // an installation was refused that day
}

// NewActivityCap returns a cap of limit installations a day.
func NewActivityCap(limit int) *ActivityCap {
	return &ActivityCap{limit: limit, ids: make(map[string]struct{})}
}

// Seed counts installIDs as recorded on day, the limit notwithstanding: added
// to the count of the counted day, the start of a new count for a later day,
// ignored for an earlier one.
func (c *ActivityCap) Seed(day time.Time, installIDs []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case day.After(c.day):
		c.day, c.ids, c.refused = day, make(map[string]struct{}, len(installIDs)), false
	case day.Before(c.day):
		return
	}
	for _, id := range installIDs {
		c.ids[id] = struct{}{}
	}
}

// Admit reports whether a write without a device token for installID on day
// may go ahead: always for an installation already counted that day, for a
// new one while fewer than the limit are. A day after the counted one starts
// a new count; a request dated before it (finished around midnight) is
// refused. first is true for the day's first refusal of a new installation.
func (c *ActivityCap) Admit(day time.Time, installID string) (ok, first bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case day.After(c.day):
		c.day, c.ids, c.refused = day, make(map[string]struct{}), false
	case day.Before(c.day):
		return false, false
	}
	if _, counted := c.ids[installID]; counted {
		return true, false
	}
	if len(c.ids) < c.limit {
		c.ids[installID] = struct{}{}
		return true, false
	}
	first = !c.refused
	c.refused = true
	return false, first
}
