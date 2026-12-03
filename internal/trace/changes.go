package trace

import "sync/atomic"

var changes atomic.Uint64

// Changes counts commits to every trace this process has open, and hints that
// execution capacity changed. Two equal readings mean no such change landed
// between them.
func Changes() uint64 { return changes.Load() }
