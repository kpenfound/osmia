package skills_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/home"
	"github.com/kpenfound/osmia/internal/kitchen/notes"
	"github.com/kpenfound/osmia/internal/kitchen/skills"
)

var supplierBuild struct {
	sync.Once
	path string
	err  error
}

func supplier(t *testing.T) string {
	t.Helper()
	supplierBuild.Do(func() {
		dir, err := os.MkdirTemp("", "controlled-supplier-")
		if err != nil {
			supplierBuild.err = err
			return
		}
		supplierBuild.path = filepath.Join(dir, "supplier")
		cmd := exec.Command("go", "build", "-buildvcs=false", "-o", supplierBuild.path, "../../../testdata/kitchen-skills")
		if output, err := cmd.CombinedOutput(); err != nil {
			supplierBuild.err = errors.New(string(output) + err.Error())
		}
	})
	if supplierBuild.err != nil {
		t.Fatal(supplierBuild.err)
	}
	return supplierBuild.path
}

func TestMain(m *testing.M) {
	result := m.Run()
	if supplierBuild.path != "" {
		os.RemoveAll(filepath.Dir(supplierBuild.path))
	}
	os.Exit(result)
}

type approvalObservation struct {
	identity skills.Identity
	merged   bool
}

func (a *approvalObservation) Verify(_ context.Context, _ skills.Identity) (skills.Approval, error) {
	if !a.merged {
		return skills.Approval{}, errors.New("unmerged proposal supplier-secret-value")
	}
	return skills.Approval{Identity: a.identity, Kind: "owner-merge", EvidenceRef: "fake-external-owner-merge-observation"}, nil
}

type fixture struct {
	base       string
	home       string
	state      string
	executable string
	env        *home.Environment
	intent     skills.Intent
	artifact   skills.Artifact
	approval   *approvalObservation
}

func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{base: t.TempDir(), executable: supplier(t)}
	f.home = filepath.Join(f.base, "shared home ; $literal")
	f.state = filepath.Join(f.base, "records")
	personal := filepath.Join(f.base, "personal")
	must(t, os.MkdirAll(personal, 0700))
	var err error
	f.env, err = home.Prepare(home.Options{
		Home: f.home, PersonalHome: personal, Launcher: "/bin/true",
		Environ: []string{"PATH=/usr/local/go/bin:/usr/bin:/bin", "GH_TOKEN=environment-secret-value"},
	})
	must(t, err)
	f.revision(t, "one")
	f.approval = &approvalObservation{identity: f.intent.Identity, merged: true}
	_, err = notes.Initialize(f.home)
	must(t, err)
	return f
}

func (f *fixture) revision(t *testing.T, revision string) {
	t.Helper()
	b, err := exec.Command(f.executable, "artifact-"+revision).Output()
	must(t, err)
	must(t, json.Unmarshal(b, &f.artifact))
	source := filepath.Join(f.base, "source-"+revision)
	must(t, os.MkdirAll(source, 0700))
	path := filepath.Join(source, "artifact.json")
	must(t, os.WriteFile(path, b, 0400))
	f.intent = skills.Intent{Locator: path, Identity: skills.Identity{
		Source: f.artifact.Source, Digest: hash(b), ArtifactRef: "controlled-fixture-" + revision,
		ApprovalRef: "simulated-owner-merge-" + revision, Scope: "catalog-index-content", Protocol: skills.Protocol,
	}}
}

func (f *fixture) consumer(t *testing.T, mode string, arguments ...string) *skills.Consumer {
	t.Helper()
	args := append([]string{mode}, arguments...)
	c, err := skills.Open(f.state, skills.ProcessAdapter{Executable: f.executable, Arguments: args}, f.approval)
	must(t, err)
	return c
}

func (f *fixture) request() skills.Request {
	return skills.Request{Intent: f.intent, Home: f.home, Environment: f.env, Targets: map[string]string{"claude": "fixture-claude", "codex": "fixture-codex"}}
}

func (f *fixture) prepare(t *testing.T, mode string) skills.Attempt {
	t.Helper()
	a, err := f.consumer(t, mode).Prepare(context.Background(), f.request())
	must(t, err)
	return a
}

