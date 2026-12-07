package kitchenjourney

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/kitchen/recovery"
	"github.com/kpenfound/osmia/internal/kitchen/skills"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/kitchenfixture"
)

type supplierConfiguration struct {
	Intent       skills.Intent
	Executable   string
	Arguments    []string
	ApprovalFile string
}

func readJSON(t *testing.T, path string, value any) {
	t.Helper()
	fixturekit.Must(t, json.Unmarshal([]byte(readFile(t, path)), value))
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	fixturekit.Must(t, err)
	return string(b)
}

func putJSON(t *testing.T, path string, value any) {
	t.Helper()
	b, err := json.Marshal(value)
	fixturekit.Must(t, err)
	kitchenfixture.Put(t, path, string(b), 0600)
}

func selectRevisionTwo(t *testing.T, f *kitchenfixture.Rig, cfg *supplierConfiguration) {
	t.Helper()
	b, err := exec.Command(cfg.Executable, "artifact-two").Output()
	fixturekit.Must(t, err)
	var artifact skills.Artifact
	fixturekit.Must(t, json.Unmarshal(b, &artifact))
	digest := sha256.Sum256(b)
	cfg.Intent = skills.Intent{Locator: filepath.Join(filepath.Dir(f.SupplierConfig), "source-two", "artifact.json"), Identity: skills.Identity{
		Source: artifact.Source, Digest: hex.EncodeToString(digest[:]), ArtifactRef: "controlled-connected-artifact-two",
		ApprovalRef: "simulated-owner-merge-two", Scope: "catalog-index-content", Protocol: skills.Protocol,
	}}
	kitchenfixture.Put(t, cfg.Intent.Locator, string(b), 0400)
}

func observeApproval(t *testing.T, cfg supplierConfiguration, kind string) {
	t.Helper()
	evidence := "simulated-external-owner-merge-observation"
	if kind == "unmerged-proposal" {
		evidence = "simulated-open-unmerged-proposal"
	}
	putJSON(t, cfg.ApprovalFile, skills.Approval{Identity: cfg.Intent.Identity, Kind: kind, EvidenceRef: evidence})
}

func supplierStatus(t *testing.T, f *kitchenfixture.Rig) skills.Record {
	t.Helper()
	c, err := skills.Open(filepath.Join(f.LocalDirectory(), "skills"), nil, nil)
	fixturekit.Must(t, err)
	r, err := c.Status(f.Home)
	fixturekit.Must(t, err)
	return r
}

func awaitSkillsHold(t *testing.T, f *kitchenfixture.Rig, order state.Order, stateName, stage, previousAttempt string) skills.Record {
	t.Helper()
	c, err := skills.Open(filepath.Join(f.LocalDirectory(), "skills"), nil, nil)
	fixturekit.Must(t, err)
	var r skills.Record
	kitchenfixture.Await(t, stateName+" skills hold at "+stage, func() bool {
		r, err = c.Status(f.Home)
		return err == nil && r.Current.ID != previousAttempt && r.Current.State == stateName && r.Current.Stage == stage
	}, func() string {
		b, _ := json.Marshal(r)
		return string(b) + "\n" + f.Output.String()
	})
	kitchenfixture.Await(t, "owner-visible skills repair", func() bool {
		var out transport.ConnectionsResponse
		err := f.C.Do(context.Background(), "GET", api.Prefix+"/kitchens/connections", nil, &out)
		return err == nil && len(out.Kitchens) == 1 && slices.ContainsFunc(out.Kitchens[0].Capabilities, func(c transport.Capability) bool {
			return c.Name == "skills" && !c.Available && strings.Contains(c.Repair, r.Current.Reason)
		})
	}, f.Output.String)
	assertChefHeld(t, f, order)
	b, err := json.Marshal(r)
	fixturekit.Must(t, err)
	for _, secret := range []string{"supplier-secret-value", "token=private", "private@"} {
		if strings.Contains(string(b)+f.Output.String(), secret) {
			t.Fatalf("supplier diagnostics exposed %s", secret)
		}
	}
	if r.Current.Reason == "" || r.Current.Repair == "" {
		t.Fatal("hold lacks actionable repair prerequisites")
	}
	return r
}

