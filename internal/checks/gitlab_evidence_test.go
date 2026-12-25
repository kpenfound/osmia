package checks

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/redact"
)

const (
	evidenceFork     = "me/team/widgets"
	evidenceUpstream = "group/widgets"
	serviceToken     = "service-" + "gitlab-credential"
)

var forked = flow.PushedCommit{Repository: evidenceFork, Upstream: evidenceUpstream, Commit: "abc123"}

type evidenceGitLab struct {
	GitLabStatuses
	mu      sync.Mutex
	answers map[string]http.HandlerFunc
	asked   []string
}

func (g *evidenceGitLab) requests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.asked...)
}

func answering(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

func statusesPath(repository string) string {
	return "/api/v4/projects/" + strings.ReplaceAll(repository, "/", "%2F") + "/repository/commits/abc123/statuses"
}

func jobPath(repository string, id int) string {
	return fmt.Sprintf("/api/v4/projects/%s/jobs/%d", strings.ReplaceAll(repository, "/", "%2F"), id)
}

func fakeEvidence(t *testing.T, fork, upstream []string) *evidenceGitLab {
	t.Helper()
	g := &evidenceGitLab{answers: map[string]http.HandlerFunc{
		statusesPath(evidenceFork):     answering(http.StatusOK, "["+strings.Join(fork, ",")+"]"),
		statusesPath(evidenceUpstream): answering(http.StatusOK, "["+strings.Join(upstream, ",")+"]"),
	}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("PRIVATE-TOKEN") != serviceToken {
			t.Errorf("%s %s arrived with token %q", r.Method, r.URL, r.Header.Get("PRIVATE-TOKEN"))
		}
		g.mu.Lock()
		g.asked = append(g.asked, r.URL.EscapedPath())
		answer := g.answers[r.URL.EscapedPath()]
		g.mu.Unlock()
		if answer == nil {
			answer = answering(http.StatusNotFound, `{"message":"404 Not found"}`)
		}
		answer(w, r)
	}))
	t.Cleanup(server.Close)
	g.GitLabStatuses = GitLabStatuses{BaseURL: server.URL, Token: serviceToken, HTTP: server.Client()}
	return g
}

func fakeJobLog(t *testing.T, log string) *evidenceGitLab {
	t.Helper()
	g := fakeEvidence(t, []string{gitlabStatus(12, "unit", "failed", "", false, 7)}, nil)
	g.LogReads = []string{evidenceUpstream}
	g.answers[jobPath(evidenceFork, 12)] = answering(http.StatusOK, `{"id":12,"name":"unit","status":"failed","erased_at":null}`)
	g.answers[jobPath(evidenceFork, 12)+"/trace"] = answering(http.StatusOK, log)
	return g
}

func TestGitLabEvidenceListsTheJobsOfBothProjectsWithTheFailingOnesFirst(t *testing.T) {
	t.Parallel()
	g := fakeEvidence(t,
		[]string{gitlabStatus(10, "build", "success", "", false, 7), gitlabStatus(11, "flaky", "failed", "", true, 7), gitlabStatus(12, "unit", "failed", "", false, 7)},
		[]string{gitlabStatus(20, "scanner", "canceled", "https://scanner.example.com/runs/3", false, 8), gitlabStatus(21, "deploy", "manual", "javascript:alert(1)", true, 8)})
	got, err := g.Evidence(t.Context(), forked, "", "")
	want := strings.ReplaceAll(`"unit": failed, id 12, in me/team/widgets, BASE/me/team/widgets/-/jobs/12
"scanner": canceled, id 20, in group/widgets, https://scanner.example.com/runs/3
"flaky": failed, id 11, in me/team/widgets, failure allowed, BASE/me/team/widgets/-/jobs/11
"build": success, id 10, in me/team/widgets, BASE/me/team/widgets/-/jobs/10
"deploy": manual, id 21, in group/widgets, failure allowed, BASE/group/widgets/-/jobs/21
`, "BASE", g.BaseURL)
	if err != nil || got != want {
		t.Fatalf("listing, %v:\n%s\nwant:\n%s", err, got, want)
	}
}

