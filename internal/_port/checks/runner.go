package checks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/checkselect"
	"github.com/kpenfound/osmia/internal/engine"
	"github.com/kpenfound/osmia/internal/ghlog"
	"github.com/kpenfound/osmia/internal/redact"
)

// ReviewChecks lists and runs the project's checks in a disposable export of
// a candidate. Implementations must not inherit delivery or provider
// credentials.
type ReviewChecks interface {
	// List returns the link of every check, with collections expanded to
	// their items.
	List(ctx context.Context, dir string, identity Identity) ([]string, error)
	// Check runs the checks the links select, or every check without links,
	// until ctx ends; callers bound it by the project's checks_timeout. It
	// calls ReportLaunch each time a dagger check process has started.
	Check(ctx context.Context, dir string, identity Identity, links []string) (CheckResult, error)
}

// TopLevelChecks is a ReviewChecks that can list unexpanded checks for breadth
// selection. Callers fall back to the expanded listing when it is unavailable.
type TopLevelChecks interface {
	ReviewChecks
	// ListTopLevel returns Dagger's top-level checks, leaving collections
	// unexpanded. An error leaves the expanded-list selection path available.
	ListTopLevel(ctx context.Context, dir string, identity Identity) ([]string, error)
}

// ScopedChecks can list the expanded items of one Dagger-listed top-level
// check. An unavailable or failed scoped listing is a breadth failure.
type ScopedChecks interface {
	TopLevelChecks
	ListScoped(ctx context.Context, dir string, identity Identity, root string) ([]string, error)
}

// SkippingChecks is a ReviewChecks that can leave checks it names out of a run.
type SkippingChecks interface {
	ReviewChecks
	// CheckSkipping is Check without the checks the skip links select, which
	// already passed. A run that has nothing left to run passes.
	CheckSkipping(ctx context.Context, dir string, identity Identity, links, skip []string) (CheckResult, error)
}

// DaggerChecks runs the project's Dagger checks through the service's engine.
// The agent receives neither the engine endpoint nor command selection.
// Its zero value preserves anonymous checks and host engine selection.
type DaggerChecks struct {
	// Engine selects "auto" (also the empty value), "cloud", or a resolved
	// runner address. An address overrides host engine selection.
	Engine string
	// CloudToken authenticates checks, which also request candidate identity
	// in their exports.
	// Listings receive it only when Engine is "cloud".
	CloudToken string `json:"-"`
	// CIIdentityExport requests real candidate metadata in check exports.
	CIIdentityExport bool
	// Program is the Dagger CLI a Cloud rerun or a trace fetch runs; empty means "dagger" from
	// the search path.
	Program string
	// TraceTimeout bounds one trace fetch; zero means TraceFetchTimeout.
	TraceTimeout time.Duration
}

// Identity names the candidate checked by a unit, final review or session.
type Identity = api.CheckIdentity

// Preparation describes whether the check export carries the candidate identity.
// FallbackReason is empty when identity was not requested or was prepared.
type Preparation struct {
	CIIdentity     bool
	FallbackReason string
}

type CheckResult = api.CheckResult

func (d DaggerChecks) List(ctx context.Context, dir string, identity Identity) ([]string, error) {
	return d.list(ctx, dir, identity, true)
}

func (d DaggerChecks) ListTopLevel(ctx context.Context, dir string, identity Identity) ([]string, error) {
	return d.list(ctx, dir, identity, false)
}

// ListScoped reads complete metadata for the items of one top-level check.
func (d DaggerChecks) ListScoped(ctx context.Context, dir string, identity Identity, root string) ([]string, error) {
	return d.list(ctx, dir, identity, true, root)
}

func (d DaggerChecks) list(ctx context.Context, dir string, identity Identity, all bool, roots ...string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	links, err := checkselect.List(ctx, all, roots, func(ctx context.Context, stdout, stderr io.Writer, args ...string) (int, error) {
		exit, _, err := d.daggerOutput(ctx, dir, identity, false, stdout, stderr, args...)
		return exit, err
	})
	if err != nil {
		return nil, &redactedError{message: lastLines(redact.Secrets(err.Error(), redact.KnownSecrets()...), 5), cause: err}
	}
	for i, link := range links {
		links[i] = redact.Secrets(link, redact.KnownSecrets()...)
	}
	return links, nil
}