func assertChefHeld(t *testing.T, f *kitchenfixture.Rig, order state.Order) {
	t.Helper()
	record := f.Record(t, order.ID)
	if record.Attempt.ID != "" || record.Begun {
		t.Fatal("new chef started without complete approved synchronization")
	}
	controls, err := f.C.KitchenOrderControls(context.Background(), order.ID)
	fixturekit.Must(t, err)
	if controls.Reservation != nil {
		t.Fatal("incomplete skills preparation reserved a launch")
	}
}

func directSkillsOrder(t *testing.T, f *kitchenfixture.Rig, operation state.OperationID) state.Order {
	t.Helper()
	out, err := f.C.SubmitKitchenOrder(context.Background(), api.KitchenOrderRequest{
		Operation: operation, Kitchen: kitchenfixture.KitchenID(), Projects: f.Projects,
		Text: "Check both applications and maintain useful PRs; leave merging to the owner.",
	})
	fixturekit.Must(t, err)
	return out.Order
}

func preserveKitchenState(t *testing.T, f *kitchenfixture.Rig) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, path := range []string{
		"notes/index.md", "notes/local-lessons.md", ".codex/auth.json", ".claude/.credentials.json",
		".cache/compiler", ".codex/sessions/retained", ".claude/sessions/retained",
		".agents/skills/unmanaged/SKILL.md", "unmanaged.txt",
	} {
		full := filepath.Join(f.Home, path)
		content := "preserve:" + path
		if path == "notes/local-lessons.md" {
			content = "The old API process can occupy the preview port. Generate the fixture before starting."
		}
		kitchenfixture.Put(t, full, content, 0600)
		files[full] = content
	}
	fixturekit.Must(t, os.Remove(filepath.Join(f.Home, "notes/general.md")))
	return files
}

func assertPreserved(t *testing.T, f *kitchenfixture.Rig, files map[string]string) {
	t.Helper()
	for path, want := range files {
		if got := readFile(t, path); got != want {
			t.Fatalf("preserved content changed: %s", path)
		}
	}
	for _, path := range []string{"notes/general.md", "notes/.git"} {
		if _, err := os.Stat(filepath.Join(f.Home, path)); !os.IsNotExist(err) {
			t.Fatalf("editable notes deletion or local-only storage was not retained: %s", path)
		}
	}
}

func expectedRefreshedGuidance() map[string]string {
	text := "# preview\nChoose useful checks and disclose what you did not exercise.\nIdentify the service and build used for a preview.\n"
	return map[string]string{
		".claude/skills/preview/SKILL.md": text,
		".agents/skills/preview/SKILL.md": text,
		"guidance/preview/example.txt":    "Local preview example, with observed limits.\n",
		"guidance/preview/LICENSE":        "Controlled conformance fixture. CC0-1.0.\n",
		".claude/CLAUDE.md":               "# Skills\n\npreview\n",
		".codex/AGENTS.md":                "# Skills\n\npreview\n",
	}
}

func assertGuidanceRead(t *testing.T, f *kitchenfixture.Rig, session, stage string) {
	t.Helper()
	var evidence struct {
		Home     string
		Guidance map[string]string
	}
	readJSON(t, filepath.Join(f.Home, "launch-evidence", session+"-"+stage+".json"), &evidence)
	if evidence.Home != f.Home || len(evidence.Guidance) != 6 {
		t.Fatal("external CLI did not read the complete installed fixture in the designated home")
	}
	for path, want := range expectedRefreshedGuidance() {
		if evidence.Guidance[path] != want {
			t.Fatalf("external CLI read unexpected copied guidance: %s", path)
		}
	}
}

