package initiative

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/issues"
	"github.com/kpenfound/osmia/internal/kinds/feature"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/traces"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

type pullsWithoutReviews struct {
	pulls.Client
	token string
}

func (client pullsWithoutReviews) Credentialed() bool { return client.token != "" }

type pullsWithReviews struct {
	pullsWithoutReviews
	recent []pulls.ReviewedPull
	asked  []string
}

func (client *pullsWithReviews) RecentReviews(_ context.Context, repository string) ([]pulls.ReviewedPull, error) {
	client.asked = append(client.asked, repository)
	return client.recent, nil
}

func reviewing(token, reviewer string) *pullsWithReviews {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return &pullsWithReviews{pullsWithoutReviews: pullsWithoutReviews{token: token}, recent: []pulls.ReviewedPull{{
		PullRequest: pulls.PullRequest{Number: 7, Title: "Resume uploads"},
		Reviews:     []pulls.Review{{Reviewer: reviewer, State: "APPROVED", SubmittedAt: at, Body: "ship it"}},
		Comments:    []pulls.ReviewComment{{Author: reviewer, File: "upload.go", Line: 12, Body: "off by one", CreatedAt: at.Add(time.Hour)}},
	}}}
}

type session func(turns.Request) error

func (run session) Run(_ context.Context, request turns.Request) (turns.Result, error) {
	return turns.Result{}, run(request)
}

type activated struct {
	prompt       string
	descriptions map[string]string
	replies      map[string]string
	events       []store.Event
}

type caller func(name, arguments string) (string, error)

func activate(t *testing.T, host string, clients map[string]pulls.Client) activated {
	t.Helper()
	replies := map[string]string{}
	result := converse(t, host, clients, nil, func(call caller) error {
		for _, step := range [][2]string{
			{"reviews", `{}`},
			{"issues", `{"state":"open"}`},
			{"finish", `{"outcome":"nothing-actionable","reason":"No faults","findings":"Uploads completed"}`},
		} {
			reply, err := call(step[0], step[1])
			if err != nil {
				return fmt.Errorf("%s: %w", step[0], err)
			}
			replies[step[0]] = reply
		}
		return nil
	})
	result.replies = replies
	if !strings.Contains(result.prompt, "- issues: available\n") || !strings.Contains(result.replies["issues"], "Lost chunk") {
		t.Errorf("issues: %s\n%s", result.replies["issues"], result.prompt)
	}
	if last := result.events[len(result.events)-1]; !strings.Contains(string(last.Body), `"nothing-actionable"`) {
		t.Errorf("the activation ended with %s: %s", last.Body, last.Summary)
	}
	return result
}

