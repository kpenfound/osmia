package pulls

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// gitlabServer answers the GitLab v4 endpoints the merge-request client calls,
// checking every request carries the token and targets /api/v4.
func gitlabServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "secret" {
			t.Errorf("missing or wrong token: %v", r.Header.Get("PRIVATE-TOKEN"))
		}
		if !strings.HasPrefix(r.URL.Path, "/api/v4/") {
			t.Errorf("request outside the v4 API: %s", r.URL.Path)
		}
		handler(w, r)
	}))
}

func TestGitLabFindsMergeRequestsOfTheSourceProjectAndBranch(t *testing.T) {
	t.Parallel()
	server := gitlabServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v4/projects/owner/widgets":
			io.WriteString(w, `{"id": 42}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v4/projects/acme/widgets/merge_requests":
			if q := r.URL.Query(); q.Get("source_branch") != "osmia/w" || q.Get("state") != "all" {
				t.Errorf("query %v", q)
			}
			io.WriteString(w, `[
				{"iid": 7, "web_url": "https://gitlab.com/acme/widgets/-/merge_requests/7", "state": "opened", "title": "T", "description": "B", "source_branch": "osmia/w", "target_branch": "main", "sha": "abc", "source_project_id": 42, "target_project_id": 1},
				{"iid": 8, "web_url": "https://gitlab.com/acme/widgets/-/merge_requests/8", "state": "merged", "merged_at": "2026-01-01T00:00:00Z", "merge_commit_sha": "zzz", "title": "T", "description": "", "source_branch": "osmia/w", "target_branch": "main", "sha": "def", "source_project_id": 99, "target_project_id": 1},
				{"iid": 9, "web_url": "https://gitlab.com/acme/widgets/-/merge_requests/9", "state": "closed", "title": "Draft: T", "draft": true, "description": "", "source_branch": "osmia/w", "target_branch": "main", "sha": "ghi", "source_project_id": 42, "target_project_id": 1}
			]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	defer server.Close()
	g := GitLab{BaseURL: server.URL, Token: "secret", HTTP: server.Client()}
	found, err := g.Find(context.Background(), "acme/widgets", "owner/widgets", "osmia/w")
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if len(found) != 2 {
		t.Fatalf("found %+v, want the two merge requests of source project 42", found)
	}
	want := PullRequest{Number: 7, URL: "https://gitlab.com/acme/widgets/-/merge_requests/7", State: "open", Head: "osmia/w", HeadRepository: "owner/widgets", HeadCommit: "abc", Base: "main", Title: "T", Body: "B"}
	if found[0] != want {
		t.Fatalf("found[0] %+v, want %+v", found[0], want)
	}
	if !found[1].Draft || found[1].State != "closed" || found[1].Number != 9 || found[1].Title != "T" {
		t.Fatalf("found[1] %+v, want the closed draft with its marker stripped", found[1])
	}
}

func TestGitLabCreatesDraftAndRetargetsAcrossAFork(t *testing.T) {
	t.Parallel()
	var created, updated map[string]any
	server := gitlabServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v4/projects/acme/widgets":
			io.WriteString(w, `{"id": 1}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v4/projects/owner/widgets/merge_requests":
			if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"iid": 10, "web_url": "https://gitlab.com/acme/widgets/-/merge_requests/10", "state": "opened", "draft": true, "title": "Draft: Title", "description": "Body", "source_branch": "osmia/w", "target_branch": "main", "sha": "abc"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v4/projects/acme/widgets/merge_requests/10":
			io.WriteString(w, `{"iid": 10, "state": "opened", "draft": true, "title": "Draft: Title", "target_branch": "main"}`)
		case r.Method == http.MethodPut && r.URL.Path == "/api/v4/projects/acme/widgets/merge_requests/10":
			if err := json.NewDecoder(r.Body).Decode(&updated); err != nil {
				t.Error(err)
			}
			io.WriteString(w, `{"iid": 10, "state": "opened", "draft": true, "title": "Draft: Ready", "description": "Approved", "target_branch": "release"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	defer server.Close()
	g := GitLab{BaseURL: server.URL, Token: "secret", HTTP: server.Client()}
	pr, err := g.Create(context.Background(), "acme/widgets", New{HeadRepository: "owner/widgets", Head: "osmia/w", Base: "main", Title: "Title", Body: "Body", Draft: true})
	if err != nil || pr.Number != 10 || !pr.Draft || pr.Title != "Title" {
		t.Fatalf("create %+v: %v", pr, err)
	}
	if created["source_branch"] != "osmia/w" || created["target_branch"] != "main" || created["title"] != "Draft: Title" || created["description"] != "Body" {
		t.Fatalf("create body %v", created)
	}
	if created["target_project_id"] != float64(1) {
		t.Fatalf("a fork's merge request must name the target project id, got %v", created["target_project_id"])
	}
	// Update preserves the draft marker so retargeting a draft does not ready it.
	pr, err = g.Update(context.Background(), "acme/widgets", 10, Update{Base: "release", Title: "Ready", Body: "Approved"})
	if err != nil || pr.Base != "release" || pr.Title != "Ready" {
		t.Fatalf("update %+v: %v", pr, err)
	}
	if updated["target_branch"] != "release" || updated["title"] != "Draft: Ready" || updated["description"] != "Approved" {
		t.Fatalf("update body %v, want the draft marker kept", updated)
	}
}

func TestGitLabCreateWithinOneProjectOmitsTheTargetProjectID(t *testing.T) {
	t.Parallel()
	var created map[string]any
	server := gitlabServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v4/projects/owner/repo/merge_requests" {
			if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"iid": 3, "state": "opened", "title": "T", "source_branch": "osmia/w", "target_branch": "main"}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	defer server.Close()
	g := GitLab{BaseURL: server.URL, Token: "secret", HTTP: server.Client()}
	pr, err := g.Create(context.Background(), "owner/repo", New{HeadRepository: "owner/repo", Head: "osmia/w", Base: "main", Title: "T"})
	if err != nil || pr.Number != 3 || pr.Draft {
		t.Fatalf("create %+v: %v", pr, err)
	}
	if _, ok := created["target_project_id"]; ok {
		t.Fatalf("a same-project merge request must not name a target project id: %v", created)
	}
}

func TestGitLabReadyStripsTheDraftMarkerAndLeavesAReadyRequestAlone(t *testing.T) {
	t.Parallel()
	draft := true
	var puts int
	var put map[string]any
	server := gitlabServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			title := "Title"
			if draft {
				title = "Draft: Title"
			}
			io.WriteString(w, fmt.Sprintf(`{"iid": 11, "web_url": "u", "state": "opened", "draft": %t, "title": %q, "target_branch": "main"}`, draft, title))
		case http.MethodPut:
			puts++
			if err := json.NewDecoder(r.Body).Decode(&put); err != nil {
				t.Error(err)
			}
			draft = false
			io.WriteString(w, `{"iid": 11, "web_url": "u", "state": "opened", "draft": false, "title": "Title", "target_branch": "main"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	defer server.Close()
	g := GitLab{BaseURL: server.URL, Token: "secret", HTTP: server.Client()}
	pr, err := g.Ready(context.Background(), "acme/widgets", 11)
	if err != nil || pr.Draft || pr.Title != "Title" {
		t.Fatalf("ready %+v: %v", pr, err)
	}
	if puts != 1 || put["title"] != "Title" {
		t.Fatalf("ready sent %d puts with %v, want one that strips the marker", puts, put)
	}
	pr, err = g.Ready(context.Background(), "acme/widgets", 11)
	if err != nil || pr.Draft || puts != 1 {
		t.Fatalf("ready again %+v: %v after %d puts", pr, err, puts)
	}
}

func TestGitLabCancellationRetriesAndLeavesMergedRequestsAlone(t *testing.T) {
	t.Parallel()
	for _, choice := range []string{"close", "draft"} {
		for _, merged := range []bool{false, true} {
			name := choice + map[bool]string{true: "merged", false: "open"}[merged]
			t.Run(name, func(t *testing.T) {
				state, draft, writes := "opened", false, 0
				if merged {
					state = "merged"
				}
				server := gitlabServer(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPut {
						var body map[string]any
						if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
							t.Error(err)
						}
						writes++
						if choice == "close" {
							if body["state_event"] != "close" {
								t.Errorf("close body %v", body)
							}
							state = "closed"
						} else {
							title, _ := body["title"].(string)
							if !strings.HasPrefix(title, "Draft: ") {
								t.Errorf("draft body %v", body)
							}
							draft = true
						}
					}
					io.WriteString(w, fmt.Sprintf(`{"iid": 7, "state": %q, "draft": %t, "title": "Title"}`, state, draft))
				})
				defer server.Close()
				g := GitLab{BaseURL: server.URL, Token: "secret", HTTP: server.Client()}
				dispose := g.Close
				if choice == "draft" {
					dispose = g.Draft
				}
				for range 2 {
					pr, err := dispose(context.Background(), "owner/repo", 7)
					if err != nil || pr.Merged != merged {
						t.Fatalf("disposition %+v: %v", pr, err)
					}
				}
				want := 1
				if merged {
					want = 0
				}
				if writes != want {
					t.Fatalf("writes=%d want=%d", writes, want)
				}
			})
		}
	}
}

func TestGitLabCloseWithCommentCommentsOnceAndClosesOnlyAnOpenRequest(t *testing.T) {
	t.Parallel()
	state, notes := "opened", []string{}
	var posts, puts int
	server := gitlabServer(t, func(w http.ResponseWriter, r *http.Request) {
		mr := fmt.Sprintf(`{"iid": 7, "web_url": "u", "state": %q, "title": "T", "source_branch": "osmia/w", "target_branch": "main"}`, state)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v4/projects/acme/widgets/merge_requests/7":
			io.WriteString(w, mr)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v4/projects/acme/widgets/merge_requests/7/notes":
			out, _ := json.Marshal(func() []map[string]string {
				var list []map[string]string
				for _, n := range notes {
					list = append(list, map[string]string{"body": n})
				}
				return list
			}())
			w.Write(out)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v4/projects/acme/widgets/merge_requests/7/notes":
			var in map[string]string
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Error(err)
			}
			posts++
			notes = append(notes, in["body"])
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"body": "x"}`)
		case r.Method == http.MethodPut && r.URL.Path == "/api/v4/projects/acme/widgets/merge_requests/7":
			var in map[string]any
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in["state_event"] != "close" {
				t.Errorf("close body %v %v", in, err)
			}
			puts++
			state = "closed"
			io.WriteString(w, `{"iid": 7, "web_url": "u", "state": "closed", "title": "T", "source_branch": "osmia/w", "target_branch": "main"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	defer server.Close()
	g := GitLab{BaseURL: server.URL, Token: "secret", HTTP: server.Client()}
	ctx := context.Background()

	// A comment already on the merge request is not posted again.
	notes = append(notes, "landed abc")
	pr, err := g.CloseWithComment(ctx, "acme/widgets", 7, "landed abc")
	if err != nil || pr.State != "closed" || posts != 0 || puts != 1 {
		t.Fatalf("closed %+v: %v after %d posts and %d closes", pr, err, posts, puts)
	}
	// A closed merge request is left alone.
	if _, err := g.CloseWithComment(ctx, "acme/widgets", 7, "landed abc"); err != nil || posts != 0 || puts != 1 {
		t.Fatalf("a closed merge request was written: %v after %d posts and %d closes", err, posts, puts)
	}
	// With no matching note, the comment is posted exactly once before closing.
	state, notes = "opened", nil
	if _, err := g.CloseWithComment(ctx, "acme/widgets", 7, "landed abc"); err != nil || posts != 1 || puts != 2 || len(notes) != 1 || notes[0] != "landed abc" {
		t.Fatalf("%v after %d posts and %d closes: %v", err, posts, puts, notes)
	}
}

func TestGitLabReportsAMergeInProgressAsOpenUntilItSettles(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		state, want string
		merged      bool
	}{
		{"opened", "open", false},
		{"locked", "open", false},
		{"merged", "closed", true},
		{"closed", "closed", false},
	} {
		server := gitlabServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v4/projects/acme/widgets" {
				io.WriteString(w, `{"id": 42}`)
				return
			}
			fmt.Fprintf(w, `[{"iid": 7, "state": %q, "title": "T", "source_branch": "osmia/w", "source_project_id": 42}]`, test.state)
		})
		found, err := GitLab{BaseURL: server.URL, Token: "secret", HTTP: server.Client()}.Find(t.Context(), "acme/widgets", "acme/widgets", "osmia/w")
		server.Close()
		if err != nil || len(found) != 1 || found[0].State != test.want || found[0].Merged != test.merged {
			t.Errorf("a %s merge request was found as %+v, %v", test.state, found, err)
		}
	}
}

func TestGitLabLeavesAMergeInProgressAlone(t *testing.T) {
	t.Parallel()
	for name, dispose := range map[string]func(context.Context, GitLab) (PullRequest, error){
		"close": func(ctx context.Context, g GitLab) (PullRequest, error) { return g.Close(ctx, "acme/widgets", 7) },
		"draft": func(ctx context.Context, g GitLab) (PullRequest, error) { return g.Draft(ctx, "acme/widgets", 7) },
		"close with comment": func(ctx context.Context, g GitLab) (PullRequest, error) {
			return g.CloseWithComment(ctx, "acme/widgets", 7, "landed abc")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := gitlabServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v4/projects/acme/widgets/merge_requests/7" {
					t.Errorf("a locked merge request received %s %s", r.Method, r.URL.Path)
				}
				io.WriteString(w, `{"iid": 7, "state": "locked", "title": "T"}`)
			})
			defer server.Close()
			pr, err := dispose(t.Context(), GitLab{BaseURL: server.URL, Token: "secret", HTTP: server.Client()})
			if err != nil || pr.State != "open" || pr.Merged || pr.Draft {
				t.Fatalf("a locked merge request was left as %+v, %v", pr, err)
			}
		})
	}
}

func TestGitLabCredentialedOnlyWithAToken(t *testing.T) {
	t.Parallel()
	none, tokened := GitLab{}, GitLab{Token: "secret"}
	if none.Credentialed() || !tokened.Credentialed() {
		t.Fatal("GitLab is credentialed exactly when it has a token")
	}
	if Credentialed(GitLab{}) || !Credentialed(GitLab{Token: "secret"}) {
		t.Fatal("Credentialed must read GitLab's token")
	}
}

func TestGitLabErrorsKeepGitLabsExplanationWithoutLeakingTheToken(t *testing.T) {
	t.Parallel()
	server := gitlabServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v4/projects/acme/forbidden/merge_requests":
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"message": "403 Forbidden"}`)
		case "/api/v4/projects/acme/invalid/merge_requests":
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"message": {"source_branch": ["can't be blank"]}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	defer server.Close()
	g := GitLab{BaseURL: server.URL, Token: "secret", HTTP: server.Client()}
	// Find resolves the head project first; make it the same path so the list is reached.
	_, err := g.Create(context.Background(), "acme/forbidden", New{HeadRepository: "acme/forbidden", Head: "osmia/w", Base: "main", Title: "T"})
	if err == nil || !strings.Contains(err.Error(), "GitLab answered 403: 403 Forbidden") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("a refused token: %v", err)
	}
	_, err = g.Create(context.Background(), "acme/invalid", New{HeadRepository: "acme/invalid", Head: "osmia/w", Base: "main", Title: "T"})
	if err == nil || !strings.Contains(err.Error(), "source_branch can't be blank") {
		t.Fatalf("a rejected change: %v", err)
	}
}
