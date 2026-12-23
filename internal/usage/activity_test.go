package usage

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

const testInstall = "6f1c2e3a-5b1f-4c2e-9a77-0d3b2f6a9c10"

var (
	actT0  = time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	actDay = time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
)

func testActivity() Activity {
	return Activity{
		Day: actDay,
		Info: AppInfo{
			InstallID:      testInstall,
			AppVersion:     "1.11.0",
			AppVersionCode: 41,
			AndroidSDK:     30,
			AndroidRelease: "11",
			DeviceModel:    "Cat S62 Pro",
		},
	}
}

func admitExpect(t *testing.T, th *ActivityThrottle, now time.Time, a Activity, want bool) Activity {
	t.Helper()
	eff, ok := th.Admit(now, a)
	if ok != want {
		t.Fatalf("Admit at %s (%+v) = %v, want %v", now.Format(time.TimeOnly), a, ok, want)
	}
	return eff
}

func TestActivityThrottle(t *testing.T) {
	th := NewActivityThrottle()
	a := testActivity()
	at := func(n int) time.Time { return actT0.Add(time.Duration(n) * time.Minute) }

	admitExpect(t, th, at(0), a, true)
	admitExpect(t, th, at(5), a, false)
	admitExpect(t, th, at(10), a, true)

	a.Info.AppVersion = "1.11.1"
	admitExpect(t, th, at(11), a, true)

	a.Info.AppVersionCode = 42
	admitExpect(t, th, at(12), a, true)

	a.Paired = true
	admitExpect(t, th, at(13), a, true)

	a.TeamID = "T1"
	eff := admitExpect(t, th, at(14), a, true)
	if !eff.Paired || eff.TeamID != "T1" {
		t.Fatalf("effective after team change = Paired %v TeamID %q, want true T1", eff.Paired, eff.TeamID)
	}
	admitExpect(t, th, at(15), a, false)
}

func TestActivityThrottleTokenlessKeepsPaired(t *testing.T) {
	th := NewActivityThrottle()
	paired := testActivity()
	paired.Paired, paired.TeamID = true, "T1"
	tokenless := testActivity()

	admitExpect(t, th, actT0, paired, true)
	for _, step := range []struct {
		after time.Duration
		want  bool
	}{{time.Minute, false}, {10 * time.Minute, true}} {
		eff := admitExpect(t, th, actT0.Add(step.after), tokenless, step.want)
		if !eff.Paired || eff.TeamID != "T1" {
			t.Fatalf("+%v tokenless: effective Paired %v TeamID %q, want true T1", step.after, eff.Paired, eff.TeamID)
		}
	}
}

func TestActivityThrottleNewDay(t *testing.T) {
	loc := warsaw(t)
	th := NewActivityThrottle()
	lateEvening := time.Date(2026, 12, 8, 23, 55, 0, 0, loc)
	afterMidnight := time.Date(2026, 12, 9, 0, 1, 0, 0, loc)

	paired := testActivity()
	paired.Day = DayOf(lateEvening, loc)
	paired.Paired, paired.TeamID = true, "T1"
	admitExpect(t, th, lateEvening, paired, true)

	next := testActivity()
	next.Day = DayOf(afterMidnight, loc)
	eff := admitExpect(t, th, afterMidnight, next, true)
	if eff.Paired || eff.TeamID != "" {
		t.Fatalf("next day: effective Paired %v TeamID %q, want false and empty", eff.Paired, eff.TeamID)
	}
	if !eff.Day.Equal(next.Day) {
		t.Fatalf("next day: effective Day %s, want %s", FormatDay(eff.Day), FormatDay(next.Day))
	}
}

func TestActivityThrottleForgetSweep(t *testing.T) {
	th := NewActivityThrottle()
	a := testActivity()
	admitExpect(t, th, actT0, a, true)
	th.Forget(testInstall)
	admitExpect(t, th, actT0.Add(time.Minute), a, true)

	th = NewActivityThrottle()
	other := testActivity()
	other.Info.InstallID = "0d3b2f6a-9c10-4c2e-9a77-6f1c2e3a5b1f"
	admitExpect(t, th, actT0, a, true)
	admitExpect(t, th, actT0.Add(5*time.Minute), other, true)
	th.Sweep(actT0.Add(10 * time.Minute))
	if n := th.Len(); n != 1 {
		t.Fatalf("Len after Sweep = %d, want 1", n)
	}
	admitExpect(t, th, actT0.Add(10*time.Minute), other, false)
}

func installID(i int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012x", i)
}