func converse(t *testing.T, host string, clients map[string]pulls.Client, earlier []store.Suggestion, script func(caller) error) activated {
	t.Helper()
	ctx, root, remotes := t.Context(), t.TempDir(), t.TempDir()
	upstream := filepath.Join(remotes, "acme", "widgets.git")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", upstream},
		{"-C", upstream, "-c", "user.name=Owner", "-c", "user.email=owner@example.test", "commit", "-q", "--allow-empty", "-m", "base"},
	} {
		if out, err := exec.CommandContext(ctx, "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	st, err := store.Open(ctx, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := config.Default()
	spine := core.New(machine.Spine())
	runner := &turns.Runner{Store: st, Core: spine, Config: cfg}
	git := workspace.Host{BaseURL: remotes}
	factory := flow.New(&flow.Factory{Root: root, Store: st, Core: spine, Config: cfg, Turns: runner, Pulls: clients,
		GitHosts: map[string]workspace.Host{flow.GitHubHost: git, flow.GitLabHost: git},
		Issues: map[string]flow.Issues{
			flow.GitHubHost: &fakeIssues{summaries: []issues.Summary{{Number: 1, Title: "Lost chunk"}}},
			flow.GitLabHost: &fakeIssues{summaries: []issues.Summary{{Number: 1, Title: "Lost chunk"}}},
		}})
	feature.Register(factory)
	Register(factory, traces.Reader{})

	name, concern, interval := "Reliability", "Protect uploads", "1h"
	var id string
	var turn store.Turn
	if err := st.Update(ctx, func(tx *store.Tx) error {
		if _, err := tx.Create(store.Subject{ID: "p_widgets", Kind: string(machine.Project), Project: "p_widgets", Name: "widgets", State: "active"},
			flow.ProjectData{Host: host, Upstream: "acme/widgets", BaseBranch: "main"}); err != nil {
			return err
		}
		for _, suggestion := range earlier {
			if err := tx.InsertSuggestion(suggestion); err != nil {
				return err
			}
		}
		def, err := Create(tx, "widgets", Settings{Name: &name, Concern: &concern, Interval: &interval, Inputs: []string{"reviews", "issues"}})
		if err != nil {
			return err
		}
		id = def.ID
		queued, err := Queue(tx, []string{id})
		if err != nil {
			return err
		}
		turn = queued[0]
		return runner.Claim(tx, &turn)
	}); err != nil {
		t.Fatal(err)
	}

	result := activated{descriptions: map[string]string{}}
	if err := runner.Run(ctx, turn, session(func(request turns.Request) error {
		result.prompt = request.Prompt
		for _, tool := range request.Tools {
			result.descriptions[tool.Name] = tool.Description
		}
		return script(func(name, arguments string) (string, error) {
			index := slices.IndexFunc(request.Tools, func(tool turns.Tool) bool { return tool.Name == name })
			if index < 0 {
				return "", fmt.Errorf("the advocate has no %s tool", name)
			}
			return request.Tools[index].Call(ctx, json.RawMessage(arguments))
		})
	})); err != nil {
		t.Fatal(err)
	}
	if err := st.View(ctx, func(reader *store.Reader) (err error) {
		result.events, err = reader.HistoryOf(id, "initiative", 0, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return result
}

func (result activated) unavailable(t *testing.T) []string {
	t.Helper()
	var reasons []string
	for _, entry := range result.events {
		var body event
		if err := json.Unmarshal(entry.Body, &body); err != nil {
			t.Fatal(err)
		}
		if body.Event == "unavailable" {
			reasons = append(reasons, body.Input+": "+entry.Summary)
		}
	}
	return reasons
}

func TestAnAdvocateIsToldWhyItsProjectsHostGivesNoReviews(t *testing.T) {
	const (
		github         = "GitHub reviews need a credentialed reader"
		unsupported    = "reading reviews from the repository host gitlab is not supported"
		uncredentialed = "the repository host gitlab has no credentialed client to read reviews with"
	)
	for _, tc := range []struct {
		name   string
		host   string
		mine   pulls.Client
		reason string
	}{
		{"GitLab client that cannot read reviews", flow.GitLabHost, pullsWithoutReviews{token: "secret"}, unsupported},
		{"GitLab client that cannot read reviews and has no credential", flow.GitLabHost, pullsWithoutReviews{}, unsupported},
		{"GitLab without a client", flow.GitLabHost, nil, uncredentialed},
		{"GitLab client without a credential", flow.GitLabHost, reviewing("", "sam"), uncredentialed},
		{"GitHub without a client", flow.GitHubHost, nil, github},
		{"GitHub client without a credential", flow.GitHubHost, reviewing("", "sam"), github},
		{"GitHub by default without a credential", "", reviewing("", "sam"), github},
		{"GitHub client that cannot read reviews", flow.GitHubHost, pullsWithoutReviews{token: "secret"}, github},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			own, other := flow.GitHubHost, flow.GitLabHost
			if tc.host == flow.GitLabHost {
				own, other = other, own
			}
			elsewhere := reviewing("secret", "stranger")
			clients := map[string]pulls.Client{other: elsewhere}
			if tc.mine != nil {
				clients[own] = tc.mine
			}
			result := activate(t, tc.host, clients)
			if want := "- reviews: unavailable: " + tc.reason + "\n"; !strings.Contains(result.prompt, want) {
				t.Errorf("the prompt lacks %q:\n%s", want, result.prompt)
			}
			if got, want := result.replies["reviews"], "reviews unavailable: "+tc.reason; got != want {
				t.Errorf("reply %q, want %q", got, want)
			}
			if got, want := result.unavailable(t), []string{"reviews: " + tc.reason, "reviews: " + tc.reason}; !slices.Equal(got, want) {
				t.Errorf("recorded at the start and by the call %q, want %q", got, want)
			}
			if len(elsewhere.asked) != 0 {
				t.Errorf("%s was asked for the reviews of %v", other, elsewhere.asked)
			}
			if mine, ok := tc.mine.(*pullsWithReviews); ok && len(mine.asked) != 0 {
				t.Errorf("%s was asked for the reviews of %v without a credential", own, mine.asked)
			}
		})
	}
}

func TestAnAdvocateReadsReviewsFromItsProjectsOwnHost(t *testing.T) {
	for _, tc := range []struct {
		name  string
		host  string
		other bool
	}{
		{"GitHub by default", "", true},
		{"GitHub by default without GitLab", "", false},
		{"GitHub", flow.GitHubHost, true},
		{"GitHub without GitLab", flow.GitHubHost, false},
		{"GitLab client that reads reviews", flow.GitLabHost, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			own, other := flow.GitHubHost, flow.GitLabHost
			if tc.host == flow.GitLabHost {
				own, other = other, own
			}
			mine, elsewhere := reviewing("secret", "sam"), reviewing("secret", "stranger")
			clients := map[string]pulls.Client{own: mine}
			if tc.other {
				clients[other] = elsewhere
			}
			result := activate(t, tc.host, clients)
			if !strings.Contains(result.prompt, "- reviews: available\n") {
				t.Errorf("reviews are not available:\n%s", result.prompt)
			}
			if got := result.unavailable(t); len(got) != 0 {
				t.Errorf("recorded as unavailable: %q", got)
			}
			if !slices.Equal(mine.asked, []string{"acme/widgets"}) || len(elsewhere.asked) != 0 {
				t.Errorf("%s was asked for %v and %s for %v", own, mine.asked, other, elsewhere.asked)
			}
			var got []struct {
				ID, Input string
				At        time.Time
				Data      struct {
					Pull    pulls.PullRequest
					Review  *pulls.Review
					Comment *pulls.ReviewComment
				}
			}
			if err := json.Unmarshal([]byte(result.replies["reviews"]), &got); err != nil || len(got) != 2 {
				t.Fatalf("observations %s: %v", result.replies["reviews"], err)
			}
			pull := mine.recent[0]
			for index, item := range got {
				if item.ID == "" || item.Input != "reviews" || item.Data.Pull != pull.PullRequest {
					t.Errorf("observation %d: %+v", index, item)
				}
			}
			if review := got[0].Data.Review; review == nil || *review != pull.Reviews[0] || !got[0].At.Equal(pull.Reviews[0].SubmittedAt) {
				t.Errorf("review: %+v", got[0])
			}
			if comment := got[1].Data.Comment; comment == nil || *comment != pull.Comments[0] || !got[1].At.Equal(pull.Comments[0].CreatedAt) {
				t.Errorf("comment: %+v", got[1])
			}
		})
	}
}
