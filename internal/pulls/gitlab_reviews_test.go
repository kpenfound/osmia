package pulls

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/ghlog"
)

const reviewedProject = "/gitlab/api/v4/projects/group%2Fsubgroup%2Fshop/merge_requests"

func reviewedGitLab(t *testing.T, answers map[string]http.HandlerFunc) GitLab {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("PRIVATE-TOKEN") != "secret" {
			t.Errorf("expected an authenticated GET for %s %s", r.Method, r.URL)
		}
		path, ok := strings.CutPrefix(r.URL.EscapedPath(), reviewedProject)
		if answer := answers[path]; ok && answer != nil {
			answer(w, r)
			return
		}
		switch {
		case strings.HasSuffix(path, "/approvals"):
			io.WriteString(w, `{"approved_by":[]}`)
		case strings.HasSuffix(path, "/discussions"), strings.HasSuffix(path, "/reviewers"):
			io.WriteString(w, `[]`)
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return GitLab{BaseURL: server.URL + "/gitlab/", Token: "secret", HTTP: server.Client()}
}

func answer(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) }
}

func threads(first, count int) string {
	items := make([]string, count)
	for index := range items {
		items[index] = fmt.Sprintf(`{"notes":[{"body":"note %d","author":{"username":"sam"}}]}`, first+index)
	}
	return "[" + strings.Join(items, ",") + "]"
}

