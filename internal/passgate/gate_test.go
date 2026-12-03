package passgate

import (
	"testing"
	"time"
)

func TestScansAreDueOnlyForChangesAndTime(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var changes uint64
	g := &Gate{Changes: func() uint64 { return changes }, Now: func() time.Time { return now }, Settle: func() time.Duration { return 5 * time.Second }}
	expect := func(want bool, when string) {
		t.Helper()
		if got := g.Due(); got != want {
			t.Fatalf("%s: due=%v", when, got)
		}
	}
	scan := func(ok bool, deadline time.Time) { g.Begin()(ok, deadline) }
	expect(true, "before the first scan")
	scan(true, time.Time{})
	expect(false, "after a scan")
	now = now.Add(5 * time.Second)
	expect(true, "once the first scan settles")
	scan(true, time.Time{})
	expect(false, "after the settling scan")
	now = now.Add(10 * time.Second)
	expect(false, "while idle")
	now = now.Add(DefaultIdle)
	expect(true, "after the idle time")
	scan(true, time.Time{})
	changes++
	expect(true, "after a change")
	scan(true, time.Time{})
	now = now.Add(4 * time.Second)
	expect(false, "before the change settles")
	now = now.Add(time.Second)
	expect(true, "when the change settles")
	scan(true, now.Add(3*time.Second))
	now = now.Add(2 * time.Second)
	expect(false, "before the deadline")
	now = now.Add(time.Second)
	expect(true, "at the deadline")
	scan(false, time.Time{})
	expect(true, "after a failed scan")
	end := g.Begin()
	changes++
	end(true, time.Time{})
	expect(true, "after a change during the scan")
	scan(true, time.Time{})
	end = g.Begin()
	g.Reset()
	end(true, time.Time{})
	expect(true, "after a reset during the scan")
}

func TestScansWithoutACounterAreAlwaysDue(t *testing.T) {
	t.Parallel()
	g := &Gate{}
	g.Begin()(true, time.Time{})
	if !g.Due() {
		t.Fatal("scan skipped without a counter")
	}
}
