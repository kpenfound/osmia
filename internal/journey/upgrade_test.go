package journey

import (
	"crypto/sha256"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/kinds/feature"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

const oldBranch = "osmia/uploads-widgets"

type checkoutFactory struct {
	*factory
	checkout, repo, work, base string
	plan                       string
}

func putFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func checkoutProject(t *testing.T) *checkoutFactory {
	f := emptyFactory(t)
	f.project = "p_widgets"
	home := filepath.Dir(f.root)
	old := filepath.Join(home, "widgets")
	f.scratch = filepath.Join(home, "scratch")
	git(t, "init", "--quiet", "-b", "main", f.scratch)
	putFile(t, filepath.Join(f.scratch, "README"), "widgets\n")
	git(t, "-C", f.scratch, "add", "README")
	git(t, "-C", f.scratch, "commit", "-qm", "base")
	git(t, "clone", "-q", "--bare", f.scratch, f.upstream)
	git(t, "-C", f.scratch, "remote", "add", "origin", f.upstream)
	git(t, "clone", "-q", "--shared", f.upstream, old)
	git(t, "-C", old, "branch", "personal")
	putFile(t, filepath.Join(old, "README"), "private notes")
	git(t, "-C", old, "add", "README")
	git(t, "-C", old, "config", "credential.helper", "private-helper")
	work := filepath.Join(f.root, "workspaces", f.project, "w_widgets")
	git(t, "-C", old, "worktree", "add", "-q", "-b", oldBranch, work, "main")
	text := plan(unitPlan("resume", 1, "resume.txt"))
	f.builders(text)
	return &checkoutFactory{f, old, filepath.Join(f.root, "repositories", f.project+".git"), work, git(t, "-C", old, "rev-parse", "HEAD"), text}
}

func (f *checkoutFactory) seed(state string, extra func(*store.Tx, *flow.WorkstreamData) error) {
	t := f.t
	st, err := store.Open(t.Context(), f.root, f.now)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ws := flow.WorkstreamData{Kind: "feature", Branch: oldBranch, Head: git(t, "-C", f.checkout, "rev-parse", oldBranch), Seal: &flow.Seal{Base: f.base, Pins: map[string]int{"spec.md": 1, "plan.json": 1}}}
	err = st.Update(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Create(store.Subject{ID: f.project, Name: "widgets", Kind: "project", Project: f.project, State: "active"}, map[string]any{"clone": f.checkout, "upstream": "acme/widgets", "base_branch": "main", "checks": provider, "ci": provider, "telemetry_services": []string{"uploads"}}); err != nil {
			return err
		}
		if err := extra(tx, &ws); err != nil {
			return err
		}
		group := flow.WorkgroupData{Projects: []string{f.project}, Kind: ws.Kind}
		if ws.Seal != nil {
			for ref := range ws.Seal.References {
				group.References = append(group.References, ref)
			}
		}
		if _, err := tx.Create(store.Subject{ID: "g_widgets", Name: "Uploads", Kind: "workgroup", Project: f.project, Workgroup: "g_widgets", State: "open"}, group); err != nil {
			return err
		}
		if _, err := tx.Create(store.Subject{ID: "w_widgets", Name: "Uploads", Kind: "workstream", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", State: state}, ws); err != nil {
			return err
		}
		for path, text := range map[string]string{"spec.md": spec, "plan.json": f.plan} {
			if _, err := tx.PutDocument("w_widgets", path, text, "architect", 0); err != nil {
				return err
			}
		}
		return tx.SetSetting(flow.PausedSetting, "true")
	})
	if err != nil {
		t.Fatal(err)
	}
}

func snapshotCheckout(t *testing.T, dir string) map[string][32]byte {
	files := map[string][32]byte{}
	if err := filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		files[path] = sha256.Sum256(data)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

func (f *checkoutFactory) waitForUpgrade() {
	t := f.t
	f.eventually("storage upgrade", func(b server.Board) bool {
		for _, d := range b.Decisions {
			if d.Kind == "storage-repair" {
				t.Fatal(d.Detail)
			}
		}
		for _, s := range b.Subjects {
			if s.Kind != "project" {
				continue
			}
			p := projectData(t, s)
			if p.Storage.State != "managed" {
				return false
			}
			upgraded := s.ID == f.project || s.ID == "p_library"
			if (upgraded && !strings.Contains(p.Storage.Message, "may be removed")) || strings.Contains(string(s.Data), f.checkout) {
				t.Fatalf("upgrade status: %s", s.Data)
			}
			if s.ID == f.project && (p.CI != provider || strings.Join(p.TelemetryServices, ",") != "uploads") {
				t.Fatalf("settings: %s", s.Data)
			}
		}
		return true
	})
}

func (f *checkoutFactory) removeCheckout() {
	f.waitForUpgrade()
	f.stop()
	if err := os.RemoveAll(f.checkout); err != nil {
		f.t.Fatal(err)
	}
}

func TestUpgradeResumesUnpublishedUnitWorkWithItsIndexAndPinnedReference(t *testing.T) {
	f := checkoutProject(t)
	unit := filepath.Join(filepath.Dir(f.work), "u_resume")
	git(t, "-C", f.checkout, "worktree", "add", "-q", "-b", oldBranch+"--resume", unit, "main")
	putFile(t, filepath.Join(unit, "resume.txt"), "unpublished")
	git(t, "-C", unit, "add", "resume.txt")
	git(t, "-C", unit, "commit", "-qm", "resume")
	tip := git(t, "-C", unit, "rev-parse", "HEAD")
	putFile(t, filepath.Join(unit, "resume.txt"), "staged")
	git(t, "-C", unit, "add", "resume.txt")
	putFile(t, filepath.Join(unit, "resume.txt"), "pending")
	candidate := git(t, "-C", unit, "commit-tree", "HEAD^{tree}", "-p", tip, "-m", "candidate")
	reference := filepath.Join(filepath.Dir(f.root), "library")
	git(t, "clone", "-q", f.upstream, reference)
	blob := gitWithInput(t, "pinned library", "-C", reference, "hash-object", "-w", "--stdin")
	tree := gitWithInput(t, "100644 blob "+blob+"\tlibrary.txt\n", "-C", reference, "mktree")
	pin := git(t, "-C", reference, "commit-tree", tree, "-m", "library snapshot")
	f.seed("building", func(tx *store.Tx, ws *flow.WorkstreamData) error {
		if _, err := tx.Create(store.Subject{ID: "p_library", Name: "library", Kind: "project", Project: "p_library", State: "active"}, map[string]string{"clone": reference, "upstream": "acme/library", "base_branch": "main"}); err != nil {
			return err
		}
		ws.Seal.References = map[string]string{"p_library": pin}
		return f.queueBuilder(tx, feature.UnitData{Base: f.base, Candidate: candidate})
	})
	before := snapshotCheckout(t, f.checkout)
	f.start(journeyConfig(nil))
	f.waitForUpgrade()
	if !maps.Equal(before, snapshotCheckout(t, f.checkout)) {
		t.Fatal("the owner's checkout changed")
	}
	f.removeCheckout()
	if err := os.RemoveAll(reference); err != nil {
		t.Fatal(err)
	}
	git(t, "-C", f.repo, "gc", "--prune=now")
	git(t, "-C", f.repo, "cat-file", "-e", candidate+"^{commit}")
	if branches := git(t, "-C", f.repo, "for-each-ref", "--format=%(refname:short)", "refs/heads"); branches != oldBranch+"\n"+oldBranch+"--resume" {
		t.Fatal(branches)
	}
	if got := git(t, "-C", f.repo, "rev-parse", "refs/remotes/upstream/main"); got != f.base {
		t.Fatal(got)
	}
	if config := git(t, "-C", f.repo, "config", "--local", "--list"); strings.Contains(config, "private-helper") || strings.Contains(config, "remote.origin") {
		t.Fatal(config)
	}
	f.agents.on("implement", func(t *testing.T, r turns.Request) (string, error) {
		for path, want := range map[string]string{"resume.txt": "pending", ".osmia-references/library/library.txt": "pinned library", "README": "widgets\n"} {
			if got, err := os.ReadFile(filepath.Join(r.View, path)); err != nil || string(got) != want {
				t.Errorf("%s: %q %v", path, got, err)
			}
		}
		call(t, r, "done", map[string]string{"summary": "Kept the pending edit."})
		return "Done", nil
	})
	f.start(journeyConfig(nil))
	if got := git(t, "-C", unit, "rev-parse", "HEAD"); got != tip {
		t.Fatalf("unit moved to %s", got)
	}
	if got := git(t, "-C", unit, "show", ":resume.txt"); got != "staged" {
		t.Fatalf("index: %s", got)
	}
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	d := f.card("deliver")
	if got := git(t, "-C", f.upstream, "show", oldBranch+":resume.txt"); got != "pending" {
		t.Fatal(got)
	}
	f.answer(d, "ready", "")
	f.host.merge(1)
	f.eventually("workspaces removed after merge", func(server.Board) bool {
		_, err := os.Stat(f.work)
		return os.IsNotExist(err)
	})
}

func (f *checkoutFactory) publish(tx *store.Tx, _ *flow.WorkstreamData) error {
	op, err := tx.StartOperation(store.Operation{ID: "o_publish", Subject: "w_widgets", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", Action: "publish"})
	if err != nil {
		return err
	}
	op.State, op.Attempts = store.OperationRunning, 1
	return tx.SaveOperation(op, store.OperationPending)
}

func TestUpgradeContinuesTheInterruptedReplayWithThePendingResolution(t *testing.T) {
	for _, stop := range []string{"conflicted", "core finished", "settled"} {
		t.Run(stop, func(t *testing.T) { resumeResolution(t, stop) })
	}
}

func resumeResolution(t *testing.T, stop string) {
	f := checkoutProject(t)
	putFile(t, filepath.Join(f.work, "README"), "feature\n")
	git(t, "-C", f.work, "commit", "-qam", "feature")
	from := git(t, "-C", f.work, "rev-parse", "HEAD")
	f.upstreamCommit("README", "upstream\n")
	git(t, "-C", f.checkout, "fetch", "-q", "origin")
	onto := git(t, "-C", f.checkout, "rev-parse", "origin/main")
	provider := workspace.Git{Repository: f.checkout, Directory: filepath.Dir(f.work)}
	_, conflicts, err := provider.ReplayIn(t.Context(), workspace.Worktree{Path: f.work, Branch: oldBranch}, onto, f.now())
	if err != nil || strings.Join(conflicts, ",") != "README" {
		t.Fatalf("start replay: %v %v", conflicts, err)
	}
	putFile(t, filepath.Join(f.work, "README"), "resolved before restart\n")
	if stop != "conflicted" {
		file := git(t, "-C", f.work, "rev-parse", "--git-path", "osmia-replay.json")
		record, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, left, err := provider.ContinueReplay(t.Context(), workspace.Worktree{Path: f.work, Branch: oldBranch}, f.now()); err != nil || len(left) != 0 {
			t.Fatalf("finish replay: %v %v", left, err)
		}
		if stop == "core finished" {
			putFile(t, file, string(record))
		}
	}
	f.seed("assembled", func(tx *store.Tx, ws *flow.WorkstreamData) error {
		ws.Head = from
		if _, err := tx.Create(store.Subject{ID: "b_conflict", Name: "rebase", Kind: "rebase", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", State: "conflicted"}, flow.RebaseData{From: ws.Head, Onto: onto, Conflicts: conflicts}); err != nil {
			return err
		}
		_, err := tx.QueueTurn(store.Turn{ID: "t_resolve", Subject: "b_conflict", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", Type: "resolve-conflict", Role: "integrator", Thread: "w_widgets/integrator"})
		return err
	})
	f.start(journeyConfig(nil))
	f.removeCheckout()
	f.agents.on("resolve-conflict", func(t *testing.T, r turns.Request) (string, error) {
		if data, err := os.ReadFile(filepath.Join(r.View, "README")); err != nil || string(data) != "resolved before restart\n" {
			t.Errorf("resolution: %q %v", data, err)
		}
		call(t, r, "done", map[string]string{"notes": "Kept the resolution."})
		return "Resolved", nil
	})
	f.agents.on("review-conflict", func(t *testing.T, r turns.Request) (string, error) {
		call(t, r, "verdict", map[string]string{"decision": "satisfactory", "summary": "Both changes stand."})
		return "Reviewed", nil
	})
	f.start(journeyConfig(nil))
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.card("deliver")
	if got := git(t, "-C", f.upstream, "show", oldBranch+":README"); got != "resolved before restart" {
		t.Fatal(got)
	}
	if parent := git(t, "-C", f.upstream, "rev-parse", oldBranch+"^"); parent != onto {
		t.Fatal(parent)
	}
}

func TestUpgradeReusesTheSignedPushAndOpenPullRequest(t *testing.T) {
	f := checkoutProject(t)
	f.sign = nil
	home := t.TempDir()
	key := filepath.Join(home, "signing")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("%s %v", out, err)
	}
	log := filepath.Join(home, "signed")
	signer := filepath.Join(home, "sign")
	if err := os.WriteFile(signer, []byte("#!/bin/sh\necho signing >> "+log+"\nexec ssh-keygen \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"user.name": "Project Owner", "user.email": "local@example.test",
		"author.name": "Project Author", "author.email": "author@example.test",
		"committer.name": "Project Committer", "committer.email": "committer@example.test",
		"user.signingkey": key, "gpg.format": "ssh", "gpg.ssh.program": signer,
	} {
		git(t, "-C", f.checkout, "config", k, v)
	}
	putFile(t, filepath.Join(f.work, "README"), "delivered\n")
	git(t, "-C", f.work, "commit", "-qam", "project work")
	head := git(t, "-C", f.work, "rev-parse", "HEAD")
	old := workspace.Git{Repository: f.checkout}
	messages, err := old.DeliveryMessages(t.Context(), f.base, head)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := old.SignDelivery(t.Context(), "o_publish", f.base, head, messages, false)
	if err != nil {
		t.Fatal(err)
	}
	git(t, "-C", f.checkout, "push", "-q", "origin", signed+":refs/heads/"+oldBranch)
	if _, err := f.host.Create(t.Context(), "acme/widgets", pulls.New{HeadRepository: "acme/widgets", Head: oldBranch, Base: "main", Draft: true}); err != nil {
		t.Fatal(err)
	}
	f.seed("assembled", f.publish)
	global := filepath.Join(home, "global.gitconfig")
	git(t, "config", "--file", global, "url."+filepath.Join(home, "missing")+".insteadOf", f.upstream)
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	forbidPush(t)
	f.start(journeyConfig(nil))
	f.removeCheckout()
	f.start(journeyConfig(nil))
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.card("deliver")
	ws, _ := subject(f.board(), "workstream", "")
	state, err := flow.Workstream(ws)
	if err != nil || state.PullRequest == nil || state.PullRequest.Pushed != signed || state.PullRequest.Number != 1 || f.host.pull(2).Number != 0 {
		t.Fatalf("delivery: %+v %v", state, err)
	}
	if data, err := os.ReadFile(log); err != nil || string(data) != "signing\n" {
		t.Fatalf("signatures: %q %v", data, err)
	}
	if got := git(t, "-C", f.upstream, "rev-parse", oldBranch); got != signed {
		t.Fatalf("replaced signed commit: %s", got)
	}
	f.stop()
	managed := f.gitHost.Project(f.root, f.project, "acme/widgets", "")
	next, err := managed.SignDelivery(t.Context(), "o_another", f.base, head, messages, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := git(t, "-C", f.repo, "show", "-s", "--format=%an <%ae> %cn <%ce>%n%B", next); !strings.HasPrefix(got, "Project Author <author@example.test> Project Committer <committer@example.test>\n") || !strings.Contains(got, "Signed-off-by: Project Owner <local@example.test>") {
		t.Fatal(got)
	}
	if data, err := os.ReadFile(log); err != nil || string(data) != "signing\nsigning\n" {
		t.Fatalf("checkout signing program: %q %v", data, err)
	}
}

func (f *checkoutFactory) waitForRepair() store.Decision {
	t := f.t
	t.Helper()
	d := f.card("storage-repair")
	f.eventually("project points to its repair decision", func(b server.Board) bool {
		p, _ := subject(b, "project", "widgets")
		storage := projectData(t, p).Storage
		if storage.State == "upgrading" {
			return false
		}
		if storage.State != "needs_repair" || storage.Decision != d.ID || storage.Repair == "" || strings.Contains(string(p.Data), f.checkout) {
			t.Fatalf("repair status: %s", p.Data)
		}
		return true
	})
	return d
}

func TestUpgradeHoldsOnlyTheUnrepairedProjectUntilTheOwnerRetries(t *testing.T) {
	collector := receiveTiming(t, nil)
	cfg := journeyConfig(func(c *config.Config) { c.Telemetry.Endpoint = collector.endpoint })
	f := checkoutProject(t)
	putFile(t, filepath.Join(f.work, "README"), "unpublished")
	git(t, "-C", f.work, "commit", "-qam", "unpublished")
	f.seed("assembled", f.publish)
	stray := filepath.Join(filepath.Dir(f.work), "u_deleted")
	if err := os.Mkdir(stray, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.checkout, f.checkout+".moved"); err != nil {
		t.Fatal(err)
	}
	f.start(cfg)
	d := f.waitForRepair()
	if !strings.Contains(d.Detail, f.checkout) || !strings.Contains(d.Detail, "no such file") || !strings.Contains(d.Question, "widgets") {
		t.Fatalf("repair: %+v", d)
	}
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	other := f.gadgets()
	f.agents.on("design", func(t *testing.T, r turns.Request) (string, error) {
		if r.Turn.Project != other {
			t.Errorf("held project ran a design")
		}
		if got := call(t, r, "open_project", map[string]string{"project": "widgets"}); !strings.Contains(got, "could not be read") {
			t.Errorf("opened held project: %s", got)
		}
		return "Read gadgets", nil
	})
	for _, id := range []string{f.project, other} {
		session := f.post("/design", map[string]string{"project": id}, http.StatusCreated)["id"].(string)
		f.post("/design/"+session+"/message", map[string]string{"text": "Read the project."}, http.StatusAccepted)
		if id == other {
			f.eventually("the other project runs", func(server.Board) bool {
				return strings.Contains(string(f.request(http.MethodGet, "/design/"+session+"/conversation", nil, http.StatusOK)), "Read gadgets")
			})
		}
	}
	if _, err := os.Stat(stray); err != nil {
		t.Fatalf("held workspace swept: %v", err)
	}
	if _, err := os.Stat(f.repo); !os.IsNotExist(err) {
		t.Fatalf("managed repository used: %v", err)
	}
	b := f.eventually("only the held design remains queued", func(b server.Board) bool { return len(b.Turns) == 1 && b.Turns[0].Project == f.project })
	if len(b.Operations) != 1 || b.Operations[0].Attempts != 0 || len(b.Turns) != 1 || b.Turns[0].Project != f.project || b.Turns[0].Attempt != 0 {
		t.Fatalf("held turns %+v, operations %+v", b.Turns, b.Operations)
	}
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
	handed := f.post("/handin", flow.HandIn{
		Key: "storage-reference-gate", Brief: "# Gadget uploads", Projects: []string{other}, References: []string{f.project},
	}, http.StatusAccepted)
	group, member := handed["workgroup"].(string), handed["workstreams"].([]any)[0].(string)
	applicability := f.timingSpans(collector, "decision-timing", map[string]string{
		"event": "gate-applies", "gate_kind": "storage-repair", "timing_bounds": "event",
		"subject_kind": "workgroup", "subject": group, "workgroup": group, "project": f.project,
	}, 1)[0]
	handIn := f.timingSpans(collector, "transition", map[string]string{
		"workgroup": group, "workstream": member, "project": other, "to": "handed",
	}, 1)[0]
	if applicability.EndTimeUnixNano != handIn.EndTimeUnixNano || f.sessions("draft", member) != 0 {
		t.Fatalf("the reference hold did not apply from hand-in: %+v", applicability)
	}
	f.request(http.MethodPut, "/pause", nil, http.StatusOK)
	start := f.decisionSpan(collector, d, "gate-start", f.project)
	assertDecisionBounds(t, start, d.Opened, d.Opened)

	f.stop()
	f.start(cfg)
	reopened := f.waitForRepair()
	withdrawn := f.decisionSpan(collector, d, "withdrawn", f.project)
	released := f.decisionSpan(collector, d, "gate-end", f.project)
	if reopened.ID == d.ID || withdrawn.fields()["holder"] != "owner" ||
		withdrawn.StartTimeUnixNano != start.EndTimeUnixNano || released.EndTimeUnixNano != withdrawn.EndTimeUnixNano {
		t.Fatalf("startup did not close the initial repair hold: %+v %+v", withdrawn, released)
	}
	if err := os.Rename(f.checkout+".moved", f.checkout); err != nil {
		t.Fatal(err)
	}
	f.answer(reopened, "retry", "")
	answered := f.decisionSpan(collector, reopened, "answered", f.project)
	gateStart := f.decisionSpan(collector, reopened, "gate-start", f.project)
	gateEnd := f.decisionSpan(collector, reopened, "gate-end", f.project)
	assertDecisionBounds(t, gateStart, reopened.Opened, reopened.Opened)
	for _, span := range []telemetrySpan{start, released, gateStart, gateEnd} {
		if !span.matches("decision-timing", map[string]string{
			"gate_kind": "storage-repair", "holder": "owner", "subject_kind": "project", "project": f.project,
			"workgroup": "", "workstream": "", "timing_bounds": "event",
		}) {
			t.Fatalf("storage gate leaked outside its project: %v", span.fields())
		}
		for _, value := range span.fields() {
			if strings.Contains(value, f.checkout) {
				t.Fatalf("storage gate exposed its checkout: %s", value)
			}
		}
	}
	if gateEnd.StartTimeUnixNano != gateEnd.EndTimeUnixNano || gateEnd.EndTimeUnixNano != answered.EndTimeUnixNano {
		t.Fatalf("the owner's retry did not end the repair gate: %+v", gateEnd)
	}
	f.removeCheckout()
	f.agents.on("design", func(t *testing.T, r turns.Request) (string, error) { return "Read widgets", nil })
	f.start(journeyConfig(nil))
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.card("deliver")
	if got := git(t, "-C", f.upstream, "show", oldBranch+":README"); got != "unpublished" {
		t.Fatal(got)
	}
}

func TestUpgradeRetriesAMissingReviewedCommitAtStartup(t *testing.T) {
	f := checkoutProject(t)
	putFile(t, filepath.Join(f.work, "README"), "unpublished feature")
	git(t, "-C", f.work, "commit", "-qam", "feature")
	reviewed := git(t, "-C", f.work, "commit-tree", "HEAD^{tree}", "-m", "reviewed")
	f.seed("assembled", func(tx *store.Tx, ws *flow.WorkstreamData) error {
		ws.Review = &flow.FinalReview{Number: 1, Commit: reviewed}
		return f.publish(tx, ws)
	})
	object := filepath.Join(f.checkout, ".git", "objects", reviewed[:2], reviewed[2:])
	backup := filepath.Join(t.TempDir(), "reviewed")
	if err := os.Rename(object, backup); err != nil {
		t.Fatal(err)
	}
	f.start(journeyConfig(nil))
	d := f.card("storage-repair")
	if !strings.Contains(d.Detail, reviewed) || !strings.Contains(d.Detail, "abandon workstream w_widgets") {
		t.Fatalf("missing commit repair: %s", d.Detail)
	}
	f.stop()
	if err := os.Rename(backup, object); err != nil {
		t.Fatal(err)
	}
	f.start(journeyConfig(nil))
	f.removeCheckout()
	f.start(journeyConfig(nil))
	git(t, "-C", f.repo, "cat-file", "-e", reviewed+"^{commit}")
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.card("deliver")
	if got := git(t, "-C", f.upstream, "show", oldBranch+":README"); got != "unpublished feature" {
		t.Fatal(got)
	}
}

func interruptUpgrade(t *testing.T) (*checkoutFactory, string) {
	f := checkoutProject(t)
	putFile(t, filepath.Join(f.work, "README"), "unpublished feature")
	git(t, "-C", f.work, "commit", "-qam", "feature")
	unit := filepath.Join(filepath.Dir(f.work), "u_resume")
	git(t, "-C", f.checkout, "worktree", "add", "-q", "-b", oldBranch+"--resume", unit, oldBranch)
	putFile(t, filepath.Join(unit, "resume.txt"), "staged")
	git(t, "-C", unit, "add", "resume.txt")
	f.seed("assembled", func(tx *store.Tx, ws *flow.WorkstreamData) error {
		if _, err := tx.Create(store.Subject{ID: "u_resume", Name: "resume", Kind: "unit", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", State: "merged"}, feature.UnitData{Merged: ws.Head}); err != nil {
			return err
		}
		return f.publish(tx, ws)
	})
	restore := stopUpgradeAtGit(t, "test -f .git && grep -q '"+f.repo+"/worktrees/' .git")
	f.start(journeyConfig(nil))
	f.eventually("one workspace linked and the other still held", func(b server.Board) bool {
		for _, d := range b.Decisions {
			if d.Kind == "storage-repair" {
				t.Fatal(d.Detail)
			}
		}
		p, _ := subject(b, "project", "widgets")
		links := 0
		for _, dir := range []string{unit, f.work} {
			data, err := os.ReadFile(filepath.Join(dir, ".git"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), f.repo) {
				links++
			}
		}
		return links == 1 && projectData(t, p).Storage.State == "upgrading"
	})
	f.stop()
	restore()
	return f, unit
}

func stopUpgradeAtGit(t *testing.T, condition string) func() {
	t.Helper()
	return interceptUpgradeGit(t, condition, "exec sleep 60")
}

func interceptUpgradeGit(t *testing.T, condition, action string) func() {
	t.Helper()
	bin := t.TempDir()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nif " + condition + "; then " + action + "; fi\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("PATH")
	t.Setenv("PATH", bin+":"+path)
	return func() { t.Setenv("PATH", path) }
}

func (f *checkoutFactory) linkedWorkspaces(unit string) (string, string) {
	t := f.t
	t.Helper()
	if git(t, "-C", unit, "rev-parse", "--path-format=absolute", "--git-common-dir") == f.repo {
		return unit, f.work
	}
	return f.work, unit
}

func TestUpgradeKeepsBothIndexesAfterPartialRelink(t *testing.T) {
	f, unit := interruptUpgrade(t)
	managed, checkout := f.linkedWorkspaces(unit)
	edits := []struct{ dir, staged, pending string }{{managed, "A", "B"}, {checkout, "C", "D"}}
	for _, edit := range edits {
		path := filepath.Join(edit.dir, "edit")
		putFile(t, path, edit.staged)
		git(t, "-C", edit.dir, "add", "edit")
		putFile(t, path, edit.pending)
	}
	before := snapshotCheckout(t, f.checkout)
	f.start(journeyConfig(nil))
	f.waitForUpgrade()
	if !maps.Equal(before, snapshotCheckout(t, f.checkout)) {
		t.Fatal("the owner's checkout changed")
	}
	f.removeCheckout()
	f.start(journeyConfig(nil))
	for _, edit := range edits {
		if got := git(t, "-C", edit.dir, "show", ":edit"); got != edit.staged {
			t.Errorf("%s staged %q, want %q", edit.dir, got, edit.staged)
		}
		if got, err := os.ReadFile(filepath.Join(edit.dir, "edit")); err != nil || string(got) != edit.pending {
			t.Errorf("%s pending %q, want %q (%v)", edit.dir, got, edit.pending, err)
		}
	}
}

func TestUpgradeReadsTheRemainingCheckoutIndexBeforeRelinking(t *testing.T) {
	f, unit := interruptUpgrade(t)
	managed, checkout := f.linkedWorkspaces(unit)
	blob := gitWithInput(t, "staged", "-C", managed, "hash-object", "-w", "--stdin")
	git(t, "-C", checkout, "update-index", "--add", "--cacheinfo", "100644", blob, "edit")
	putFile(t, filepath.Join(checkout, "edit"), "pending")
	f.start(journeyConfig(nil))
	f.removeCheckout()
	f.start(journeyConfig(nil))
	if got := git(t, "-C", checkout, "show", ":edit"); got != "staged" {
		t.Fatal(got)
	}
}

func TestUpgradePicksUpACheckoutIndexPublishedAsTheLinkSwitches(t *testing.T) {
	f, unit := interruptUpgrade(t)
	_, checkout := f.linkedWorkspaces(unit)
	index := git(t, "-C", checkout, "rev-parse", "--git-path", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(checkout, "edit")
	putFile(t, file, "late")
	git(t, "-C", checkout, "add", "edit")
	putFile(t, file, "pending")
	if err := os.Rename(index, index+".lock"); err != nil {
		t.Fatal(err)
	}
	putFile(t, index, string(before))
	condition := "test \"$PWD\" = '" + checkout + "' && grep -q '" + f.repo + "/worktrees/' .git && test -f '" + index + ".lock'"
	restore := interceptUpgradeGit(t, condition, "mv '"+index+".lock' '"+index+"'")
	f.start(journeyConfig(nil))
	f.removeCheckout()
	restore()
	f.start(journeyConfig(nil))
	if got := git(t, "-C", checkout, "show", ":edit"); got != "late" {
		t.Fatal(got)
	}
}

func TestUpgradeRecoversAnIndexPublishedDuringHandoff(t *testing.T) {
	for _, source := range []string{"managed", "checkout", "both indexes changed"} {
		t.Run(source, func(t *testing.T) {
			f, unit := interruptUpgrade(t)
			managed, checkout := f.linkedWorkspaces(unit)
			dir := checkout
			condition := "test \"$PWD\" = '" + checkout + "' && grep -q '" + f.repo + "/worktrees/' .git"
			if source != "checkout" {
				dir = managed
				putFile(t, filepath.Join(dir, "trigger"), "prepare another copy")
				git(t, "-C", dir, "add", "trigger")
				condition = "test -d '" + f.repo + "'.*.previous"
			}
			admin := git(t, "-C", dir, "rev-parse", "--absolute-git-dir")
			file := filepath.Join(dir, "edit")
			putFile(t, file, "late staged version")
			marker := filepath.Join(t.TempDir(), "switched")
			restore := stopUpgradeAtGit(t, condition+" && touch '"+marker+"'")
			f.start(journeyConfig(nil))
			f.eventually("handoff before cleanup", func(b server.Board) bool {
				_, err := os.Stat(marker)
				return err == nil
			})
			f.stop()
			restore()
			if source != "checkout" {
				previous, err := filepath.Glob(f.repo + ".*.previous")
				if err != nil || len(previous) != 1 {
					t.Fatalf("outgoing repository: %v %v", previous, err)
				}
				admin = filepath.Join(previous[0], "worktrees", filepath.Base(dir))
			}
			git(t, "-C", dir, "--git-dir="+admin, "--work-tree="+dir, "add", "edit")
			putFile(t, file, "pending version")
			if source == "both indexes changed" {
				index := git(t, "-C", dir, "rev-parse", "--git-path", "index")
				saved, err := os.ReadFile(index)
				if err != nil {
					t.Fatal(err)
				}
				git(t, "-C", dir, "add", "edit")
				f.start(journeyConfig(nil))
				d := f.waitForRepair()
				if !strings.Contains(d.Detail, filepath.Base(dir)) || !strings.Contains(d.Detail, "indexes") {
					t.Fatal(d.Detail)
				}
				if got := git(t, "-C", dir, "--git-dir="+admin, "show", ":edit"); got != "late staged version" {
					t.Fatal(got)
				}
				if got := git(t, "-C", dir, "show", ":edit"); got != "pending version" {
					t.Fatal(got)
				}
				putFile(t, index, string(saved))
				f.answer(d, "retry", "")
			} else {
				f.start(journeyConfig(nil))
			}
			f.removeCheckout()
			f.start(journeyConfig(nil))
			if got := git(t, "-C", dir, "show", ":edit"); got != "late staged version" {
				t.Fatal(got)
			}
			if got, err := os.ReadFile(file); err != nil || string(got) != "pending version" {
				t.Fatalf("working file: %q %v", got, err)
			}
		})
	}
}

func TestUpgradeRecoversAStagedBlobFromThePreviousRepository(t *testing.T) {
	f, unit := interruptUpgrade(t)
	managed, _ := f.linkedWorkspaces(unit)
	putFile(t, filepath.Join(managed, "edit"), "staged before retry")
	git(t, "-C", managed, "add", "edit")
	putFile(t, filepath.Join(managed, "edit"), "pending")
	restore := stopUpgradeAtGit(t, "test -d '"+f.repo+"'.*.previous")
	f.start(journeyConfig(nil))
	f.eventually("replacement installed with the previous repository retained", func(b server.Board) bool {
		for _, d := range b.Decisions {
			if d.Kind == "storage-repair" {
				t.Fatal(d.Detail)
			}
		}
		previous, err := filepath.Glob(f.repo + ".*.previous")
		_, stat := os.Stat(f.repo)
		return err == nil && len(previous) == 1 && stat == nil
	})
	f.stop()
	restore()
	removePreparedPack(t, f.repo)
	f.start(journeyConfig(nil))
	f.removeCheckout()
	f.start(journeyConfig(nil))
	if got := git(t, "-C", managed, "show", ":edit"); got != "staged before retry" {
		t.Fatal(got)
	}
	if copies, err := filepath.Glob(f.repo + ".*"); err != nil || len(copies) != 0 {
		t.Fatalf("upgrade left copies %v (%v)", copies, err)
	}
}

func removePreparedPack(t *testing.T, repo string) {
	t.Helper()
	packs, err := filepath.Glob(filepath.Join(repo, "objects", "pack", "*.pack"))
	if err != nil || len(packs) != 1 {
		t.Fatalf("find prepared pack: %v %v", packs, err)
	}
	if err := os.Remove(packs[0]); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeHoldsAMissingStagedBlobAfterPartialRelink(t *testing.T) {
	f, unit := interruptUpgrade(t)
	managed, checkout := f.linkedWorkspaces(unit)
	putFile(t, filepath.Join(managed, "edit"), "only staged here")
	git(t, "-C", managed, "add", "edit")
	oid := git(t, "-C", managed, "rev-parse", ":edit")
	putFile(t, filepath.Join(managed, "edit"), "pending")
	object := filepath.Join(f.repo, "objects", oid[:2], oid[2:])
	backup := filepath.Join(t.TempDir(), "blob")
	if err := os.Rename(object, backup); err != nil {
		t.Fatal(err)
	}
	prepared, original := snapshotCheckout(t, f.repo), snapshotCheckout(t, f.checkout)
	f.start(journeyConfig(nil))
	d := f.waitForRepair()
	if !strings.Contains(d.Question, f.project) || !strings.Contains(d.Detail, f.checkout) || !strings.Contains(d.Detail, filepath.Base(managed)) || !strings.Contains(d.Detail, oid) {
		t.Fatal(d.Detail)
	}
	if !maps.Equal(prepared, snapshotCheckout(t, f.repo)) || !maps.Equal(original, snapshotCheckout(t, f.checkout)) {
		t.Fatal("repository changed while held for repair")
	}
	for dir, common := range map[string]string{managed: f.repo, checkout: filepath.Join(f.checkout, ".git")} {
		if got := git(t, "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir"); got != common {
			t.Fatalf("%s points to %s, want %s", dir, got, common)
		}
	}
	if err := os.Rename(backup, object); err != nil {
		t.Fatal(err)
	}
	f.answer(d, "retry", "")
	f.removeCheckout()
	f.start(journeyConfig(nil))
	if got := git(t, "-C", managed, "show", ":edit"); got != "only staged here" {
		t.Fatal(got)
	}
}

func TestUpgradeResumesAfterRelinkingAWorktree(t *testing.T) {
	for _, damage := range []string{"intact", "missing pack", "damaged spare index", "damaged live index"} {
		t.Run(damage, func(t *testing.T) {
			f, unit := interruptUpgrade(t)
			putFile(t, filepath.Join(unit, "resume.txt"), "pending")
			switch damage {
			case "intact":
				f.start(journeyConfig(nil))
			case "missing pack":
				removePreparedPack(t, f.repo)
				f.start(journeyConfig(nil))
			case "damaged live index":
				managed, _ := f.linkedWorkspaces(unit)
				index := git(t, "-C", managed, "rev-parse", "--git-path", "index")
				data, err := os.ReadFile(index)
				if err != nil {
					t.Fatal(err)
				}
				putFile(t, index, "damaged")
				f.start(journeyConfig(nil))
				d := f.card("storage-repair")
				if !strings.Contains(d.Detail, filepath.Base(managed)) || !strings.Contains(d.Detail, "index") {
					t.Fatal(d.Detail)
				}
				putFile(t, index, string(data))
				f.answer(d, "retry", "")
			case "damaged spare index":
				_, checkout := f.linkedWorkspaces(unit)
				putFile(t, filepath.Join(f.repo, "worktrees", filepath.Base(checkout), "index"), "damaged")
				if err := os.Rename(f.checkout, f.checkout+".moved"); err != nil {
					t.Fatal(err)
				}
				f.start(journeyConfig(nil))
				d := f.card("storage-repair")
				if err := os.Rename(f.checkout+".moved", f.checkout); err != nil {
					t.Fatal(err)
				}
				f.answer(d, "retry", "")
			}
			f.removeCheckout()
			f.start(journeyConfig(nil))
			if data, err := os.ReadFile(filepath.Join(unit, "resume.txt")); err != nil || string(data) != "pending" {
				t.Fatalf("pending edit: %q %v", data, err)
			}
			if got := git(t, "-C", unit, "show", ":resume.txt"); got != "staged" {
				t.Fatal(got)
			}
			f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
			f.card("deliver")
			if got := git(t, "-C", f.upstream, "show", oldBranch+":README"); got != "unpublished feature" || f.host.pull(2).Number != 0 {
				t.Fatalf("published %s", got)
			}
		})
	}
}

func TestUpgradeRetryReleasesAbandonedWork(t *testing.T) {
	f, unit := interruptUpgrade(t)
	if err := os.Rename(unit, filepath.Join(t.TempDir(), "moved")); err != nil {
		t.Fatal(err)
	}
	f.start(journeyConfig(nil))
	d := f.card("storage-repair")
	if !strings.Contains(d.Detail, "u_resume") || !strings.Contains(d.Detail, "abandon workstream w_widgets") {
		t.Fatal(d.Detail)
	}
	f.post("/transition", server.TransitionRequest{Subject: "w_widgets", To: "gone"}, http.StatusOK)
	f.answer(d, "retry", "")
	f.removeCheckout()
	f.start(journeyConfig(nil))
	f.waitForUpgrade()
	if got := git(t, "-C", f.repo, "for-each-ref", "--format=%(refname)", "refs/heads"); got != "" {
		t.Fatalf("retained abandoned branches: %s", got)
	}
}

func forbidPush(t *testing.T) {
	bin := t.TempDir()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nfor arg; do if [ \"$arg\" = push ]; then echo push >> " + bin + "/attempted; exit 1; fi; done\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Cleanup(func() {
		if _, err := os.Stat(filepath.Join(bin, "attempted")); !os.IsNotExist(err) {
			t.Errorf("repeated a push already on the remote: %v", err)
		}
	})
}

func TestUpgradeRecognizesADirectLandingEvenAfterTheBaseAdvances(t *testing.T) {
	f := checkoutProject(t)
	putFile(t, filepath.Join(f.work, "README"), "already landed")
	git(t, "-C", f.work, "commit", "-qam", "landed")
	git(t, "-C", f.work, "push", "-q", "origin", "HEAD:main")
	f.upstreamCommit("later", "more work")
	tip := git(t, "-C", f.upstream, "rev-parse", "main")
	f.seed("assembled", func(tx *store.Tx, ws *flow.WorkstreamData) error {
		project, err := tx.Reader().Subject(f.project)
		if err != nil {
			return err
		}
		data := projectData(t, project)
		data.Delivery = "jev"
		if _, err := data.SaveSettings(tx, project); err != nil {
			return err
		}
		ws.PullRequest = &flow.PullRequest{Number: 1, Base: f.base, Reviewed: ws.Head, Pushed: ws.Head}
		op, err := tx.StartOperation(store.Operation{ID: "o_land", Subject: "w_widgets", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", Action: "land-delivery"})
		if err != nil {
			return err
		}
		op.State, op.Attempts = store.OperationRunning, 1
		return tx.SaveOperation(op, store.OperationPending)
	})
	forbidPush(t)
	f.start(journeyConfig(nil))
	f.removeCheckout()
	f.start(journeyConfig(nil))
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.eventually("the landed workstream is retired", func(b server.Board) bool { return state(b, "w_widgets") == "" })
	if got := git(t, "-C", f.upstream, "rev-parse", "main"); got != tip {
		t.Fatalf("base moved to %s", got)
	}
}

func (f *checkoutFactory) queueBuilder(tx *store.Tx, unit feature.UnitData) error {
	plan, err := feature.ParsePlan(f.plan)
	if err != nil {
		return err
	}
	unit.PlanUnit = plan.Units[0]
	_, err = tx.Create(store.Subject{ID: "u_resume", Name: "resume", Kind: "unit", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", State: "implementing"}, unit)
	if err != nil {
		return err
	}
	_, err = tx.QueueTurn(store.Turn{ID: "t_builder", Subject: "u_resume", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", Type: "implement", Role: "builder", Thread: "w_widgets/builder/resume"})
	return err
}

func (f *checkoutFactory) seedBuilder() {
	f.seed("building", func(tx *store.Tx, _ *flow.WorkstreamData) error {
		return f.queueBuilder(tx, feature.UnitData{})
	})
}

func (f *checkoutFactory) unitRepairDecision(problem string) store.Decision {
	t := f.t
	t.Helper()
	f.start(journeyConfig(nil))
	f.eventually("storage decision for interrupted unit", func(b server.Board) bool {
		p, _ := subject(b, "project", "widgets")
		if projectData(t, p).Storage.State == "managed" {
			t.Fatal("checkout released despite " + problem)
		}
		return projectData(t, p).Storage.State == "needs_repair"
	})
	d := f.card("storage-repair")
	if !strings.Contains(d.Detail, problem) || !strings.Contains(d.Detail, "abandon workstream w_widgets") {
		t.Fatal(d.Detail)
	}
	return d
}

func (f *checkoutFactory) repairUnit(path, problem string) {
	t := f.t
	backup := filepath.Join(t.TempDir(), "saved")
	if err := os.Rename(path, backup); err != nil {
		t.Fatal(err)
	}
	d := f.unitRepairDecision(problem)
	if err := os.Rename(backup, path); err != nil {
		t.Fatal(err)
	}
	f.answer(d, "retry", "")
	f.removeCheckout()
	f.start(journeyConfig(nil))
}

func TestUpgradeAllowsTheFirstBuilderToAcquireItsWorkspace(t *testing.T) {
	f := checkoutProject(t)
	f.seedBuilder()
	f.start(journeyConfig(nil))
	f.removeCheckout()
	f.start(journeyConfig(nil))
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.card("deliver")
	if got := git(t, "-C", f.upstream, "show", oldBranch+":resume.txt"); got != "built by w_widgets/builder/resume" {
		t.Fatal(got)
	}
}

func TestUpgradeSkipsAPersonalBranchNamedForAPlannedUnit(t *testing.T) {
	f := checkoutProject(t)
	f.plan = plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedup", 2, "dedup.txt", "resume"))
	branch := oldBranch + "--dedup"
	personal := filepath.Join(t.TempDir(), "u_dedup")
	git(t, "-C", f.checkout, "worktree", "add", "-q", "-b", branch, personal, oldBranch)
	putFile(t, filepath.Join(personal, "README"), "personal work")
	git(t, "-C", personal, "commit", "-qam", "personal")
	putFile(t, filepath.Join(personal, "README"), "private notes")
	f.seed("building", func(tx *store.Tx, _ *flow.WorkstreamData) error {
		if err := f.queueBuilder(tx, feature.UnitData{}); err != nil {
			return err
		}
		plan, err := feature.ParsePlan(f.plan)
		if err != nil {
			return err
		}
		_, err = tx.Create(store.Subject{ID: "u_dedup", Name: "dedup", Kind: "unit", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", State: "planned"}, feature.UnitData{PlanUnit: plan.Units[1]})
		return err
	})
	checkoutBefore, personalBefore := snapshotCheckout(t, f.checkout), snapshotCheckout(t, personal)
	f.start(journeyConfig(nil))
	f.waitForUpgrade()
	if !maps.Equal(checkoutBefore, snapshotCheckout(t, f.checkout)) || !maps.Equal(personalBefore, snapshotCheckout(t, personal)) {
		t.Fatal("the owner's checkout or worktree changed")
	}
	f.removeCheckout()
	f.agents.on("implement", func(t *testing.T, r turns.Request) (string, error) {
		if r.Turn.Subject == "u_resume" {
			putFile(t, filepath.Join(r.View, "resume.txt"), "built")
		} else {
			head := git(t, "-C", f.repo, "rev-parse", oldBranch)
			if got := git(t, "-C", f.repo, "rev-parse", branch); got != head || head == f.base {
				t.Errorf("builder started at %s, want feature head %s after resume landed", got, head)
			}
			putFile(t, filepath.Join(r.View, "dedup.txt"), "built")
		}
		call(t, r, "done", map[string]string{"summary": "Built the unit."})
		return "Done", nil
	})
	f.start(journeyConfig(nil))
	if got := git(t, "-C", f.repo, "for-each-ref", "--format=%(refname:short)", "refs/heads"); got != oldBranch {
		t.Fatalf("upgraded branches: %s", got)
	}
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.card("deliver")
	if got := git(t, "-C", f.upstream, "show", oldBranch+":README"); got != "widgets" {
		t.Fatal(got)
	}
}

func TestUpgradeKeepsAnUnlinkedBranchAtTheUnitsRecordedBase(t *testing.T) {
	f := checkoutProject(t)
	branch := oldBranch + "--resume"
	git(t, "-C", f.checkout, "branch", branch, f.base)
	f.seed("building", func(tx *store.Tx, _ *flow.WorkstreamData) error {
		return f.queueBuilder(tx, feature.UnitData{Base: f.base})
	})
	f.start(journeyConfig(nil))
	f.removeCheckout()
	f.start(journeyConfig(nil))
	if got := git(t, "-C", f.repo, "rev-parse", branch); got != f.base {
		t.Fatalf("unit branch at %s, want %s", got, f.base)
	}
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.card("deliver")
}

func TestUpgradeHoldsAnInterruptedBuilderWithAnUnverifiedBranch(t *testing.T) {
	f := checkoutProject(t)
	branch := oldBranch + "--resume"
	git(t, "-C", f.checkout, "branch", branch, oldBranch)
	f.seed("building", func(tx *store.Tx, _ *flow.WorkstreamData) error {
		if err := f.queueBuilder(tx, feature.UnitData{}); err != nil {
			return err
		}
		turn, err := tx.Reader().Turn("t_builder")
		if err != nil {
			return err
		}
		turn.State, turn.Started, turn.Attempt = store.TurnRunning, tx.Now(), 1
		return tx.SaveTurn(turn, store.TurnQueued)
	})
	before := snapshotCheckout(t, f.checkout)
	f.unitRepairDecision(branch)
	f.stop()
	d := f.unitRepairDecision(branch)
	if !strings.Contains(d.Question, "widgets") || !strings.Contains(d.Detail, f.checkout) || !strings.Contains(d.Detail, "rename or remove") {
		t.Fatalf("repair: %+v", d)
	}
	if !maps.Equal(before, snapshotCheckout(t, f.checkout)) {
		t.Fatal("the checkout changed while held")
	}
	git(t, "-C", f.checkout, "branch", "-m", branch, "mine")
	f.answer(d, "retry", "")
	f.removeCheckout()
	f.start(journeyConfig(nil))
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.card("deliver")
}

func TestUpgradeChecksWhetherSealingStartedBeforeClaimingAFeatureBranch(t *testing.T) {
	for _, state := range []string{"pending", "running"} {
		t.Run(state, func(t *testing.T) {
			f := checkoutProject(t)
			f.seed("ratified", func(tx *store.Tx, ws *flow.WorkstreamData) error {
				ws.Branch, ws.Head, ws.Seal = "", "", nil
				op, err := tx.StartOperation(store.Operation{ID: "o_seal", Subject: "w_widgets", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", Action: "seal"})
				if err != nil || state == "pending" {
					return err
				}
				op.State, op.Attempts = store.OperationRunning, 1
				return tx.SaveOperation(op, store.OperationPending)
			})
			git(t, "-C", f.checkout, "worktree", "remove", f.work)
			branch := "osmia/uploads-idgets"
			git(t, "-C", f.checkout, "branch", branch, "main")
			if state == "running" {
				d := f.unitRepairDecision(branch)
				git(t, "-C", f.checkout, "branch", "-m", branch, "mine")
				f.answer(d, "retry", "")
			} else {
				f.start(journeyConfig(nil))
			}
			f.removeCheckout()
			f.start(journeyConfig(nil))
			if got := git(t, "-C", f.repo, "for-each-ref", "--format=%(refname)", "refs/heads"); got != "" {
				t.Fatalf("imported personal branches: %s", got)
			}
			f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
			f.card("deliver")
			git(t, "-C", f.upstream, "show", branch+":resume.txt")
		})
	}
}

func TestUpgradeProtectsTheIndexBeforeAUnitHasACandidate(t *testing.T) {
	for _, missing := range []string{"u_resume", "index"} {
		t.Run(missing, func(t *testing.T) {
			f := checkoutProject(t)
			unit := filepath.Join(filepath.Dir(f.work), "u_resume")
			git(t, "-C", f.checkout, "worktree", "add", "-q", "-b", oldBranch+"--resume", unit, oldBranch)
			putFile(t, filepath.Join(unit, "resume.txt"), "staged")
			git(t, "-C", unit, "add", "resume.txt")
			putFile(t, filepath.Join(unit, "resume.txt"), "pending")
			f.seedBuilder()
			path := unit
			if missing == "index" {
				path = git(t, "-C", unit, "rev-parse", "--git-path", "index")
			}
			f.repairUnit(path, missing)
			if got := git(t, "-C", unit, "show", ":resume.txt"); got != "staged" {
				t.Fatal(got)
			}
			if data, err := os.ReadFile(filepath.Join(unit, "resume.txt")); err != nil || string(data) != "pending" {
				t.Fatalf("pending edit: %q %v", data, err)
			}
		})
	}
}

func conflictedUnit(t *testing.T) (*checkoutFactory, string) {
	t.Helper()
	f := checkoutProject(t)
	unit := filepath.Join(filepath.Dir(f.work), "u_resume")
	branch := oldBranch + "--resume"
	git(t, "-C", f.checkout, "worktree", "add", "-q", "-b", branch, unit, oldBranch)
	putFile(t, filepath.Join(unit, "README"), "unit\n")
	git(t, "-C", unit, "commit", "-qam", "unit")
	putFile(t, filepath.Join(unit, "resume.txt"), "second pick")
	git(t, "-C", unit, "add", "resume.txt")
	git(t, "-C", unit, "commit", "-qm", "later")
	putFile(t, filepath.Join(f.work, "README"), "feature\n")
	git(t, "-C", f.work, "commit", "-qam", "feature")
	onto := git(t, "-C", f.work, "rev-parse", "HEAD")
	provider := workspace.Git{Repository: f.checkout, Directory: filepath.Dir(f.work)}
	if _, conflicts, err := provider.ReplayIn(t.Context(), workspace.Worktree{Path: unit, Branch: branch}, onto, f.now()); err != nil || len(conflicts) != 1 {
		t.Fatalf("start unit replay: %v %v", conflicts, err)
	}
	putFile(t, filepath.Join(unit, "README"), "resolved\n")
	f.seedBuilder()
	return f, unit
}

func TestUpgradeRequiresTheRemainingPicksOfAUnitReplay(t *testing.T) {
	f, unit := conflictedUnit(t)
	f.agents.on("implement", func(t *testing.T, r turns.Request) (string, error) {
		call(t, r, "done", map[string]string{"summary": "Kept the resolution."})
		return "Done", nil
	})
	f.repairUnit(git(t, "-C", unit, "rev-parse", "--git-path", "core-replay.json"), "core-replay.json")
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.card("deliver")
	if got := git(t, "-C", f.upstream, "show", oldBranch+":resume.txt"); got != "second pick" {
		t.Fatal(got)
	}
}

func interruptedFeatureReplay(t *testing.T, picks bool) (*checkoutFactory, workspace.ReplayRecord) {
	t.Helper()
	f := checkoutProject(t)
	if picks {
		for _, name := range []string{"first", "second"} {
			putFile(t, filepath.Join(f.work, name), name)
			git(t, "-C", f.work, "add", name)
			git(t, "-C", f.work, "commit", "-qm", name)
		}
	}
	head := git(t, "-C", f.work, "rev-parse", "HEAD")
	f.upstreamCommit("new.txt", "upstream\n")
	git(t, "-C", f.checkout, "fetch", "-q", "origin")
	onto := git(t, "-C", f.checkout, "rev-parse", "origin/main")
	f.seed("building", func(tx *store.Tx, _ *flow.WorkstreamData) error {
		if _, err := tx.Create(store.Subject{ID: "b_drift", Name: "rebase", Kind: "rebase", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", State: "rebasing"}, flow.RebaseData{}); err != nil {
			return err
		}
		op, err := tx.StartOperation(store.Operation{ID: "o_drift", Subject: "b_drift", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", Action: "rebase"})
		if err != nil {
			return err
		}
		op.State, op.Attempts = store.OperationRunning, 1
		return tx.SaveOperation(op, store.OperationPending)
	})
	git(t, "-C", f.work, "checkout", "--detach", "-q", onto)
	return f, workspace.ReplayRecord{Branch: oldBranch, Head: head, Onto: onto}
}

func (f *checkoutFactory) moveReplayBranch(rec workspace.ReplayRecord) string {
	t := f.t
	t.Helper()
	record, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, git(t, "-C", f.work, "rev-parse", "--git-path", "osmia-replay.json"), string(record))
	git(t, "-C", f.work, "update-ref", "refs/heads/"+oldBranch, "HEAD", rec.Head)
	return string(record)
}

func TestUpgradeHoldsAnUnverifiedReplayCandidate(t *testing.T) {
	for _, problem := range []string{"missing pick", "extra commit", "unrelated history", "wrong order", "wrong attachment", "branch differs"} {
		t.Run(problem, func(t *testing.T) {
			f, rec := interruptedFeatureReplay(t, true)
			want := "cannot verify replay"
			switch problem {
			case "missing pick":
				git(t, "-C", f.work, "cherry-pick", rec.Head+"^")
				want = "1 of 2 picks"
			case "unrelated history":
				git(t, "-C", f.work, "checkout", "--detach", "-q", f.base)
			case "wrong order":
				git(t, "-C", f.work, "cherry-pick", rec.Head, rec.Head+"^")
			default:
				git(t, "-C", f.work, "cherry-pick", rec.Head+"^", rec.Head)
				if problem == "extra commit" {
					git(t, "-C", f.work, "commit", "--allow-empty", "-qm", "extra")
					want = "3 of 2 picks"
				}
				if problem == "wrong attachment" {
					rec.Attach = rec.Onto
					want = "replay attachment"
				}
			}
			f.moveReplayBranch(rec)
			if problem == "branch differs" {
				git(t, "-C", f.work, "update-ref", "refs/heads/"+oldBranch, rec.Onto)
				want = oldBranch
			}
			before, work := snapshotCheckout(t, f.checkout), snapshotCheckout(t, f.work)
			f.unitRepairDecision(want)
			if !maps.Equal(before, snapshotCheckout(t, f.checkout)) || !maps.Equal(work, snapshotCheckout(t, f.work)) {
				t.Fatal("the held upgrade changed the checkout or worktree")
			}
		})
	}
}

func TestUpgradeSettlesAReattachedFeatureReplayWithNoPicks(t *testing.T) {
	f, rec := interruptedFeatureReplay(t, false)
	record := f.moveReplayBranch(rec)
	git(t, "-C", f.work, "symbolic-ref", "HEAD", "refs/heads/"+oldBranch)
	f.resumeFeatureReplay(record, rec.Onto)
}

func TestUpgradeAttachesTheCompletedReplayAfterCheckoutRemoval(t *testing.T) {
	for _, stop := range []string{"recorded", "without attachment record"} {
		t.Run(stop, func(t *testing.T) {
			f, rec := interruptedFeatureReplay(t, true)
			git(t, "-C", f.work, "cherry-pick", rec.Head+"^", rec.Head)
			candidate := git(t, "-C", f.work, "rev-parse", "HEAD")
			if stop == "recorded" {
				rec.Attach = candidate
			}
			record := f.moveReplayBranch(rec)
			f.resumeFeatureReplay(record, candidate)
		})
	}
}

func (f *checkoutFactory) resumeFeatureReplay(record, candidate string) {
	t := f.t
	t.Helper()
	f.start(journeyConfig(nil))
	f.removeCheckout()
	f.start(journeyConfig(nil))
	path := git(t, "-C", f.work, "rev-parse", "--git-path", "osmia-replay.json")
	if data, err := os.ReadFile(path); err != nil || string(data) != record {
		t.Fatalf("replay record after upgrade: %s %v", data, err)
	}
	f.agents.on("implement", func(t *testing.T, r turns.Request) (string, error) {
		if got := git(t, "-C", f.work, "rev-parse", "HEAD"); got != candidate {
			t.Errorf("feature at %s, want %s", got, candidate)
		}
		if got := git(t, "-C", f.work, "symbolic-ref", "HEAD"); got != "refs/heads/"+oldBranch {
			t.Errorf("feature HEAD: %s", got)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("replay record after drift: %v", err)
		}
		putFile(t, filepath.Join(r.View, "resume.txt"), "built")
		call(t, r, "done", map[string]string{"summary": "Built on the new base."})
		return "Done", nil
	})
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.card("deliver")
	if parent := git(t, "-C", f.upstream, "rev-parse", oldBranch+"^"); parent != candidate {
		t.Fatalf("delivered on %s, want %s", parent, candidate)
	}
}

func TestUpgradeResumesAUnitAfterItsBranchMovedToTheConflictStop(t *testing.T) {
	f, unit := conflictedUnit(t)
	onto := git(t, "-C", unit, "rev-parse", "HEAD")
	git(t, "-C", unit, "update-ref", "--no-deref", "HEAD", onto)
	git(t, "-C", unit, "add", "README")
	putFile(t, filepath.Join(unit, "README"), "final resolution\n")
	f.start(journeyConfig(nil))
	f.removeCheckout()
	putFile(t, filepath.Join(f.work, "later"), "feature advanced\n")
	git(t, "-C", f.work, "add", "later")
	git(t, "-C", f.work, "commit", "-qm", "advance during conflict")
	f.agents.on("implement", func(t *testing.T, r turns.Request) (string, error) {
		if !strings.Contains(r.Prompt, "Conflicts to resolve first") || !strings.Contains(r.Prompt, "README") {
			t.Errorf("builder did not receive the README conflict: %s", r.Prompt)
		}
		if got := git(t, "-C", unit, "symbolic-ref", "HEAD"); got != "refs/heads/"+oldBranch+"--resume" {
			t.Errorf("unit HEAD: %s", got)
		}
		if got := git(t, "-C", unit, "show", ":README"); got != "resolved" {
			t.Errorf("staged resolution: %s", got)
		}
		if data, err := os.ReadFile(filepath.Join(r.View, "README")); err != nil || string(data) != "final resolution\n" {
			t.Errorf("pending resolution: %q %v", data, err)
		}
		call(t, r, "done", map[string]string{"summary": "Kept the resolution."})
		return "Done", nil
	})
	f.start(journeyConfig(nil))
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.card("deliver")
	s, _ := subject(f.board(), "unit", "resume")
	var data feature.UnitData
	if err := s.Decode(&data); err != nil || data.Base != onto || git(t, "-C", unit, "rev-parse", data.Candidate+"~2") != onto {
		t.Fatalf("resolved unit expected on %s: %s %v", onto, s.Data, err)
	}
	if history := git(t, "-C", unit, "log", "--format=%s", onto+"..HEAD"); history != "later\nunit" {
		t.Errorf("replayed unit commits: %s", history)
	}
	for _, name := range []string{"osmia-replay.json", "core-replay.json"} {
		if _, err := os.Stat(git(t, "-C", unit, "rev-parse", "--git-path", name)); !os.IsNotExist(err) {
			t.Errorf("%s after continuing: %v", name, err)
		}
	}
	for file, want := range map[string]string{"README": "final resolution", "resume.txt": "second pick", "later": "feature advanced"} {
		if got := git(t, "-C", f.upstream, "show", oldBranch+":"+file); got != want {
			t.Errorf("%s: %s", file, got)
		}
	}
}

func TestUpgradeHoldsUnverifiableUnitReplays(t *testing.T) {
	for _, problem := range []string{"unrelated branch", "no picks", "one pick", "missing conflict"} {
		t.Run(problem, func(t *testing.T) {
			f, unit := conflictedUnit(t)
			git(t, "-C", unit, "add", "README")
			remove := func(name string) {
				t.Helper()
				if err := os.Remove(git(t, "-C", unit, "rev-parse", "--git-path", name)); err != nil {
					t.Fatal(err)
				}
			}
			switch problem {
			case "unrelated branch":
				git(t, "-C", unit, "update-ref", "--no-deref", "HEAD", "HEAD")
				git(t, "-C", unit, "update-ref", "refs/heads/"+oldBranch+"--resume", f.base)
				f.unitRepairDecision(oldBranch + "--resume")
			case "no picks":
				remove("CHERRY_PICK_HEAD")
				remove("core-replay.json")
				f.unitRepairDecision("0 of 2 picks")
			case "one pick":
				git(t, "-C", unit, "commit", "-qm", "first pick")
				remove("core-replay.json")
				f.unitRepairDecision("1 of 2 picks")
			case "missing conflict":
				remove("CHERRY_PICK_HEAD")
				f.unitRepairDecision("CHERRY_PICK_HEAD")
			}
		})
	}
}

func TestUpgradeDoesNotHoldDeliveryForAReferenceUnderRepair(t *testing.T) {
	f := checkoutProject(t)
	if _, err := f.host.Create(t.Context(), "acme/widgets", pulls.New{HeadRepository: "acme/widgets", Head: oldBranch, Base: "main", Draft: true}); err != nil {
		t.Fatal(err)
	}
	f.seed("delivered", func(tx *store.Tx, ws *flow.WorkstreamData) error {
		if _, err := tx.Create(store.Subject{ID: "p_library", Name: "library", Kind: "project", Project: "p_library", State: "active"}, map[string]string{"clone": filepath.Join(t.TempDir(), "missing"), "upstream": "acme/library", "base_branch": "main"}); err != nil {
			return err
		}
		ws.Seal.References = map[string]string{"p_library": f.base}
		ws.PullRequest = &flow.PullRequest{Number: 1, Base: f.base, Reviewed: ws.Head, Pushed: ws.Head}
		_, err := tx.StartOperation(store.Operation{ID: "o_ready", Subject: "w_widgets", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", Action: "mark-ready"})
		return err
	})
	f.start(journeyConfig(nil))
	d := f.card("storage-repair")
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.eventually("pull request ready", func(server.Board) bool { return !f.host.pull(1).Draft })
	f.host.merge(1)
	f.eventually("merged work retired", func(b server.Board) bool { return state(b, "w_widgets") == "" })
	if got := f.card("storage-repair"); got.ID != d.ID {
		t.Fatal(got)
	}
}

func (f *checkoutFactory) candidate() feature.UnitData {
	t := f.t
	dir := filepath.Join(filepath.Dir(f.work), "u_resume")
	git(t, "-C", f.checkout, "worktree", "add", "-q", "-b", oldBranch+"--resume", dir, "main")
	putFile(t, filepath.Join(dir, "README"), "resume uploads\n")
	git(t, "-C", dir, "commit", "-qam", "resume")
	plan, err := feature.ParsePlan(f.plan)
	if err != nil {
		t.Fatal(err)
	}
	return feature.UnitData{PlanUnit: plan.Units[0], Base: f.base, Candidate: git(t, "-C", dir, "rev-parse", "HEAD"), Report: "Implemented resume."}
}

func (f *checkoutFactory) seedCandidate(data feature.UnitData, direct bool, state, action string, running bool) {
	f.seed("building", func(tx *store.Tx, ws *flow.WorkstreamData) error {
		ws.Direct = direct
		u, err := tx.Create(store.Subject{ID: "u_resume", Name: "resume", Kind: "unit", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", State: state}, data)
		if err != nil {
			return err
		}
		if action == "unit-checks" || action == "land" {
			op, err := tx.StartOperation(store.Operation{ID: "o_unit", Subject: u.ID, Project: u.Project, Workstream: u.Workstream, Workgroup: u.Workgroup, Action: action})
			if err != nil || !running {
				return err
			}
			op.State, op.Attempts = store.OperationRunning, 1
			return tx.SaveOperation(op, store.OperationPending)
		}
		role := "reviewer"
		if action == "check-unit" || action == "implement" {
			role = "builder"
		}
		turn, err := tx.QueueTurn(store.Turn{ID: "t_unit", Subject: u.ID, Project: u.Project, Workstream: u.Workstream, Workgroup: u.Workgroup, Type: action, Role: role, Thread: "w_widgets/" + role + "/resume"})
		if err != nil || !running {
			return err
		}
		turn.State, turn.Started, turn.Attempt = store.TurnRunning, tx.Now(), 1
		if action == "check-unit" {
			turn.Outcome, turn.Report = "checked", json.RawMessage(`{"result":{"state":"failed","reported":true}}`)
		} else {
			turn.Outcome, turn.Report = "verdict", json.RawMessage(`{"decision":"findings","summary":"Discard this result."}`)
		}
		return tx.SaveTurn(turn, store.TurnQueued)
	})
}

func TestStartupRoutesPendingCandidatesAndRetainsCompletedEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, state, action string
		direct, running     bool
	}{
		{"queued operation", "checking", "unit-checks", false, false},
		{"running operation", "checking", "unit-checks", true, true},
		{"queued check turn", "checking", "check-unit", true, false},
		{"running check turn", "checking", "check-unit", false, true},
		{"queued planned review", "reviewing", "review-unit", false, false},
		{"running planned review", "reviewing", "review-unit", false, true},
		{"queued direct review", "reviewing", "review-unit", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := checkoutProject(t)
			data := f.candidate()
			if tc.state == "reviewing" {
				data.CheckedCandidate = data.Candidate
				data.Checks = &flow.CheckResult{State: "passed", Reported: tc.running}
				data.Verdict = &feature.Verdict{Decision: "findings", Summary: "Earlier verdict", Candidate: f.base}
				data.Notes = []string{"Earlier note"}
				data.Open = []flow.Finding{{What: "Earlier finding"}}
				data.Reviewed, data.SendBacks = 1, 1
			}
			f.seedCandidate(data, tc.direct, tc.state, tc.action, tc.running)
			f.start(journeyConfig(nil))
			f.waitForUpgrade()
			f.stop()
			f.start(journeyConfig(nil))
			board := f.board()
			u, _ := subject(board, "unit", "resume")
			var got feature.UnitData
			if err := u.Decode(&got); err != nil || !reflect.DeepEqual(got, data) {
				t.Fatalf("candidate or evidence changed during recovery: %s (%v)", u.Data, err)
			}
			if tc.direct {
				if u.State != "reviewing" || len(board.Turns) != 1 || board.Turns[0].Type != "review-unit" || (board.Turns[0].ID == "t_unit") != (tc.state == "reviewing") {
					t.Fatalf("expected one direct review: %s", f.describe())
				}
				f.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
					if !strings.Contains(req.Prompt, "No builder verification report for this candidate") {
						t.Errorf("the reviewer was not told the builder report lacks a candidate")
					}
					return approveDirect(t, req)
				})
			} else if u.State != "approved" || len(board.Turns) != 0 || len(board.Operations) != 1 || board.Operations[0].Action != "land" {
				t.Fatalf("expected only landing: %s", f.describe())
			}
			f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
			f.card("deliver")
			if len(f.agents.turnsOf("check-unit")) != 0 || (len(f.agents.turnsOf("review-unit")) > 0) != tc.direct || git(t, "-C", f.upstream, "show", oldBranch+":README") != "resume uploads" {
				t.Fatalf("unexpected work after recovery: %s", f.describe())
			}
			body := f.host.pull(1).Body
			if strings.Contains(body, "Builders reported") ||
				strings.Contains(body, "An agent reported separate test results") != (data.Checks != nil && data.Checks.Reported) ||
				strings.Contains(body, "The service ran checks") != (data.Checks != nil && !data.Checks.Reported) {
				t.Errorf("wrong verification source after recovery: %s", body)
			}
			if tc.state == "reviewing" && !tc.direct {
				prompt := f.agents.turnsOf("review-final")[0].Prompt
				if !strings.Contains(prompt, "Earlier note") || !strings.Contains(prompt, "Earlier finding") || strings.Contains(prompt, "Discard this result.") {
					t.Errorf("wrong review evidence: %s", prompt)
				}
			}
		})
	}
}

func TestDirectLandingConflictReturnsToReviewOnTheNewBase(t *testing.T) {
	f := checkoutProject(t)
	data := f.candidate()
	data.Verdict = &feature.Verdict{Decision: "findings", Base: f.base, Candidate: data.Candidate, Findings: []flow.Finding{{What: "Missing progress.", Action: "Show progress."}}}
	data.Approval, data.ApprovalCandidate, data.Open = "owner", data.Candidate, data.Verdict.Findings
	putFile(t, filepath.Join(f.work, "README"), "show progress\n")
	git(t, "-C", f.work, "commit", "-qam", "progress")
	head := git(t, "-C", f.work, "rev-parse", "HEAD")
	f.seedCandidate(data, true, "approved", "land", false)
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		if !strings.Contains(req.Turn.Note, "README") || !strings.Contains(req.Prompt, head) || git(t, "-C", req.View, "rev-parse", "osmia-base") != head {
			t.Errorf("builder missing conflict path or replay base: %s", req.Prompt)
		}
		putFile(t, filepath.Join(req.View, "README"), "show progress and resume uploads\n")
		call(t, req, "done", map[string]string{"summary": "Kept both changes."})
		return "Done.", nil
	})
	f.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
		if _, err := gitTry("-C", req.View, "rev-parse", "--verify", "osmia-previous"); err == nil || !strings.Contains(req.Prompt, "base moved") || !strings.Contains(req.Prompt, "Missing progress.") {
			t.Errorf("unexpected follow-up: %s", req.Prompt)
		}
		diff := git(t, "-C", req.View, "diff", "osmia-base", "osmia-reviewed")
		if !strings.Contains(diff, "-show progress\n+show progress and resume uploads") {
			t.Errorf("wrong full comparison: %s", diff)
		}
		return approveDirect(t, req)
	})
	f.start(journeyConfig(nil))
	f.waitForUpgrade()
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	d := f.card("deliver")
	ws, err := flow.Workstream(findSubject(f.board(), d.Subject))
	if err != nil || ws.Review == nil || ws.Review.Approval != flow.Satisfactory || ws.Review.Candidate == data.Candidate || len(ws.Review.Findings) != 0 || strings.Contains(d.Detail, "Missing progress.") {
		t.Fatalf("approval after resolving conflicts: %+v, %v, %s", ws.Review, err, d.Detail)
	}
	if len(f.agents.turnsOf("review-unit")) != 1 || len(f.agents.turnsOf("implement")) != 1 || git(t, "-C", f.upstream, "show", oldBranch+":README") != "show progress and resume uploads" {
		t.Fatalf("expected a reviewed resolution: %s", f.describe())
	}
}

func TestDirectReviewRequiresTheRecordedComparison(t *testing.T) {
	for _, tc := range []struct{ revision, why string }{
		{"missing base", "unavailable"},
		{"missing candidate", "unavailable"},
		{"unrelated", "does not descend"},
	} {
		t.Run(tc.revision, func(t *testing.T) {
			f := checkoutProject(t)
			data := f.candidate()
			f.seedCandidate(data, true, "reviewing", "review-unit", false)
			f.start(journeyConfig(func(cfg *config.Config) { cfg.Budget.Retries = 0 }))
			f.waitForUpgrade()
			switch tc.revision {
			case "missing base":
				data.Base = strings.Repeat("0", 40)
			case "missing candidate":
				data.Candidate = strings.Repeat("0", 40)
			case "unrelated":
				data.Base = git(t, "-C", f.repo, "commit-tree", f.base+"^{tree}", "-m", "unrelated")
			}
			if err := f.server.Store.Update(t.Context(), func(tx *store.Tx) error {
				u, err := tx.Reader().Subject("u_resume")
				if err != nil {
					return err
				}
				_, err = tx.SetData(u, data)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
				for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
					call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "Review blocked.", "recommendation": "Restore the recorded commit."}})
				}
				return "Passed.", nil
			})
			f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
			d := f.card("work-stuck")
			if !strings.Contains(d.Detail, tc.why) || len(f.agents.turnsOf("review-unit")) != 0 {
				t.Fatalf("expected a visible preparation failure before review: %+v", d)
			}
		})
	}
}

func TestManagerRetriesAPlannedLandingWithoutChecksOrReview(t *testing.T) {
	f := checkoutProject(t)
	f.seedCandidate(f.candidate(), false, "approved", "land", false)
	f.start(journeyConfig(func(cfg *config.Config) { cfg.Budget.Retries = 0 }))
	f.waitForUpgrade()
	lock := git(t, "-C", f.work, "rev-parse", "--git-path", "index.lock")
	putFile(t, lock, "")
	f.agents.on("manage", func(t *testing.T, req turns.Request) (string, error) {
		for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
			switch m[2] {
			case "work-stuck":
				for _, to := range []string{"reviewing", "checking"} {
					if strings.Contains(req.Prompt, "move:"+to) {
						t.Errorf("the manager was offered move:%s for a planned landing", to)
					}
					answer := call(t, req, "transition", map[string]string{"subject": "u_resume", "to": to, "note": "Try again."})
					if !strings.HasPrefix(answer, "Refused: ") {
						t.Errorf("manager moved a planned candidate to %s: %s", to, answer)
					}
				}
				if err := os.Remove(lock); err != nil {
					return "", err
				}
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "move:approved", "text": "The lock is gone. Retry landing."})
			case "final-outcome":
				call(t, req, "answer", map[string]string{"decision": m[1], "option": "deliver", "text": "Ready."})
			}
		}
		return "Handled.", nil
	})
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.card("deliver")
	if _, err := os.Stat(lock); !os.IsNotExist(err) || git(t, "-C", f.upstream, "show", oldBranch+":README") != "resume uploads" || len(f.agents.turnsOf("review-unit")) != 0 || len(f.agents.turnsOf("implement")) != 0 {
		t.Fatalf("expected the manager to retry landing the same candidate: %s", f.describe())
	}
}

func TestBuilderVerificationAndEarlierChecksOnTheSameCandidateReachThePullRequest(t *testing.T) {
	for _, source := range []string{"agent", "service"} {
		t.Run(source, func(t *testing.T) {
			f := checkoutProject(t)
			data := f.candidate()
			data.Checks = &flow.CheckResult{State: "failed", Reported: source == "agent"}
			data.CheckedCandidate = data.Candidate
			f.seedCandidate(data, false, "implementing", "implement", false)
			f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
				call(t, req, "done", map[string]string{"summary": "The resume test passed on retry without edits."})
				return "Done.", nil
			})
			f.start(journeyConfig(nil))
			f.waitForUpgrade()
			f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
			f.card("deliver")
			body := f.host.pull(1).Body
			disclosure := "Builders reported their own verification. The service ran no new checks on those units. The service ran checks on earlier work."
			if source == "agent" {
				disclosure = "Builders reported their own verification. The service ran no checks on those units. An agent reported separate test results for earlier work."
			}
			if !strings.Contains(body, disclosure) {
				t.Errorf("verification with earlier %s checks: %s", source, body)
			}
		})
	}
}

func TestStartupKeepsTheOwnersDirectUnitDecisionWithApplicableMoves(t *testing.T) {
	f := checkoutProject(t)
	data := f.candidate()
	data.Stuck = 2
	f.seed("building", func(tx *store.Tx, ws *flow.WorkstreamData) error {
		ws.Direct = true
		u, err := tx.Create(store.Subject{ID: "u_resume", Name: "resume", Kind: "unit", Project: f.project, Workgroup: "g_widgets", Workstream: "w_widgets", State: "reviewing"}, data)
		if err != nil {
			return err
		}
		var options []store.Option
		for _, move := range []string{"implementing", "checking", "reviewing", "approved"} {
			options = append(options, store.Option{Name: "move:" + move, Move: move, Needs: "owner", Text: true})
		}
		_, err = tx.OpenDecision(store.Decision{ID: "d_stuck", Subject: u.ID, Project: u.Project, Workstream: u.Workstream, Workgroup: u.Workgroup,
			Kind: "unit-stuck", Question: "What should happen?", Answerer: "owner", Options: options,
			Recommended: "move:checking", Recommendation: "Run checks again.", RecommendationBy: "manager"})
		return err
	})
	f.start(journeyConfig(nil))
	f.waitForUpgrade()
	card := f.card("unit-stuck")
	if card.ID != "d_stuck" || card.Recommended != "" || card.Recommendation != "" || len(card.Options) != 3 {
		t.Fatalf("recovered decision: %+v", card)
	}
	for _, o := range card.Options {
		if o.Needs != "owner" || o.Move == "checking" {
			t.Errorf("unexpected option: %+v", o)
		}
	}
	f.answer(card, "move:approved", "Land this candidate.")
	f.request(http.MethodDelete, "/pause", nil, http.StatusOK)
	f.card("deliver")
}