func TestApprovedCatalogCopiesRefreshAndNotes(t *testing.T) {
	f := setup(t)
	if len(f.artifact.Catalog) != 2 || len(f.artifact.Entries) != 10 {
		t.Fatal("fixture must declare both complete skills, support, attribution and indices")
	}
	sentinels := preserve(t, f)
	original := filepath.Join(f.base, "source-one", "original.txt")
	must(t, os.WriteFile(original, []byte("# preview\nChoose useful checks and disclose what you did not exercise.\n"), 0400))
	sentinels[original] = read(t, original)
	c := f.consumer(t, "complete")
	starts := 0
	must(t, c.WithPrepared(context.Background(), f.request(), func(a skills.Attempt) error {
		if a.State != "ready" || a.Identity != f.intent.Identity || !a.Verified || a.Approval == nil || a.Installation.Attempt != a.ID {
			t.Fatal("admission lacks verified matching provenance")
		}
		starts++
		return nil
	}))
	first, err := c.Status(f.home)
	must(t, err)
	allInstalled(t, f)
	checkPreserved(t, sentinels)
	installed := filepath.Join(f.home, ".claude/skills/preview/SKILL.md")
	must(t, os.WriteFile(installed, []byte("local experiment"), 0600))
	if read(t, original) != sentinels[original] {
		t.Fatal("installed edits wrote through into source")
	}
	status, err := c.Status(f.home)
	must(t, err)
	if status.Current.State == "ready" {
		t.Fatal("changed installed evidence retained readiness")
	}
	must(t, os.WriteFile(installed, []byte(sentinels[original]), 0600))
	repeated := f.prepare(t, "complete")
	if repeated.State != "ready" || repeated.ID == first.Current.ID {
		t.Fatalf("repeat must synchronize under a fresh attempt: %+v", repeated)
	}
	renamed := filepath.Join(f.base, "source-unavailable")
	must(t, os.Rename(filepath.Dir(f.intent.Locator), renamed))
	allInstalled(t, f)
	must(t, os.Rename(renamed, filepath.Dir(f.intent.Locator)))
	project, err := notes.ProjectPath(f.home, "dashboard")
	must(t, err)
	must(t, os.WriteFile(project, []byte("fixture command and observed local port"), 0600))
	must(t, os.Remove(filepath.Join(f.home, "notes", "general.md")))
	must(t, os.Rename(project, filepath.Join(f.home, "notes", "local-lessons.md")))
	_, err = notes.Initialize(f.home)
	must(t, err)
	if _, err := os.Stat(filepath.Join(f.home, "notes", "general.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("deleted notes were regenerated")
	}
	sentinels[filepath.Join(f.home, "notes", "local-lessons.md")] = "fixture command and observed local port"
	f.revision(t, "two")
	if err := c.WithPrepared(context.Background(), f.request(), func(skills.Attempt) error { starts++; return nil }); err == nil || starts != 1 {
		t.Fatal("unmerged proposal admitted a new chef")
	}
	f.approval.identity = f.intent.Identity
	refreshed := f.prepare(t, "complete")
	if refreshed.State != "ready" || refreshed.Identity != f.intent.Identity {
		t.Fatalf("owner merged refresh not ready: %+v", refreshed)
	}
	allInstalled(t, f)
	for _, p := range []string{".claude/skills/startup/SKILL.md", ".agents/skills/startup/SKILL.md", "guidance/startup/example.txt", "guidance/startup/LICENSE"} {
		if _, err := os.Stat(filepath.Join(f.home, p)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("dropped managed file remains: %s", p)
		}
	}
	checkPreserved(t, sentinels)
	record, err := c.Status(f.home)
	must(t, err)
	if len(record.History) < 3 || record.History[0].Identity.Source.Revision != strings.Repeat("1", 40) {
		t.Fatal("approved source history was discarded")
	}
}

func TestSupplierFailuresHoldNewChefsAndRedactDiagnostics(t *testing.T) {
	for _, mode := range []string{"acquire-fail", "wrong-source", "incompatible", "zero-empty", "malformed", "partial", "interrupt", "stale", "wrong-home", "wrong-revision", "missing-entry", "no-drop"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t)
			if a := f.prepare(t, "complete"); a.State != "ready" {
				t.Fatal(a)
			}
			sentinels := preserve(t, f)
			f.revision(t, "two")
			f.approval.identity = f.intent.Identity
			c := f.consumer(t, mode)
			started := false
			err := c.WithPrepared(context.Background(), f.request(), func(skills.Attempt) error { started = true; return nil })
			if err == nil || started {
				t.Fatal("incomplete refresh admitted a chef")
			}
			r, err := c.Status(f.home)
			must(t, err)
			if r.Current.State == "ready" || r.Current.Reason == "" || r.Current.Stage == "" || r.Current.Repair == "" || r.Installed.Identity.Source.Revision != strings.Repeat("1", 40) {
				t.Fatalf("failure lost the current hold or previous ownership: %+v", r)
			}
			b, err := json.Marshal(r)
			must(t, err)
			assertRedacted(t, string(b))
			files, err := os.ReadDir(f.state)
			must(t, err)
			for _, file := range files {
				if strings.HasSuffix(file.Name(), ".json") {
					assertRedacted(t, read(t, filepath.Join(f.state, file.Name())))
				}
			}
			checkPreserved(t, sentinels)
		})
	}
}