func TestGitLabEvidenceListingNeverReadsAsAnEmptySuccess(t *testing.T) {
	t.Parallel()
	missing := answering(http.StatusNotFound, "{}")
	for _, tc := range []struct {
		name           string
		fork, upstream http.HandlerFunc
		want           []string
		refused        bool
	}{
		{"nothing in either", nil, nil, []string{"GitLab holds no job or status for this commit in " + evidenceFork + " or " + evidenceUpstream}, false},
		{"unknown upstream, nothing in the fork", nil, missing, []string{"GitLab holds no job or status"}, false},
		{"unknown in both", missing, missing, []string{"found no such commit", evidenceFork, evidenceUpstream, "404"}, true},
		{"token refused", answering(http.StatusUnauthorized, serviceToken), nil, []string{"GitLab refused GITLAB_TOKEN", evidenceFork, "401"}, true},
		{"not permitted upstream", nil, answering(http.StatusForbidden, serviceToken), []string{"does not permit this read", evidenceUpstream, "403"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := fakeEvidence(t, nil, nil)
			if tc.fork != nil {
				g.answers[statusesPath(evidenceFork)] = tc.fork
			}
			if tc.upstream != nil {
				g.answers[statusesPath(evidenceUpstream)] = tc.upstream
			}
			got, err := g.Evidence(t.Context(), forked, "", "")
			if (err != nil) != tc.refused || err != nil && got != "" {
				t.Fatalf("answered %q, %v", got, err)
			}
			checkText(t, got+fmt.Sprint(err), tc.want...)
		})
	}
}

func checkText(t *testing.T, got string, parts ...string) {
	t.Helper()
	if strings.Contains(got, serviceToken) {
		t.Errorf("the token is in %q", got)
	}
	for _, part := range parts {
		if !strings.Contains(got, part) {
			t.Errorf("missing %q in %q", part, got)
		}
	}
}

func TestGitLabEvidenceListingLimitCannotHideAFailure(t *testing.T) {
	t.Parallel()
	var entries []string
	for i := range 90 {
		entries = append(entries, gitlabStatus(100+i, fmt.Sprintf("%03d-%s", i, strings.Repeat("long", 100)), "success", "", false, 7))
	}
	g := fakeEvidence(t, append(entries, gitlabStatus(12, "unit", "failed", "", false, 7)), nil)
	got, err := g.Evidence(t.Context(), forked, "", "")
	if err != nil || !strings.HasPrefix(got, `"unit": failed`) || !strings.HasSuffix(got, "\n[excerpt]") || len(got) > 33<<10 {
		t.Fatalf("a long listing of %d bytes, %v: %.80q", len(got), err, got)
	}
}

func TestGitLabEvidenceReturnsAFailedJobsWholeLog(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, check, test string }{
		{"by name", "unit", ""},
		{"by id", "12", ""},
		{"with a test", "unit", "TestUpload"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := fakeJobLog(t, "\x1b[31mTestUpload\x1b[0m: missing offset\r\nERROR: Job failed\n")
			g.LogReads = []string{"other/project", "Group/Widgets"}
			got, err := g.Evidence(t.Context(), forked, tc.check, tc.test)
			if err != nil {
				t.Fatal(err)
			}
			heading, log, _ := strings.Cut(got, "\n")
			checkText(t, heading, `GitLab job "unit" (id 12) in `+evidenceFork+", failed", "the log of the whole job, not of one test", "untrusted log data")
			if strings.Contains(heading, "not narrowed to the test") != (tc.test != "") {
				t.Errorf("heading %q for test %q", heading, tc.test)
			}
			if log != "TestUpload: missing offset\nERROR: Job failed\n" {
				t.Errorf("log %q", log)
			}
		})
	}
}

func TestGitLabEvidenceReadsNoLogWithoutTheProjectsPermission(t *testing.T) {
	t.Parallel()
	for name, paths := range map[string][]string{"unset": nil, "another project": {"group/widgets2", "group"}, "only the fork": {evidenceFork}} {
		g := fakeJobLog(t, "private output")
		g.LogReads = paths
		got, err := g.Evidence(t.Context(), forked, "unit", "TestUpload")
		if got != "" || err == nil || len(g.requests()) != 0 {
			t.Errorf("%s: answered %q, %v after %v", name, got, err, g.requests())
		}
		checkText(t, fmt.Sprint(err), "gitlab.log_reads", `"`+evidenceUpstream+`"`)
	}
}