func TestActivityThrottleBounded(t *testing.T) {
	th := NewActivityThrottle()
	a := testActivity()
	for i := 0; i < activityMaxEntries+1; i++ {
		a.Info.InstallID = installID(i)
		admitExpect(t, th, actT0, a, true)
	}
	if n := th.Len(); n != activityMaxEntries {
		t.Fatalf("Len = %d, want %d", n, activityMaxEntries)
	}
	a.Info.InstallID = installID(activityMaxEntries)
	for i := 1; i <= 3; i++ {
		admitExpect(t, th, actT0.Add(time.Duration(i)*time.Second), a, true)
	}
	if n := th.Len(); n != activityMaxEntries {
		t.Fatalf("Len after repeats = %d, want %d", n, activityMaxEntries)
	}
}

// Concurrent Admit, Forget and Sweep; the check is the race detector (the
// package's tests run under -race).
func TestActivityThrottleConcurrent(t *testing.T) {
	th := NewActivityThrottle()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			a := testActivity()
			for i := 0; i < 1000; i++ {
				a.Info.InstallID = installID(i % 50)
				now := actT0.Add(time.Duration(i) * time.Second)
				switch (g + i) % 10 {
				case 0:
					th.Forget(a.Info.InstallID)
				case 1:
					th.Sweep(now)
				default:
					th.Admit(now, a)
				}
			}
		}(g)
	}
	wg.Wait()
}

// The cap counts installations per day: one counted keeps writing after the
// limit is reached, a new one is refused (the first refusal of the day is
// flagged), and a later day starts from zero. A request of a day before the
// counted one is refused.
func TestActivityCap(t *testing.T) {
	c := NewActivityCap(UnpairedActivityLimit)
	admit := func(when string, day time.Time, id string, wantOK, wantFirst bool) {
		t.Helper()
		if ok, first := c.Admit(day, id); ok != wantOK || first != wantFirst {
			t.Fatalf("%s: Admit(%s, %s) = %v, %v; want %v, %v", when, FormatDay(day), id, ok, first, wantOK, wantFirst)
		}
	}
	for i := range UnpairedActivityLimit {
		admit("below the limit", actDay, installID(i), true, false)
	}
	admit("one over", actDay, installID(UnpairedActivityLimit), false, true)
	admit("two over", actDay, installID(UnpairedActivityLimit+1), false, false)
	admit("one over again", actDay, installID(UnpairedActivityLimit), false, false)
	admit("counted", actDay, installID(0), true, false)
	admit("counted, last", actDay, installID(UnpairedActivityLimit-1), true, false)

	next := actDay.AddDate(0, 0, 1)
	admit("next day", next, installID(UnpairedActivityLimit), true, false)
	for i := 1; i < UnpairedActivityLimit; i++ {
		admit("next day, below the limit", next, installID(UnpairedActivityLimit+i), true, false)
	}
	admit("next day, one over", next, installID(0), false, true)
	admit("the day before", actDay, installID(UnpairedActivityLimit), false, false)
}

// Seed counts installations already recorded on a day: they keep writing and
// take their place in the limit. A seed of a day before the counted one
// changes nothing, a later day starts a new count from the seed, and the
// count may start above the limit.
func TestActivityCapSeed(t *testing.T) {
	admit := func(c *ActivityCap, when string, day time.Time, id string, wantOK, wantFirst bool) {
		t.Helper()
		if ok, first := c.Admit(day, id); ok != wantOK || first != wantFirst {
			t.Fatalf("%s: Admit(%s, %s) = %v, %v; want %v, %v", when, FormatDay(day), id, ok, first, wantOK, wantFirst)
		}
	}

	c := NewActivityCap(3)
	admit(c, "before the seed", actDay, installID(0), true, false)
	c.Seed(actDay, []string{installID(0), installID(1)})
	admit(c, "seeded", actDay, installID(1), true, false)
	admit(c, "third", actDay, installID(2), true, false)
	admit(c, "over the limit", actDay, installID(3), false, true)

	c.Seed(actDay.AddDate(0, 0, -1), []string{installID(4)})
	admit(c, "after a seed of the day before", actDay, installID(4), false, false)

	next := actDay.AddDate(0, 0, 1)
	c.Seed(next, []string{installID(5), installID(6), installID(7), installID(8)})
	admit(c, "next day, seeded above the limit", next, installID(8), true, false)
	admit(c, "next day, new", next, installID(0), false, true)
	admit(c, "the counted day before", actDay, installID(0), false, false)
}

func TestActivityCapConcurrent(t *testing.T) {
	c := NewActivityCap(100)
	var wg sync.WaitGroup
	var mu sync.Mutex
	admitted := map[string]bool{}
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				id := installID(g*1000 + i)
				day := actDay.AddDate(0, 0, i/100)
				if ok, _ := c.Admit(day, id); ok && day.Equal(actDay) {
					mu.Lock()
					admitted[id] = true
					mu.Unlock()
				}
			}
		}(g)
	}
	wg.Wait()
	if len(admitted) > 100 {
		t.Fatalf("installations admitted on the first day = %d, want at most 100", len(admitted))
	}
}
