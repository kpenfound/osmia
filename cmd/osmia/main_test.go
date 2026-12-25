package main

import (
	"bytes"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kpenfound/agentcore/agent/agenttest"
	"github.com/kpenfound/agentcore/agent/procs"
	"github.com/kpenfound/osmia/internal/checks"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/redact"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
	"github.com/kpenfound/osmia/internal/workspace"
)

func projectService(t *testing.T) (string, func(...string) string) {
	t.Helper()
	return projectServiceWith(t, nil)
}

func projectServiceWith(t *testing.T, hosts map[string]workspace.Host) (string, func(...string) string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	service, err := server.New(t.Context(), server.Options{
		Root:     root,
		GitHosts: hosts,
		Statuses: map[string]flow.Statuses{checks.CI: checks.PullStatuses{}, checks.GitLabCI: checks.GitLabStatuses{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Close() })
	socket, err := net.Listen("unix", filepath.Join(root, service.Config.Listen.Socket))
	if err != nil {
		t.Fatal(err)
	}
	api := &http.Server{Handler: service.Handler()}
	go api.Serve(socket)
	t.Cleanup(func() { api.Close() })
	return root, func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := run(append([]string{"project", "--root", root}, args...), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
}

func TestProjectRegistration(t *testing.T) {
	root, project := projectService(t)
	var out bytes.Buffer
	err := run([]string{"project", "--root", root, "add", "widgets", "acme/widgets", root}, &out)
	if err == nil || !strings.Contains(err.Error(), "no longer takes a checkout") {
		t.Fatalf("registration with a checkout: %v", err)
	}
	if list := project("list"); list != "" {
		t.Fatalf("refused registration left %s", list)
	}
	project("add", "widgets", "acme/widgets")
	project("add", "gadgets", "acme/gadgets", "--base", "release", "--fork", "owner/gadgets", "--id", "p_gadgets", "--ci", "dagger-cloud")
	list := project("list")
	if strings.Count(list, "On Osmia’s storage") != 2 {
		t.Errorf("expected storage status for both projects: %s", list)
	}
	for _, want := range []string{"widgets  acme/widgets", "base main", "p_gadgets  gadgets  acme/gadgets", "base release", "ci dagger-cloud", "fork owner/gadgets"} {
		if !strings.Contains(list, want) {
			t.Errorf("project list missing %q: %s", want, list)
		}
	}
}

func TestProjectRegistrationInANestedGitLabGroup(t *testing.T) {
	root, project := projectServiceWith(t, map[string]workspace.Host{flow.GitLabHost: {BaseURL: "https://gitlab.com"}})
	project("add", "widgets", "group/subgroup/widgets", "--host", "gitlab")
	project("add", "gadgets", "group/subgroup/gadgets", "--host", "gitlab", "--fork", "me/group/subgroup/gadgets")
	list := project("list")
	for _, want := range []string{"widgets  group/subgroup/widgets  host gitlab", "gadgets  group/subgroup/gadgets  host gitlab", "fork me/group/subgroup/gadgets"} {
		if !strings.Contains(list, want) {
			t.Errorf("project list missing %q: %s", want, list)
		}
	}
	var out bytes.Buffer
	if err := run([]string{"project", "--root", root, "add", "cogs", "group/subgroup/cogs"}, &out); err == nil || !strings.Contains(err.Error(), "owner/repository") {
		t.Errorf("a nested path on GitHub: %v", err)
	}
}

func TestAProjectsCIFitsItsHost(t *testing.T) {
	root, project := projectServiceWith(t, map[string]workspace.Host{flow.GitLabHost: {BaseURL: "https://gitlab.com"}})
	const github, gitlab = "ci is none or dagger-cloud for a project on github", "ci is none or gitlab-ci for a project on gitlab"
	refused := func(want string, args ...string) {
		t.Helper()
		var out bytes.Buffer
		if err := run(append([]string{"project", "--root", root}, args...), &out); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("project %s: %v", strings.Join(args, " "), err)
		}
	}
	refused(github, "add", "widgets", "acme/widgets", "--ci", "gitlab-ci")
	refused(gitlab, "add", "gadgets", "acme/gadgets", "--host", "gitlab", "--ci", "dagger-cloud")
	if list := project("list"); list != "" {
		t.Fatalf("refused registrations left %s", list)
	}
	project("add", "widgets", "acme/widgets", "--ci", "dagger-cloud")
	project("add", "gadgets", "acme/gadgets", "--host", "gitlab", "--ci", "gitlab-ci")
	refused(github, "set", "widgets", "--ci", "gitlab-ci")
	refused(gitlab, "set", "gadgets", "--ci", "dagger-cloud")
	list := project("list")
	for _, want := range []string{"host github  base main  ci dagger-cloud", "host gitlab  base main  ci gitlab-ci"} {
		if !strings.Contains(list, want) {
			t.Errorf("project list missing %q: %s", want, list)
		}
	}
}

func TestProjectTelemetryMapping(t *testing.T) {
	root, project := projectService(t)
	project("add", "widgets", "acme/widgets", "--id", "p_widgets")
	project("set", "widgets", "--telemetry-services", "checkout,jobs")
	owner := client{root: root}
	for _, invalid := range [][]string{{"checkout", "checkout"}, {"  "}, {"jobs\ncheckout"}, {"jobs\r"}} {
		err := owner.call(t.Context(), http.MethodPatch, "/projects/p_widgets", map[string][]string{"telemetry_services": invalid}, nil)
		if err == nil || !strings.Contains(err.Error(), "telemetry_services") {
			t.Errorf("setting %q: %v", invalid, err)
		}
	}
	if list := project("list"); !strings.Contains(list, "checkout, jobs") {
		t.Fatalf("project list after unrelated and refused settings: %s", list)
	}
	project("set", "p_widgets", "--telemetry-services", "")
	if list := project("list"); !strings.Contains(list, "telemetry services none") {
		t.Errorf("project list after clearing the mapping: %s", list)
	}
}

func TestTelemetryReadConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	load := func(text string) (*config.Config, error) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return config.LoadFile(path)
	}
	const export = "[telemetry]\nendpoint = 'http://collector:4318'\n"
	const read = `[telemetry_read]
url = "http://127.0.0.1:8123"
database_env = "CLICKHOUSE_DATABASE"
user = "osmia_reader"
password_env = "CLICKHOUSE_READER_PASSWORD"
`
	if cfg, err := load(export); err != nil || cfg.TelemetryRead != nil || cfg.Telemetry.Endpoint != "http://collector:4318" {
		t.Fatalf("export alone: %+v, %v", cfg, err)
	}
	want := config.TelemetryRead{URL: "http://127.0.0.1:8123", DatabaseEnv: "CLICKHOUSE_DATABASE", User: "osmia_reader", PasswordEnv: "CLICKHOUSE_READER_PASSWORD"}
	if cfg, err := load(export + read); err != nil || cfg.TelemetryRead == nil || *cfg.TelemetryRead != want || cfg.Telemetry.Endpoint != "http://collector:4318" {
		t.Fatalf("export and reads: %+v, %v", cfg, err)
	}
	if _, err := load(read + "password = 'secret'"); err == nil || !strings.Contains(err.Error(), "telemetry_read.password") || strings.Contains(err.Error(), "secret") {
		t.Errorf("literal password: %v", err)
	}
	for _, unsafe := range []string{
		strings.Replace(read, "CLICKHOUSE_DATABASE", "CLICKHOUSE_READER_PASSWORD", 1),
		read + "[sandbox]\nenv = ['CLICKHOUSE_READER_PASSWORD']\n",
	} {
		if _, err := load(unsafe); err == nil || !strings.Contains(err.Error(), "telemetry_read.password_env") {
			t.Errorf("sharing the password variable: %v", err)
		}
	}
}