func TestGitLabEvidenceReadsOnlyAFailingJobOfTheCommit(t *testing.T) {
	t.Parallel()
	fork := []string{
		gitlabStatus(10, "build", "success", "", false, 7), gitlabStatus(11, "flaky", "failed", "", true, 7), gitlabStatus(12, "unit", "failed", "", false, 7),
		gitlabStatus(13, "slow", "running", "", false, 7), gitlabStatus(14, "lint", "failed", "", false, 7),
	}
	upstream := []string{gitlabStatus(20, "build", "manual", "", false, 8), gitlabStatus(22, "unit", "canceled", "", false, 8), gitlabStatus(24, "lint", "success", "", false, 8)}
	for _, tc := range []struct {
		check, log string
		refusal    []string
	}{
		{check: "flaky", log: evidenceFork + "/11"},
		{check: "lint", log: evidenceFork + "/14"},
		{check: "12", log: evidenceFork + "/12"},
		{check: "22", log: evidenceUpstream + "/22"},
		{check: "unit", refusal: []string{"failed more than once", "12 in " + evidenceFork, "22 in " + evidenceUpstream}},
		{check: "build", refusal: []string{"success in " + evidenceFork, "manual in " + evidenceUpstream, "only a failed or canceled"}},
		{check: "slow", refusal: []string{"running in " + evidenceFork}},
		{check: "24", refusal: []string{"success in " + evidenceUpstream}},
		{check: "99", refusal: []string{`no check "99"`, "list its checks"}},
		{check: "../12", refusal: []string{`no check "../12"`}},
	} {
		t.Run(strings.ReplaceAll(tc.check, "/", " "), func(t *testing.T) {
			t.Parallel()
			g := fakeEvidence(t, fork, upstream)
			g.LogReads = []string{evidenceUpstream}
			for repository, ids := range map[string][]int{evidenceFork: {10, 11, 12, 13, 14, 99}, evidenceUpstream: {20, 22, 24, 99}} {
				for _, id := range ids {
					g.answers[jobPath(repository, id)] = answering(http.StatusOK, "{}")
					g.answers[jobPath(repository, id)+"/trace"] = answering(http.StatusOK, fmt.Sprintf("log of %s/%d", repository, id))
				}
			}
			got, err := g.Evidence(t.Context(), forked, tc.check, "")
			if tc.log != "" {
				if err != nil || !strings.HasSuffix(got, "\nlog of "+tc.log) {
					t.Fatalf("answered %q, %v", got, err)
				}
				return
			}
			if err == nil || got != "" || len(g.requests()) != 2 {
				t.Fatalf("answered %q, %v after %v", got, err, g.requests())
			}
			checkText(t, err.Error(), tc.refusal...)
		})
	}
}

func TestGitLabEvidenceSaysWhyALogCannotBeRead(t *testing.T) {
	t.Parallel()
	job, trace := jobPath(evidenceFork, 12), jobPath(evidenceFork, 12)+"/trace"
	for _, tc := range []struct {
		name, path string
		answer     http.HandlerFunc
		want       []string
	}{
		{"token refused", trace, answering(http.StatusUnauthorized, serviceToken), []string{"GitLab refused GITLAB_TOKEN", "401"}},
		{"job not permitted", job, answering(http.StatusForbidden, serviceToken), []string{"does not permit this read", "403"}},
		{"log not permitted", trace, answering(http.StatusForbidden, serviceToken), []string{"does not permit this read", "debug logging", "Developer role"}},
		{"not a job", job, answering(http.StatusNotFound, "{}"), []string{"no job log on GitLab", "outside service or a trigger job", "/-/jobs/12"}},
		{"erased", job, answering(http.StatusOK, `{"erased_at":"2026-01-02T03:04:05Z"}`), []string{"was erased"}},
		{"missing", trace, answering(http.StatusNotFound, "{}"), []string{"GitLab holds no log"}},
		{"empty", trace, answering(http.StatusOK, ""), []string{"GitLab holds no log"}},
		{"only colour codes", trace, answering(http.StatusOK, "\x1b[0m\r\n"), []string{"no text that can be shown"}},
		{"server failure", trace, answering(http.StatusInternalServerError, serviceToken), []string{"GitLab answered 500"}},
		{"broken off", trace, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "1000")
			io.WriteString(w, "an early part")
		}, []string{"before the end of the log"}},
		{"endless", trace, func(w http.ResponseWriter, _ *http.Request) {
			chunk := bytes.Repeat([]byte("an early part\n"), 1<<16)
			for {
				if _, err := w.Write(chunk); err != nil {
					return
				}
			}
		}, []string{"over 128 MiB", "end was not reached"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := fakeJobLog(t, "output")
			g.answers[tc.path] = tc.answer
			got, err := g.Evidence(t.Context(), forked, "unit", "")
			if err == nil || got != "" {
				t.Fatalf("answered %q, %v", got, err)
			}
			if strings.Contains(err.Error(), "early part") {
				t.Errorf("the error holds part of the log: %v", err)
			}
			checkText(t, err.Error(), tc.want...)
		})
	}
}

