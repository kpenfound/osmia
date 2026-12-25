package initiative

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/store"
)

func reviewedOnGitLab(t *testing.T, failing string) pulls.GitLab {
	t.Helper()
	const project = "/api/v4/projects/acme%2Fwidgets/merge_requests"
	answers := map[string]string{
		"":               `[{"iid":7,"title":"Resume uploads","state":"merged"},{"iid":6,"title":"Chunk size","state":"closed"}]`,
		"/7/discussions": `[{"notes":[{"body":"off by one","author":{"username":"sam"},"created_at":"2026-01-02T00:00:00Z","position":{"new_path":"upload.go","new_line":12}},{"body":"resolved all threads","system":true,"author":{"username":"sam"},"created_at":"2026-01-05T00:00:00Z"}]}]`,
		"/7/approvals":   `{"approved_by":[{"user":{"username":"lee"},"approved_at":"2026-01-04T00:00:00Z"}]}`,
		"/7/reviewers":   `[{"user":{"username":"lee"},"state":"approved","created_at":"2026-01-06T00:00:00Z"},{"user":{"username":"sam"},"state":"requested_changes","created_at":"2026-01-06T00:00:00Z"}]`,
		"/6/discussions": `[{"notes":[{"body":"too small","author":{"username":"kim"},"created_at":"2026-01-01T00:00:00Z"}]}]`,
		"/6/approvals":   `{"approved_by":[]}`,
		"/6/reviewers":   `[]`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, ours := strings.CutPrefix(r.URL.EscapedPath(), project)
		answer, known := answers[path]
		if !ours || !known || r.Method != http.MethodGet {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		if failing != "" && path == failing {
			http.Error(w, "", http.StatusBadGateway)
			return
		}
		io.WriteString(w, answer)
	}))
	t.Cleanup(server.Close)
	return pulls.GitLab{BaseURL: server.URL, Token: "secret", HTTP: server.Client()}
}

func TestAGitLabProjectsAdvocateReadsMergeRequestReviews(t *testing.T) {
	t.Parallel()
	github := reviewing("secret", "stranger")
	result := activate(t, flow.GitLabHost, map[string]pulls.Client{flow.GitLabHost: reviewedOnGitLab(t, ""), flow.GitHubHost: github})
	if !strings.Contains(result.prompt, "- reviews: available\n") || len(result.unavailable(t)) != 0 {
		t.Errorf("reviews are not available: %q\n%s", result.unavailable(t), result.prompt)
	}
	if len(github.asked) != 0 {
		t.Errorf("GitHub was asked for the reviews of %v", github.asked)
	}
	var observations []struct {
		At   string
		Data struct {
			Pull            pulls.PullRequest
			Review, Comment json.RawMessage
		}
	}
	if err := json.Unmarshal([]byte(result.replies["reviews"]), &observations); err != nil {
		t.Fatalf("%s: %v", result.replies["reviews"], err)
	}
	var got []string
	for _, item := range observations {
		got = append(got, fmt.Sprintf("%d %s at %q: %s%s", item.Data.Pull.Number, item.Data.Pull.State, item.At, string(item.Data.Review), string(item.Data.Comment)))
	}
	want := []string{
		`7 closed at "2026-01-04T00:00:00Z": {"reviewer":"lee","state":"approved","submitted_at":"2026-01-04T00:00:00Z","body":""}`,
		`7 closed at "": {"reviewer":"sam","state":"requested_changes","body":""}`,
		`7 closed at "2026-01-02T00:00:00Z": {"author":"sam","file":"upload.go","line":12,"body":"off by one","created_at":"2026-01-02T00:00:00Z"}`,
		`6 closed at "2026-01-01T00:00:00Z": {"author":"kim","file":"","line":0,"body":"too small","created_at":"2026-01-01T00:00:00Z"}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("observations\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestAGitLabProjectsReviewsAreUnavailableWhenAnyPartCannotBeRead(t *testing.T) {
	t.Parallel()
	result := activate(t, flow.GitLabHost, map[string]pulls.Client{flow.GitLabHost: reviewedOnGitLab(t, "/6/approvals")})
	const want = "reviews unavailable: read approvals of merge request acme/widgets!6: GitLab answered 502"
	if got := result.replies["reviews"]; got != want {
		t.Errorf("reply %q, want %q", got, want)
	}
}

func TestAnUndatedVerdictIsNoEvidenceFromAfterAMerge(t *testing.T) {
	t.Parallel()
	earlier := store.Suggestion{ID: "d_uploads", Project: "p_widgets", Initiative: "Reliability", Title: "Resume uploads", Brief: "# Resume uploads",
		History: []store.SuggestionChange{{At: time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC), Status: "merged", Design: "d_uploads"}}}
	clients := map[string]pulls.Client{flow.GitLabHost: reviewedOnGitLab(t, "")}
	converse(t, flow.GitLabHost, clients, []store.Suggestion{earlier}, func(call caller) error {
		for _, name := range []string{"list_work", "read_suggestions"} {
			if _, err := call(name, `{}`); err != nil {
				return err
			}
		}
		reply, err := call("reviews", `{}`)
		if err != nil {
			return err
		}
		var observations []struct {
			ID   string
			Data struct{ Review *pulls.Review }
		}
		if err := json.Unmarshal([]byte(reply), &observations); err != nil {
			return err
		}
		verdicts := map[string]string{}
		for _, item := range observations {
			if item.Data.Review != nil {
				verdicts[item.Data.Review.State] = item.ID
			}
		}
		propose := func(state string) (string, error) {
			return call("propose", fmt.Sprintf(`{"title":"Resume uploads again","problem":"Uploads stop","work":"Resume them","why_now":"Reviewers object","goal":"Reliable uploads",
				"observations":[%q],"repeat":"d_uploads","changed":"A reviewer requested changes","running":"The merged code was reviewed"}`, verdicts[state]))
		}
		if reply, err := propose("requested_changes"); err != nil || !strings.HasPrefix(reply, "Refused: ") || !strings.Contains(reply, "starting after the merge") {
			t.Errorf("an undated verdict was answered %q, %v", reply, err)
		}
		if reply, err := propose("approved"); err != nil || !strings.HasPrefix(reply, "Proposed ") {
			t.Errorf("an approval after the merge was answered %q, %v", reply, err)
		}
		return nil
	})
}

func TestTheReviewsAndIssuesToolsDescribeTheProjectsHost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		host, mine, other string
	}{
		{"", "GitHub", "GitLab"},
		{flow.GitHubHost, "GitHub", "GitLab"},
		{flow.GitLabHost, "GitLab", "GitHub"},
	} {
		result := activate(t, tc.host, map[string]pulls.Client{flow.GitHubHost: reviewing("secret", "sam"), flow.GitLabHost: reviewing("secret", "sam")})
		for _, name := range []string{"reviews", "issues"} {
			if text := result.descriptions[name]; !strings.Contains(text, tc.mine) || strings.Contains(text, tc.other) {
				t.Errorf("host %q: %s is described as %q", tc.host, name, text)
			}
		}
	}
}