func TestOpenAPIPrintsTheDocumentBuiltFromTheRoutesAndHelpListsIt(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	var out bytes.Buffer
	if err := run([]string{"openapi"}, &out); err != nil {
		t.Fatal(err)
	}
	built, err := server.BuildOpenAPI(server.Routes)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), built) {
		t.Error("osmia openapi prints a different document from the one built from server.Routes")
	}
	var help bytes.Buffer
	if err := run([]string{"help"}, &help); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(help.String(), "osmia openapi") {
		t.Errorf("the usage text does not list osmia openapi:\n%s", help.String())
	}
}

func TestOpenAPIWritesNothingAndReturnsTheErrorWhenBuildingFails(t *testing.T) {
	build := buildOpenAPI
	t.Cleanup(func() { buildOpenAPI = build })
	buildOpenAPI = func() ([]byte, error) {
		return []byte(`{"openapi":"3.1.0","paths":{`), errors.New("GET /v1/broken: the operation has no success response")
	}
	var out bytes.Buffer
	err := run([]string{"openapi"}, &out)
	if err == nil || !strings.Contains(err.Error(), "GET /v1/broken: the operation has no success response") {
		t.Errorf("run returned %v, want the build error", err)
	}
	if out.Len() != 0 {
		t.Errorf("osmia openapi wrote %q to standard output when building failed", out.String())
	}
}

