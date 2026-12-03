// Package passgate decides whether a periodic scan has anything new to see.
package passgate

import (
	"sync"
	"time"
)

// DefaultIdle is the longest a scan waits while nothing it counts changes. It
// bounds the delay of work that depends on time or on state outside the
// service.
const DefaultIdle = 30 * time.Second

// Gate compares a change counter with the count before the last scan. A
// failed scan, a due deadline and an elapsed idle or settle time also make
// the next scan due. Idle time is measured on both the monotonic clock and
// Now, so a scan is due when either has moved far enough.
type Gate struct {
	// Changes counts everything a scan can react to. A nil Changes makes every
	// scan due.
	Changes func() uint64
	// Idle defaults to DefaultIdle.
	Idle time.Duration
	// Settle is how long after a change one more scan is due, for work that
	// waits a short time before it acts. Zero asks for none.
	Settle func() time.Duration
	// Now defaults to time.Now.
	Now func() time.Time

	mu       sync.Mutex
	scanned  bool
	resets   int
	seen     uint64
	at       time.Time
	clock    time.Time
	settle   time.Time
	deadline time.Time
}

func (g *Gate) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

// Due reports whether a scan can find something the last one did not.
func (g *Gate) Due() bool {
	if g.Changes == nil {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.scanned || g.Changes() != g.seen {
		return true
	}
	idle := g.Idle
	if idle <= 0 {
		idle = DefaultIdle
	}
	now := g.now()
	return time.Since(g.at) >= idle || now.Sub(g.clock) >= idle ||
		!g.settle.IsZero() && !now.Before(g.settle) ||
		!g.deadline.IsZero() && !now.Before(g.deadline)
}

// Reset makes the next scan due.
func (g *Gate) Reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.scanned = false
	g.resets++
}

// Begin starts a scan and returns the function that ends it. Changes that land
// during the scan make the next one due. The end function takes the scan's
// success and the earliest time it found work waiting for, or zero.
func (g *Gate) Begin() func(ok bool, deadline time.Time) {
	var seen uint64
	if g.Changes != nil {
		seen = g.Changes()
	}
	started := g.now()
	g.mu.Lock()
	resets := g.resets
	g.mu.Unlock()
	return func(ok bool, deadline time.Time) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if !g.scanned || seen != g.seen {
			g.settle = time.Time{}
			if g.Settle != nil {
				if wait := g.Settle(); wait > 0 {
					g.settle = started.Add(wait)
				}
			}
		} else if !g.settle.IsZero() && !started.Before(g.settle) {
			g.settle = time.Time{}
		}
		g.scanned, g.seen, g.deadline = ok && resets == g.resets, seen, deadline
		g.at, g.clock = time.Now(), started
	}
}
