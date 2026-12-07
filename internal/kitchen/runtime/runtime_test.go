package runtime_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/home"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/skills"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

var supplierBuild struct {
	sync.Once
	path string
	err  error
}

func supplier(t *testing.T) string {
	t.Helper()
	supplierBuild.Do(func() {
		dir, err := os.MkdirTemp("", "runtime-supplier-")
		if err != nil {
			supplierBuild.err = err
			return
		}
		supplierBuild.path = filepath.Join(dir, "supplier")
		out, err := exec.Command("go", "build", "-buildvcs=false", "-o", supplierBuild.path, "../../../testdata/kitchen-skills").CombinedOutput()
		if err != nil {
			supplierBuild.err = errors.New(string(out) + err.Error())
		}
	})
	must(t, supplierBuild.err)
	return supplierBuild.path
}

func TestMain(m *testing.M) {
	result := m.Run()
	if supplierBuild.path != "" {
		os.RemoveAll(filepath.Dir(supplierBuild.path))
	}
	os.Exit(result)
}

type approved struct{}

func (approved) Verify(_ context.Context, i skills.Identity) (skills.Approval, error) {
	return skills.Approval{Identity: i, Kind: "owner-merge", EvidenceRef: "simulated-owner-merge-observation"}, nil
}

type fixture struct {
	base    string
	env     *home.Environment
	request skills.Request
	options kr.Options
	journal *transport.Journal
	runtime *kr.Runtime
	order   state.Order
}

