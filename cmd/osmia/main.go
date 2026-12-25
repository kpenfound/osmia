// Command osmia runs the Osmia service and talks to a running one.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/kpenfound/osmia/internal/buildinfo"
	"github.com/kpenfound/osmia/internal/checks"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/decide"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/issues"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/redact"
	"github.com/kpenfound/osmia/internal/research"
	"github.com/kpenfound/osmia/internal/sandbox"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/sessions"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/tailnet"
	"github.com/kpenfound/osmia/internal/workspace"
)

const usage = `osmia runs a personal software factory.

  osmia serve                               run the service
  osmia project add <name> <repository> [--host github|gitlab] [--fork repository] [--base main]
                                            [--id p_...] [--ci none|dagger-cloud|gitlab-ci]
                                            a repository is owner/repo on GitHub and
                                            group/subgroup/project on GitLab
  osmia project set <project> [--ci none|dagger-cloud|gitlab-ci]
                              [--telemetry-services name,name | --telemetry-services ""]
  osmia project list                        show every project, its identifier and its settings
  osmia handin <project>... --brief <file> | --issue <url> [--direct] [--skip-debate] [--kind feature]
  osmia status                              show every workstream and what it waits on
  osmia inbox                               show the decisions that wait on you
  osmia answer <decision> <option> [text]   answer a decision
  osmia move <subject> <state> [note]       move a workstream or unit
  osmia say <workgroup> <text>              write to a workgroup's manager
  osmia client --server <url> [--slots n]   run sessions on this machine for a service
  osmia pause | osmia resume                stop or start scheduling work
  osmia sandbox build | osmia sandbox check build or check the template of the sbx sandbox
  osmia doctor                              check what this machine needs to run the service
  osmia config validate [--config <file>]   check a configuration file without starting anything
  osmia openapi                             print the OpenAPI document that describes the HTTP API

Every command takes --root <dir>; the default is ~/.local/share/osmia.
`

var buildOpenAPI = func() ([]byte, error) { return server.BuildOpenAPI(server.Routes) }

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "osmia:", err)
		os.Exit(1)
	}
}