func TestMissingApprovalSupplierAndIntegrityRemainPending(t *testing.T) {
	for _, scenario := range []string{"absent-supplier", "absent-verifier", "unmerged", "mutable-revision", "wrong-digest", "token-source", "partial-catalog", "bad-environment", "unsupported-version"} {
		t.Run(scenario, func(t *testing.T) {
			f := setup(t)
			var adapter skills.Adapter = skills.ProcessAdapter{Executable: f.executable, Arguments: []string{"complete"}}
			var approvals skills.ApprovalVerifier = f.approval
			r := f.request()
			switch scenario {
			case "absent-supplier":
				adapter = nil
			case "absent-verifier":
				approvals = nil
			case "unmerged":
				f.approval.merged = false
			case "mutable-revision":
				r.Intent.Identity.Source.Revision = "main"
			case "wrong-digest":
				r.Intent.Identity.Digest = strings.Repeat("0", 64)
			case "token-source":
				r.Intent.Identity.Source.Repository = "https://private:supplier-secret-value@supplier.invalid/?token=private"
			case "partial-catalog":
				f.artifact.Entries = f.artifact.Entries[:len(f.artifact.Entries)-1]
				b, err := json.Marshal(f.artifact)
				must(t, err)
				must(t, os.WriteFile(f.intent.Locator, b, 0600))
				r.Intent.Identity.Digest = hash(b)
			case "bad-environment":
				r.Environment = nil
			case "unsupported-version":
				r.Targets["codex"] = "unknown"
			}
			if scenario != "unmerged" {
				f.approval.identity = r.Intent.Identity
			}
			c, err := skills.Open(f.state, adapter, approvals)
			must(t, err)
			started := false
			err = c.WithPrepared(context.Background(), r, func(skills.Attempt) error { started = true; return nil })
			if err == nil || started {
				t.Fatal("unverified supplier admitted a chef")
			}
			record, err := c.Status(f.home)
			must(t, err)
			if record.Current.State == "ready" || record.Current.Repair == "" {
				t.Fatal("missing actionable hold")
			}
			b, err := json.Marshal(record)
			must(t, err)
			assertRedacted(t, string(b))
		})
	}
}

func TestUnsafeDestinationsCollisionsAndSharedCopiesAreRefused(t *testing.T) {
	for _, scenario := range []string{"redirect", "collision", "escape", "protected", "hardlink"} {
		t.Run(scenario, func(t *testing.T) {
			f := setup(t)
			sentinels := preserve(t, f)
			mode := "complete"
			var arguments []string
			switch scenario {
			case "redirect":
				must(t, os.Symlink(filepath.Join(f.base, "personal"), filepath.Join(f.home, ".agents", "skills", "preview")))
			case "collision":
				path := filepath.Join(f.home, ".claude/skills/preview/SKILL.md")
				must(t, os.MkdirAll(filepath.Dir(path), 0700))
				must(t, os.WriteFile(path, []byte("unmanaged owner content"), 0600))
				sentinels[path] = "unmanaged owner content"
			case "escape", "protected":
				f.artifact.Entries[0].Path = "../outside"
				if scenario == "protected" {
					f.artifact.Entries[0].Path = ".codex/auth.json"
				}
				b, err := json.Marshal(f.artifact)
				must(t, err)
				must(t, os.WriteFile(f.intent.Locator, b, 0600))
				f.intent.Identity.Digest = hash(b)
				f.approval.identity = f.intent.Identity
			case "hardlink":
				mode = "hardlink"
				path := filepath.Join(f.base, "source-one", "original.txt")
				must(t, os.WriteFile(path, []byte("# preview\nChoose useful checks and disclose what you did not exercise.\n"), 0400))
				sentinels[path] = read(t, path)
				arguments = []string{path}
			}
			sentinels[f.intent.Locator] = read(t, f.intent.Locator)
			c := f.consumer(t, mode, arguments...)
			started := false
			err := c.WithPrepared(context.Background(), f.request(), func(skills.Attempt) error { started = true; return nil })
			if err == nil || started {
				t.Fatal("unsafe installation admitted a chef")
			}
			checkPreserved(t, sentinels)
		})
	}
}