func setup(t *testing.T, mode string) *fixture {
	t.Helper()
	f := &fixture{base: t.TempDir()}
	personal := filepath.Join(f.base, "personal")
	must(t, os.MkdirAll(personal, 0700))
	bin := filepath.Join(f.base, "bin")
	must(t, os.MkdirAll(bin, 0700))
	executable, err := os.Executable()
	must(t, err)
	script := "#!/bin/sh\ncase \"$1\" in\n--version) echo '2.1.63'; exit;;\n--help) echo '--strict-mcp-config --mcp-config --settings'; exit;;\nauth) echo '{\"loggedIn\":true}'; exit;;\nesac\nexec '" + strings.ReplaceAll(executable, "'", "'\"'\"'") + "' -test.run='^TestKitchenFakeProcess$' -- \"$@\"\n"
	must(t, os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0700))
	f.env, err = home.Prepare(home.Options{
		Home: filepath.Join(f.base, "home"), PersonalHome: personal, Launcher: "/bin/true",
		Environ: []string{"PATH=" + bin + ":/usr/local/go/bin:/usr/bin:/bin", "OSMIA_SERVICE_TOKEN=server-secret", "OSMIA_ORDER_ID=private-order-marker", "BASH_ENV=/personal/startup", "CODEX_HOME=/personal/codex", "GH_TOKEN=local-github-credential", "SSH_AUTH_SOCK=/local/agent"},
	})
	must(t, err)
	source := filepath.Join(f.base, "source")
	must(t, os.MkdirAll(source, 0700))
	git(t, source, "init", "-b", "main")
	must(t, os.WriteFile(filepath.Join(source, "README.md"), []byte("app"), 0600))
	git(t, source, "add", ".")
	git(t, source, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "initial")
	f.order = state.Order{ID: "private-order-marker", Conversation: "server-conversation-marker", Request: state.Request{
		Text: "Implement the requested endpoint.", Projects: []state.ProjectSelection{{Project: config.ProjectID("registry-project-marker"), Repository: source, SettingsRevision: 1}},
	}}
	w, err := workspace.Open(filepath.Join(f.base, "clone-records"), filepath.Join(f.base, "directories"), f.env)
	must(t, err)
	data, err := exec.Command(supplier(t), "artifact-one").Output()
	must(t, err)
	var artifact skills.Artifact
	must(t, json.Unmarshal(data, &artifact))
	artifactPath := filepath.Join(f.base, "artifact.json")
	must(t, os.WriteFile(artifactPath, data, 0600))
	digest := sha256.Sum256(data)
	f.request = skills.Request{Home: f.env.Home, Environment: f.env, Targets: map[string]string{"claude": "fixture-claude", "codex": "fixture-codex"},
		Intent: skills.Intent{Locator: artifactPath, Identity: skills.Identity{Source: artifact.Source, Digest: hex.EncodeToString(digest[:]), ArtifactRef: "controlled-artifact", ApprovalRef: "simulated-merge", Scope: "catalog-index-content", Protocol: skills.Protocol}},
	}
	consumer, err := skills.Open(filepath.Join(f.base, "skills-state"), skills.ProcessAdapter{Executable: supplier(t), Arguments: []string{mode}}, approved{})
	must(t, err)
	f.journal, err = transport.OpenJournal(filepath.Join(f.base, "transport"))
	must(t, err)
	t.Cleanup(func() { f.journal.Close() })
	f.options = kr.Options{Directory: filepath.Join(f.base, "execution-records"), Workspaces: w, Environment: f.env, Skills: consumer, Journal: f.journal}
	f.runtime, err = kr.Open(f.options)
	must(t, err)
	_, err = f.runtime.Prepare(context.Background(), f.order, "claude")
	must(t, err)
	return f
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("local git: %v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

type backend struct {
	start  func(context.Context, kr.Launch, kr.Observer) (kr.Submission, error)
	resume func(context.Context, kr.Launch, kr.Observer) (kr.Submission, error)
	stop   func(context.Context, kr.StopRequest) (kr.StopResult, error)
}

func (b backend) Name() string { return "claude" }
func (b backend) Start(c context.Context, l kr.Launch, o kr.Observer) (kr.Submission, error) {
	return b.start(c, l, o)
}
func (b backend) Resume(c context.Context, l kr.Launch, o kr.Observer) (kr.Submission, error) {
	return b.resume(c, l, o)
}
func (b backend) Stop(c context.Context, s kr.StopRequest) (kr.StopResult, error) {
	return b.stop(c, s)
}

func TestKitchenRuntimeNeutralLaunchAndDurableObservations(t *testing.T) {
	t.Parallel()
	f := setup(t, "complete")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var child *kr.Child
	var observer kr.Observer
	var launch kr.Launch
	b := backend{start: func(ctx context.Context, l kr.Launch, o kr.Observer) (kr.Submission, error) {
		launch, observer = l, o
		cmd, err := l.Environment.BackendCommand(ctx, "claude", l.Directory, []string{"--runtime-process"})
		if err != nil {
			return kr.Submission{Acceptance: kr.NotStarted, Evidence: "home diagnostics refused launch"}, err
		}
		cmd.Stdin = strings.NewReader(l.Task)
		var result kr.Submission
		child, result, err = kr.StartProcess(cmd, filepath.Join(f.base, "output"))
		if err != nil {
			return result, err
		}
		if err := o(child.Started()); err != nil {
			return result, err
		}
		return kr.Submission{Acceptance: kr.Accepted, Evidence: "fixture CLI acknowledged intended native session", NativeSession: "neutral-native-session", Process: &child.Process}, nil
	}}
	result, err := f.runtime.Start(ctx, f.order.ID, f.request, b)
	must(t, err)
	if result.Acceptance != kr.Accepted {
		t.Fatal("submission not recorded")
	}
	t.Cleanup(func() { cleanupChild(t, child) })
	cancel()
	waitFile(t, filepath.Join(launch.Directory, "fixture-ready"))
	if kr.Inspect(child.Process) != kr.Owned {
		t.Fatal("caller cancellation stopped active work")
	}
	neutral, err := json.Marshal(launch)
	must(t, err)
	output := read(t, child.Process.Stdout) + string(neutral)
	for _, secret := range []string{"private-order-marker", "server-conversation-marker", "registry-project-marker", "server-secret", "OSMIA_", "BASH_ENV=", "/personal/codex", "factory_context", "reporting tool"} {
		if strings.Contains(output, secret) {
			t.Fatalf("execution context contains forbidden inherited material: %s", secret)
		}
	}
	for _, expected := range []string{f.env.Home, "GH_TOKEN=local-github-credential", "SSH_AUTH_SOCK=/local/agent", "--strict-mcp-config", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "Implement the requested endpoint."} {
		if !strings.Contains(output, expected) {
			t.Fatalf("ordinary launch context missing %s", expected)
		}
	}
	if launch.SessionName == "" || launch.NotesIndex != filepath.Join(f.env.Home, "notes", "index.md") || len(launch.Repositories) != 1 {
		t.Fatal("neutral context incomplete")
	}
	if git(t, launch.Repositories[0].Directory, "rev-list", "--count", "HEAD") != "2" {
		t.Fatal("ordinary local VCS access did not create one commit")
	}
	record, err := f.runtime.Read(f.order.ID)
	must(t, err)
	if record.Phase != kr.Running || record.Skills == nil || record.Skills.State != "ready" {
		t.Fatal("running evidence or prepared provenance missing")
	}
	if _, err := f.runtime.Start(context.Background(), f.order.ID, f.request, b); err == nil {
		t.Fatal("duplicate lead admitted")
	}
	reopened, err := kr.Open(f.options)
	must(t, err)
	retained, err := reopened.Read(f.order.ID)
	must(t, err)
	if !reflect.DeepEqual(record, retained) {
		t.Fatal("restart lost session, clones, process or preparation evidence")
	}
	text := kr.Observation{ID: "prose-1", At: time.Now().UTC(), Kind: kr.Narration, Text: "Which endpoint should be public?"}
	must(t, observer(text))
	must(t, observer(text))
	amount := 0.12
	must(t, observer(kr.Observation{ID: "cost-1", At: time.Now().UTC(), Kind: kr.Spend, Cost: &state.Cost{USD: &amount, Coverage: state.Approximate, Helpers: "unavailable", Source: state.Provenance{Source: "fake-cli-usage", ObservedAt: time.Now().UTC()}}}))
	must(t, observer(kr.Observation{ID: "end-1", At: time.Now().UTC(), Kind: state.TurnEnded}))
	must(t, reopened.Flush(context.Background(), f.order.ID))
	must(t, reopened.Flush(context.Background(), f.order.ID))
	request, err := f.journal.Request(context.Background(), false)
	must(t, err)
	suppliedProse, startingCommits, skillsProvenance, costCoverage := false, false, false, false
	for _, upload := range request.Uploads {
		e := upload.Event
		if e.Message != nil {
			suppliedProse = e.Message.Author == state.Chef && e.Message.Text == text.Text
		}
		if e.Observation != nil {
			if len(e.Observation.StartingCommits) == 1 {
				startingCommits = e.Observation.StartingCommits[0].Commit == launch.Repositories[0].StartingCommit
			}
			if e.Observation.Skills != nil {
				skillsProvenance = e.Observation.Skills.Revision == f.request.Intent.Identity.Source.Revision
			}
			if e.Observation.Cost != nil {
				costCoverage = e.Observation.Cost.Coverage == state.Approximate && e.Observation.Cost.Helpers == "unavailable"
			}
		}
	}
	if !suppliedProse || !startingCommits || !skillsProvenance || !costCoverage {
		t.Fatal("conversation prose, commit, skills or spend evidence was lost during buffering")
	}
	if len(request.Uploads) != 6 {
		t.Fatalf("expected one of each external event after duplicate flush: %d", len(request.Uploads))
	}
	last, err := reopened.Read(f.order.ID)
	must(t, err)
	if last.Phase != kr.Quiet || kr.Inspect(child.Process) != kr.Owned {
		t.Fatal("quiet turn was conflated with remaining process")
	}
	b.resume = func(_ context.Context, l kr.Launch, o kr.Observer) (kr.Submission, error) {
		if l.NativeSession != "neutral-native-session" || l.Directory != launch.Directory || l.SessionName != launch.SessionName || l.Task != "Use the private endpoint." {
			t.Fatal("resume lost native context or replayed the initial brief")
		}
		must(t, o(kr.Observation{ID: "resume-started", At: time.Now().UTC(), Kind: state.TurnStarted}))
		return kr.Submission{Acceptance: kr.Accepted, Evidence: "native reply acknowledged", NativeSession: l.NativeSession}, nil
	}
	_, err = reopened.Resume(context.Background(), f.order.ID, "Use the private endpoint.", b)
	must(t, err)
	must(t, observer(kr.Observation{ID: "late-process-exit", At: time.Now().UTC(), Kind: kr.ProcessExited}))
	resumed, err := reopened.Read(f.order.ID)
	must(t, err)
	if resumed.Phase != kr.Running || len(resumed.History) != 1 {
		t.Fatal("late prior-process exit overwrote a newer running turn or invocation history")
	}
}

func TestKitchenRuntimePreparationAndSubmissionCertainty(t *testing.T) {
	t.Parallel()
	f := setup(t, "incompatible")
	calls := 0
	b := backend{start: func(context.Context, kr.Launch, kr.Observer) (kr.Submission, error) {
		calls++
		return kr.Submission{}, errors.New("lost acknowledgement")
	}}
	result, err := f.runtime.Start(context.Background(), f.order.ID, f.request, b)
	if err == nil || result.Acceptance != kr.NotStarted || calls != 0 {
		t.Fatal("incompatible skills admitted a chef")
	}
	consumer, err := skills.Open(filepath.Join(f.base, "skills-state"), skills.ProcessAdapter{Executable: supplier(t), Arguments: []string{"complete"}}, approved{})
	must(t, err)
	f.options.Skills = consumer
	f.runtime, err = kr.Open(f.options)
	must(t, err)
	result, err = f.runtime.Start(context.Background(), f.order.ID, f.request, b)
	if err == nil || result.Acceptance != kr.Unknown || calls != 1 {
		t.Fatalf("arbitrary failure was claimed not started: acceptance=%s calls=%d error=%v", result.Acceptance, calls, err)
	}
	record, err := f.runtime.Read(f.order.ID)
	must(t, err)
	restarted, err := kr.Open(f.options)
	must(t, err)
	if _, err := restarted.Start(context.Background(), f.order.ID, f.request, b); err == nil || calls != 1 {
		t.Fatal("uncertain launch was replayed")
	}
	must(t, restarted.Reconcile(f.order.ID, record.Attempt.ID, kr.Submission{Acceptance: kr.NotStarted, Evidence: "fake CLI journal proves request was rejected before acceptance"}, kr.Prepared, time.Now().UTC()))
	b.start = func(context.Context, kr.Launch, kr.Observer) (kr.Submission, error) {
		calls++
		return kr.Submission{Acceptance: kr.NotStarted, Evidence: "CLI rejected input before accepting work"}, errors.New("unsupported")
	}
	result, err = restarted.Start(context.Background(), f.order.ID, f.request, b)
	if err == nil || result.Acceptance != kr.NotStarted || calls != 2 {
		t.Fatal("proven no-start or native unavailability was lost")
	}
	retry, err := restarted.Read(f.order.ID)
	must(t, err)
	if retry.Workspace.Lead != record.Workspace.Lead || retry.Workspace.Directory != record.Workspace.Directory {
		t.Fatal("retry replaced lead or directory")
	}
	b.start = func(_ context.Context, l kr.Launch, o kr.Observer) (kr.Submission, error) {
		calls++
		must(t, o(kr.Observation{ID: "turn", At: time.Now().UTC(), Kind: state.TurnStarted}))
		must(t, o(kr.Observation{ID: "exit", At: time.Now().UTC(), Kind: kr.ProcessExited}))
		return kr.Submission{Acceptance: kr.Accepted, Evidence: "CLI acknowledged work", NativeSession: "native"}, nil
	}
	_, err = restarted.Start(context.Background(), f.order.ID, f.request, b)
	must(t, err)
	ended, err := restarted.Read(f.order.ID)
	must(t, err)
	if ended.Phase != kr.Uncertain {
		t.Fatal("process exit manufactured a completed turn")
	}
	if err := restarted.Reconcile(f.order.ID, ended.Attempt.ID, kr.Submission{Acceptance: kr.NotStarted, Evidence: "unrelated no-start claim"}, kr.Prepared, time.Now().UTC()); err == nil {
		t.Fatal("observed agent work was discarded")
	}
	if _, err := restarted.Resume(context.Background(), f.order.ID, "again", b); err == nil {
		t.Fatal("uncertain exit admitted a resume")
	}
	must(t, restarted.Reconcile(f.order.ID, ended.Attempt.ID, kr.Submission{Acceptance: kr.Accepted, Evidence: "native journal confirms interrupted work with retained state", NativeSession: "native"}, kr.Quiet, time.Now().UTC()))
	b.resume = func(context.Context, kr.Launch, kr.Observer) (kr.Submission, error) {
		return kr.Submission{Acceptance: kr.NotStarted, Evidence: "native CLI rejects this resume format before accepting new work", NativeSession: "native", ResumeUnavailable: true}, errors.New("unsupported native continuation")
	}
	unavailable, err := restarted.Resume(context.Background(), f.order.ID, "resume request", b)
	if err == nil || unavailable.Acceptance != kr.NotStarted || !unavailable.ResumeUnavailable || calls != 3 {
		t.Fatal("unsupported native resume triggered replacement or lost no-start proof")
	}
	if _, err := restarted.Start(context.Background(), f.order.ID, f.request, b); err == nil || calls != 3 {
		t.Fatal("native resume unavailability automatically replaced the lead")
	}
}

func TestKitchenRuntimeConcurrentDispatchAndPendingStop(t *testing.T) {
	t.Parallel()
	f := setup(t, "complete")
	entered, release := make(chan struct{}), make(chan struct{})
	b := backend{
		start: func(_ context.Context, _ kr.Launch, o kr.Observer) (kr.Submission, error) {
			close(entered)
			<-release
			must(t, o(kr.Observation{ID: "started", At: time.Now().UTC(), Kind: state.TurnStarted}))
			return kr.Submission{Acceptance: kr.Accepted, Evidence: "fake native acknowledgement", NativeSession: "native"}, nil
		},
		stop: func(context.Context, kr.StopRequest) (kr.StopResult, error) {
			return kr.StopResult{Stage: "requested", Evidence: "resumable interruption requested; native end not yet observed"}, nil
		},
	}
	completed := make(chan error, 1)
	go func() { _, err := f.runtime.Start(context.Background(), f.order.ID, f.request, b); completed <- err }()
	<-entered
	if _, err := f.runtime.Start(context.Background(), f.order.ID, f.request, b); err == nil {
		t.Fatal("concurrent duplicate lead admitted")
	}
	result, err := f.runtime.RequestStop(context.Background(), f.order.ID, "owner-interrupt", b)
	if err == nil || result.Stage != "requested" {
		t.Fatal("stop while dispatching was claimed confirmed")
	}
	retained, err := f.runtime.Read(f.order.ID)
	must(t, err)
	if len(retained.Stops) != 1 || retained.Stops[0].Attempted {
		t.Fatal("pending stop was not persisted independently of dispatch")
	}
	close(release)
	must(t, <-completed)
	restarted, err := kr.Open(f.options)
	must(t, err)
	result, err = restarted.DeliverStop(context.Background(), f.order.ID, "owner-interrupt", b)
	must(t, err)
	if result.Stage != "requested" {
		t.Fatal("signal request claimed immediate stop")
	}
	b.stop = func(context.Context, kr.StopRequest) (kr.StopResult, error) {
		t.Fatal("accepted stop was blindly redelivered")
		return kr.StopResult{}, nil
	}
	_, err = restarted.RequestStop(context.Background(), f.order.ID, "owner-interrupt", b)
	must(t, err)
	must(t, restarted.ConfirmStop(f.order.ID, "owner-interrupt", kr.StopResult{Stage: "confirmed", Evidence: "native CLI confirms interrupted turn, session retained"}))
	record, err := restarted.Read(f.order.ID)
	must(t, err)
	if record.Phase != kr.Quiet || record.NativeSession != "native" {
		t.Fatal("confirmed stop discarded native continuation")
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	must(t, err)
	return string(b)
}

func waitFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("fixture did not create %s", path)
		case <-tick.C:
		}
	}
}