func defaultRoot() string {
	if dir := os.Getenv("XDG_DATA_HOME"); dir != "" {
		return filepath.Join(dir, "osmia")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "osmia")
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(out, usage)
		return nil
	}
	if args[0] == "--version" || args[0] == "version" {
		fmt.Fprintf(out, "osmia %s (%s)\n", buildinfo.Version, buildinfo.Commit)
		return nil
	}
	command, args := args[0], args[1:]
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	root := flags.String("root", defaultRoot(), "the Osmia root directory")
	brief := flags.String("brief", "", "the file that holds the brief; - reads standard input")
	kind := flags.String("kind", "", "the workstream kind")
	skipDebate := flags.Bool("skip-debate", false, "go straight to ratification")
	direct := flags.Bool("direct", false, "build straight from the brief with one builder and one review; without it an architect drafts a spec and a plan for you to ratify")
	fork := flags.String("fork", "", "the fork to deliver through, as owner/repo, or as namespace/project on GitLab")
	projectID := flags.String("id", "", "register the project under an identifier it already has, as p_...")
	base := flags.String("base", "main", "the upstream base branch")
	projectHost := flags.String("host", "", "the repository host: github (default) or gitlab")
	projectCI := flags.String("ci", "", "the CI a project's final review waits for: none, dagger-cloud for a project on GitHub, or gitlab-ci for one on GitLab")
	var telemetryServices []string
	flags.Func("telemetry-services", "comma-separated service names, or an empty string to clear the mapping", func(value string) error {
		telemetryServices = []string{}
		if value != "" {
			telemetryServices = strings.Split(value, ",")
		}
		return nil
	})
	key := flags.String("key", "", "the hand-in key; handing in the same key twice makes one workgroup")
	serverURL := flags.String("server", "", "the service's base URL, for osmia client")
	name := flags.String("name", "", "this machine's name as a client; the default is its host name")
	slots := flags.Int("slots", 2, "the sessions this client runs at once")
	configFile := flags.String("config", "", "the configuration file to validate")
	issue := flags.String("issue", "", "a GitHub or GitLab issue URL to hand in as the brief")
	var positional []string
	for len(args) > 0 {
		if err := flags.Parse(args); err != nil {
			return err
		}
		if flags.NArg() == 0 {
			break
		}
		positional = append(positional, flags.Arg(0))
		args = flags.Args()[1:]
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if command == "serve" {
		return serve(ctx, *root)
	}
	if command == "client" {
		if *serverURL == "" {
			return errors.New("usage: osmia client --server <url> [--name <name>] [--slots <n>]")
		}
		cfg, err := config.Load(*root)
		if err != nil {
			return err
		}
		host, _ := os.Hostname()
		if *name == "" {
			*name = host
		}
		log := slog.New(slog.NewTextHandler(os.Stderr, nil))
		sandboxes, err := newSessions(ctx, *root, cfg, log)
		if err != nil {
			return err
		}
		return (&fleet.Worker{Server: *serverURL, Name: *name, Slots: *slots, Sandbox: sandboxes.Sandbox(), Root: *root, Sessions: sandboxes, Log: log}).Run(ctx)
	}
	if command == "config" {
		if len(positional) != 1 || positional[0] != "validate" {
			return errors.New("usage: osmia config validate [--config <file>]")
		}
		path := *configFile
		if path == "" {
			path = config.Locate(*root)
		}
		if _, err := os.Stat(path); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if _, err := config.LoadFile(path); err != nil {
			return err
		}
		fmt.Fprintf(out, "%s is valid.\n", path)
		return nil
	}
	if command == "openapi" {
		if len(positional) != 0 {
			return errors.New("usage: osmia openapi")
		}
		doc, err := buildOpenAPI()
		if err != nil {
			return err
		}
		_, err = out.Write(doc)
		return err
	}
	if command == "doctor" {
		return doctor(ctx, *root, out)
	}
	if command == "sandbox" {
		return sandboxCommand(ctx, positional, out)
	}
	c := client{root: *root}
	need := func(n int, shape string) error {
		if len(positional) < n {
			return fmt.Errorf("usage: osmia %s", shape)
		}
		return nil
	}
	switch command {
	case "project":
		if len(positional) == 1 && positional[0] == "list" {
			var board server.Board
			if err := c.call(ctx, http.MethodGet, "/board", nil, &board); err != nil {
				return err
			}
			for _, s := range board.Subjects {
				if s.Kind != "project" {
					continue
				}
				var data flow.ProjectData
				json.Unmarshal(s.Data, &data)
				host := data.Host
				if host == "" {
					host = flow.GitHubHost
				}
				line := fmt.Sprintf("%s  %s  %s  host %s  base %s  ci %s", s.ID, s.Name, data.Upstream, host, data.BaseBranch, data.CI)
				if data.Fork != "" {
					line += "  fork " + data.Fork
				}
				line += "  telemetry services " + serviceNames(data.TelemetryServices)
				line += "  " + data.Storage.Message
				if data.Storage.Decision != "" {
					line += " " + data.Storage.Repair + " Decision " + data.Storage.Decision
				}
				fmt.Fprintln(out, line)
			}
			return nil
		}
		if len(positional) == 2 && positional[0] == "set" {
			settings := server.ProjectSettings{CI: *projectCI, TelemetryServices: telemetryServices}
			var changed store.Subject
			if err := c.call(ctx, http.MethodPatch, "/projects/"+positional[1], settings, &changed); err != nil {
				return err
			}
			var data flow.ProjectData
			json.Unmarshal(changed.Data, &data)
			fmt.Fprintf(out, "Project %s: ci %s, telemetry services %s.\n", changed.Name, data.CI, serviceNames(data.TelemetryServices))
			return nil
		}
		if err := need(3, "project add <name> <owner/repo or GitLab group/subgroup/project> [--host github|gitlab] [--fork repository] [--base main] [--id p_...] [--ci none|dagger-cloud|gitlab-ci]"); err != nil || positional[0] != "add" {
			return errors.Join(err, errors.New("usage: osmia project add <name> <repository> | osmia project set <project> | osmia project list"))
		}
		if len(positional) > 3 {
			return server.ErrProjectCheckout
		}
		var created store.Subject
		if err := c.call(ctx, http.MethodPost, "/projects", server.ProjectRequest{Name: positional[1], ID: *projectID, ProjectData: flow.ProjectData{Upstream: positional[2], Fork: *fork, BaseBranch: *base, Host: *projectHost, CI: *projectCI}}, &created); err != nil {
			return err
		}
		fmt.Fprintf(out, "Registered project %s as %s.\n", created.Name, created.ID)
		return nil
	case "handin":
		if err := need(1, "handin <project>... --brief <file>"); err != nil {
			return err
		}
		var text []byte
		var err error
		switch {
		case *issue != "":
			cfg, err := config.Load(*root)
			if err != nil {
				return err
			}
			fetched, closes, err := fetchIssue(ctx, *issue, cfg.GitLab.BaseURL)
			if err != nil {
				return err
			}
			text = []byte(fetched + "\nThis work closes " + closes + ".\n")
		case *brief == "":
			return errors.New("handin needs --brief <file> or --issue <url>")
		case *brief == "-":
			text, err = io.ReadAll(os.Stdin)
		default:
			text, err = os.ReadFile(*brief)
		}
		if err != nil {
			return err
		}
		projects, err := c.projects(ctx, positional)
		if err != nil {
			return err
		}
		if *key == "" {
			*key = fmt.Sprintf("cli-%d", time.Now().UnixNano())
		}
		var handed server.HandInResponse
		if err := c.call(ctx, http.MethodPost, "/handin", flow.HandIn{Key: *key, Projects: projects, Brief: string(text), Kind: *kind, SkipDebate: *skipDebate, Direct: *direct}, &handed); err != nil {
			return err
		}
		fmt.Fprintf(out, "Handed in as workgroup %s with workstreams %s.\n", handed.Workgroup, strings.Join(handed.Workstreams, ", "))
		return nil
	case "status":
		return c.status(ctx, out)
	case "inbox":
		return c.inbox(ctx, out)
	case "answer":
		if err := need(2, "answer <decision> <option> [text]"); err != nil {
			return err
		}
		if err := c.call(ctx, http.MethodPost, "/decisions/"+positional[0]+"/answer", server.AnswerRequest{Option: positional[1], Text: strings.Join(positional[2:], " ")}, nil); err != nil {
			return err
		}
		fmt.Fprintln(out, "Answered.")
		return nil
	case "move":
		if err := need(2, "move <subject> <state> [note]"); err != nil {
			return err
		}
		var moved store.Subject
		if err := c.call(ctx, http.MethodPost, "/transition", server.TransitionRequest{Subject: positional[0], To: positional[1], Note: strings.Join(positional[2:], " ")}, &moved); err != nil {
			return err
		}
		fmt.Fprintf(out, "%s %s is now %s.\n", moved.Kind, moved.ID, moved.State)
		return nil
	case "say":
		if err := need(2, "say <workgroup> <text>"); err != nil {
			return err
		}
		if err := c.call(ctx, http.MethodPost, "/workgroups/"+positional[0]+"/message", map[string]string{"text": strings.Join(positional[1:], " ")}, nil); err != nil {
			return err
		}
		fmt.Fprintln(out, "Sent.")
		return nil
	case "pause":
		return c.call(ctx, http.MethodPut, "/pause", nil, nil)
	case "resume":
		return c.call(ctx, http.MethodDelete, "/pause", nil, nil)
	}
	return fmt.Errorf("unknown command %q; run osmia help", command)
}

func sandboxCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: osmia sandbox build | osmia sandbox check")
	}
	host := sandbox.Host{Stdout: out}
	switch args[0] {
	case "build":
		return host.Build(ctx)
	case "check":
		return host.Check(ctx)
	}
	return errors.New("usage: osmia sandbox build | osmia sandbox check")
}

// newSessions returns the session runner of this machine, once the machine
// can provide the sandbox its configuration names. With dagger.docker_host
// set, the process and every command it runs use that Docker endpoint.
func newSessions(ctx context.Context, root string, cfg *config.Config, log *slog.Logger) (*sessions.Runner, error) {
	if cfg.Dagger.DockerHost != "" {
		os.Setenv("DOCKER_HOST", cfg.Dagger.DockerHost)
	}
	var engine sessions.Engine
	if cfg.Dagger.Builders {
		engine = checks.Engine
	}
	sandboxes, err := sessions.New(root, cfg.Sandbox, engine)
	if err != nil {
		return nil, err
	}
	if err := sandboxes.Check(ctx); err != nil {
		return nil, fmt.Errorf("sandbox.provider is %s, and this machine cannot run sessions in it: %w. Fix that, or set sandbox.provider to another of %s; nothing falls back to a weaker sandbox", cfg.Sandbox.Provider, err, strings.Join(config.Sandboxes, ", "))
	}
	if cfg.Sandbox.Provider == config.SandboxNone {
		log.Warn("sessions run with no sandbox: an agent reaches every file, credential and network this user can")
	}
	if err := sandboxes.Reap(ctx); err != nil {
		log.Warn("sandboxes an earlier run left could not all be removed", "error", err.Error())
	}
	return sandboxes, nil
}