func TestInterruptedPreparationRequiresCompatibleRepair(t *testing.T) {
	f := setup(t)
	if a := f.prepare(t, "complete"); a.State != "ready" {
		t.Fatal(a)
	}
	sentinels := preserve(t, f)
	f.revision(t, "two")
	f.approval.identity = f.intent.Identity
	sentinels[f.intent.Locator] = read(t, f.intent.Locator)
	a := f.prepare(t, "interrupt")
	if a.State != "interrupted" {
		t.Fatalf("interruption not held: %+v", a)
	}
	for _, mode := range []string{"recover-busy", "recover-stale", "incompatible"} {
		if a := f.prepare(t, mode); a.State == "ready" {
			t.Fatalf("unsafe repair admitted: %s", mode)
		}
	}
	started := false
	must(t, f.consumer(t, "complete").WithPrepared(context.Background(), f.request(), func(repaired skills.Attempt) error {
		if repaired.State != "ready" || repaired.Identity != f.intent.Identity {
			t.Fatalf("repair did not validate the intended revision: %+v", repaired)
		}
		started = true
		return nil
	}))
	if !started {
		t.Fatal("validated repair did not admit the new chef")
	}
	allInstalled(t, f)
	checkPreserved(t, sentinels)
}

func TestCrashAndConcurrentWriterCannotClearPreparationHold(t *testing.T) {
	f := setup(t)
	sentinels := preserve(t, f)
	marker := filepath.Join(f.base, "supplier-partial")
	request, err := json.Marshal(f.request().Intent)
	must(t, err)
	child := exec.Command(os.Args[0], "-test.run=^TestConsumerCrashProcess$")
	child.Env = append(os.Environ(),
		"OSMIA_SKILLS_CONSUMER_CHILD=1", "FIXTURE_HOME="+f.home, "FIXTURE_STATE="+f.state,
		"FIXTURE_ADAPTER="+f.executable, "FIXTURE_MARKER="+marker, "FIXTURE_INTENT="+string(request),
	)
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var output bytes.Buffer
	child.Stdout = &output
	child.Stderr = &output
	must(t, child.Start())
	childReaped := false
	defer func() {
		if !childReaped {
			_ = syscall.Kill(-child.Process.Pid, syscall.SIGKILL)
			_ = child.Wait()
		}
	}()
	deadline := time.After(10 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		select {
		case <-deadline:
			t.Fatal("controlled supplier did not reach partial write")
		case <-time.After(10 * time.Millisecond):
		}
	}
	c := f.consumer(t, "complete")
	if _, err := c.Prepare(context.Background(), f.request()); err == nil {
		t.Fatal("concurrent writer acquired shared home")
	}
	must(t, syscall.Kill(-child.Process.Pid, syscall.SIGKILL))
	_ = child.Wait()
	childReaped = true
	r, err := c.Status(f.home)
	must(t, err)
	if r.Current.State != "interrupted" || r.Incomplete == nil || r.Current.Identity != f.intent.Identity || r.Current.Repair == "" {
		t.Fatalf("restart lost durable interruption: %+v", r)
	}
	if a := f.prepare(t, "recover-busy"); a.State != "interrupted" {
		t.Fatal("vanished consumer cleared active supplier hold")
	}
	if a := f.prepare(t, "complete"); a.State != "ready" {
		t.Fatalf("restart repair failed: %+v", a)
	}
	checkPreserved(t, sentinels)
}