func TestKitchenApprovedLearningRefreshAndRepairStartsNextChef(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"claude", "codex"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := kitchenfixture.New(t, backend)
			f.ReleaseSupplier(t)
			f.Start(t)
			f.Connected(t)
			first := directSkillsOrder(t, f, "before-learning")
			awaitTurn(t, f, first, 1)
			firstRecord := f.Record(t, first.ID)
			if firstRecord.Skills == nil || len(firstRecord.Skills.Installation.Entries) != 10 {
				t.Fatal("first chef lacks the whole revision-one fixture catalog")
			}
			f.Stop(t)
			files := preserveKitchenState(t, f)
			var cfg supplierConfiguration
			readJSON(t, f.SupplierConfig, &cfg)
			sourceOne := cfg.Intent.Locator
			files[sourceOne] = readFile(t, sourceOne)
			selectRevisionTwo(t, f, &cfg)
			files[cfg.Intent.Locator] = readFile(t, cfg.Intent.Locator)
			observeApproval(t, cfg, "unmerged-proposal")
			putJSON(t, f.SupplierConfig, cfg)
			f.Start(t)
			f.Connected(t)
			next := directSkillsOrder(t, f, "after-learning")
			unmerged := awaitSkillsHold(t, f, next, "unavailable", "approval", "")
			if unmerged.Current.Approval != nil || unmerged.Current.Identity != cfg.Intent.Identity || unmerged.Installed.Identity != f.Identity {
				t.Fatal("unmerged proposal was approved or erased prior ownership")
			}
			for _, entry := range firstRecord.Skills.Installation.Entries {
				b := readFile(t, filepath.Join(f.Home, entry.Path))
				digest := sha256.Sum256([]byte(b))
				if hex.EncodeToString(digest[:]) != entry.Digest {
					t.Fatalf("unmerged proposal changed installed content: %s", entry.Path)
				}
			}
			assertPreserved(t, f, files)
			f.Stop(t)
			observeApproval(t, cfg, "owner-merge")
			fixturekit.Must(t, os.Remove(f.Gate))
			fixturekit.Must(t, os.Remove(f.Gate+".release"))
			f.Start(t)
			f.Connected(t)
			kitchenfixture.Await(t, "partial approved refresh", func() bool { _, err := os.Stat(f.Gate); return err == nil }, f.Output.String)
			assertChefHeld(t, f, next)
			f.Stop(t)
			interrupted := supplierStatus(t, f)
			if interrupted.Current.State != "interrupted" || interrupted.Incomplete == nil || interrupted.Incomplete.Identity != cfg.Intent.Identity ||
				interrupted.Current.Approval == nil || interrupted.Current.Approval.Kind != "owner-merge" || interrupted.Current.Home != f.Home {
				t.Fatalf("interrupted refresh lost its hold/provenance: %+v", interrupted)
			}
			cfg.Arguments = []string{"connected", f.Gate, "recover-busy"}
			putJSON(t, f.SupplierConfig, cfg)
			f.Start(t)
			f.Connected(t)
			blocked := awaitSkillsHold(t, f, next, "interrupted", "reconcile", "")
			if blocked.Incomplete.ID != interrupted.Incomplete.ID {
				t.Fatal("restart forgot the unresolved writer")
			}
			assertPreserved(t, f, files)
			f.Stop(t)
			cfg.Arguments = []string{"connected", f.Gate, "no-drop"}
			putJSON(t, f.SupplierConfig, cfg)
			f.Start(t)
			f.Connected(t)
			awaitSkillsHold(t, f, next, "failed", "installation", "")
			f.Stop(t)
			cfg.Arguments = []string{"connected", f.Gate}
			putJSON(t, f.SupplierConfig, cfg)
			fixturekit.Must(t, os.Remove(f.Gate))
			putJSON(t, filepath.Join(f.Home, "cli-control.json"), map[string]string{"Mode": "skills"})
			f.Start(t)
			f.Connected(t)
			kitchenfixture.Await(t, "reconciled full retry", func() bool { _, err := os.Stat(f.Gate); return err == nil }, f.Output.String)
			assertChefHeld(t, f, next)
			f.ReleaseSupplier(t)
			view := awaitTurn(t, f, next, 1)
			record := f.Record(t, next.ID)
			a := record.Skills
			if a == nil || a.State != "ready" || !a.Verified || a.Identity != cfg.Intent.Identity ||
				a.Approval == nil || a.Approval.Kind != "owner-merge" || a.Approval.EvidenceRef != "simulated-external-owner-merge-observation" ||
				a.Installation == nil || a.Installation.Attempt != a.ID || a.Installation.Home != f.Home || a.Installation.Identity != cfg.Intent.Identity || len(a.Installation.Entries) != 6 {
				t.Fatalf("subsequent chef lacks complete provenance-bound approval/install evidence: %+v", a)
			}
			if record.NativeSession == firstRecord.NativeSession || record.Workspace.Directory == firstRecord.Workspace.Directory {
				t.Fatal("new order reused the earlier chef")
			}
			if !slices.ContainsFunc(view.Activity, func(e state.Entry) bool {
				o := e.Event.Observation
				return o != nil && o.Skills != nil && o.Skills.Revision == cfg.Intent.Identity.Source.Revision && o.Skills.Artifact == cfg.Intent.Identity.ArtifactRef
			}) {
				t.Fatal("approved learning provenance missing from owner Activity")
			}
			for path, want := range expectedRefreshedGuidance() {
				full := filepath.Join(f.Home, path)
				if readFile(t, full) != want {
					t.Fatalf("refreshed content missing: %s", path)
				}
				info, err := os.Lstat(full)
				fixturekit.Must(t, err)
				if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
					t.Fatalf("installed file is not an independent copy: %s", path)
				}
			}
			for _, path := range []string{".claude/skills/startup/SKILL.md", ".agents/skills/startup/SKILL.md", "guidance/startup/example.txt", "guidance/startup/LICENSE"} {
				if _, err := os.Stat(filepath.Join(f.Home, path)); !os.IsNotExist(err) {
					t.Fatalf("dropped managed content remains: %s", path)
				}
			}
			assertGuidanceRead(t, f, record.NativeSession, "start")
			assertPreserved(t, f, files)
			status := supplierStatus(t, f)
			if status.Incomplete != nil || !slices.ContainsFunc(status.History, func(a skills.Attempt) bool { return a.State == "interrupted" && a.Identity == cfg.Intent.Identity }) {
				t.Fatal("repair did not retain interruption history and clear the unresolved writer")
			}
			fixturekit.Must(t, os.Remove(sourceOne))
			fixturekit.Must(t, os.Remove(cfg.Intent.Locator))
			delete(files, sourceOne)
			delete(files, cfg.Intent.Locator)
			_, err := f.C.ReplyToKitchen(ctx, next.ID, recovery.Input{Operation: "use-independent-copies", Conversation: next.Conversation, Kind: "message", Text: "Keep the filters inline."})
			fixturekit.Must(t, err)
			awaitTurn(t, f, next, 2)
			assertGuidanceRead(t, f, record.NativeSession, "reply")
			assertPreserved(t, f, files)
			firstView, err := f.C.KitchenOrder(ctx, first.ID)
			fixturekit.Must(t, err)
			if f.Record(t, first.ID).NativeSession != firstRecord.NativeSession || countTurns(firstView) != 1 {
				t.Fatal("skills learning forced a closing turn or replaced the older chef")
			}
			t.Logf("CONTROLLED artifacts %s -> %s; SIMULATED owner merge=%s; protocol=%s home=%s source=%s revision=%s digest=%s; interruption/reconciliation/drop validated; source absent on CLI reply; installed discovery remains unverified",
				f.Identity.ArtifactRef, a.Identity.ArtifactRef, a.Approval.EvidenceRef, skills.Protocol, a.Home, a.Identity.Source.Repository, a.Identity.Source.Revision, a.Identity.Digest)
		})
	}
}