func TestTheMinimumOfActiveWorkgroupsIsACapacitySettingThatDefaultsToNoneAndIsNeverNegative(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	write := func(dir, text string) string {
		path := filepath.Join(dir, "config.toml")
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	set := write(t.TempDir(), "[capacity]\nmin_active_workgroups = 1\n")
	var out bytes.Buffer
	if err := run([]string{"config", "validate", "--config", set}, &out); err != nil || !strings.Contains(out.String(), "is valid") {
		t.Fatalf("validating a minimum of 1 answered %q, %v", out.String(), err)
	}

	omitted := write(t.TempDir(), "[capacity]\nturns = 4\n")
	if err := run([]string{"config", "validate", "--config", omitted}, &out); err != nil {
		t.Fatalf("a [capacity] section without a minimum is refused: %v", err)
	}
	cfg, err := config.LoadFile(omitted)
	if err != nil {
		t.Fatal(err)
	}
	if c := cfg.Capacity; c.MinActiveWorkgroups != 0 || c.Turns != 4 || c.Checks != 2 || c.PerWorkstream != 3 || c.LocalSlots != nil {
		t.Fatalf("a [capacity] section without a minimum loads as %+v", c)
	}

	root := t.TempDir()
	negative := write(root, "[capacity]\nmin_active_workgroups = -1\n")
	const refused = "capacity.min_active_workgroups must not be negative"
	if err := run([]string{"config", "validate", "--config", negative}, &out); err == nil || !strings.Contains(err.Error(), refused) {
		t.Errorf("validating a negative minimum answered %v", err)
	}
	if err := run([]string{"serve", "--root", root}, &out); err == nil || !strings.Contains(err.Error(), refused) {
		t.Errorf("serving with a negative minimum answered %v", err)
	}
}

func TestTheGitLabBaseURLIsAnInstanceWideSettingThatDefaultsToGitLabDotCom(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	write := func(dir, text string) string {
		path := filepath.Join(dir, "config.toml")
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	omitted := write(t.TempDir(), "[capacity]\nturns = 4\n")
	cfg, err := config.LoadFile(omitted)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GitLab.BaseURL != "https://gitlab.com" {
		t.Fatalf("the default GitLab base URL is %q", cfg.GitLab.BaseURL)
	}

	self := write(t.TempDir(), "[gitlab]\nbase_url = \"https://gitlab.example.com\"\n")
	var out bytes.Buffer
	if err := run([]string{"config", "validate", "--config", self}, &out); err != nil || !strings.Contains(out.String(), "is valid") {
		t.Fatalf("validating a self-managed GitLab base URL answered %q, %v", out.String(), err)
	}
	cfg, err = config.LoadFile(self)
	if err != nil || cfg.GitLab.BaseURL != "https://gitlab.example.com" {
		t.Fatalf("a self-managed base URL loads as %q (%v)", cfg.GitLab.BaseURL, err)
	}

	bad := write(t.TempDir(), "[gitlab]\nbase_url = \"http://gitlab.example.com\"\n")
	const refused = "gitlab.base_url must be an https URL"
	if err := run([]string{"config", "validate", "--config", bad}, &out); err == nil || !strings.Contains(err.Error(), refused) {
		t.Errorf("validating a non-HTTPS GitLab base URL answered %v", err)
	}

	empty := write(t.TempDir(), "[gitlab]\nbase_url = \"\"\n")
	if err := run([]string{"config", "validate", "--config", empty}, &out); err == nil || !strings.Contains(err.Error(), refused) {
		t.Errorf("validating an empty GitLab base URL answered %v", err)
	}

	table := write(t.TempDir(), "[gitlab]\n")
	if cfg, err := config.LoadFile(table); err != nil || cfg.GitLab.BaseURL != "https://gitlab.com" {
		t.Errorf("a gitlab table without a base URL loads as %+v (%v)", cfg, err)
	}
}

func TestGitLabLogReadsAreOffUntilAProjectIsListed(t *testing.T) {
	load := func(text string) (*config.Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return config.LoadFile(path)
	}
	for text, want := range map[string][]string{
		"":                               nil,
		"[dagger]\ntrace_reads = true\n": nil,
		"[gitlab]\nlog_reads = [\"group/subgroup/widgets\", \"Group/gadgets\"]\n": {"group/subgroup/widgets", "Group/gadgets"},
	} {
		if cfg, err := load(text); err != nil || !slices.Equal(cfg.GitLab.LogReads, want) {
			t.Errorf("%q loads as %+v, %v", text, cfg, err)
		}
	}
	for _, entry := range []string{"", "widgets", "https://gitlab.com/group/widgets", "gitlab.com:group/widgets", "group/widgets.git", "/group/widgets", "group/widgets/", "group/../widgets", "group/*"} {
		if _, err := load("[gitlab]\nlog_reads = [\"group/gadgets\", \"" + entry + "\"]\n"); err == nil || !strings.Contains(err.Error(), "gitlab.log_reads must list upstream project paths") {
			t.Errorf("an entry of %q answered %v", entry, err)
		}
	}
}

func TestTheServiceReadsAndUnsetsItsGitLabToken(t *testing.T) {
	const token = "private-gitlab-token"
	t.Setenv("GITLAB_TOKEN", token)
	got, err := serviceGitLab()
	if err != nil || got != token {
		t.Fatalf("the service could not take its GitLab token: %q, %v", got, err)
	}
	if _, set := os.LookupEnv("GITLAB_TOKEN"); set {
		t.Error("GITLAB_TOKEN is still set after the service read it")
	}
	t.Setenv("GITLAB_TOKEN", "")
	os.Unsetenv("GITLAB_TOKEN")
	got, err = serviceGitLab()
	if err != nil || got != "" {
		t.Fatalf("an unset GITLAB_TOKEN answered %q, %v", got, err)
	}
}

func TestTheServiceTakesItsHostTokensBeforeItRunsAnyCommand(t *testing.T) {
	tokens := map[string]string{"GITHUB_TOKEN": "startup-github-token", "GITLAB_TOKEN": "startup-gitlab-token"}
	for name, token := range tokens {
		t.Setenv(name, token)
	}
	root, bin := t.TempDir(), t.TempDir()
	left := filepath.Join(root, "sessions", "left-by-an-earlier-run")
	if err := os.MkdirAll(left, 0700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join(root, config.File):           "[sandbox]\nprovider = \"sbx\"\n",
		filepath.Join(left, procs.SandboxNameFile): "osmia-left",
		filepath.Join(root, "blobs"):               "a file here keeps the store from opening",
		filepath.Join(bin, "sbx"):                  "#!/bin/sh\nenv > \"$0.environment\"\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	if err := serve(t.Context(), root); err == nil || !strings.Contains(err.Error(), "blobs") {
		t.Fatalf("serve did not stop at the store it cannot open: %v", err)
	}
	environment, err := os.ReadFile(filepath.Join(bin, "sbx.environment"))
	if err != nil || !strings.Contains(string(environment), "PATH="+bin) {
		t.Fatalf("no startup command recorded its environment: %v", err)
	}
	for name, token := range tokens {
		if strings.Contains(string(environment), name) || strings.Contains(string(environment), token) {
			t.Errorf("a startup command was given %s", name)
		}
		if _, set := os.LookupEnv(name); set {
			t.Errorf("%s is still set after the service started", name)
		}
		if !slices.Contains(redact.KnownSecrets(), token) {
			t.Errorf("the value of %s is not registered for redaction", name)
		}
	}
}

func TestHandInIssueDispatchesByHost(t *testing.T) {
	if _, _, err := fetchIssue(t.Context(), "https://github.com/owner/repo/pulls/1", "https://gitlab.com"); err == nil || !strings.Contains(err.Error(), "github.com/OWNER/REPO/issues") {
		t.Errorf("a github.com URL dispatched to %v", err)
	}
	if _, _, err := fetchIssue(t.Context(), "https://gitlab.example.com/group/sub/project/-/merge_requests/1", "https://gitlab.example.com"); err == nil || !strings.Contains(err.Error(), "gitlab.example.com/NAMESPACE/PROJECT/-/issues") {
		t.Errorf("a GitLab host URL dispatched to %v", err)
	}
	if _, _, err := fetchIssue(t.Context(), "https://gitlab.example.com/groups/group/-/work_items/1", "https://gitlab.example.com"); err == nil || !strings.Contains(err.Error(), "gitlab.example.com/NAMESPACE/PROJECT/-/work_items/NUMBER") {
		t.Errorf("a group's work item answered %v", err)
	}
}

func TestTheServiceKeepsItsGitHubTokenOutOfBuilderSessions(t *testing.T) {
	const token = "private-git-token"
	t.Setenv("GITHUB_TOKEN", token)
	github, err := serviceGitHub()
	if err != nil || github.Token != token {
		t.Fatalf("the service could not take its token: %v", err)
	}
	for _, provider := range []string{config.SandboxNone, config.SandboxSbx} {
		t.Run(provider, func(t *testing.T) {
			session := agenttest.Session(t, "claude", agenttest.Turn{ResultText: "Built."})
			bin := filepath.Dir(agenttest.Sbx(t, "PWD"))
			t.Setenv("PATH", strings.Join([]string{bin, session.Dir, os.Getenv("PATH")}, string(os.PathListSeparator)))
			cfg := config.Default()
			cfg.Sandbox.Provider = provider
			runner, err := newSessions(t.Context(), t.TempDir(), cfg, slog.Default())
			if err != nil {
				t.Fatal(err)
			}
			_, err = runner.Run(t.Context(), turns.Request{
				Turn: store.Turn{ID: "turn-1", Attempt: 1}, Type: turns.Type{Name: "implement", Role: "builder", Writable: true, Execute: true},
				Prompt: "Build.", View: t.TempDir(), Profile: config.Profile{Agent: "claude"},
			})
			if err != nil {
				t.Fatal(err)
			}
			record := session.Record(t)
			if record.Starts != 1 || len(record.Sessions[0].Environment) == 0 {
				t.Fatal("missing session environment")
			}
			for name, value := range record.Sessions[0].Environment {
				if strings.Contains(value, token) {
					t.Errorf("%s exposed the GitHub token", name)
				}
			}
		})
	}
}