func serviceNames(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

func serviceGitHub() (pulls.GitHub, error) {
	github := pulls.GitHub{Token: os.Getenv("GITHUB_TOKEN")}
	redact.Register(github.Token)
	return github, os.Unsetenv("GITHUB_TOKEN")
}

// serviceGitLab reads the optional GitLab credential the way serviceGitHub
// reads GitHub's: it registers the token for redaction and unsets it from the
// environment, so no session inherits it. An empty token means GitLab support
// is unavailable; GitHub keeps working.
func serviceGitLab() (string, error) {
	token := os.Getenv("GITLAB_TOKEN")
	if token == "" {
		return "", nil
	}
	redact.Register(token)
	return token, os.Unsetenv("GITLAB_TOKEN")
}

// fetchIssue renders the issue at raw to Markdown and returns its canonical
// URL, dispatching by host: a github.com URL goes to the GitHub client with
// GITHUB_TOKEN, and any other issue URL is parsed against the configured
// GitLab base URL and fetched through the GitLab client with GITLAB_TOKEN. When
// neither host parses the URL, the message for the host the URL names is
// returned.
func fetchIssue(ctx context.Context, raw, gitlabBase string) (string, string, error) {
	if ref, err := issues.Parse(raw); err == nil {
		text, err := issues.GitHub{Token: os.Getenv("GITHUB_TOKEN")}.Fetch(ctx, ref)
		return text, ref.URL(), err
	} else if u, uerr := url.Parse(raw); uerr == nil && u.Host == "github.com" {
		return "", "", err
	}
	ref, err := issues.ParseGitLab(raw, gitlabBase)
	if err != nil {
		return "", "", err
	}
	text, err := issues.GitLab{BaseURL: gitlabBase, Token: os.Getenv("GITLAB_TOKEN")}.Fetch(ctx, ref)
	return text, ref.URL(), err
}

func serve(ctx context.Context, root string) error {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	cfg, err := config.Load(root)
	if err != nil {
		return err
	}
	github, err := serviceGitHub()
	if err != nil {
		return err
	}
	gitlabToken, err := serviceGitLab()
	if err != nil {
		return err
	}
	ci := checks.PullStatuses{Reader: github}
	token := os.Getenv("DAGGER_CLOUD_TOKEN")
	if cfg.Dagger.TraceReads {
		if token == "" {
			return errors.New("dagger.trace_reads needs DAGGER_CLOUD_TOKEN")
		}
		ci.TraceToken = token
	}
	if token != "" {
		redact.Register(token)
		if err := os.Unsetenv("DAGGER_CLOUD_TOKEN"); err != nil {
			return err
		}
	}
	sandboxes, err := newSessions(ctx, root, cfg, log)
	if err != nil {
		return err
	}
	gitHosts := map[string]workspace.Host{flow.GitHubHost: {Token: github.Token}}
	pullsByHost := map[string]pulls.Client{flow.GitHubHost: github}
	issuesByHost := map[string]flow.Issues{}
	if github.Token != "" {
		issuesByHost[flow.GitHubHost] = issues.GitHub{Token: github.Token}
	}
	statusesByName := map[string]flow.Statuses{checks.CI: ci}
	if gitlabToken != "" {
		base := cfg.GitLab.BaseURL
		gitHosts[flow.GitLabHost] = workspace.Host{BaseURL: base, Token: gitlabToken, User: workspace.GitLabUser}
		pullsByHost[flow.GitLabHost] = pulls.GitLab{BaseURL: base, Token: gitlabToken}
		issuesByHost[flow.GitLabHost] = issues.GitLab{BaseURL: base, Token: gitlabToken}
		statusesByName[checks.GitLabCI] = checks.GitLabStatuses{BaseURL: base, Token: gitlabToken, LogReads: cfg.GitLab.LogReads}
	}
	srv, err := server.New(ctx, server.Options{Root: root, Config: cfg, Sessions: sandboxes, Log: log,
		GitHosts: gitHosts,
		Pulls:    pullsByHost,
		Issues:   issuesByHost,
		Statuses: statusesByName})
	if err != nil {
		return err
	}
	defer srv.Close()
	if err := srv.Flow.Adopt(ctx, checks.CI); err != nil {
		return err
	}
	socket := filepath.Join(root, cfg.Listen.Socket)
	os.Remove(socket)
	listeners := []net.Listener{}
	unix, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer os.Remove(socket)
	listeners = append(listeners, unix)
	if cfg.Listen.Web != "" {
		web, err := net.Listen("tcp", cfg.Listen.Web)
		if err != nil {
			return err
		}
		listeners = append(listeners, web)
	}
	if cfg.Listen.Tailnet != "" {
		go func() {
			if err := tailnet.Serve(ctx, root, cfg.Listen.Tailnet, srv.Handler(), log); err != nil {
				log.Error("the tailnet listener stopped", "error", err.Error())
			}
		}()
	}
	web := &http.Server{Handler: srv.Handler()}
	for _, l := range listeners {
		go web.Serve(l)
		log.Info("listening", "address", l.Addr().String())
	}
	err = srv.Run(ctx)
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	web.Shutdown(shutdown)
	return err
}

type client struct{ root string }

func (c client) call(ctx context.Context, method, path string, body, out any) error {
	cfg, err := config.Load(c.root)
	if err != nil {
		return err
	}
	socket := filepath.Join(c.root, cfg.Listen.Socket)
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://osmia"+server.Prefix+path, reader)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		return fmt.Errorf("the service at %s does not answer; start it with osmia serve: %w", socket, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var failure struct {
			Error struct{ Message string } `json:"error"`
		}
		if json.Unmarshal(data, &failure) == nil && failure.Error.Message != "" {
			return errors.New(failure.Error.Message)
		}
		return fmt.Errorf("%s %s: %s", method, path, resp.Status)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

func (c client) projects(ctx context.Context, names []string) ([]string, error) {
	var board server.Board
	if err := c.call(ctx, http.MethodGet, "/board", nil, &board); err != nil {
		return nil, err
	}
	var ids []string
	for _, name := range names {
		found := ""
		for _, s := range board.Subjects {
			if s.Kind == "project" && (s.Name == name || s.ID == name) {
				found = s.ID
			}
		}
		if found == "" {
			return nil, fmt.Errorf("%q is not a registered project", name)
		}
		ids = append(ids, found)
	}
	return ids, nil
}

func (c client) status(ctx context.Context, out io.Writer) error {
	var board server.Board
	if err := c.call(ctx, http.MethodGet, "/board", nil, &board); err != nil {
		return err
	}
	waiting := map[string]string{}
	for _, d := range board.Decisions {
		waiting[d.Subject] = fmt.Sprintf("waits on the %s (%s)", d.Answerer, d.Kind)
	}
	for _, turn := range board.Turns {
		if waiting[turn.Subject] == "" {
			waiting[turn.Subject] = fmt.Sprintf("%s turn %s", turn.Type, turn.State)
		}
	}
	for _, op := range board.Operations {
		if waiting[op.Subject] == "" {
			waiting[op.Subject] = fmt.Sprintf("%s %s", op.Action, op.State)
		}
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintf(w, "As of %s", board.AsOf.Local().Format(time.TimeOnly))
	if board.Paused {
		fmt.Fprint(w, " (paused)")
	}
	fmt.Fprintln(w)
	for _, s := range board.Subjects {
		switch s.Kind {
		case "workstream":
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", s.ID, s.Name, s.State, waiting[s.ID])
		case "project", "workgroup":
		default:
			fmt.Fprintf(w, "  %s %s\t%s\t%s\t%s\n", s.Kind, s.ID, s.Name, s.State, waiting[s.ID])
		}
	}
	return w.Flush()
}

func (c client) inbox(ctx context.Context, out io.Writer) error {
	var inbox server.Inbox
	if err := c.call(ctx, http.MethodGet, "/inbox", nil, &inbox); err != nil {
		return err
	}
	if len(inbox.Decisions) == 0 {
		fmt.Fprintln(out, "Nothing waits on you.")
		return nil
	}
	for _, d := range inbox.Decisions {
		fmt.Fprintf(out, "%s  %s\n  %s\n", d.ID, d.Kind, d.Question)
		if d.Detail != "" {
			fmt.Fprintf(out, "  %s\n", strings.ReplaceAll(strings.TrimSpace(d.Detail), "\n", "\n  "))
		}
		for _, departure := range d.Departures {
			fmt.Fprintf(out, "  Departs from the brief: %s\n", departure)
		}
		if d.Spend != "" {
			fmt.Fprintf(out, "  %s\n", d.Spend)
		}
		if d.Recommendation != "" {
			fmt.Fprintf(out, "  Recommended: %s\n", d.Recommendation)
		}
		for _, o := range d.Options {
			fmt.Fprintf(out, "    %s: %s\n", o.Name, o.Label)
		}
		fmt.Fprintln(out)
	}
	return nil
}

func doctor(ctx context.Context, root string, out io.Writer) error {
	problems := 0
	report := func(ok bool, what, fix string) {
		mark := "ok  "
		if !ok {
			mark, problems = "FAIL", problems+1
			what += ": " + fix
		}
		fmt.Fprintf(out, "%s %s\n", mark, what)
	}
	optional := func(on bool, what, without string) {
		if on {
			fmt.Fprintf(out, "ok   %s\n", what)
			return
		}
		fmt.Fprintf(out, "off  %s: %s\n", what, without)
	}
	found := func(name string) bool {
		_, err := exec.LookPath(name)
		return err == nil
	}
	cfg, err := config.Load(root)
	report(err == nil, "configuration in "+root, fmt.Sprint(err))
	report(found("git"), "git on PATH", "install Git; the service owns every commit, rebase and push")
	report(os.Getenv("GITHUB_TOKEN") != "", "GITHUB_TOKEN", "set it; without it nothing is pushed and no pull request is opened")
	optional(os.Getenv("GITLAB_TOKEN") != "", "GITLAB_TOKEN", "no GitLab project can be registered and existing ones wait untouched until it is set; GitHub projects still work")
	optional(found("dagger"), "dagger on PATH", "builder engine access and trace reads need Dagger")
	if cfg != nil {
		optional(decide.NewJudge(cfg.Jev, nil) != nil, "Jev API key", "every decision goes to the manager or to you")
		_, err := research.New(cfg.Research, nil)
		report(err == nil, "web access through "+cfg.Research.Provider, fmt.Sprint(err))
		if cfg.Dagger.DockerHost != "" {
			os.Setenv("DOCKER_HOST", cfg.Dagger.DockerHost)
		}
		sandboxes, err := sessions.New(root, cfg.Sandbox, nil)
		if err == nil {
			err = sandboxes.Check(ctx)
		}
		report(err == nil, "sandbox "+cfg.Sandbox.Provider, fmt.Sprintf("%v; fix it, or set sandbox.provider to another of %s", err, strings.Join(config.Sandboxes, ", ")))
		switch cfg.Sandbox.Provider {
		case config.SandboxNone:
			fmt.Fprintln(out, "WARN sessions run with no sandbox: an agent reaches every file, credential and network this user can")
		case config.SandboxSbx:
			if err == nil {
				report(sandbox.Host{}.Check(ctx) == nil, "sandbox template "+sandbox.Template, "run osmia sandbox build")
			}
		}
		if cfg.Dagger.Builders {
			report(found("docker"), "docker on PATH", "install a Docker CLI; a builder's sandbox reaches the Dagger engine through docker exec")
			address, _, err := checks.Engine(ctx)
			report(err == nil, "Dagger engine for builders", fmt.Sprint(err))
			if err == nil {
				name := strings.TrimPrefix(address, "docker-container://")
				out, err := exec.CommandContext(ctx, "docker", "exec", name, "true").CombinedOutput()
				report(err == nil, "engine container "+name, fmt.Sprintf("docker exec could not reach it: %s", strings.TrimSpace(string(out))))
			}
		}
	}
	if problems != 0 {
		return fmt.Errorf("%d checks failed", problems)
	}
	return nil
}
