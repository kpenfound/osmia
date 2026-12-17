package machine

import "time"

// WatchPullRequest observes closure or merge. Only delivered work waits on that alone.
const WatchPullRequest = "watch-pull-request"

// Liveness is what currently keeps a subject from being stalled.
type Liveness struct {
	// Work counts the subject's turns and operations that are running or
	// queued to run.
	Work int
	// Decisions counts the open decisions that name the subject.
	Decisions int
	// Dependency is true while the subject waits on another live subject.
	Dependency bool
	// Until is the deadline of an external wait, such as a pull request
	// poll or a provider limit reset. The zero time is no wait.
	Until time.Time
}

// Stalled reports whether a non-terminal subject has nothing that will move
// it: no work, no open decision, no live dependency and no external wait that
// is still running.
func (l Liveness) Stalled(now time.Time) bool {
	return l.Work == 0 && l.Decisions == 0 && !l.Dependency && !l.Until.After(now)
}
