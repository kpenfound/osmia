package journey

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

type missingCI struct{ f *factory }

func (ci missingCI) Statuses(_ context.Context, _, commit string) (flow.CheckResult, error) {
	f := ci.f
	if pushed := git(f.t, "-C", f.upstream, "rev-parse", f.host.pull(1).Head); commit != pushed {
		f.t.Errorf("CI asked about %s, pushed %s", commit, pushed)
	}
	return flow.CheckResult{State: "none"}, nil
}

func (f *factory) publishWithoutStatuses() {
	f.server.Flow.Sign = func(_ context.Context, repo *workspace.Git, _, base, head string, _ []workspace.DeliveryMessage) (string, error) {
		return git(f.t, "-C", repo.Repository, "commit-tree", head+"^{tree}", "-p", base, "-m", "Signed for delivery"), nil
	}
	f.server.Flow.Statuses[provider] = missingCI{f}
}

func passReviewDecision(t *testing.T, req turns.Request) (string, error) {
	for _, m := range waitingDecision.FindAllStringSubmatch(req.Prompt, -1) {
		call(t, req, "answer", map[string]any{"decision": m[1], "pass": map[string]string{"why": "Review blocked.", "recommendation": "Check the recorded commits."}})
	}
	return "Passed.", nil
}

func (f *factory) plannedReview() store.Decision {
	f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt", "resume")))
	f.handIn("final-review")
	ratify := f.card("ratify")
	f.agents.on("manage", passReviewDecision)
	f.answer(ratify, "ratify", "")
	return f.card("checks-missing")
}

func (f *factory) reviewAfterMissingCI(missing store.Decision, changed string, files map[string]string) {
	t := f.t
	t.Helper()
	if !strings.Contains(missing.Detail, "start final review") {
		t.Fatalf("continuing without CI on the assembled branch: %+v", missing)
	}
	ws, err := flow.Workstream(findSubject(f.board(), missing.Subject))
	if err != nil || ws.PullRequest == nil {
		t.Fatalf("missing pull request: %+v, %v", ws, err)
	}
	pr := ws.PullRequest
	if pr.Pushed == pr.Reviewed || pr.Reviewed != ws.Head || len(f.agents.turnsOf("review-final")) != 0 {
		t.Fatalf("expected distinct commits awaiting review: %+v", pr)
	}
	f.agents.on("review-final", func(t *testing.T, req turns.Request) (string, error) {
		if !req.Type.Commands || req.Type.Writable || req.Type.Execute {
			t.Errorf("final reviewer permissions: %+v", req.Type)
		}
		for ref, want := range map[string]string{"osmia-base": pr.Base, "osmia-reviewed": pr.Reviewed, "HEAD": pr.Reviewed} {
			if got := git(t, "-C", req.View, "rev-parse", ref); got != want {
				t.Errorf("%s = %s, want %s", ref, got, want)
			}
		}
		for _, want := range []string{"osmia-base", pr.Base, "osmia-reviewed", pr.Reviewed, "The owner chose to continue without them."} {
			if !strings.Contains(req.Prompt, want) {
				t.Errorf("missing %q in final review task:\n%s", want, req.Prompt)
			}
		}
		if got := git(t, "-C", req.View, "diff", "--name-only", "osmia-base", "osmia-reviewed", "--"); got != changed {
			t.Errorf("reviewed paths %q, want %q", got, changed)
		}
		if got := git(t, "-C", req.View, "status", "--porcelain"); got != "" {
			t.Errorf("view differs from reviewed tree: %s", got)
		}
		for name, want := range files {
			if got, err := os.ReadFile(filepath.Join(req.View, name)); err != nil || string(got) != want {
				t.Errorf("reviewed %s = %q, want %q: %v", name, got, want, err)
			}
		}
		call(t, req, "final_report", map[string]string{"summary": "Ready without CI.", "title": "Improve uploads", "body": "CI did not report."})
		return "Reviewed.", nil
	})
	f.agents.on("manage", manager(map[string][2]string{"final-outcome": {"deliver", "Ready without CI."}}))
	f.answer(missing, "continue", "")
	deliver := f.card("deliver")
	ws, err = flow.Workstream(findSubject(f.board(), deliver.Subject))
	if err != nil || ws.Review == nil || ws.Review.Commit != pr.Reviewed || !ws.Review.Unchecked || !f.host.pull(1).Draft {
		t.Fatalf("unexpected review awaiting owner approval: %+v, %v", ws.Review, err)
	}
	f.answer(deliver, "ready", "")
	f.eventually("the reviewed pull request marked ready", func(server.Board) bool { return !f.host.pull(1).Draft })
}