func TestKitchenFakeProcess(t *testing.T) {
	for _, arg := range os.Args {
		if arg == "--runtime-process" {
			signals := make(chan os.Signal, 1)
			signal.Notify(signals, os.Interrupt)
			input, err := io.ReadAll(os.Stdin)
			if err != nil {
				os.Exit(4)
			}
			cwd, err := os.Getwd()
			if err != nil {
				os.Exit(5)
			}
			if strings.Contains(strings.Join(os.Args, " "), "--spawn-app") {
				executable, err := os.Executable()
				if err != nil {
					os.Exit(7)
				}
				app := exec.Command(executable, "-test.run=^TestKitchenFakeProcess$", "--", "--runtime-process", "--app")
				app.Dir = cwd
				if err := app.Start(); err != nil {
					os.Exit(8)
				}
				if err := os.WriteFile(filepath.Join(cwd, "fixture-child.pid"), []byte(strconv.Itoa(app.Process.Pid)), 0600); err != nil {
					os.Exit(9)
				}
			}
			if _, err := os.Stat(filepath.Join(cwd, "project-1", ".git")); err == nil {
				cmd := exec.Command("git", "-C", filepath.Join(cwd, "project-1"), "-c", "user.name=Chef", "-c", "user.email=chef@example.invalid", "commit", "--allow-empty", "-m", "local chef work")
				if _, err := cmd.CombinedOutput(); err != nil {
					os.Exit(10)
				}
			}
			json.NewEncoder(os.Stdout).Encode(struct {
				Arguments       []string
				Environment     []string
				Directory, Task string
			}{os.Args, os.Environ(), cwd, string(input)})
			ready := "fixture-ready"
			if strings.Contains(strings.Join(os.Args, " "), "--app") {
				ready = "fixture-app-ready"
			}
			if err := os.WriteFile(filepath.Join(cwd, ready), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
				os.Exit(6)
			}
			<-signals
			os.Stdout.WriteString("interrupted\\n")
			os.Exit(0)
		}
	}
}