func TestConsumerCrashProcess(t *testing.T) {
	if os.Getenv("OSMIA_SKILLS_CONSUMER_CHILD") != "1" {
		return
	}
	var intent skills.Intent
	must(t, json.Unmarshal([]byte(os.Getenv("FIXTURE_INTENT")), &intent))
	env, err := home.Prepare(home.Options{
		Home: os.Getenv("FIXTURE_HOME"), PersonalHome: filepath.Join(filepath.Dir(os.Getenv("FIXTURE_HOME")), "personal"),
		Launcher: "/bin/true", Environ: []string{"PATH=/usr/bin:/bin"},
	})
	must(t, err)
	approval := &approvalObservation{identity: intent.Identity, merged: true}
	c, err := skills.Open(os.Getenv("FIXTURE_STATE"), skills.ProcessAdapter{
		Executable: os.Getenv("FIXTURE_ADAPTER"), Arguments: []string{"wait", os.Getenv("FIXTURE_MARKER")},
	}, approval)
	must(t, err)
	_, err = c.Prepare(context.Background(), skills.Request{
		Intent: intent, Home: env.Home, Environment: env, Targets: map[string]string{"claude": "fixture-claude", "codex": "fixture-codex"},
	})
	must(t, err)
	t.Fatal("consumer was expected to be killed while synchronization remained in progress")
}

func TestSupplierOutputIsNotPersistedAsCapabilityEvidence(t *testing.T) {
	f := setup(t)
	a := f.prepare(t, "leaky-extra-capability")
	if a.State != "ready" {
		t.Fatal(a)
	}
	b, err := json.Marshal(a)
	must(t, err)
	assertRedacted(t, string(b))
}

func allInstalled(t *testing.T, f *fixture) {
	t.Helper()
	for _, e := range f.artifact.Entries {
		b := read(t, filepath.Join(f.home, e.Path))
		if hash([]byte(b)) != e.Digest {
			t.Fatalf("missing or changed %s", e.Path)
		}
		if strings.Contains(b, "consumer-v1") || strings.Contains(b, f.intent.Identity.ApprovalRef) {
			t.Fatalf("orchestration content in %s", e.Path)
		}
	}
	if !strings.Contains(read(t, filepath.Join(f.home, ".codex/AGENTS.md")), "preview") ||
		!strings.Contains(read(t, filepath.Join(f.home, ".claude/CLAUDE.md")), "preview") {
		t.Fatal("both ordinary indices must describe the catalog")
	}
}

func preserve(t *testing.T, f *fixture) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, p := range []string{
		filepath.Join(f.home, "notes", "owner.md"), filepath.Join(f.home, ".codex", "auth.json"),
		filepath.Join(f.home, ".claude", ".credentials.json"), filepath.Join(f.home, ".cache", "compiler"),
		filepath.Join(f.home, ".codex", "sessions", "session.json"), filepath.Join(f.home, ".claude", "sessions", "native"),
		filepath.Join(f.home, "unmanaged.txt"), filepath.Join(f.home, ".agents", "skills", "unmanaged", "SKILL.md"),
		filepath.Join(f.base, "personal", "private"), filepath.Join(f.base, "other-kitchen", "notes", "general.md"),
		filepath.Join(f.base, "orders", "accepted-order.json"), f.intent.Locator,
	} {
		content := "preserved:" + filepath.Base(p)
		if p == f.intent.Locator {
			content = read(t, p)
		} else {
			must(t, os.MkdirAll(filepath.Dir(p), 0700))
			must(t, os.WriteFile(p, []byte(content), 0600))
		}
		files[p] = content
	}
	return files
}

func checkPreserved(t *testing.T, files map[string]string) {
	t.Helper()
	for path, expected := range files {
		if actual := read(t, path); actual != expected {
			t.Fatalf("unrelated content changed: %s", path)
		}
	}
}

func assertRedacted(t *testing.T, text string) {
	t.Helper()
	for _, secret := range []string{"supplier-secret-value", "environment-secret-value", "token=private", "private@"} {
		if strings.Contains(text, secret) {
			t.Fatalf("diagnostics disclosed %s", secret)
		}
	}
}

func hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	must(t, err)
	return string(b)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