func TestKitchenSupplierFailuresHoldProductionAdmission(t *testing.T) {
	t.Parallel()
	f := kitchenfixture.New(t, "claude")
	var base supplierConfiguration
	readJSON(t, f.SupplierConfig, &base)
	initial := base
	initial.Arguments = []string{"connected", f.Gate, "acquire-fail"}
	putJSON(t, f.SupplierConfig, initial)
	f.Start(t)
	f.Connected(t)
	order := directSkillsOrder(t, f, "supplier-repair")
	awaitSkillsHold(t, f, order, "unavailable", "acquisition", "")
	f.Stop(t)
	files := preserveKitchenState(t, f)
	for _, scenario := range []struct{ mode, state, stage string }{
		{"absent-artifact", "unavailable", "acquisition"},
		{"approval-mismatch", "unavailable", "approval"},
		{"wrong-source", "failed", "acquisition"},
		{"digest-mismatch", "failed", "integrity"},
		{"incompatible", "incompatible", "compatibility"},
		{"redirect", "failed", "destinations"},
		{"collision", "failed", "destinations"},
		{"zero-empty", "interrupted", "synchronization"},
		{"partial", "failed", "installation"},
		{"wrong-home", "failed", "installation"},
		{"wrong-revision", "failed", "installation"},
		{"missing-entry", "failed", "installation"},
	} {
		t.Run(scenario.mode, func(t *testing.T) {
			cfg := base
			cfg.Arguments = []string{"connected", f.Gate, scenario.mode}
			observeApproval(t, cfg, "owner-merge")
			var repair func()
			switch scenario.mode {
			case "absent-artifact":
				cfg.Intent.Locator += "-absent"
			case "approval-mismatch":
				wrong := cfg
				wrong.Intent.Identity.ArtifactRef = "unapproved-other-artifact"
				observeApproval(t, wrong, "owner-merge")
			case "digest-mismatch":
				cfg.Intent.Identity.Digest = strings.Repeat("f", 64)
				observeApproval(t, cfg, "owner-merge")
			case "redirect":
				target := filepath.Join(t.TempDir(), "outside")
				kitchenfixture.Put(t, filepath.Join(target, "sentinel"), "outside preserved", 0600)
				link := filepath.Join(f.Home, ".agents/skills/preview")
				fixturekit.Must(t, os.Symlink(target, link))
				repair = func() {
					if readFile(t, filepath.Join(target, "sentinel")) != "outside preserved" {
						t.Fatal("redirect wrote outside designated home")
					}
					entries, err := os.ReadDir(target)
					fixturekit.Must(t, err)
					if len(entries) != 1 {
						t.Fatal("supplier followed redirect")
					}
					fixturekit.Must(t, os.Remove(link))
				}
			case "collision":
				path := filepath.Join(f.Home, ".claude/skills/preview/SKILL.md")
				kitchenfixture.Put(t, path, "unmanaged owner experiment", 0600)
				repair = func() {
					if readFile(t, path) != "unmanaged owner experiment" {
						t.Fatal("collision replaced unmanaged content")
					}
					fixturekit.Must(t, os.Rename(path, filepath.Join(f.Home, "saved-experiment")))
				}
			}
			putJSON(t, f.SupplierConfig, cfg)
			before := supplierStatus(t, f).Current.ID
			f.Start(t)
			defer f.Stop(t)
			f.Connected(t)
			r := awaitSkillsHold(t, f, order, scenario.state, scenario.stage, before)
			if r.Current.Identity != cfg.Intent.Identity {
				t.Fatal("failure lost intended artifact provenance")
			}
			if entries, _ := os.ReadDir(filepath.Join(f.Home, "launch-evidence")); len(entries) != 0 {
				t.Fatal("supplier failure reached an external chef")
			}
			assertPreserved(t, f, files)
			f.Stop(t)
			if repair != nil {
				repair()
			}
		})
	}
	base.Arguments = []string{"connected", f.Gate}
	observeApproval(t, base, "owner-merge")
	putJSON(t, f.SupplierConfig, base)
	f.ReleaseSupplier(t)
	f.Start(t)
	f.Connected(t)
	awaitTurn(t, f, order, 1)
	assertPreserved(t, f, files)
	if a := f.Record(t, order.ID).Skills; a == nil || a.Identity != f.Identity || len(a.Installation.Entries) != 10 {
		t.Fatal("successful validated repair did not admit the retained order with the full fixture catalog")
	}
}