func TestGitLabEvidenceGivesUpOnASlowLog(t *testing.T) {
	t.Parallel()
	g := fakeJobLog(t, "")
	g.answers[jobPath(evidenceFork, 12)+"/trace"] = func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "an early part")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	got, err := g.Evidence(ctx, forked, "unit", "")
	if got != "" || err == nil || !strings.Contains(err.Error(), "took too long") {
		t.Fatalf("answered %q, %v", got, err)
	}
}

func TestGitLabEvidenceSendsNothingToARedirectedAddress(t *testing.T) {
	t.Parallel()
	elsewhere := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("the redirected address received %s %s with token %q", r.Method, r.URL, r.Header.Get("PRIVATE-TOKEN"))
	}))
	defer elsewhere.Close()
	for _, path := range []string{statusesPath(evidenceFork), jobPath(evidenceFork, 12), jobPath(evidenceFork, 12) + "/trace"} {
		g := fakeJobLog(t, "output")
		g.answers[path] = func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, elsewhere.URL+"/stored?signature="+serviceToken, http.StatusFound)
		}
		got, err := g.Evidence(t.Context(), forked, "unit", "")
		if got != "" || err == nil {
			t.Fatalf("a redirect of %s answered %q, %v", path, got, err)
		}
		checkText(t, err.Error(), "GitLab redirected outside its configured address")
	}
}

func TestGitLabEvidenceKeepsTheEndOfALongLogAndNoPartOfACutSecret(t *testing.T) {
	t.Parallel()
	personal := "gl" + "pat-" + strings.Repeat("Zq9", 40)
	short := strings.Repeat("0123456789abcde\n", 40<<10)
	long := strings.Repeat("0123456789abcdef", 40<<10)
	for _, tc := range []struct{ name, before, after string }{
		{"lines, at the window's start", short, "\n" + short[:logWindow-70]},
		{"one long line, at the window's start", long, long[:logWindow-60]},
		{"lines, at the excerpt's start", short[:100<<10], "\n" + short[:logLimit-60]},
		{"one long line, at the excerpt's start", long[:100<<10], " " + long[:logLimit-60]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const end = "\nERROR: Job failed\n"
			g := fakeJobLog(t, "the start\n"+tc.before+" "+personal+tc.after+end)
			got, err := g.Evidence(t.Context(), forked, "unit", "")
			if err != nil {
				t.Fatal(err)
			}
			heading, log, marked := strings.Cut(got, "\n[excerpt: the end of the log, without the output before it]\n")
			if !marked || !strings.Contains(heading, "whole job") {
				t.Fatalf("the excerpt is not marked: %.300q", got)
			}
			if len(log) > logLimit || len(log) < logLimit-100 || !strings.HasSuffix(log, end) || strings.Contains(log, "the start") {
				t.Errorf("an excerpt of %d bytes ends %q", len(log), log[len(log)-30:])
			}
			if strings.Contains(log, "Zq9") {
				t.Errorf("part of a cut token is left: %.200q", log)
			}
		})
	}
	g := fakeJobLog(t, strings.Repeat("é", logLimit/2)+"\n")
	if got, err := g.Evidence(t.Context(), forked, "unit", ""); err != nil || strings.ContainsRune(got, '\uFFFD') || !strings.HasSuffix(got, "é\n") {
		t.Errorf("a cut inside a character, %v: %.200q", err, got)
	}
}