// Command is the record of the check runs for links: each dagger check in the
// order it runs, joined by && because a failed run stops the rest. Empty links
// select every check.
func Command(links []string) []string {
	var command []string
	for i, addresses := range checkselect.Invocations(links) {
		if i > 0 {
			command = append(command, "&&")
		}
		command = append(append(command, "dagger"), checkArgs(addresses)...)
	}
	return command
}

// ResultCommand returns the commands actually started by the runner, or the
// selection's command for runners that do not supply execution details.
func ResultCommand(result CheckResult, links []string) []string {
	if result.Command != nil {
		return result.Command
	}
	return Command(links)
}

// CheckParallelism is the number of checks one dagger check run runs at once.
const CheckParallelism = 4

func checkArgs(addresses []string) []string {
	return append([]string{"check", "--progress=report", "--parallel", strconv.Itoa(CheckParallelism)}, addresses...)
}

func skipArgs(addresses, skip []string) []string {
	args := checkArgs(nil)
	for _, link := range skip {
		args = append(args, "--skip", link)
	}
	return append(args, addresses...)
}

// Check runs links as the separate dagger check runs they need, in one export
// and one after another so no more than four checks run at once. A run whose
// report shows failed checks reruns them once. A check that
// passes its rerun counts as passed and is listed in Flaky. Failed checks do
// not stop later invocations. Refusals and infrastructure errors stop the run.
// Output holds every run's report, and TraceURL is the latest trace link Dagger
// printed while any run streamed its output, kept when a later run prints none
// and when the runs end by timeout or cancellation. The link is read only when
// the checks have a CloudToken, and a TraceObserver in ctx hears it as soon as
// it is printed.
func (d DaggerChecks) Check(ctx context.Context, dir string, identity Identity, links []string) (CheckResult, error) {
	return d.CheckSkipping(ctx, dir, identity, links, nil)
}

// CheckSkipping is Check without the checks the skip links select.
func (d DaggerChecks) CheckSkipping(ctx context.Context, dir string, identity Identity, links, skip []string) (CheckResult, error) {
	env, preparation, cleanup, err := d.prepare(ctx, dir, identity, d.CIIdentityExport || d.CloudToken != "")
	if err != nil {
		return CheckResult{ExitCode: -1, CIIdentityFallback: preparation.FallbackReason}, redactError(err)
	}
	defer cleanup()
	invocations := checkselect.Invocations(links)
	run := checkRun{checks: d, dir: dir, env: env, labelled: len(invocations) > 1}
	run.result.CIIdentityFallback = preparation.FallbackReason
	exitCode := 0
	for _, addresses := range invocations {
		if err := run.view(ctx, addresses, skip); err != nil || run.result.Refusal != "" {
			return run.result, redactError(err)
		}
		if run.result.ExitCode != 0 {
			exitCode = run.result.ExitCode
			if len(FailedChecks(run.result.Output)) == 0 {
				return run.result, nil
			}
		}
		if ctx.Err() != nil {
			break
		}
	}
	run.result.ExitCode = exitCode
	return run.result, nil
}

const maxRerunFailures = 10

type checkRun struct {
	checks   DaggerChecks
	dir      string
	env      []string
	result   CheckResult
	output   strings.Builder
	labelled bool
}

func (r *checkRun) view(ctx context.Context, addresses, skip []string) error {
	flaky := slices.Clone(skip)
	for {
		args := checkArgs(addresses)
		if len(flaky) > 0 {
			args = skipArgs(addresses, flaky)
		}
		exit, report, err := r.attempt(ctx, args)
		r.result.ExitCode, r.result.Refusal = exit, refusal(report, exit)
		if len(flaky) > 0 && reportNothingSelected.MatchString(r.result.Refusal) {
			r.result.ExitCode, r.result.Refusal = 0, ""
			return nil
		}
		if err != nil || exit == 0 {
			return err
		}
		failed := FailedChecks(report)
		if len(failed) == 0 || len(failed) > maxRerunFailures || slices.ContainsFunc(failed, func(link string) bool { return slices.Contains(flaky, link) }) {
			return nil
		}
		passed, err := r.rerun(ctx, failed)
		r.result.Flaky = append(r.result.Flaky, passed...)
		if err != nil || len(passed) < len(failed) {
			return err
		}
		flaky = append(flaky, passed...)
	}
}