func TestRemoteFinalReviewReadsTheAssembledBranchAtItsRecordedRevisions(t *testing.T) {
	none := 0
	collector := receiveTiming(t, nil)
	f := newFactory(t, func(c *config.Config) {
		c.Capacity.LocalSlots = &none
		c.Telemetry.Endpoint = collector.endpoint
	})
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	worker := fleet.Worker{Server: f.url, Name: "workshop", Slots: 2, Sandbox: "none", Root: t.TempDir(), Sessions: f.agents, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	go func() { done <- worker.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done })

	f.publishWithoutStatuses()
	f.upstreamCommit("diff.patch", "project patch\n")
	f.upstreamCommit("since-last-review.patch", "another project patch\n")
	missing := f.plannedReview()
	f.upstreamCommit("later.txt", "after publication\n")
	f.reviewAfterMissingCI(missing, "dedupe.txt\nresume.txt", map[string]string{
		"diff.patch":              "project patch\n",
		"since-last-review.patch": "another project patch\n",
	})
	checks := f.checkTiming(collector, missing.Subject, 1)
	review := f.timingSpans(collector, "turn", map[string]string{"workstream": missing.Subject, "type": "review-final"}, 1)[0]
	if len(checks) != 1 || !checks[0].matches("final-checks", map[string]string{
		"outcome": "missing", "timing_bounds": "interval", "coverage": "complete",
	}) || !spanEnd(checks[0], missing.Opened) || checks[0].EndTimeUnixNano > review.StartTimeUnixNano {
		t.Fatalf("missing checks and final review must have separate intervals: %+v, %+v", checks, review)
	}
}

func TestFinalReviewRequiresTheRecordedComparison(t *testing.T) {
	for _, tc := range []struct{ problem, why string }{
		{"missing base", "unavailable"},
		{"missing reviewed commit", "unavailable"},
		{"unrelated", "does not descend"},
	} {
		t.Run(tc.problem, func(t *testing.T) {
			f := newFactory(t, func(c *config.Config) { c.Budget.Retries = 0 })
			f.publishWithoutStatuses()
			missing := f.plannedReview()
			if err := f.server.Store.Update(t.Context(), func(tx *store.Tx) error {
				s, err := tx.Reader().Subject(missing.Subject)
				if err != nil {
					return err
				}
				ws, err := flow.Workstream(s)
				if err != nil {
					return err
				}
				pr := ws.PullRequest
				switch tc.problem {
				case "missing base":
					pr.Base = strings.Repeat("0", 40)
				case "missing reviewed commit":
					pr.Reviewed = strings.Repeat("0", 40)
				case "unrelated":
					pr.Base = pr.Pushed
				}
				_, err = tx.SetData(s, ws)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			f.answer(missing, "continue", "")
			stuck := f.card("work-stuck")
			if !slices.ContainsFunc(stuck.Options, func(o store.Option) bool {
				return o.Name == "move:assembled" && strings.Contains(o.Label, "final review")
			}) {
				t.Fatalf("republishing a planned branch: %+v", stuck.Options)
			}
			if !strings.Contains(stuck.Detail, tc.why) || len(f.agents.turnsOf("review-final")) != 0 {
				t.Fatalf("expected a visible failure before the final reviewer started: %+v", stuck)
			}
		})
	}
}