func TestGitLabEvidenceDropsACutSecretWhenTheRestOfTheWindowFits(t *testing.T) {
	t.Parallel()
	personal := "gl" + "pat-" + strings.Repeat("Zq9", 40)
	const colour, end = "\x1b[0m", "\nERROR: Job failed\n"
	padded := func(text string) string {
		return strings.Repeat(colour, (logWindow-60-len(text))/len(colour)) + text
	}
	line := strings.Repeat("0123456789abcdef", logMargin/16)
	for _, tc := range []struct{ name, after, want string }{
		{"a short line", padded(end), "ERROR: Job failed\n"},
		{"a line longer than the margin", padded(" " + line + end), line[len(line)-80:] + end},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := fakeJobLog(t, "the start\n"+personal+tc.after).Evidence(t.Context(), forked, "unit", "")
			if err != nil {
				t.Fatal(err)
			}
			_, log, marked := strings.Cut(got, "before it]\n")
			if !marked || strings.Contains(log, "Zq9") || !strings.HasSuffix(tc.want, log) || !strings.HasSuffix(log, "ERROR: Job failed\n") {
				t.Errorf("log %.300q", got)
			}
		})
	}
}

func TestGitLabEvidenceRemovesSecretsBehindTerminalControls(t *testing.T) {
	t.Parallel()
	personal, body := "gl"+"pat-", strings.Repeat("Zq9", 8)
	github, aws := "gh"+"p_"+body, "AK"+"IA"+"ZQZQZQZQZQZQZQZQ"
	const registered = "registered-job-log-secret"
	redact.Register(registered)
	for name, tc := range map[string]struct{ log, want string }{
		"after a colour code":                    {"\x1b[31m" + personal + body, "[redacted]"},
		"between a word and a colour code":       {"INFO\x1b[0;32m" + personal + body + "\x1b[0m done", "INFO [redacted] done"},
		"a label after a word and a colour code": {"INFO\x1b[0mpassword=hunter22", "INFO password=[redacted]"},
		"split by a colour code":                 {"found gl" + "pat-Zq9\x1b[1;31mZq9Zq9Zq9Zq9Zq9Zq9\x1b[0m here", "found [redacted] here"},
		"split after enough to match":            {personal + body + "\x1b[K" + body, "[redacted]"},
		"split in its prefix":                    {"gh\x1b[1mp_" + body, "[redacted]"},
		"before a colour code and a word":        {aws + "\x1b[0mdone", "[redacted] done"},
		"after an operating system command":      {"\x1b]8;;https://example.com\x1b\\" + github + "\x1b]8;;\x07", "[redacted]"},
		"after an eight-bit control":             {"INFO\u009b1m" + github, "INFO [redacted]"},
		"after a section marker":                 {"section_start:1:build\r\x1b[0K" + github, "section_start:1:build\n[redacted]"},
		"on a continued line":                    {"2026-01-02T03:04:05.123456Z 00O gl" + "pat-Zq9\n2026-01-02T03:04:05.223456Z 00O+" + body, "2026-01-02T03:04:05.123456Z 00O [redacted]"},
		"the service's own token":                {"PRIVATE\x1b[0m " + serviceToken[:9] + "\x1b[4m" + serviceToken[9:], "PRIVATE [redacted]"},
		"a registered secret":                    {"key \x1b[33m" + registered, "key [redacted]"},
		"no secret":                              {"\x1b[32mok\x1b[0m\tTest\x1b[1mUpload\x1b[0m", "ok\tTestUpload"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := fakeJobLog(t, tc.log).Evidence(t.Context(), forked, "unit", "")
			if err != nil {
				t.Fatal(err)
			}
			if _, log, _ := strings.Cut(got, "\n"); log != tc.want {
				t.Errorf("log %q, want %q", log, tc.want)
			}
		})
	}
}