func (r *checkRun) rerun(ctx context.Context, failed []string) ([]string, error) {
	r.labelled = true
	allPassed := true
	for _, addresses := range checkselect.Invocations(failed) {
		exit, _, err := r.attempt(ctx, checkArgs(addresses))
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, err
		}
		allPassed = allPassed && err == nil && exit == 0
	}
	if allPassed {
		return failed, nil
	}
	latest := FailedChecks(r.output.String())
	return slices.DeleteFunc(slices.Clone(failed), func(link string) bool { return slices.Contains(latest, link) }), nil
}

func (r *checkRun) attempt(ctx context.Context, args []string) (int, string, error) {
	if len(r.result.Command) > 0 {
		r.result.Command = append(r.result.Command, "&&")
	}
	r.result.Command = append(append(r.result.Command, "dagger"), args...)
	var output bytes.Buffer
	var sink io.Writer = &output
	var scan *traceScanner
	if r.checks.CloudToken != "" {
		scan = newTraceScanner(r.result.TraceURL, traceObserverFrom(ctx))
		sink = &scanned{output: &output, scan: scan}
	}
	exit, err := r.checks.run(ctx, r.dir, r.env, sink, args...)
	if scan != nil {
		scan.Flush()
		r.result.TraceURL = scan.URL()
	}
	report := redact.Secrets(output.String(), redact.KnownSecrets()...)
	if r.labelled {
		r.endLine()
		fmt.Fprintf(&r.output, "$ dagger %s\n", strings.Join(args, " "))
	}
	r.output.WriteString(report)
	if r.labelled {
		r.endLine()
	}
	r.result.Output = r.output.String()
	return exit, report, err
}

func (r *checkRun) endLine() {
	if text := r.output.String(); text != "" && !strings.HasSuffix(text, "\n") {
		r.output.WriteString("\n")
	}
}

func (d DaggerChecks) dagger(ctx context.Context, dir string, identity Identity, withIdentity bool, output io.Writer, args ...string) (int, Preparation, error) {
	return d.daggerOutput(ctx, dir, identity, withIdentity, output, output, args...)
}

func (d DaggerChecks) daggerOutput(ctx context.Context, dir string, identity Identity, withIdentity bool, stdout, stderr io.Writer, args ...string) (int, Preparation, error) {
	env, preparation, cleanup, err := d.prepare(ctx, dir, identity, withIdentity)
	if err != nil {
		return -1, preparation, redactError(err)
	}
	defer cleanup()
	exit, err := d.runOutput(ctx, dir, env, stdout, stderr, args...)
	return exit, preparation, redactError(err)
}

func redactError(err error) error {
	if err == nil {
		return nil
	}
	clean := redact.Secrets(err.Error(), redact.KnownSecrets()...)
	if clean != err.Error() {
		return &redactedError{message: clean, cause: err}
	}
	return err
}

func (d DaggerChecks) prepare(ctx context.Context, dir string, identity Identity, withIdentity bool) (env []string, preparation Preparation, cleanup func(), err error) {
	redact.Register(d.CloudToken)
	if err := engine.ValidateDockerSelectors(d.Engine, os.Getenv); err != nil {
		return nil, Preparation{}, nil, err
	}
	if d.Engine == "cloud" && d.CloudToken == "" {
		return nil, Preparation{}, nil, errors.New("cloud engine requires a Dagger Cloud token")
	}
	home, err := os.MkdirTemp("", "osmia-check-home-")
	if err != nil {
		return nil, Preparation{}, nil, err
	}
	cleanup = func() { os.RemoveAll(home) }
	env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home, "NO_COLOR=1"}
	if withIdentity {
		if err := prepareIdentity(ctx, dir, env, identity); err != nil {
			preparation.FallbackReason = redact.Secrets(err.Error(), redact.KnownSecrets()...)
			if removeErr := os.RemoveAll(filepath.Join(dir, ".git")); removeErr != nil {
				cleanup()
				return nil, preparation, nil, fmt.Errorf("remove export metadata for anonymous checks: %w", removeErr)
			}
			ghlog.Logger(ctx).WarnContext(ctx, "check export uses anonymous Git identity", "candidate", redact.Secrets(identity.Candidate, redact.KnownSecrets()...), "reason", preparation.FallbackReason)
		} else {
			preparation.CIIdentity = true
		}
	}
	if !preparation.CIIdentity {
		initialise := exec.CommandContext(ctx, "git", "init", "--quiet", dir)
		initialise.Env = env
		if out, err := initialise.CombinedOutput(); err != nil {
			cleanup()
			return nil, preparation, nil, fmt.Errorf("git init: %w: %s", err, out)
		}
	}
	return env, preparation, cleanup, nil
}