func TestGitLabRecentReviewsGiveEachMergeRequestsFeedback(t *testing.T) {
	t.Parallel()
	client := reviewedGitLab(t, map[string]http.HandlerFunc{
		"": func(w http.ResponseWriter, r *http.Request) {
			query := r.URL.Query()
			for key, want := range map[string]string{"state": "all", "order_by": "updated_at", "sort": "desc", "per_page": "10"} {
				if query.Get(key) != want {
					t.Errorf("%s is %q, want %q", key, query.Get(key), want)
				}
			}
			io.WriteString(w, `[
				{"iid":3,"title":"Cache","state":"merged","web_url":"https://git.example/group/subgroup/shop/-/merge_requests/3","updated_at":"2026-02-09T00:00:00Z","source_project_id":9,"target_project_id":1},
				{"iid":5,"title":"Draft: Retries","draft":true,"state":"opened"},
				{"iid":4,"title":"Old","state":"closed"}]`)
		},
		"/3/discussions": answer(`[
			{"notes":[{"body":"approved this merge request","system":true,"author":{"username":"lee"},"created_at":"2026-02-08T00:00:00Z"}]},
			{"notes":[
				{"body":"Bound the wait","system":false,"author":{"username":"sam"},"created_at":"2026-02-01T00:00:00Z","position":{"position_type":"text","old_path":"store.go","new_path":"cache.go","old_line":null,"new_line":21}},
				{"body":"Done","author":{"username":"alex"},"created_at":"2026-02-02T00:00:00Z","position":{"position_type":"text","old_path":"store.go","new_path":"cache.go","old_line":null,"new_line":21}},
				{"body":"changed this line in version 2 of the diff","system":true,"author":{"username":"alex"},"created_at":"2026-02-02T00:00:00Z"}]},
			{"notes":[{"body":"Why remove this?","author":{"username":"sam"},"created_at":"2026-02-03T00:00:00Z","position":{"position_type":"text","old_path":"store.go","new_path":"cache.go","old_line":14,"new_line":null}}]},
			{"notes":[{"body":"Unchanged line","author":{"username":"sam"},"created_at":"2026-02-03T00:00:00Z","position":{"position_type":"text","old_path":"store.go","new_path":"cache.go","old_line":30,"new_line":33}}]},
			{"notes":[{"body":"Split this file","author":{"username":"sam"},"created_at":"2026-02-03T00:00:00Z","position":{"position_type":"file","old_path":"store.go","new_path":"cache.go"}}]},
			{"notes":[{"body":"Blurry","author":{"username":"sam"},"created_at":"2026-02-03T00:00:00Z","position":{"position_type":"image","old_path":"a.png","new_path":"a.png","width":10,"height":10,"x":1,"y":2}}]},
			{"notes":[{"body":"Nice work","author":{"username":"kim"},"created_at":"2026-02-04T00:00:00Z"}]}]`),
		"/3/approvals": answer(`{"approved":true,"approved_by":[
			{"user":{"username":"lee"},"approved_at":"2026-02-08T00:00:00Z"},
			{"user":{"username":"visitor"},"approved_at":"2026-02-07T00:00:00Z"},
			{"user":{"username":"early"}}]}`),
		"/3/reviewers": answer(`[
			{"user":{"username":"lee"},"state":"approved","created_at":"2026-01-01T00:00:00Z"},
			{"user":{"username":"sam"},"state":"requested_changes","created_at":"2026-01-01T00:00:00Z"},
			{"user":{"username":"kim"},"state":"reviewed","created_at":"2026-01-01T00:00:00Z"},
			{"user":{"username":"pat"},"state":"unapproved","created_at":"2026-01-01T00:00:00Z"},
			{"user":{"username":"a"},"state":"unreviewed","created_at":"2026-01-01T00:00:00Z"},
			{"user":{"username":"b"},"state":"review_started","created_at":"2026-01-01T00:00:00Z"},
			{"user":{"username":"c"},"state":"review_failed","created_at":"2026-01-01T00:00:00Z"}]`),
		"/4/discussions": answer(threads(1, 1)),
	})
	var logs bytes.Buffer
	ctx := ghlog.WithLogger(t.Context(), slog.New(slog.NewJSONHandler(&logs, nil)))
	got, err := client.RecentReviews(ctx, "group/subgroup/shop")
	if err != nil || len(got) != 3 {
		t.Fatalf("recent merge requests: %+v, %v", got, err)
	}
	day := func(day int) time.Time { return time.Date(2026, 2, day, 0, 0, 0, 0, time.UTC) }
	first := got[0]
	wantPull := PullRequest{Number: 3, Title: "Cache", State: "closed", Merged: true, URL: "https://git.example/group/subgroup/shop/-/merge_requests/3"}
	if first.PullRequest != wantPull || !first.UpdatedAt.Equal(day(9)) {
		t.Errorf("merge request %+v", first)
	}
	wantReviews := []Review{
		{Reviewer: "lee", State: "approved", SubmittedAt: day(8)},
		{Reviewer: "visitor", State: "approved", SubmittedAt: day(7)},
		{Reviewer: "early", State: "approved", Undated: true},
		{Reviewer: "sam", State: "requested_changes", Undated: true},
		{Reviewer: "kim", State: "reviewed", Undated: true},
		{Reviewer: "pat", State: "unapproved", Undated: true},
	}
	if !reflect.DeepEqual(first.Reviews, wantReviews) {
		t.Errorf("verdicts\n%+v\nwant\n%+v", first.Reviews, wantReviews)
	}
	wantComments := []ReviewComment{
		{Author: "sam", File: "cache.go", Line: 21, Body: "Bound the wait", CreatedAt: day(1)},
		{Author: "alex", File: "cache.go", Line: 21, Body: "Done", CreatedAt: day(2)},
		{Author: "sam", File: "store.go", Line: 14, Body: "Why remove this?", CreatedAt: day(3)},
		{Author: "sam", File: "cache.go", Line: 33, Body: "Unchanged line", CreatedAt: day(3)},
		{Author: "sam", File: "cache.go", Body: "Split this file", CreatedAt: day(3)},
		{Author: "sam", File: "a.png", Body: "Blurry", CreatedAt: day(3)},
		{Author: "kim", Body: "Nice work", CreatedAt: day(4)},
	}
	if !reflect.DeepEqual(first.Comments, wantComments) {
		t.Errorf("comments\n%+v\nwant\n%+v", first.Comments, wantComments)
	}
	if got[1].Number != 5 || !got[1].Draft || got[1].Title != "Retries" || len(got[1].Reviews)+len(got[1].Comments) != 0 {
		t.Errorf("second merge request %+v", got[1])
	}
	if got[2].Number != 4 || got[2].State != "closed" || got[2].Merged || len(got[2].Comments) != 1 {
		t.Errorf("third merge request %+v", got[2])
	}
	if strings.Count(logs.String(), `"access":"read"`) != 10 || strings.Contains(logs.String(), "secret") || strings.Contains(logs.String(), "Bound the wait") {
		t.Errorf("expected ten reads without the credential or content: %s", logs.String())
	}
}