type supplierGate struct {
	skills.Adapter
	entered chan struct{}
	release chan struct{}
}

func (g supplierGate) Check(ctx context.Context, request skills.CheckRequest) (skills.Compatibility, error) {
	result, err := g.Adapter.Check(ctx, request)
	close(g.entered)
	select {
	case <-ctx.Done():
		return result, ctx.Err()
	case <-g.release:
		return result, err
	}
}

func TestKitchenRuntimeStopDuringSkillsPreparationHoldsLaunch(t *testing.T) {
	t.Parallel()
	f := setup(t, "complete")
	gate := supplierGate{Adapter: skills.ProcessAdapter{Executable: supplier(t), Arguments: []string{"complete"}}, entered: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	unblock := func() { once.Do(func() { close(gate.release) }) }
	t.Cleanup(unblock)
	consumer, err := skills.Open(filepath.Join(f.base, "skills-state"), gate, approved{})
	must(t, err)
	f.options.Skills = consumer
	runtime, err := kr.Open(f.options)
	must(t, err)
	calls := 0
	b := backend{start: func(context.Context, kr.Launch, kr.Observer) (kr.Submission, error) {
		calls++
		return kr.Submission{}, errors.New("unexpected start")
	},
		stop: func(context.Context, kr.StopRequest) (kr.StopResult, error) {
			return kr.StopResult{Stage: "confirmed", Evidence: "no native work was invoked before the pending stop"}, nil
		}}
	type outcome struct {
		result kr.Submission
		err    error
	}
	finished := make(chan outcome, 1)
	go func() {
		result, err := runtime.Start(context.Background(), f.order.ID, f.request, b)
		finished <- outcome{result, err}
	}()
	<-gate.entered
	pending, err := runtime.RequestStop(context.Background(), f.order.ID, "stop-before-launch", b)
	if err == nil || pending.Stage != "requested" {
		t.Fatal("stop during preparation was claimed delivered")
	}
	unblock()
	result := <-finished
	if result.err == nil || result.result.Acceptance != kr.NotStarted || calls != 0 {
		t.Fatal("pending stop admitted work after skills synchronization")
	}
	record, err := runtime.Read(f.order.ID)
	must(t, err)
	if record.Attempt.ID != "" || record.Phase != kr.Prepared || len(record.Stops) != 1 {
		t.Fatal("pre-launch stop lost its pending identity or manufactured execution")
	}
	confirmed, err := runtime.DeliverStop(context.Background(), f.order.ID, "stop-before-launch", b)
	must(t, err)
	if confirmed.Stage != "confirmed" {
		t.Fatal("empty invocation could not reconcile its stop")
	}
}