func (d DaggerChecks) run(ctx context.Context, dir string, env []string, output io.Writer, args ...string) (int, error) {
	return d.runOutput(ctx, dir, env, output, output, args...)
}

func (d DaggerChecks) runOutput(ctx context.Context, dir string, env []string, stdout, stderr io.Writer, args ...string) (int, error) {
	cmd := exec.CommandContext(ctx, "dagger", args...)
	cmd.Dir = dir
	cmd.Env = slices.Clone(env)
	if d.Engine == "" || d.Engine == "auto" {
		for _, name := range []string{"DOCKER_HOST", "_EXPERIMENTAL_DAGGER_RUNNER_HOST", "DAGGER_X_RELEASE"} {
			if value := os.Getenv(name); value != "" {
				cmd.Env = append(cmd.Env, name+"="+value)
			}
		}
		if os.Getenv("DOCKER_HOST") == "" {
			if hostHome, err := os.UserHomeDir(); err == nil {
				socket := filepath.Join(hostHome, ".docker", "run", "docker.sock")
				if info, err := os.Stat(socket); err == nil && info.Mode()&os.ModeSocket != 0 {
					cmd.Env = append(cmd.Env, "DOCKER_HOST=unix://"+socket)
				}
			}
		}
	} else {
		cmd.Env = append(cmd.Env, "DAGGER_ENGINE="+d.Engine)
		if strings.HasPrefix(d.Engine, "docker-container://") {
			if host := os.Getenv("DOCKER_HOST"); host != "" {
				cmd.Env = append(cmd.Env, "DOCKER_HOST="+host)
			}
		}
		if d.Engine != "cloud" {
			cmd.Env = append(cmd.Env, "_EXPERIMENTAL_DAGGER_RUNNER_HOST="+d.Engine)
		}
		if release := os.Getenv("DAGGER_X_RELEASE"); release != "" {
			cmd.Env = append(cmd.Env, "DAGGER_X_RELEASE="+release)
		}
	}
	isCheck := len(args) > 0 && args[0] == "check"
	isPreview := len(args) > 0 && (args[0] == "call" || args[0] == "core")
	if d.CloudToken != "" && (isCheck || isPreview || d.Engine == "cloud") {
		cmd.Env = append(cmd.Env, "DAGGER_CLOUD_TOKEN="+d.CloudToken)
	}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Start()
	if err == nil {
		if isCheck {
			ReportLaunch(ctx)
		}
		err = cmd.Wait()
	}
	exit := -1
	if cmd.ProcessState != nil {
		exit = cmd.ProcessState.ExitCode()
	}
	if ctx.Err() != nil {
		return exit, ctx.Err()
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exit, nil
	}
	return exit, err
}

type checkOutput struct {
	mu        sync.Mutex
	limit     int
	text      []byte
	truncated bool
}

func (b *checkOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.text = append(b.text, p...)
	if over := len(b.text) - b.limit; over > 0 {
		for over < len(b.text) && !utf8.RuneStart(b.text[over]) {
			over++
		}
		b.text = append(b.text[:0], b.text[over:]...)
		b.truncated = true
	}
	return len(p), nil
}
func (b *checkOutput) String() string { b.mu.Lock(); defer b.mu.Unlock(); return string(b.text) }

func lastLines(text string, n int) string {
	lines := slices.DeleteFunc(strings.Split(strings.TrimSpace(text), "\n"), func(l string) bool { return strings.TrimSpace(l) == "" })
	return strings.Join(lines[max(len(lines)-n, 0):], "\n")
}

type redactedError struct {
	message string
	cause   error
}

func (e *redactedError) Error() string { return e.message }
func (e *redactedError) Unwrap() error { return e.cause }