func TestAnUndatedReviewIsWrittenWithoutASubmissionTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		review Review
		want   string
	}{
		{Review{Reviewer: "lee", State: "APPROVED", Body: "ok", SubmittedAt: time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)}, `{"reviewer":"lee","state":"APPROVED","submitted_at":"2026-02-01T00:00:00Z","body":"ok"}`},
		{Review{Reviewer: "lee", State: "PENDING"}, `{"reviewer":"lee","state":"PENDING","submitted_at":"0001-01-01T00:00:00Z","body":""}`},
		{Review{Reviewer: "sam", State: "reviewed", Undated: true}, `{"reviewer":"sam","state":"reviewed","body":""}`},
	} {
		if got, err := json.Marshal(tc.review); err != nil || string(got) != tc.want {
			t.Errorf("wrote %s, want %s: %v", got, tc.want, err)
		}
	}
}

func TestGitLabRecentReviewsFollowReportedPagination(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		pages []int
		mark  func(header http.Header, page, last int)
	}{
		{"X-Next-Page with short pages", []int{2, 0, 100, 1}, func(header http.Header, page, last int) {
			next := ""
			if page < last {
				next = strconv.Itoa(page + 1)
			}
			header.Set("X-Next-Page", next)
		}},
		{"X-Next-Page empty after a full page", []int{100}, func(header http.Header, _, _ int) { header.Set("X-Next-Page", "") }},
		{"Link to another address", []int{3, 100, 100}, func(header http.Header, page, last int) {
			links := `<https://elsewhere.invalid/api/v4?page=1>; rel="first"`
			if page < last {
				links = `<https://elsewhere.invalid/api/v4?page=9>; rel="next", ` + links
			}
			header.Set("Link", links)
		}},
		{"nothing reported", []int{100, 100, 4}, func(http.Header, int, int) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var asked []string
			client := reviewedGitLab(t, map[string]http.HandlerFunc{
				"": answer(`[{"iid":7}]`),
				"/7/discussions": func(w http.ResponseWriter, r *http.Request) {
					asked = append(asked, r.URL.Query().Get("page"))
					page, _ := strconv.Atoi(r.URL.Query().Get("page"))
					if page < 1 || page > len(tc.pages) || r.URL.Query().Get("per_page") != "100" {
						t.Errorf("unexpected page %s", r.URL)
						return
					}
					first := 1
					for _, count := range tc.pages[:page-1] {
						first += count
					}
					tc.mark(w.Header(), page, len(tc.pages))
					io.WriteString(w, threads(first, tc.pages[page-1]))
				},
			})
			got, err := client.RecentReviews(t.Context(), "group/subgroup/shop")
			if err != nil || len(got) != 1 {
				t.Fatalf("recent merge requests: %+v, %v", got, err)
			}
			total := 0
			for _, count := range tc.pages {
				total += count
			}
			if len(asked) != len(tc.pages) || len(got[0].Comments) != total {
				t.Fatalf("read %d comments from pages %v, want %d from %d pages", len(got[0].Comments), asked, total, len(tc.pages))
			}
			for index, comment := range got[0].Comments {
				if comment.Body != fmt.Sprintf("note %d", index+1) {
					t.Fatalf("comment %d is %q", index, comment.Body)
				}
			}
		})
	}
}

