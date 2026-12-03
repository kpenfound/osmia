package workspace

import (
	"context"
	"io/fs"
	"time"

	"github.com/kpenfound/agentcore/vcs"
)

// Provider is the version control backend of one set of workspaces on a
// project's clone: everything the service asks of version control goes
// through it. A commit is the backend's immutable revision ID, and a branch
// is a named, movable pointer at one: a Git branch, or a Jujutsu bookmark. A
// Worktree is one checked-out workspace: its Path is the directory an agent's
// files come from and its Branch the branch the workspace works on.
//
// Every operation that makes a commit moves no branch unless its
// documentation says so, and is deterministic for its arguments but for a
// Jujutsu rebase that conflicts; conflicted paths come back sorted. The
// methods are documented on Git, and where Jujutsu differs, on Jujutsu.
type Provider interface {
	vcs.Provider

	// Workspace lookup and upkeep.
	Workspace(ctx context.Context, name string) (Worktree, bool, error)
	Prune(ctx context.Context) error

	// Branches and history.
	Branch(ctx context.Context, name string) (string, bool, error)
	Ancestor(ctx context.Context, commit, tip string) (bool, error)
	Known(ctx context.Context, commit string) (bool, error)
	MergeBase(ctx context.Context, a, b string) (string, error)
	Integrated(ctx context.Context, head, onto string) (bool, error)
	Commit(ctx context.Context, revision string) (Commit, error)
	Diff(ctx context.Context, base, candidate string) (string, error)
	ChangedPaths(ctx context.Context, base, candidate string) ([]string, error)
	Markers(ctx context.Context, commit string, paths []string) ([]string, error)
	StoredConflicts(ctx context.Context, commit string) ([]string, error)
	Tree(ctx context.Context, commit string) (fs.FS, error)
	Export(ctx context.Context, commit, dir string) error
	ExportValidated(ctx context.Context, commit, dir string, validate func(string) error) error

	// Making commits.
	Snapshot(ctx context.Context, w Worktree, base string) (string, error)
	Squash(ctx context.Context, base, candidate, message string, at time.Time) (string, error)
	Rebase(ctx context.Context, onto, head, message string, at time.Time) (string, []string, error)
	RebaseFrom(ctx context.Context, base, onto, head, message string, at time.Time) (string, []string, error)
	Replay(ctx context.Context, head, onto string, at time.Time) (string, []string, error)
	ReplayFrom(ctx context.Context, base, head, onto string, at time.Time) (string, []string, error)

	// Change identity.
	Change(ctx context.Context, w Worktree) (string, error)
	ChangeOf(ctx context.Context, commit string) (string, error)
	Carry(ctx context.Context, commit, change string) (string, error)

	// Recording a workspace's files between commits.
	Record(ctx context.Context, w Worktree) (string, error)
	Changed(ctx context.Context, w Worktree, since string) ([]string, error)

	// Telling the files a snapshot leaves out from those it records.
	Stray(ctx context.Context, w Worktree, dir string) ([]string, error)

	// Moving a workspace, and replaying in it with conflicts to resolve.
	Move(ctx context.Context, w Worktree, from, to string) error
	Advance(ctx context.Context, w Worktree, from, to string) error
	ReplayIn(ctx context.Context, w Worktree, onto string, at time.Time) (string, []string, error)
	ReplayInFrom(ctx context.Context, w Worktree, base, onto string, at time.Time) (string, []string, error)
	ContinueReplay(ctx context.Context, w Worktree, at time.Time) (string, []string, error)
	Replaying(ctx context.Context, w Worktree) (string, []string, bool, error)
	MarkedFiles(w Worktree, paths []string) ([]string, error)

	// Remotes.
	Remote(ctx context.Context, repository string) (string, error)
	Fetch(ctx context.Context, remote, branch string) (string, error)
	RemoteBranch(ctx context.Context, remote, branch string) (string, bool, error)
	Push(ctx context.Context, remote, commit, branch, expected string) error
	FastForward(ctx context.Context, remote, commit, branch string) (FastForwardResult, error)

	// Restoring the backend's own state after an interrupted operation.
	// Jujutsu Checkpoint requires the ownership context supplied by LocalStep;
	// callers use LocalStep to keep checkpoint, commands and settlement in one
	// clone lock hold. Recover runs at startup before operations are dispatched.
	Checkpoint(ctx context.Context, operation string, at time.Time) error
	Settle(ctx context.Context, operation string) error
	Recover(ctx context.Context) ([]string, error)
}

var _ Provider = (*Git)(nil)
