package skills

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
)

// ProcessAdapter invokes a separately configured trusted protocol adapter without a shell.
// No executable or artifact is configured by default. Supplier stdout/stderr is private.
type ProcessAdapter struct {
	Executable  string
	Arguments   []string
	Environment []string
}

type boundedBuffer struct{ bytes.Buffer }

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > 4<<20 {
		return 0, errors.New("adapter response exceeds limit")
	}
	return b.Buffer.Write(p)
}

func (a ProcessAdapter) call(ctx context.Context, operation string, input, output any, env []string, dir string) error {
	if !filepath.IsAbs(a.Executable) {
		return errors.New("configure an absolute trusted adapter executable")
	}
	body, err := json.Marshal(input)
	if err != nil {
		return errors.New("cannot encode adapter request")
	}
	request, err := json.Marshal(WireRequest{Protocol: Protocol, Operation: operation, Input: body})
	if err != nil {
		return errors.New("cannot encode adapter envelope")
	}
	cmd := exec.CommandContext(ctx, a.Executable, a.Arguments...)
	cmd.Env = append([]string{}, env...)
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(request)
	cmd.Stderr = io.Discard
	var response boundedBuffer
	cmd.Stdout = &response
	if err := cmd.Run(); err != nil {
		return errors.New("adapter operation did not return completion evidence")
	}
	if err := decode(response.Bytes(), output); err != nil {
		return errors.New("adapter returned malformed completion evidence")
	}
	return nil
}

func decode(b []byte, value any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil {
		return err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return errors.New("expected exactly one JSON value")
	}
	return nil
}

// Acquire invokes the configured acquisition bridge with no inherited personal environment.
func (a ProcessAdapter) Acquire(ctx context.Context, i Intent) (Acquired, error) {
	var result Acquired
	err := a.call(ctx, "acquire", i, &result, a.Environment, "/")
	return result, err
}

// Check asks the adapter to check the artifact against installed versions and runtime.
func (a ProcessAdapter) Check(ctx context.Context, r CheckRequest) (Compatibility, error) {
	var result Compatibility
	err := a.call(ctx, "check", r, &result, a.Environment, "/")
	return result, err
}

// Sync passes the explicit home and effective kitchen environment to synchronization.
func (a ProcessAdapter) Sync(ctx context.Context, r Invocation) (SyncResult, error) {
	var result SyncResult
	err := a.call(ctx, "sync", r, &result, r.Environment, r.Home)
	return result, err
}

// Reconcile requests documented inspection and recovery before another writer.
func (a ProcessAdapter) Reconcile(ctx context.Context, r Invocation) (RecoveryResult, error) {
	var result RecoveryResult
	err := a.call(ctx, "reconcile", r, &result, r.Environment, r.Home)
	return result, err
}