func TestGitLabRecentReviewsFailWhole(t *testing.T) {
	t.Parallel()
	forbidden := func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "private response", http.StatusForbidden) }
	oversized := answer(`[{"notes":[{"body":"` + strings.Repeat("x", MaxResponse) + `"}]}]`)
	for _, tc := range []struct {
		name  string
		path  string
		reply http.HandlerFunc
		want  []string
	}{
		{"list", "", forbidden, []string{"recent merge requests of group/subgroup/shop", "403"}},
		{"discussions", "/2/discussions", forbidden, []string{"discussions of merge request group/subgroup/shop!2", "403"}},
		{"later page of discussions", "/2/discussions", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "2" {
				forbidden(w, r)
				return
			}
			w.Header().Set("X-Next-Page", "2")
			io.WriteString(w, threads(1, 100))
		}, []string{"discussions of merge request group/subgroup/shop!2", "403"}},
		{"approvals", "/2/approvals", forbidden, []string{"approvals of merge request group/subgroup/shop!2", "403"}},
		{"reviewers", "/2/reviewers", forbidden, []string{"reviewers of merge request group/subgroup/shop!2", "403"}},
		{"response limit", "/2/discussions", oversized, []string{"discussions of merge request group/subgroup/shop!2", "oversized"}},
		{"page limit", "/2/discussions", func(w http.ResponseWriter, r *http.Request) {
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			if page > 50 {
				t.Errorf("asked for page %d", page)
			}
			w.Header().Set("X-Next-Page", strconv.Itoa(page+1))
			io.WriteString(w, threads(page, 1))
		}, []string{"discussions of merge request group/subgroup/shop!2", "50 pages"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			answers := map[string]http.HandlerFunc{"": answer(`[{"iid":1},{"iid":2},{"iid":3}]`)}
			answers[tc.path] = tc.reply
			got, err := reviewedGitLab(t, answers).RecentReviews(t.Context(), "group/subgroup/shop")
			if err == nil || got != nil {
				t.Fatalf("read %+v with error %v", got, err)
			}
			for _, part := range tc.want {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("error %q lacks %q", err, part)
				}
			}
			if strings.Contains(err.Error(), "private response") || strings.Contains(err.Error(), "secret") {
				t.Errorf("error %q repeats the response or the credential", err)
			}
		})
	}
}

func TestGitLabRecentReviewsReadAFewMergeRequestsAtOnceInOrder(t *testing.T) {
	t.Parallel()
	var running, most atomic.Int32
	answers := map[string]http.HandlerFunc{"": answer(`[{"iid":1},{"iid":2},{"iid":3},{"iid":4},{"iid":5},{"iid":6},{"iid":7},{"iid":8},{"iid":9},{"iid":10}]`)}
	for number := 1; number <= 10; number++ {
		answers[fmt.Sprintf("/%d/discussions", number)] = func(w http.ResponseWriter, _ *http.Request) {
			now := running.Add(1)
			defer running.Add(-1)
			for seen := most.Load(); now > seen && !most.CompareAndSwap(seen, now); seen = most.Load() {
			}
			time.Sleep(time.Duration(11-number) * 5 * time.Millisecond)
			io.WriteString(w, threads(number, 1))
		}
	}
	got, err := reviewedGitLab(t, answers).RecentReviews(t.Context(), "group/subgroup/shop")
	if err != nil {
		t.Fatal(err)
	}
	var numbers []int
	for _, pull := range got {
		numbers = append(numbers, pull.Number)
		if len(pull.Comments) != 1 || pull.Comments[0].Body != fmt.Sprintf("note %d", pull.Number) {
			t.Errorf("merge request %d has %+v", pull.Number, pull.Comments)
		}
	}
	if !slices.Equal(numbers, []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}) || most.Load() > gitlabReviewReaders {
		t.Errorf("read %v, %d at once", numbers, most.Load())
	}
}
