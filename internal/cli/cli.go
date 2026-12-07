// Package cli implements the local operator commands over the service API.
package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	wire "github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/buildinfo"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/service"
	"github.com/kpenfound/osmia/internal/shed"
	"github.com/kpenfound/osmia/internal/trace"
)

const usage = `Usage: osmia <command> [--root PATH]
       osmia --version
  serve [--detach]
  client --server URL --slots N [--dir PATH]  run sessions on this machine for a server; foreground only
  client --server URL --mode kitchen --home PATH [--backend claude|codex] [--skills-config PATH]
  client kitchen prepare|shell --home PATH  prepare or repair a persistent kitchen home
  stop
  doctor [--json]
  engine status|restart|prune [--json]
  status [workstream-id] [--json]
  project add <name> --upstream OWNER/REPO [--fork OWNER/REPO] --clone PATH [--base-branch NAME] [--json]
  project create <name> --repo NAME --charter-file PATH|- [--description TEXT] [--public] [--id PROJECT-ID] [--json]
  project create --id PROJECT-ID [--json]
  project remove <project-id> [--json]
  project settings <project-id> show [--json]  offline repair: read a stored project's settings
  project settings <project-id> set NAME=VALUE... [--json]  record a new revision; the service must be stopped
  project settings <project-id> clear NAME... [--json]  record a new revision without those settings
  project memory <project-id>
  project rebase <project-id> [--json]
  handin <project-id> <path|issue-url|-> [--with PROJECT-ID]... [--base WORKSTREAM] [--kind KIND] [--skip-debate] [--json]
  edit charter <project-id> [--from FILE]
  edit spec|plan <workstream-id> [--from FILE]
  abandon <workstream-id> <reason> [--json]
  upstream <workstream-id> <base-workstream-id> [--json]
  checks <workstream-id> <keep-waiting|continue> [--json]
  recover <workstream-id> [unit-id] [--json]  approve the recovery move its card pins
  archive <workstream-id> [--json]  permanently delete trace; retain title
  shed object <workstream-id> <argument> [--json]
  shed rule <workstream-id> <objection-id> <sustain|dismiss> [note] [--json]
  shed overrule <workstream-id> <objection-id> [reason] [--json]
  shed skip <workstream-id> [--json]
  shed more <workstream-id> <rounds> [--json]
  shed redraft <workstream-id> <note> [--json]
  packet <workstream-id> [--json]
  ratify <workstream-id> [--project-spec-revision N --spec-revision N --plan-revision N] [--json]
  amendment <workstream-id> <n> [approve|reject|round|overrule|withdraw [note]] [--json]
  delivery <workstream-id> [--json]
  merged <workstream-id> [--json]
  rebase <workstream-id> [--json]
  trace <workstream-id> [unit <id>|criterion <spec#n>|commit <sha>] [--json]
  approve <workstream-id> [description-file] [--accept] [--json]
  land <workstream-id> [--accept] [--json]  approve and land on the base branch
  decline <workstream-id> [--json]  decline the evaluator-only pull request of a Hill Climb that kept no attempt
  send <workstream-id> <message> [--json]
  conversation <workstream-id> [--json]
  feed <workstream-id|workgroup-id> [--json]
  inbox [--json]
  answer <inbox-number> <ruling>|--accept [--project ID] [--json]
  charter [<workstream-id> <question> [ratify|decline [note]]] [--json]
  contested <workstream> <unit> <review|revise> <note> [--json]
  move <workstream> <sketched|in-shed|ratified|building|assembled|delivered|abandoned> <note> [--json]
  move <workstream> <unit> <planned|ready|implementing|checking|reviewing|approved|contested> <note> [--json]
  pause <all|project-id|workstream-id> [--hard] [--reason TEXT] [--json]
  resume <all|project-id|workstream-id> [--json]
  priority set <workstream-id>... | priority clear [--json]
  profiles [set <role> <profile>|clear <role>|clear-limit <backend>] [--json]
  session open <project-id> --profile <name> [--title TEXT] [--json]
  session commit <session-id> <message> [--json]
  session check <session-id> [--json]
  session push <session-id> [--json]
  session end <session-id> [--json]
  session destroy <session-id> [--json]
  design open <project-id> [--json]
  design list [project-id] [--json]
  design send <design-id> <message> [--json]
  design read <design-id> [--json]
  design start <design-id> [--json]  starts a workgroup from the drafted brief
  design destroy <design-id> [--json]
  sandbox build  build and save the osmia:latest sbx template; refuses to save one with a Docker Engine
  sandbox check  succeed only when the saved osmia:latest has Claude Code 2.1.321 or later, which runs Fable 5.2
  config [--json]
  config validate [--config PATH]  check a top-level config file offline; no service needed
  config probe-engine [--config PATH] [--docker-host ADDRESS]  probe the candidate's engine without changing it
  reload [--json]
Client commands also accept --socket PATH (relative to root).
config validate reads only the top-level file: --config PATH, else the file --root resolves to.
sandbox build and sandbox check run offline on this host: they need sbx on PATH (build also dagger), take no flag and need no service, root or config. On failure they exit 1 with the reason on stderr.
project settings works offline on the root's store and refuses while the service runs; use the Settings page then.
serve runs in the foreground unless --detach is set. Detached logs are in root/service.log.
client runs in the foreground only, takes flags only and reads no config file; see osmia client --help.
`

type options struct {
	root, socket, reason, project, base             string
	upstream, fork, clone, baseBranch               string
	repo, description, charterFile, id              string
	profile, title, from, config, kind, dockerHost  string
	json, hard, reasonSet, help, target, accept     bool
	skipDebate, version, detach, public, creating   bool
	projectSpecRevision, specRevision, planRevision int
	args                                            []string
	with                                            []string
}

func parse(args []string) (o options, err error) {
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			o.args = append(o.args, a)
			continue
		}
		key, value, has := strings.Cut(a, "=")
		if seen[key] && key != "--with" {
			return o, errors.New("duplicate flag")
		}
		seen[key] = true
		switch key {
		case "--with", "--root", "--socket", "--reason", "--upstream", "--fork", "--clone", "--base-branch", "--repo", "--description", "--charter-file", "--id", "--project", "--base", "--kind", "--profile", "--title", "--from", "--config", "--docker-host", "--project-spec-revision", "--spec-revision", "--plan-revision":
			if !has {
				i++
				if i >= len(args) {
					return o, errors.New("missing flag value")
				}
				value = args[i]
			}
			if value == "" && key != "--reason" && key != "--title" {
				return o, errors.New("empty value")
			}
			switch key {
			case "--root":
				o.root = value
			case "--socket":
				o.socket = value
			case "--reason":
				o.reason = value
				o.reasonSet = true
			case "--upstream":
				o.upstream = value
				o.target = true
			case "--fork":
				o.fork = value
				o.target = true
			case "--clone":
				o.clone = value
				o.target = true
			case "--base-branch":
				o.baseBranch = value
				o.target = true
			case "--repo":
				o.repo = value
				o.creating = true
			case "--description":
				o.description = value
				o.creating = true
			case "--charter-file":
				o.charterFile = value
				o.creating = true
			case "--id":
				o.id = value
				o.creating = true
			case "--with":
				o.with = append(o.with, value)
			case "--base":
				o.base = value
			case "--kind":
				o.kind = value
			case "--project":
				o.project = value
			case "--profile":
				o.profile = value
			case "--title":
				o.title = value
			case "--from":
				o.from = value
			case "--config":
				o.config = value
			case "--docker-host":
				o.dockerHost = value
			case "--project-spec-revision", "--spec-revision", "--plan-revision":
				n, err := strconv.Atoi(value)
				if err != nil || n < 1 {
					return o, errors.New("revision must be a positive integer")
				}
				switch key {
				case "--project-spec-revision":
					o.projectSpecRevision = n
				case "--spec-revision":
					o.specRevision = n
				case "--plan-revision":
					o.planRevision = n
				}
			}
		case "--detach", "--json", "--hard", "--skip-debate", "--accept", "--public", "--version", "--help", "-h":
			if has {
				return o, errors.New("boolean flags take no value")
			}
			switch key {
			case "--detach":
				o.detach = true
			case "--json":
				o.json = true
			case "--hard":
				o.hard = true
			case "--skip-debate":
				o.skipDebate = true
			case "--accept":
				o.accept = true
			case "--public":
				o.public = true
				o.creating = true
			case "--version":
				o.version = true
			default:
				o.help = true
			}
		default:
			return o, errors.New("unknown flag")
		}
	}
	return o, nil
}

var enforcement = service.CoreEnforcement

func build() wire.Identity {
	version := buildinfo.Version
	if version == "" {
		version = "dev"
	}
	return wire.Identity{Version: version, Commit: buildinfo.Commit}
}

func versionLine(b wire.Identity) string {
	if b.Commit == "" {
		return "osmia " + b.Version
	}
	return "osmia " + b.Version + " (" + b.Commit + ")"
}

// Run reads hand-in input from stdin, writes results to stdout and
// diagnostics to stderr, and returns a documented exit code. Client execution
// never loads configuration or opens runtime files.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "client" {
		return runClient(ctx, args[1:], stdin, stdout, stderr)
	}
	o, err := parse(args)
	invalid := func() int { fmt.Fprintln(stderr, "invalid arguments; use osmia --help"); return 2 }
	if err != nil {
		return invalid()
	}
	if o.help {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if o.version {
		fmt.Fprintln(stdout, versionLine(build()))
		return 0
	}
	if len(o.args) == 0 {
		return invalid()
	}
	cmd := o.args[0]
	a := o.args[1:]
	valid := false
	switch cmd {
	case "serve", "stop", "doctor":
		valid = len(a) == 0
	case "engine":
		valid = len(a) == 1 && slices.Contains([]string{"status", "restart", "prune"}, a[0])
	case "status":
		valid = len(a) <= 1
	case "send", "abandon", "upstream":
		valid = len(a) == 2
	case "checks":
		valid = len(a) == 2 && (a[1] == "keep-waiting" || a[1] == "continue")
	case "recover":
		valid = len(a) == 1 || len(a) == 2
	case "packet", "ratify", "archive", "unarchive", "merged", "rebase":
		valid = len(a) == 1
	case "amendment":
		valid = len(a) == 2 || (len(a) == 3 || len(a) == 4) && slices.Contains([]string{service.AmendmentApprove, service.AmendmentReject, service.AmendmentRound, service.AmendmentOverrule, service.AmendmentWithdraw}, a[2])
	case "delivery":
		valid = len(a) == 1
	case "trace":
		valid = len(a) == 1 || len(a) == 3 && (a[1] == "unit" || a[1] == "criterion" || a[1] == "commit")
	case "approve":
		valid = len(a) == 1 || len(a) == 2
	case "land", "decline":
		valid = len(a) == 1
	case "conversation", "feed":
		valid = len(a) == 1
	case "inbox", "reload":
		valid = len(a) == 0
	case "config":
		valid = len(a) == 0 && o.config == "" || len(a) == 1 && slices.Contains([]string{"validate", "probe-engine"}, a[0]) && !o.json && o.socket == ""
	case "sandbox":
		bare := o
		bare.args = nil
		valid = len(a) == 1 && (a[0] == "build" || a[0] == "check") && reflect.DeepEqual(bare, options{})
	case "answer":
		valid = o.accept && len(a) == 1 || !o.accept && len(a) == 2
	case "charter":
		valid = len(a) == 0 || len(a) == 2 || (len(a) == 3 || len(a) == 4) && (a[2] == trace.CharterRatify || a[2] == trace.CharterDecline)
	case "contested":
		valid = len(a) == 4
	case "move":
		valid = len(a) == 3 || len(a) == 4
	case "pause", "resume":
		valid = len(a) == 1
	case "handin":
		valid = len(a) == 2
	case "edit":
		valid = len(a) == 2 && (a[0] == "charter" || a[0] == "spec" || a[0] == "plan") && !o.json
	case "priority":
		valid = len(a) >= 2 && a[0] == "set" || len(a) == 1 && a[0] == "clear"
	case "profiles":
		valid = len(a) == 0 || len(a) == 3 && a[0] == "set" || len(a) == 2 && (a[0] == "clear" || a[0] == "clear-limit")
	case "shed":
		valid = len(a) >= 2 && (a[0] == "object" && len(a) == 3 || a[0] == "rule" && (len(a) == 4 || len(a) == 5) ||
			a[0] == "overrule" && (len(a) == 3 || len(a) == 4) || a[0] == "skip" && len(a) == 2 || a[0] == "more" && len(a) == 3 ||
			a[0] == "redraft" && len(a) == 3)
	case "project":
		valid = len(a) == 2 && (a[0] == "add" && o.upstream != "" && o.clone != "" || a[0] == "create" && o.repo != "" && o.charterFile != "" || a[0] == "remove" || a[0] == "rebase" || a[0] == "memory") ||
			len(a) >= 3 && a[0] == "settings" && o.socket == "" && (len(a) == 3 && a[2] == "show" || len(a) >= 4 && (a[2] == "set" || a[2] == "clear")) ||
			len(a) == 1 && a[0] == "create" && o.id != "" && o.repo == "" && o.charterFile == "" && o.description == "" && !o.public
	case "session":
		valid = len(a) == 2 && a[0] == "open" && o.profile != "" ||
			len(a) == 3 && a[0] == "commit" ||
			len(a) == 2 && (a[0] == "check" || a[0] == "push" || a[0] == "end" || a[0] == "destroy")
	case "design":
		valid = len(a) >= 1 && (a[0] == "open" && len(a) == 2 ||
			a[0] == "list" && (len(a) == 1 || len(a) == 2) ||
			a[0] == "send" && len(a) == 3 ||
			(a[0] == "read" || a[0] == "start" || a[0] == "destroy") && len(a) == 2)
	}
	explicitRatify := o.projectSpecRevision > 0 || o.specRevision > 0 || o.planRevision > 0
	if explicitRatify && (cmd != "ratify" || o.projectSpecRevision == 0 || o.specRevision == 0 || o.planRevision == 0) {
		return invalid()
	}
	addingProject := cmd == "project" && len(a) > 0 && a[0] == "add"
	creatingProject := cmd == "project" && len(a) > 0 && a[0] == "create"
	if !valid || cmd != "serve" && o.detach || cmd != "pause" && (o.hard || o.reasonSet) || !addingProject && o.target || !creatingProject && o.creating || cmd != "handin" && (o.skipDebate || o.base != "" || o.kind != "" || len(o.with) > 0) || cmd != "answer" && o.project != "" || cmd != "answer" && cmd != "approve" && cmd != "land" && o.accept || cmd == "serve" && (o.json || o.socket != "") || cmd == "doctor" && o.socket != "" || cmd != "session" && (o.profile != "" || o.title != "") || cmd != "edit" && o.from != "" || o.config != "" && cmd != "config" {
		return invalid()
	}
	if o.dockerHost != "" && !(cmd == "config" && len(a) == 1 && a[0] == "probe-engine") {
		return invalid()
	}
	if cmd == "sandbox" {
		return runSandbox(ctx, a[0], stdout, stderr)
	}
	if cmd == "config" && len(a) == 1 {
		if a[0] == "probe-engine" {
			return runConfigProbe(ctx, o.root, o.config, o.dockerHost, stdout, stderr)
		}
		return runConfigValidate(o.root, o.config, stdout, stderr)
	}
	root, err := config.ResolveRoot(o.root, "")
	if err != nil {
		fmt.Fprintln(stderr, "invalid root; choose an accessible directory with --root")
		return 2
	}
	if cmd == "serve" {
		logger := newServiceLogger(stderr)
		if err := runService(ctx, root, o.detach, stdout, logger); err != nil {
			if o.detach {
				reportServeFailure(stderr, err, time.Now())
			} else {
				logServeFailure(logger, err)
			}
			return 6
		}
		return 0
	}
	if cmd == "doctor" {
		return runDoctor(ctx, root, o.json, stdout, stderr)
	}
	if cmd == "project" && a[0] == "settings" {
		id, err := config.ParseProjectID(a[1])
		if err != nil {
			return invalid()
		}
		return runProjectSettings(root, id, a[2], a[3:], o.json, stdout, stderr)
	}
	socket := o.socket
	if socket == "" {
		socket = "osmia.sock"
	}
	if !filepath.IsAbs(socket) {
		socket = filepath.Join(root.String(), socket)
	}
	c := service.NewClient(socket)
	defer c.Close()
	fail := func(err error) int {
		return report(stderr, err, cmd == "engine" || cmd == "project" || cmd == "handin" || cmd == "abandon" || cmd == "upstream" || cmd == "checks" || cmd == "recover" || cmd == "archive" || cmd == "unarchive" || cmd == "shed" || cmd == "ratify" || cmd == "packet" || cmd == "amendment" || cmd == "delivery" || cmd == "merged" || cmd == "rebase" || cmd == "approve" || cmd == "land" || cmd == "decline" || cmd == "send" || cmd == "conversation" || cmd == "feed" || cmd == "inbox" || cmd == "answer" || cmd == "charter" || cmd == "move" || cmd == "trace" || cmd == "reload" || cmd == "session" || cmd == "design" || cmd == "status" && len(a) == 1)
	}
	if cmd == "engine" {
		if a[0] == "status" {
			status, err := c.EngineStatus(ctx)
			if err != nil {
				return reportEngine(stderr, err)
			}
			if o.json {
				return output(stdout, stderr, status)
			}
			showEngine(stdout, status)
		} else {
			result, err := c.EngineAction(ctx, a[0])
			if err != nil {
				return reportEngine(stderr, err)
			}
			if o.json {
				return output(stdout, stderr, result)
			}
			fmt.Fprintln(stdout, "Engine "+a[0]+" completed")
		}
		return 0
	}

	if cmd == "edit" {
		return runEdit(ctx, c, a[0], a[1], o.from, stdin, stdout, stderr)
	}
	if cmd == "stop" {
		if err := c.Do(ctx, "POST", wire.Prefix+"/stop", nil, nil); err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, "Service shutdown requested.")
		return 0
	}
	noProject := func() int {
		fmt.Fprintln(stderr, "no project is configured; add one with osmia project add")
		return 4
	}
	refuse := func(err error) int {
		var api *wire.APIError
		if errors.As(err, &api) && api.Code == wire.NoProject {
			return noProject()
		}
		if errors.As(err, &api) && (api.Code == wire.Validation || api.Code == wire.NotFound) {
			fmt.Fprintf(stderr, "%s: %s\n", api.Code, api.Message)
			return 4
		}
		return fail(err)
	}
	if cmd == "config" {
		cfg, err := c.Configuration(ctx)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, cfg)
		}
		fmt.Fprintf(stdout, "Configuration: %s (%s)\n", cfg.Digest, cfg.Root)
		showConfigDrift(stdout, cfg.Drift)
		if cfg.Effective != nil {
			showRegistry(stdout, cfg.Effective.Projects)
			showErrorReports(stdout, cfg.Effective.ErrorReports)
		}
		diagnostics(stdout, cfg.Diagnostics)
		if e := cfg.LastError; e != nil {
			fmt.Fprintf(stdout, "Last reload failed at %s: %s\n", e.At.UTC().Format(time.RFC3339), e.Message)
		}
		return 0
	}
	if cmd == "reload" {
		result, err := c.Reload(ctx)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		fmt.Fprintf(stdout, "Configuration reloaded: %s\n", result.Digest)
		if len(result.RestartRequired) > 0 {
			fmt.Fprintf(stdout, "Restart required to apply: %s\n", strings.Join(result.RestartRequired, ", "))
		}
		return 0
	}
	if cmd == "project" && a[0] == "memory" {
		id, err := config.ParseProjectID(a[1])
		if err != nil {
			return invalid()
		}
		var out wire.MemorySetup
		if err := c.Do(ctx, http.MethodGet, wire.Prefix+"/projects/memory/"+string(id), nil, &out); err != nil {
			return fail(err)
		}
		return output(stdout, stderr, out)
	}
	if cmd == "project" && a[0] == "rebase" {
		id, err := config.ParseProjectID(a[1])
		if err != nil {
			return invalid()
		}
		result, err := c.RebaseProject(ctx, id)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		fmt.Fprintf(stdout, "Drift rebase requested for project %s\n", result.Project)
		if len(result.Covered) == 0 {
			fmt.Fprintln(stdout, "Covered: none")
		}
		for _, c := range result.Covered {
			fmt.Fprintf(stdout, "Covered: %s drift rebase %d\n", c.Workstream, c.Drift)
		}
		for _, s := range result.Skipped {
			fmt.Fprintf(stdout, "Skipped: %s: %s\n", s.Workstream, s.Reason)
		}
		return 0
	}
	if cmd == "project" {
		var result wire.ProjectResponse
		if a[0] == "create" && len(a) == 1 {
			id, err := config.ParseProjectID(o.id)
			if err != nil {
				return invalid()
			}
			result, err = c.CreateProject(ctx, wire.ProjectCreateRequest{ID: id})
			if err != nil {
				return fail(err)
			}
		} else if a[0] == "create" {
			charter, code := readCharter(o.charterFile, stdin, stderr)
			if code != 0 {
				return code
			}
			req := wire.ProjectCreateRequest{Name: a[1], Repo: o.repo, Description: o.description, Charter: charter}
			if o.public {
				req.Visibility = wire.VisibilityPublic
			}
			if o.id != "" {
				id, err := config.ParseProjectID(o.id)
				if err != nil {
					return invalid()
				}
				req.ID = id
			} else if req.ID, err = c.ReserveProjectCreation(ctx); err != nil {
				return fail(err)
			}
			result, err = c.CreateProject(ctx, req)
			if err != nil {
				return fail(err)
			}
		} else if a[0] == "add" {
			clone, err := filepath.Abs(o.clone)
			if err != nil {
				return invalid()
			}
			result, err = c.AddProject(ctx, wire.ProjectAddRequest{Name: a[1], Upstream: o.upstream, Fork: o.fork, Clone: clone, BaseBranch: o.baseBranch})
			if err != nil {
				return fail(err)
			}
		} else {
			id, err := config.ParseProjectID(a[1])
			if err != nil {
				return invalid()
			}
			result, err = c.RemoveProject(ctx, id)
			if err != nil {
				return fail(err)
			}
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		verb := "added"
		switch a[0] {
		case "remove":
			verb = "removed"
		case "create":
			verb = "created"
		}
		fmt.Fprintf(stdout, "Project %s (%s) %s\nUpstream: %s push repository: %s clone: %s\nTrace: %s\nNext: %s\n", result.Project.ID, result.Project.Name, verb, result.Project.Upstream, (config.Project{Upstream: result.Project.Upstream, Fork: result.Project.Fork}).PushRepository(), result.Project.Clone, result.Project.Trace, result.NextStep)
		return 0
	}
	if cmd == "handin" {
		id, err := config.ParseProjectID(a[0])
		if err != nil {
			return invalid()
		}
		key, err := handInKey()
		if err != nil {
			fmt.Fprintln(stderr, "cannot generate a hand-in key")
			return 1
		}
		req := wire.HandInRequest{Project: id, Key: key, Kind: o.kind, SkipDebate: o.skipDebate}
		if len(o.with) > 0 {
			req.Projects = []config.ProjectID{id}
			for _, raw := range o.with {
				project, err := config.ParseProjectID(raw)
				if err != nil {
					return invalid()
				}
				req.Projects = append(req.Projects, project)
			}
		}
		if o.base != "" {
			req.Base, err = config.ParseWorkstreamID(o.base)
			if err != nil {
				return invalid()
			}
		}
		switch input := a[1]; {
		case input == "-":
			data, err := io.ReadAll(io.LimitReader(stdin, service.MaxHandedBytes+1))
			if err != nil {
				fmt.Fprintln(stderr, "cannot read the hand-in from stdin")
				return 1
			}
			if len(data) > service.MaxHandedBytes {
				fmt.Fprintf(stderr, "stdin is larger than %d bytes; hand in a smaller input\n", service.MaxHandedBytes)
				return 4
			}
			if !utf8.Valid(data) {
				fmt.Fprintln(stderr, "stdin is not UTF-8 text; hand in a text input")
				return 4
			}
			text := string(data)
			req.Stdin = &text
		case strings.HasPrefix(input, "https://") || strings.HasPrefix(input, "http://"):
			req.URL = input
		case input == "":
			return invalid()
		default:
			abs, err := filepath.Abs(input)
			if err != nil {
				return invalid()
			}
			req.Path = abs
		}
		result, err := c.HandIn(ctx, req)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		fmt.Fprintf(stdout, "Workstream %s handed in to project %s\nState: %s\nSource: %s\n", result.Workstream, result.Project, result.State, result.Source)
		if result.SkipDebate {
			fmt.Fprintln(stdout, "Debate: skipped; ratify the spec and the plan once they are drafted")
		}
		return 0
	}
	if cmd == "abandon" {
		id, err := config.ParseWorkstreamID(a[0])
		if err != nil {
			return invalid()
		}
		result, err := c.Abandon(ctx, id, a[1])
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		fmt.Fprintf(stdout, "Workstream %s abandoned\nReason: %s\n", result.Workstream, result.Reason)
		return 0
	}
	if cmd == "merged" {
		id, err := config.ParseWorkstreamID(a[0])
		if err != nil {
			return invalid()
		}
		result, err := c.RecordMerge(ctx, id)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		m := result.Merge
		fmt.Fprintf(stdout, "Workstream %s delivered: %s/%s at %s holds %s at %s\n", result.Workstream, m.Upstream.Remote, m.Upstream.Branch, m.Upstream.Commit, m.Branch, m.Commit)
		if result.Refused > 0 {
			fmt.Fprintf(stdout, "The publication of owner approval %d is refused; no pull request is opened\n", result.Refused)
		}
		return 0
	}
	if cmd == "rebase" {
		id, err := config.ParseWorkstreamID(a[0])
		if err != nil {
			return invalid()
		}
		result, err := c.RebaseWorkstream(ctx, id)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		fmt.Fprintf(stdout, "Drift rebase %d requested for workstream %s\n", result.Drift, result.Workstream)
		return 0
	}
	if cmd == "checks" {
		id, err := config.ParseWorkstreamID(a[0])
		if err != nil {
			return invalid()
		}
		list, err := c.Inbox(ctx)
		if err != nil {
			return fail(err)
		}
		var entry *wire.InboxEntry
		for i, e := range list.Entries {
			if e.Kind == wire.InboxChecksChoice && e.Workstream == id {
				entry = &list.Entries[i]
			}
		}
		if entry == nil {
			fmt.Fprintf(stderr, "no question about the check results of workstream %s waits for you\n", id)
			return 1
		}
		raw, err := json.Marshal(entry.Answer.Body)
		if err != nil {
			return fail(err)
		}
		var req wire.ChecksChoiceRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return fail(err)
		}
		req.Decision = wire.ChecksChoiceKeepWaiting
		if a[1] == "continue" {
			req.Decision = wire.ChecksChoiceContinue
		}
		result, err := c.ChecksChoice(ctx, id, req)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		fmt.Fprintf(stdout, "Workstream %s, push %d (pull request #%d, commit %s): %s\n%s\n", result.Workstream, result.Push, result.PullRequest, result.PushedCommit, result.Decision, result.Detail)
		return 0
	}
	if cmd == "recover" {
		id, err := config.ParseWorkstreamID(a[0])
		if err != nil {
			return invalid()
		}
		list, err := c.Inbox(ctx)
		if err != nil {
			return fail(err)
		}
		var entries []wire.InboxEntry
		for _, e := range list.Entries {
			if e.Kind == wire.InboxRecovery && e.Workstream == id && (len(a) == 1 || e.Unit == a[1]) {
				entries = append(entries, e)
			}
		}
		switch len(entries) {
		case 0:
			fmt.Fprintf(stderr, "no recovery move of workstream %s waits for you\n", id)
			return 1
		case 1:
		default:
			fmt.Fprintf(stderr, "%d recovery moves of workstream %s wait for you; name the unit of the one to approve:\n", len(entries), id)
			for _, e := range entries {
				fmt.Fprintf(stderr, "  %s\n", recoveryLine(e))
			}
			return 1
		}
		raw, err := json.Marshal(entries[0].Answer.Body)
		if err != nil {
			return fail(err)
		}
		var req wire.RecoveryRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return fail(err)
		}
		result, err := c.Recovery(ctx, id, req)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		fmt.Fprintf(stdout, "Approved the recovery move of %s: %s from %s to %s\n%s\n", result.Workstream, result.Subject, result.From, result.Target, result.Detail)
		return 0
	}
	if cmd == "upstream" {
		id, err := config.ParseWorkstreamID(a[0])
		if err != nil {
			return invalid()
		}
		base, err := config.ParseWorkstreamID(a[1])
		if err != nil {
			return invalid()
		}
		result, err := c.BaseUpstream(ctx, id, base)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		fmt.Fprintf(stdout, "Workstream %s continues from %s/%s at %s instead of abandoned workstream %s\n", result.Workstream, result.Upstream.Remote, result.Upstream.Branch, result.Upstream.Commit, result.Base)
		if result.Integrated != "" {
			fmt.Fprintf(stdout, "Integrated: upstream holds the changes of %s at %s\n", result.Base, result.Integrated)
		}
		fmt.Fprintln(stdout, "Its next drift rebase replays its own commits onto upstream")
		return 0
	}
	if cmd == "archive" || cmd == "unarchive" {
		id, err := config.ParseWorkstreamID(a[0])
		if err != nil {
			return invalid()
		}
		call := c.Archive
		if cmd == "unarchive" {
			call = c.Unarchive
		}
		result, err := call(ctx, id)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		if result.Archived && result.ArchivedBy == wire.ArchivedByManager {
			fmt.Fprintf(stdout, "Workstream %s was permanently archived by the manager because its pull request merged; its title remains and its trace will be deleted\n", result.Workstream)
		} else if result.Archived {
			fmt.Fprintf(stdout, "Workstream %s permanently archived; its title remains and its trace will be deleted\n", result.Workstream)
		} else {
			fmt.Fprintf(stdout, "Workstream %s is in the list of work\n", result.Workstream)
		}
		return 0
	}
	if cmd == "shed" {
		id, err := config.ParseWorkstreamID(a[1])
		if err != nil {
			return invalid()
		}
		var result wire.ShedResponse
		switch a[0] {
		case "object":
			result, err = c.ShedObject(ctx, id, a[2])
		case "rule":
			note := ""
			if len(a) == 5 {
				note = a[4]
			}
			result, err = c.ShedRule(ctx, id, a[2], a[3], note)
		case "overrule":
			reason := ""
			if len(a) == 4 {
				reason = a[3]
			}
			result, err = c.ShedOverrule(ctx, id, a[2], reason)
		case "skip":
			result, err = c.ShedSkip(ctx, id)
		case "redraft":
			result, err = c.ShedRedraft(ctx, id, a[2])
		case "more":
			n, convErr := strconv.Atoi(a[2])
			if convErr != nil {
				return invalid()
			}
			result, err = c.ShedMore(ctx, id, n)
		}
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		fmt.Fprintf(stdout, "Shed of workstream %s: %s\n%s\n", result.Workstream, result.Action, result.Detail)
		return 0
	}
	if cmd == "packet" || cmd == "ratify" {
		id, err := config.ParseWorkstreamID(a[0])
		if err != nil {
			return invalid()
		}
		specRevision, planRevision := o.specRevision, o.planRevision
		if !explicitRatify {
			packet, err := c.Packet(ctx, id)
			if err != nil {
				return fail(err)
			}
			if cmd == "packet" {
				if o.json {
					return output(stdout, stderr, packet)
				}
				showPacket(stdout, id, packet)
				return 0
			}
			if packet.ProjectSpec != nil || packet.ProjectSpecRevision > 0 {
				fmt.Fprintf(stderr, "Workgroup spec revision %d; spec.md revision %d; plan.json revision %d. Read the packet again with osmia packet %s, then ratify with its --project-spec-revision, --spec-revision and --plan-revision.\n", packet.ProjectSpecRevision, packet.Packet.Revision.Spec, packet.Packet.Revision.Plan, id)
				return 5
			}
			specRevision, planRevision = packet.Packet.Revision.Spec, packet.Packet.Revision.Plan
		}
		result, err := c.Ratify(ctx, id, specRevision, planRevision, o.projectSpecRevision)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		fmt.Fprintf(stdout, "Workstream %s ratified: %s\n%s\n", result.Workstream, shed.Pin{Spec: result.Spec, Plan: result.Plan}, result.Detail)
		if o.projectSpecRevision > 0 {
			fmt.Fprintf(stdout, "Workgroup spec revision %d approved.\n", o.projectSpecRevision)
		}
		return 0
	}
	if cmd == "amendment" {
		id, err := config.ParseWorkstreamID(a[0])
		if err != nil {
			return invalid()
		}
		view, err := c.Amendment(ctx, id, a[1])
		if err != nil {
			return fail(err)
		}
		if len(a) == 2 {
			if o.json {
				return output(stdout, stderr, view)
			}
			fmt.Fprintf(stdout, "Amendment %s of %s: %s after round %d\n", view.Amendment, view.Workstream, view.State, view.Round)
			if view.Revision > 0 {
				fmt.Fprintf(stdout, "Packet revision %d:\n%s", view.Revision, view.Packet)
			}
			if d := view.Decision; d != nil {
				fmt.Fprintf(stdout, "Decision: %s on packet revision %d%s\n", d.Decision, d.Packet, decidedByJev(d.Actor))
			}
			return 0
		}
		req := wire.AmendmentDecisionRequest{Decision: a[2], Packet: view.Revision}
		if len(a) == 4 {
			req.Note = a[3]
		}
		result, err := c.DecideAmendment(ctx, id, a[1], req)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		fmt.Fprintf(stdout, "Amendment %s of %s: %s\n%s\n", result.Amendment, result.Workstream, result.State, result.Detail)
		return 0
	}
	if cmd == "delivery" || cmd == "approve" {
		id, err := config.ParseWorkstreamID(a[0])
		if err != nil {
			return invalid()
		}
		presentation, err := c.Delivery(ctx, id)
		if err != nil {
			return fail(err)
		}
		if cmd == "delivery" {
			if o.json {
				return output(stdout, stderr, presentation)
			}
			showBrief(stdout, id, presentation.Report.Review, presentation.Brief)
			fmt.Fprintf(stdout, "Final review %d of %s at %s:\n", presentation.Report.Review, id, presentation.Report.Commit)
			if summary := strings.TrimSpace(presentation.Report.Summary); summary != "" {
				fmt.Fprintf(stdout, "%s\n", summary)
			}
			for _, finding := range presentation.Report.Findings {
				if finding.Severity == service.FindingBlocking {
					fmt.Fprintf(stdout, "Blocking: %s\n", finding.Describe())
				}
			}
			for _, finding := range presentation.Report.Findings {
				if finding.Severity != service.FindingBlocking {
					fmt.Fprintf(stdout, "Advisory: %s\n", finding.Describe())
				}
			}
			if checks := presentation.Checks; checks != nil {
				fmt.Fprintf(stdout, "Checks: %s\n", checks.Summary)
			}
			if presentation.CanLand {
				fmt.Fprintf(stdout, "Landing: osmia land %s moves the base branch to the checked commit instead of marking the pull request ready\n", id)
			}
			if presentation.Recommendation != "" {
				fmt.Fprintf(stdout, "Jev recommends: %s\n", presentation.Recommendation)
			}
			for _, criterion := range presentation.Report.Criteria {
				if criterion.Gap != "" {
					fmt.Fprintf(stdout, "Unshown %s: %s — %s\n", criterion.Criterion, criterion.Text, criterion.Gap)
				} else {
					fmt.Fprintf(stdout, "Shown %s: %s — %s\n", criterion.Criterion, criterion.Text, criterion.Evidence)
				}
			}
			if !presentation.Delivered {
				for _, m := range presentation.Messages {
					fmt.Fprintf(stdout, "\nDelivery commit %s:\n%s\n", m.Commit, m.Message)
				}
				fmt.Fprintf(stdout, "\nPull request description that marking it ready for review publishes:\n%s", presentation.Draft)
			}
			if presentation.Approval != nil {
				for _, m := range presentation.Approval.Messages {
					fmt.Fprintf(stdout, "\nApproved commit %s:\n%s\n", m.Commit, m.Message)
				}
				fmt.Fprintf(stdout, "\nApproved description%s:\n%s", decidedByJev(presentation.Approval.DecidedBy), presentation.Approval.Description)
			}
			if m := presentation.Merge; m != nil {
				fmt.Fprintf(stdout, "\nMerged by you outside the factory: %s/%s at %s holds %s at %s\n", m.Upstream.Remote, m.Upstream.Branch, m.Upstream.Commit, m.Branch, m.Commit)
			}
			if l := presentation.Landing; l != nil {
				fmt.Fprintf(stdout, "\nLanded on %s of %s, decided by %s: it was fast-forwarded from %s to %s, which holds %s. No pull request was merged.\n", l.BaseBranch, l.Upstream, l.DecidedBy, l.BaseBefore, l.Confirmed, l.Commit)
			}
			if p := presentation.Publication; p != nil {
				if p.Status == "opened" {
					fmt.Fprintf(stdout, "\nPushed %s of %s at %s (%s) to pull request #%d: %s\n", p.Branch, p.Fork, p.Commit, p.Style, p.PullRequest, p.URL)
				} else {
					fmt.Fprintf(stdout, "\nPushing %s of %s at %s (%s)\n", p.Branch, p.Fork, p.Commit, p.Style)
				}
			}
			if r := presentation.Ready; r != nil {
				if r.Source == wire.ReadyOnHost {
					fmt.Fprintf(stdout, "\nYou marked pull request #%d ready for review on the pull request host: %s\n", r.PullRequest, r.URL)
				} else if r.Draft {
					fmt.Fprintf(stdout, "\nApproved marking pull request #%d ready for review; it stays a draft until its dependency merges: %s\n", r.PullRequest, r.URL)
				} else {
					fmt.Fprintf(stdout, "\nMarked pull request #%d ready for review: %s\n", r.PullRequest, r.URL)
				}
			}
			return 0
		}
		decision := wire.DeliveryDecision{Review: presentation.Report.Review, ReviewRevision: presentation.ReviewRevision, Commit: presentation.Report.Commit, DraftHash: presentation.DraftHash, AcceptBlocking: o.accept}
		description := presentation.Draft
		decision.Messages = slices.Clone(presentation.Messages)
		if presentation.Approval != nil {
			description = presentation.Approval.Description
			decision.Messages = slices.Clone(presentation.Approval.Messages)
		}
		decision.Description = &description
		if len(a) == 2 {
			content, err := os.ReadFile(a[1])
			if err != nil {
				fmt.Fprintln(stderr, "cannot read description file")
				return 2
			}
			value := string(content)
			decision.Description = &value
		}
		approved, err := c.ApproveDelivery(ctx, id, decision)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, approved)
		}
		fmt.Fprintf(stdout, "Approved marking final review %d at %s ready for review with description %s\n", approved.Review, approved.Commit, approved.DescriptionHash)
		return 0
	}
	if cmd == "decline" {
		id, err := config.ParseWorkstreamID(a[0])
		if err != nil {
			return invalid()
		}
		presentation, err := c.Delivery(ctx, id)
		if err != nil {
			return fail(err)
		}
		declined, err := c.DeclineDelivery(ctx, id, wire.DeliveryDecline{Review: presentation.Report.Review, ReviewRevision: presentation.ReviewRevision, Commit: presentation.Report.Commit})
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, declined)
		}
		fmt.Fprintf(stdout, "Declined the pull request of final review %d at %s: %s ended as %s, no improvement\n", declined.Review, declined.Commit, id, declined.State)
		if declined.PullRequest > 0 && declined.PullRequestClosed {
			fmt.Fprintf(stdout, "Closed pull request #%d with a comment\n", declined.PullRequest)
		} else if declined.PullRequest > 0 {
			fmt.Fprintf(stdout, "Pull request #%d is still open; close it yourself\n", declined.PullRequest)
		}
		return 0
	}
	if cmd == "land" {
		id, err := config.ParseWorkstreamID(a[0])
		if err != nil {
			return invalid()
		}
		presentation, err := c.Delivery(ctx, id)
		if err != nil {
			return fail(err)
		}
		landed, err := c.ApproveAndLand(ctx, id, wire.DeliveryLandDecision{Review: presentation.Report.Review, ReviewRevision: presentation.ReviewRevision, Commit: presentation.Report.Commit, DraftHash: presentation.DraftHash, AcceptBlocking: o.accept})
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, landed)
		}
		showLanding(stdout, id, landed)
		return 0
	}
	if cmd == "trace" {
		id, err := config.ParseWorkstreamID(a[0])
		if err != nil {
			return invalid()
		}
		var result any
		if len(a) == 1 {
			result, err = c.Trace(ctx, id)
		} else {
			switch a[1] {
			case "unit":
				result, err = c.TraceUnit(ctx, id, a[2])
			case "criterion":
				result, err = c.TraceCriterion(ctx, id, a[2])
			case "commit":
				result, err = c.TraceCommit(ctx, id, a[2])
			}
		}
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		showTrace(stdout, result)
		return 0
	}
	if cmd == "feed" {
		var list wire.FeedResponse
		var err error
		if group, e := config.ParseWorkgroupID(a[0]); e == nil {
			var out wire.WorkgroupFeedResponse
			err = c.Do(ctx, http.MethodGet, wire.Prefix+"/workgroups/"+string(group)+"/feed", nil, &out)
			if err == nil && o.json {
				return output(stdout, stderr, out)
			}
			list.Entries = out.Entries
		} else {
			id, e := config.ParseWorkstreamID(a[0])
			if e != nil {
				return invalid()
			}
			err = c.Do(ctx, http.MethodGet, wire.Prefix+"/feed/"+string(id), nil, &list)
		}
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, list)
		}
		showFeed(stdout, list.Entries)
		return 0
	}
	if cmd == "send" || cmd == "conversation" {
		id, err := config.ParseWorkstreamID(a[0])
		if err != nil {
			return invalid()
		}
		if cmd == "send" {
			entry, err := c.Send(ctx, id, a[1])
			if err != nil {
				return fail(err)
			}
			if o.json {
				return output(stdout, stderr, entry)
			}
			fmt.Fprintf(stdout, "Message %s sent to the manager of %s: %s\n", entry.Turn, id, entry.State)
			return 0
		}
		list, err := c.Conversation(ctx, id)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, list)
		}
		showConversation(stdout, list, "send")
		return 0
	}
	if cmd == "inbox" {
		list, err := c.Inbox(ctx)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, list)
		}
		showInbox(stdout, list)
		return 0
	}
	if cmd == "charter" {
		if len(a) == 0 {
			list, err := c.CharterProposals(ctx)
			if err != nil {
				return fail(err)
			}
			if o.json {
				return output(stdout, stderr, list)
			}
			showCharterProposals(stdout, list)
			return 0
		}
		id, err := config.ParseWorkstreamID(a[0])
		if err != nil {
			return invalid()
		}
		var view wire.CharterProposalView
		if len(a) == 2 {
			view, err = c.CharterProposal(ctx, id, a[1])
		} else {
			req := wire.CharterDecisionRequest{Decision: a[2]}
			if len(a) == 4 {
				req.Note = a[3]
			}
			view, err = c.DecideCharter(ctx, id, a[1], req)
		}
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, view)
		}
		showCharterProposal(stdout, view)
		return 0
	}
	if cmd == "answer" {
		number, err := strconv.Atoi(a[0])
		if err != nil || number < 1 {
			return invalid()
		}
		var project config.ProjectID
		if o.project != "" {
			if project, err = config.ParseProjectID(o.project); err != nil {
				return invalid()
			}
		}
		list, err := c.Inbox(ctx)
		if err != nil && o.accept {
			return fail(err)
		}
		var matches []wire.InboxEntry
		for _, entry := range list.Entries {
			if (entry.Kind == wire.InboxEscalation || entry.Kind == wire.InboxDiscoveryQuestion) && entry.Number == number && (project == "" || entry.Project == project) {
				matches = append(matches, entry)
			}
		}
		if len(matches) > 1 {
			ids := make([]string, len(matches))
			for i, m := range matches {
				ids[i] = string(m.Project)
			}
			fmt.Fprintf(stderr, "validation: inbox entry %d is open in projects %s; name one with --project\n", number, strings.Join(ids, ", "))
			return 4
		}
		if len(matches) == 1 {
			project = matches[0].Project
		}
		ruling := ""
		if o.accept {
			if len(matches) == 1 {
				ruling = matches[0].QuickReply
			}
			if ruling == "" {
				fmt.Fprintf(stderr, "validation: inbox entry %d has no eligible quick reply; give a ruling explicitly\n", number)
				return 4
			}
		} else {
			ruling = a[1]
		}
		result, err := c.Answer(ctx, number, ruling, project)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		if result.Discovery != "" {
			fmt.Fprintf(stdout, "Ruling recorded on inbox entry %d (%s, discovery %s)\nThe manager receives it and carries it out.\n", result.Number, result.Workstream, result.Discovery)
			return 0
		}
		fmt.Fprintf(stdout, "Ruling recorded on inbox entry %d (%s, questions %s)\nThe manager relays it to the askers.\n", result.Number, result.Workstream, strings.Join(result.Questions, ", "))
		return 0
	}
	if cmd == "contested" {
		id, err := config.ParseWorkstreamID(a[0])
		if err != nil {
			return invalid()
		}
		result, err := c.RuleContested(ctx, id, a[1], a[2], a[3])
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		fmt.Fprintf(stdout, "Ruling recorded for contested unit %s of %s: %s%s\n", result.Unit, result.Workstream, result.Ruling.Decision, decidedByJev(result.Ruling.By))
		return 0
	}
	if cmd == "move" && len(a) == 3 {
		id, err := config.ParseWorkstreamID(a[0])
		if err != nil {
			return invalid()
		}
		result, err := c.MoveWorkstream(ctx, id, a[1], a[2])
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		fmt.Fprintf(stdout, "Moved %s to %s: %s\n", result.Workstream, result.State, result.Detail)
		return 0
	}
	if cmd == "move" {
		id, err := config.ParseWorkstreamID(a[0])
		if err != nil {
			return invalid()
		}
		result, err := c.MoveUnit(ctx, id, a[1], a[2], a[3])
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		fmt.Fprintf(stdout, "Moved unit %s of %s from %s to %s\n", result.Unit, result.Workstream, result.Move.From, result.Move.To)
		return 0
	}
	if (cmd == "session" || cmd == "design") && a[0] == "destroy" {
		id, err := config.ParseWorkstreamID(a[1])
		if err != nil {
			if _, err := config.ParseWorkgroupID(a[1]); err != nil {
				return invalid()
			}
			id = config.WorkstreamID(a[1])
		}
		destroy, label := c.DestroySession, "Session"
		if cmd == "design" {
			destroy, label = c.DestroyDesign, "Design session"
		}
		result, err := destroy(ctx, id)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		fmt.Fprintf(stdout, "%s %s destroyed\n", label, result.Workstream)
		return 0
	}
	if cmd == "session" && a[0] == "open" {
		id, err := config.ParseProjectID(a[1])
		if err != nil {
			return invalid()
		}
		result, err := c.OpenSession(ctx, wire.SessionOpenRequest{Project: id, Profile: o.profile, Title: o.title})
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		showSession(stdout, result.Session)
		return 0
	}
	if cmd == "session" {
		id, err := config.ParseWorkstreamID(a[1])
		if err != nil {
			return invalid()
		}
		switch a[0] {
		case "commit":
			key, err := handInKey()
			if err != nil {
				fmt.Fprintln(stderr, "cannot generate a request key")
				return 1
			}
			result, err := c.SessionCommit(ctx, id, a[2], key)
			if err != nil {
				return fail(err)
			}
			if o.json {
				return output(stdout, stderr, result)
			}
			fmt.Fprintf(stdout, "Committed %s onto session %s\n", result.Commit, id)
			return 0
		case "check":
			result, err := c.SessionCheck(ctx, id)
			if err != nil {
				return fail(err)
			}
			if o.json {
				return output(stdout, stderr, result)
			}
			fmt.Fprintf(stdout, "Check run %d on commit %s: %s (%s check, exit %d)\n", result.Run, result.Commit, result.Status, result.Kind, result.ExitCode)
			if result.Kind == "smart" {
				fmt.Fprintf(stdout, "Selected checks: %s\n", strings.Join(result.Checks, ", "))
			}
			return 0
		case "push":
			result, err := c.SessionPush(ctx, id)
			if err != nil {
				return fail(err)
			}
			if o.json {
				return output(stdout, stderr, result)
			}
			fmt.Fprintf(stdout, "Pushed %s to %s as branch %s\n", result.Commit, result.Remote, result.Branch)
			return 0
		case "end":
			result, err := c.SessionEnd(ctx, id)
			if err != nil {
				return fail(err)
			}
			if o.json {
				return output(stdout, stderr, result)
			}
			showSession(stdout, result.Session)
			return 0
		}
	}
	if cmd == "design" && a[0] == "open" {
		id, err := config.ParseProjectID(a[1])
		if err != nil {
			return invalid()
		}
		result, err := c.OpenDesign(ctx, id)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, result)
		}
		fmt.Fprintf(stdout, "Design session %s opened in project %s\n", result.Design.Workstream, result.Design.Project)
		return 0
	}
	if cmd == "design" && a[0] == "list" {
		var project config.ProjectID
		if len(a) == 2 {
			id, err := config.ParseProjectID(a[1])
			if err != nil {
				return invalid()
			}
			project = id
		}
		list, err := c.Designs(ctx, project)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, list)
		}
		for _, d := range list.Designs {
			fmt.Fprintf(stdout, "%s  project %s  opened %s", d.Workstream, d.Project, d.CreatedAt.Format(time.RFC3339))
			if d.Title != "" {
				fmt.Fprintf(stdout, "  %s", d.Title)
			}
			fmt.Fprintln(stdout)
		}
		return 0
	}
	if cmd == "design" {
		id, err := config.ParseWorkstreamID(a[1])
		if err != nil {
			return invalid()
		}
		switch a[0] {
		case "send":
			entry, err := c.DesignMessage(ctx, id, a[2])
			if err != nil {
				return fail(err)
			}
			if o.json {
				return output(stdout, stderr, entry)
			}
			fmt.Fprintf(stdout, "Message %s sent to the design agent of %s: %s\n", entry.Turn, id, entry.State)
			return 0
		case "read":
			brief, err := c.Design(ctx, id)
			if err != nil {
				return fail(err)
			}
			list, err := c.DesignConversation(ctx, id)
			if err != nil {
				return fail(err)
			}
			if o.json {
				return output(stdout, stderr, struct {
					wire.ConversationResponse
					Design wire.DesignView `json:"design"`
				}{list, brief.Design})
			}
			if brief.Design.Title != "" {
				fmt.Fprintf(stdout, "Title: %s\n", brief.Design.Title)
			}
			showDesignBrief(stdout, brief.Design)
			if brief.Design.Brief != "" {
				fmt.Fprintf(stdout, "Brief:\n%s\n", brief.Design.Brief)
			}
			showConversation(stdout, list, "design send")
			return 0
		case "start":
			brief, err := c.Design(ctx, id)
			if err != nil {
				return fail(err)
			}
			if brief.Design.BriefRevision > 0 {
				writer := stdout
				if o.json {
					writer = stderr
				}
				fmt.Fprintln(writer, "Starting with:")
				showDesignBrief(writer, brief.Design)
			}
			result, err := c.DesignStartWithBriefRevision(ctx, id, brief.Design.BriefRevision)
			if err != nil {
				return fail(err)
			}
			if o.json {
				return output(stdout, stderr, result)
			}
			fmt.Fprintf(stdout, "Started a workgroup from design session %s; workstream %s is now %s\n", id, result.Workstream, result.State)
			return 0
		}
	}
	if cmd == "status" && len(a) == 1 {
		id, err := config.ParseWorkstreamID(a[0])
		if err != nil {
			return invalid()
		}
		st, err := c.Status(ctx, id)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, st)
		}
		showStatus(stdout, st)
		return 0
	}
	if cmd == "status" {
		h, err := c.Health(ctx)
		if err != nil {
			return fail(err)
		}
		cfg, err := c.Configuration(ctx)
		if err != nil {
			return fail(err)
		}
		rt, err := c.Runtime(ctx)
		if err != nil {
			return fail(err)
		}
		all, err := c.Statuses(ctx)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, struct {
				Health        wire.HealthResponse  `json:"health"`
				Configuration wire.ConfigResponse  `json:"configuration"`
				Runtime       wire.RuntimeResponse `json:"runtime"`
				Status        wire.StatusResponse  `json:"status"`
			}{h, cfg, rt, all})
		}
		fmt.Fprintf(stdout, "Service: %s ready=%t API=%d\nConfiguration: %s (%s)\n", h.Service, h.Ready, h.APIVersion, cfg.Digest, cfg.Root)
		showConfigDrift(stdout, cfg.Drift)
		showTailnet(stdout, h.Tailnet)
		showProject(stdout, cfg.Project)
		for _, p := range rt.Projects {
			fmt.Fprintf(stdout, "Context: %s context_mode=%s\n", p.Project, p.ContextMode)
		}
		diagnostics(stdout, cfg.Diagnostics)
		if e := cfg.LastError; e != nil {
			fmt.Fprintf(stdout, "Last reload failed at %s: %s\n", e.At.UTC().Format(time.RFC3339), e.Message)
		}
		showRuntime(stdout, rt)
		showDailyBudget(stdout, all.DailyBudget)
		showProviderUsage(stdout, all.ProviderUsage)
		showCapacity(stdout, all.Capacity)
		showFailureStreaks(stdout, all.FailureStreaks)
		showWorkspaces(stdout, all.Workspaces)
		showWorkstreams(stdout, all)
		return 0
	}
	if cmd == "profiles" && len(a) == 0 {
		rt, err := c.Runtime(ctx)
		if err != nil {
			return fail(err)
		}
		if o.json {
			return output(stdout, stderr, rt)
		}
		showRuntime(stdout, rt)
		return 0
	}
	var input any
	method, kind, scope := "PUT", "", ""
	switch cmd {
	case "pause", "resume":
		target := wire.ClearPauseRequest{Scope: "factory"}
		if a[0] != "all" {
			if p, err := config.ParseProjectID(a[0]); err == nil {
				target.Scope = "project"
				target.Project = p
			} else if w, err := config.ParseWorkstreamID(a[0]); err == nil {
				cfg, err := c.Configuration(ctx)
				if err != nil {
					return fail(err)
				}
				if cfg.Effective == nil {
					return fail(errors.New("missing configuration"))
				}
				project, err := projectOf(ctx, c, cfg, w)
				if err != nil {
					return refuse(err)
				}
				target.Scope = "workstream"
				target.Project = project
				target.Workstream = w
			} else {
				return invalid()
			}
		}
		kind = "pause"
		scope = a[0]
		if cmd == "resume" {
			method = "DELETE"
			input = target
		} else {
			mode := "soft"
			if o.hard {
				mode = "hard"
			}
			input = wire.PauseRequest{Target: target, Mode: mode, Reason: o.reason, Source: "owner"}
		}
	case "priority":
		ids := []config.WorkstreamID{}
		if a[0] == "set" {
			for _, s := range a[1:] {
				id, err := config.ParseWorkstreamID(s)
				if err != nil {
					return invalid()
				}
				ids = append(ids, id)
			}
		}
		cfg, err := c.Configuration(ctx)
		if err != nil {
			return fail(err)
		}
		if cfg.Effective == nil {
			return fail(errors.New("missing configuration"))
		}
		var stream config.WorkstreamID
		if len(ids) > 0 {
			stream = ids[0]
		}
		project, err := projectOf(ctx, c, cfg, stream)
		if err != nil {
			return refuse(err)
		}
		scope = string(project)
		kind = "priority"
		if a[0] == "clear" {
			method = "DELETE"
			input = wire.ClearPriorityRequest{Project: project}
		} else {
			input = wire.PriorityRequest{Project: project, Workstreams: ids}
		}
	case "profiles":
		kind = "profile"
		scope = a[1]
		if a[0] == "clear-limit" {
			kind, method = "provider-limit", "DELETE"
			input = wire.ClearProviderLimitRequest{Backend: a[1]}
		} else if a[0] == "clear" {
			method = "DELETE"
			input = wire.ClearProfileRequest{Role: a[1]}
		} else {
			input = wire.ProfileRequest{Role: a[1], Profile: a[2]}
		}
	}
	var ack wire.MutationResponse
	if err := c.Do(ctx, method, wire.Prefix+"/runtime/"+kind, input, &ack); err != nil {
		return fail(err)
	}
	rt, err := c.Runtime(ctx)
	if err != nil {
		fmt.Fprintln(stderr, "mutation acknowledged; effective-state refresh failed; run status before retrying")
		return fail(err)
	}
	if o.json {
		return output(stdout, stderr, struct {
			Mutation wire.MutationResponse `json:"mutation"`
			Runtime  wire.RuntimeResponse  `json:"runtime"`
		}{ack, rt})
	}
	fmt.Fprintf(stdout, "%s %s: applied=%t\n", cmd, scope, ack.Applied)
	showRuntime(stdout, rt)
	return 0
}

func showPacket(w io.Writer, id config.WorkstreamID, packet wire.PacketResponse) {
	fmt.Fprintf(w, "Packet revision %d of workstream %s: %s\n", packet.Revision, id, packet.Packet.Revision)
	fmt.Fprintf(w, "%s\n%s\n", packet.Packet.Conclusion, packet.Packet.Recommendation)
	for _, entry := range packet.Packet.Dissent {
		content, _ := json.MarshalIndent(entry, "", "  ")
		fmt.Fprintln(w, string(content))
	}
	if spec := packet.ProjectSpec; spec != nil {
		fmt.Fprintf(w, "\nWorkgroup spec revision %d\n%s\n", packet.ProjectSpecRevision, spec.Behavior)
		for _, contract := range spec.Contracts {
			fmt.Fprintf(w, "Contract %s: %s\n", contract.Name, contract.Text)
		}
		for _, edge := range spec.Graph {
			fmt.Fprintf(w, "%s -> %s: %s\n", edge.From, edge.To, edge.Type)
		}
		for _, slice := range spec.Slices {
			fmt.Fprintf(w, "\nMember %s (contract criteria %v)\nspec.md:\n%s\nplan.json:\n%s\n", slice.Workstream, slice.ContractCriteria, slice.Spec, slice.Plan)
		}
	}
	if packet.ProjectSpecRevision > 0 {
		fmt.Fprintf(w, "\nAfter reading, ratify with: osmia ratify %s --project-spec-revision %d --spec-revision %d --plan-revision %d\n", id, packet.ProjectSpecRevision, packet.Packet.Revision.Spec, packet.Packet.Revision.Plan)
	}
}

func output(w, stderr io.Writer, v any) int {
	if err := json.NewEncoder(w).Encode(v); err != nil {
		fmt.Fprintln(stderr, "cannot write output")
		return 1
	}
	return 0
}

func projectOf(ctx context.Context, c *service.Client, cfg wire.ConfigResponse, stream config.WorkstreamID) (config.ProjectID, error) {
	switch {
	case cfg.Project != nil:
		return cfg.Project.ID, nil
	case len(cfg.Projects) == 0:
		return "", &wire.APIError{Code: wire.NoProject, Message: "no project is configured; add one with osmia project add"}
	case stream == "":
		ids := make([]string, len(cfg.Projects))
		for i, p := range cfg.Projects {
			ids[i] = string(p.ID)
		}
		return "", &wire.APIError{Code: wire.Validation, Message: "several projects are active (" + strings.Join(ids, ", ") + "); name a workstream of the project"}
	}
	st, err := c.Status(ctx, stream)
	if err != nil {
		return "", err
	}
	return st.Project, nil
}

func showSession(w io.Writer, s wire.SessionView) {
	fmt.Fprintf(w, "Session %s project=%s profile=%s state=%s\n", s.Workstream, s.Project, s.Profile, s.State)
	fmt.Fprintf(w, "Branch: %s base: %s\n", s.Branch, s.Base)
	if s.Title != "" {
		fmt.Fprintf(w, "Title: %s\n", s.Title)
	}
}

func showProject(w io.Writer, p *wire.ProjectView) {
	if p == nil {
		fmt.Fprintln(w, "Project: none configured; add one with osmia project add <name> --upstream OWNER/REPO [--fork OWNER/REPO] --clone PATH")
		return
	}
	fmt.Fprintf(w, "Project: %s (%s) upstream=%s push-repository=%s clone=%s\nTrace: %s\n", p.ID, p.Name, p.Upstream, (config.Project{Upstream: p.Upstream, Fork: p.Fork}).PushRepository(), p.Clone, p.Trace)
	if c := p.CharterState; c != nil {
		fmt.Fprintf(w, "Charter: %d rules, revision %d; edit it with osmia edit charter %s\n", c.Rules, c.Revision, p.ID)
		for _, d := range c.Diagnostics {
			fmt.Fprintf(w, "  charter.md:%d: %s\n", d.Line, d.Message)
		}
	}
}
func diagnostics(w io.Writer, ds []wire.Diagnostic) {
	for _, d := range ds {
		fmt.Fprintf(w, "Diagnostic: %s: %s: %s\n", d.Field, d.Code, d.Message)
	}
}
func showTailnet(w io.Writer, t *wire.TailnetStatus) {
	if t == nil {
		return
	}
	line := "Tailnet: " + t.State
	if t.LoginURL != "" {
		line += " login=" + t.LoginURL
	}
	if t.Reason != "" {
		line += " (" + t.Reason + ")"
	}
	fmt.Fprintln(w, line)
	if t.HTTPSState != "" {
		line = "Tailnet HTTPS: " + t.HTTPSState
		if t.HTTPSAddress != "" {
			line += " " + t.HTTPSAddress
		}
		if t.HTTPSReason != "" {
			line += " (" + t.HTTPSReason + ")"
		}
		fmt.Fprintln(w, line)
	}
}
func showRuntime(w io.Writer, rt wire.RuntimeResponse) {
	fmt.Fprintln(w, "Pauses (absent scopes are unpaused):")
	for _, p := range rt.Effective.Pauses {
		fmt.Fprintf(w, "  %s %s %s %s: %s source=%s reason=%q set_at=%s\n", p.Target.Scope, p.Target.Project, p.Target.Workstream, p.Target.Role, p.Mode, p.Source, p.Reason, p.SetAt.UTC().Format(time.RFC3339))
	}
	for _, limit := range rt.Effective.ProviderLimits {
		fmt.Fprintf(w, "Provider limit: %s status=%s kind=%s reset=%s\n", limit.Backend, limit.Status, limit.Kind, limit.ResetsAt.UTC().Format(time.RFC3339))
	}
	fmt.Fprintln(w, "Priority (absent projects have no preference):")
	for _, p := range rt.Effective.Priorities {
		fmt.Fprintf(w, "  %s: %v\n", p.Project, p.Workstreams)
	}
	fmt.Fprintln(w, "Profiles:")
	for _, r := range slices.Sorted(maps.Keys(rt.Profiles)) {
		p := rt.Profiles[r]
		fmt.Fprintf(w, "  %s: %s source=%s", r, p.Name, p.Source)
		if p.Reason != "" {
			fmt.Fprintf(w, " reason=%q", p.Reason)
		}
		fmt.Fprintln(w)
	}
	showJev(w, rt.Jev)
	diagnostics(w, rt.Diagnostics)
}

func showJev(w io.Writer, s jev.Status) {
	line := "Jev: " + string(s.Mode)
	if s.Model != "" {
		line += " model=" + s.Model
	}
	if s.Reason != "" {
		line += fmt.Sprintf(" reason=%s detail=%q", s.Reason, s.Detail)
	}
	if s.CoolingUntil != nil {
		line += " cooling_until=" + s.CoolingUntil.UTC().Format(time.RFC3339)
	}
	fmt.Fprintln(w, line)
}

func showDailyBudget(w io.Writer, b *wire.DailyBudgetStatus) {
	if b == nil {
		return
	}
	fmt.Fprintf(w, "Daily budget: USD %s of USD %s spent on %s", b.SpendUSD, b.LimitUSD, b.Day)
	if b.LowerBound {
		fmt.Fprintf(w, " (at least; %d attempt(s) have unknown cost)", b.UnknownCosts)
	}
	fmt.Fprintln(w)
}

func showConfigDrift(w io.Writer, d wire.ConfigDrift) {
	for _, f := range d.Files {
		line := "Config file: " + f.Path + ": " + f.State
		if f.Reason != "" {
			line += ": " + f.Reason
		}
		fmt.Fprintln(w, line)
	}
}

func showRegistry(w io.Writer, projects []config.Project) {
	for _, p := range projects {
		fmt.Fprintf(w, "Registered project: %s (%s) upstream=%s push-repository=%s clone=%s base_branch=%s\n", p.ID, p.Name, p.Upstream, p.PushRepository(), p.Clone, p.BaseBranch)
	}
}

func showErrorReports(w io.Writer, e config.ErrorReports) {
	list := func(values []string) string {
		quoted := make([]string, len(values))
		for i, v := range values {
			quoted[i] = strconv.Quote(v)
		}
		return "[" + strings.Join(quoted, ", ") + "]"
	}
	fmt.Fprintln(w, "[error_reports]")
	fmt.Fprintf(w, "enabled = %t\n", e.Enabled)
	fmt.Fprintf(w, "repository = %s\n", strconv.Quote(e.Repository))
	fmt.Fprintf(w, "labels = %s\n", list(e.Labels))
	fmt.Fprintf(w, "max_issues_per_hour = %d\n", e.MaxIssuesPerHour)
	fmt.Fprintf(w, "max_issues_per_day = %d\n", e.MaxIssuesPerDay)
	fmt.Fprintf(w, "max_comments_per_day = %d\n", e.MaxCommentsPerDay)
	fmt.Fprintf(w, "sources = %s\n", list(e.Sources))
}

func showProviderUsage(w io.Writer, u *wire.ProviderUsageStatus) {
	if u == nil {
		return
	}
	spend := func(s wire.ProviderSpend) string {
		line := "USD " + s.SpendUSD + " known spend"
		if s.LowerBound {
			line += fmt.Sprintf(" (at least; %d attempt(s) have unknown cost)", s.UnknownCosts)
		}
		return line
	}
	fmt.Fprintf(w, "Provider usage on %s:\n", u.Day)
	for _, p := range u.Providers {
		fmt.Fprintf(w, "  %s: %s\n", p.Provider, spend(p.ProviderSpend))
		if l := p.Limit; l != nil {
			until := "until cleared"
			if !l.ResetsAt.IsZero() {
				until = "until " + l.ResetsAt.UTC().Format(time.RFC3339)
			}
			fmt.Fprintf(w, "    Limit: %s kind=%s %s\n", l.Status, l.Kind, until)
		}
		for _, f := range p.Fallbacks {
			fmt.Fprintf(w, "    Fallback: %s runs %s in place of %s\n", f.Role, f.Profile, f.Configured)
		}
		for _, role := range p.PausedRoles {
			fmt.Fprintf(w, "    Paused: %s has no fallback available\n", role)
		}
	}
	if u.Unattributed != nil {
		fmt.Fprintf(w, "  unattributed: %s\n", spend(*u.Unattributed))
	}
}

func showCapacity(w io.Writer, c *wire.CapacityStatus) {
	if c == nil {
		return
	}
	fmt.Fprintf(w, "Capacity (per workstream %d):\n", c.PerWorkstream)
	for _, r := range c.Roles {
		if r.Limit == nil {
			fmt.Fprintf(w, "  %s: %d in use, unbounded (no factory-wide limit; at most one turn per workstream)\n", r.Role, r.Used)
		} else {
			fmt.Fprintf(w, "  %s: %d of %d slot(s) in use", r.Role, r.Used, *r.Limit)
			if len(r.Waiting) > 0 {
				fmt.Fprintf(w, ", %d waiting", len(r.Waiting))
			}
			fmt.Fprintln(w)
		}
		for _, wait := range r.Waiting {
			what := "unit " + wait.Unit
			if wait.Turn != "" {
				what = "turn " + wait.Turn + " of " + wait.Agent
			} else if wait.Review != 0 {
				what = fmt.Sprintf("final review %d", wait.Review)
			} else if wait.Preview {
				what = "preview"
			} else if wait.Verify {
				what = "verify"
			} else if wait.Session {
				what = "session"
			}
			fmt.Fprintf(w, "    Waiting: %s %s (%s)\n", wait.Workstream, what, waitReason(wait))
		}
	}
	showClients(w, c.Clients)
}

func waitReason(w wire.SlotWait) string {
	if w.Client != "" {
		return w.Reason + " " + w.Client
	}
	return w.Reason
}

func showClients(w io.Writer, clients []wire.ClientStatus) {
	if len(clients) == 0 {
		return
	}
	fmt.Fprintln(w, "Clients:")
	for _, c := range clients {
		name := c.Name
		if !c.Local && c.ID != c.Name {
			name += " (" + c.ID + ")"
		}
		if c.Slots != nil {
			fmt.Fprintf(w, "  %s: %d of %d slot(s) in use", name, c.Used, *c.Slots)
		} else {
			fmt.Fprintf(w, "  %s: %d in use, no slot limit", name, c.Used)
		}
		if c.Lease != nil {
			fmt.Fprintf(w, ", lease %s until %s", c.Lease.Health, c.Lease.EndsAt.UTC().Format(time.RFC3339))
		}
		if c.Draining {
			fmt.Fprint(w, ", draining")
		}
		fmt.Fprintln(w)
		if c.IdleReason != "" {
			fmt.Fprintf(w, "    Takes no new turn: %s\n", c.IdleReason)
		}
		for _, t := range c.Turns {
			what := "turn " + t.Turn
			if t.Role != "" {
				what = t.Role + " " + what
			}
			if t.Workstream != "" {
				what += " of " + string(t.Workstream)
			}
			if t.Unit != "" {
				what += " unit " + t.Unit
			}
			fmt.Fprintf(w, "    Running: %s\n", what)
		}
		if !c.Reported {
			fmt.Fprintln(w, "    Profiles: not reported yet")
		}
		var can []string
		for _, p := range c.Profiles {
			if p.Runnable {
				can = append(can, p.Profile)
			}
		}
		if len(can) > 0 {
			fmt.Fprintf(w, "    Can run: %s\n", strings.Join(can, ", "))
		}
		for _, p := range c.Profiles {
			if p.Runnable {
				continue
			}
			fmt.Fprintf(w, "    Cannot run: %s\n", p.Profile)
			for _, problem := range p.Problems {
				fmt.Fprintf(w, "      Missing: %s", problem.Check)
				if problem.Detail != "" {
					fmt.Fprintf(w, " (%s)", problem.Detail)
				}
				if problem.Fix != "" {
					fmt.Fprintf(w, "; fix: %s", problem.Fix)
				}
				fmt.Fprintln(w)
			}
		}
		for _, skip := range c.Skipped {
			fmt.Fprintf(w, "    Skips fallback: %s for role %s (main profile %s)\n", skip.Profile, skip.Role, skip.Main)
		}
		for _, f := range c.Failures {
			fmt.Fprintf(w, "    Failed: %s turn %s of %s on profile %s at %s: %s\n", f.Role, f.Turn, f.Workstream, f.Profile, f.At.UTC().Format(time.RFC3339), f.Failure)
		}
	}
}

func showFailureStreaks(w io.Writer, streaks []wire.FailureStreak) {
	for _, f := range streaks {
		on := ""
		if len(f.Clients) > 0 {
			on = " on client " + strings.Join(f.Clients, ", ")
		}
		fmt.Fprintf(w, "Infrastructure failures: %s on profile %s%s failed %d time(s) in a row; last at %s: %s\n", f.Role, f.Profile, on, f.Consecutive, f.LastAt.Format(time.RFC3339), f.LastFailure)
	}
}

func showWorkspaces(w io.Writer, ws wire.WorkspacesStatus) {
	backend := ws.Backend
	if backend == "" {
		backend = "none"
	}
	fmt.Fprintf(w, "Workspaces: setting=%s new_workstreams=%s", ws.Setting, backend)
	if ws.JJ != "" {
		fmt.Fprintf(w, " jj=%s", ws.JJ)
	}
	fmt.Fprintln(w)
}

func showWorkstreams(w io.Writer, all wire.StatusResponse) {
	fmt.Fprintln(w, "Workstreams:")
	listed := 0
	for _, st := range all.Workstreams {
		if st.Archived {
			continue
		}
		listed++
		fmt.Fprintf(w, "  %s %s\n", st.Workstream, facts(st))
		if line := progressLine(st); line != "" {
			fmt.Fprintf(w, "    Progress: %s\n", line)
		}
		for _, gate := range st.Gates {
			fmt.Fprintf(w, "    Gate: %s %s\n", gate.Kind, gate.Reference)
			if gate.Reason != "" {
				fmt.Fprintf(w, "      Reason: %s\n", gate.Reason)
			}
		}
		for _, a := range st.Advisories {
			fmt.Fprintf(w, "    Overlap: %s\n", a.Message)
		}
		if d := st.Drift; d != nil {
			fmt.Fprintf(w, "    Drift: %s\n", drift(d))
		}
		if st.Status == nil {
			fmt.Fprintln(w, "    no status yet")
			continue
		}
		fmt.Fprintf(w, "    Goal: %s\n    Attention: %s\n", st.Status.Goal, attention(st.Status.Attention))
	}
	if listed == 0 {
		fmt.Fprintln(w, "  none")
	}
	diagnostics(w, all.Diagnostics)
}

func drift(d *wire.DriftStatus) string {
	return fmt.Sprintf("rebase %d %s at %s", d.Drift, d.Outcome, d.At.UTC().Format(time.RFC3339))
}

func showStatus(w io.Writer, st wire.WorkstreamStatus) {
	fmt.Fprintf(w, "Workstream: %s %s\n", st.Workstream, facts(st))
	if line := progressLine(st); line != "" {
		fmt.Fprintf(w, "Progress: %s\n", line)
	}
	for _, gate := range st.Gates {
		fmt.Fprintf(w, "Gate: %s %s\n", gate.Kind, gate.Reference)
		if gate.Reason != "" {
			fmt.Fprintf(w, "  Reason: %s\n", gate.Reason)
		}
	}
	for _, a := range st.Advisories {
		fmt.Fprintf(w, "Overlap: %s\n", a.Message)
	}
	if d := st.Drift; d != nil {
		fmt.Fprintf(w, "Drift: %s\n  Reason: %s\n", drift(d), d.Reason)
		for _, moved := range d.Moved {
			fmt.Fprintf(w, "  Moved: %s\n", moved)
		}
	}
	if len(st.Units) > 0 {
		fmt.Fprintln(w, "Units:")
		for _, u := range st.Units {
			fmt.Fprintf(w, "  %s %s\n", u.Unit, u.State)
			if u.Deferral != nil {
				fmt.Fprintf(w, "    Waiting: %s\n", u.Deferral.Message)
			} else if u.Reason != "" {
				fmt.Fprintf(w, "    Reason: %s\n", u.Reason)
			}
			if u.Card != nil {
				fmt.Fprintf(w, "    Headline: %s\n    Happened: %s\n", u.Card.Headline, u.Card.Happened)
				if u.Card.NeedsYou != "" {
					fmt.Fprintf(w, "    Needs you: %s\n", u.Card.NeedsYou)
				}
			}
			if l := u.Landing; l != nil {
				fmt.Fprintf(w, "    Landed: %s on %s\n    Candidate: %s from %s, approved by %s\n    Criteria: %s\n", l.Commit, l.Branch, l.Candidate, l.Base, l.Approval, strings.Join(l.Criteria, ", "))
			}
		}
	}
	if st.Status == nil {
		fmt.Fprintln(w, "Status: none yet; the manager has not written one")
		showAgentStatus(w, st.Agents)
		return
	}
	s := st.Status
	fmt.Fprintf(w, "Goal: %s\nAttention: %s\nNote: %s\nAgents:\n", s.Goal, attention(s.Attention), s.Note)
	if len(s.Agents) == 0 {
		fmt.Fprintln(w, "  none active")
	}
	for _, a := range s.Agents {
		fmt.Fprintf(w, "  %s\n", a)
	}
	showAgentStatus(w, st.Agents)
	fmt.Fprintf(w, "Updated: %s (revision %d)\n", s.UpdatedAt.Format(time.RFC3339), s.Revision)
}

func showAgentStatus(w io.Writer, agents []wire.AgentStatus) {
	if len(agents) == 0 {
		return
	}
	fmt.Fprintln(w, "Live agents:")
	for _, a := range agents {
		fmt.Fprintf(w, "  %s", a.Role)
		if a.Unit != "" {
			fmt.Fprintf(w, " unit=%s", a.Unit)
		}
		fmt.Fprintf(w, " state=%s started_at=%s elapsed=%ds profile=%s", a.State, a.StartedAt.Format(time.RFC3339Nano), a.Elapsed, a.Profile)
		if a.Attempt != 0 {
			fmt.Fprintf(w, " attempt=%d path=%s", a.Attempt, a.Path)
		}
		if a.QuestionID != "" {
			fmt.Fprintf(w, " question_id=%s", a.QuestionID)
		}
		fmt.Fprintln(w)
	}
}

func showDesignBrief(w io.Writer, d wire.DesignView) {
	fmt.Fprintf(w, "Brief revision: %d\nProjects:\n", d.BriefRevision)
	for _, project := range d.Projects {
		marker := ""
		if project == d.Project {
			marker = " (home)"
		}
		fmt.Fprintf(w, "  %s%s\n", project, marker)
	}
}

func showConversation(w io.Writer, list wire.ConversationResponse, hint string) {
	fmt.Fprintf(w, "Conversation: %s\n", list.Workstream)
	if len(list.Entries) == 0 {
		fmt.Fprintf(w, "  no messages yet; send one with osmia %s %s \"...\"\n", hint, list.Workstream)
	}
	for _, e := range list.Entries {
		author := "owner"
		if e.Kind == "response" {
			author = "manager"
		}
		fmt.Fprintf(w, "%s %s [%s %s]\n", e.At.Format(time.RFC3339), author, e.Turn, e.State)
		for _, line := range strings.Split(strings.TrimRight(e.Text, "\n"), "\n") {
			fmt.Fprintf(w, "  %s\n", line)
		}
	}
}

func showInbox(w io.Writer, list wire.InboxResponse) {
	if len(list.Entries) == 0 {
		fmt.Fprintln(w, "Inbox: no decisions are waiting for you")
		return
	}
	fmt.Fprintf(w, "Inbox: %d waiting; each entry names the command that answers it\n", len(list.Entries))
	block := func(label, text string) {
		lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
		fmt.Fprintf(w, "  %s: %s\n", label, lines[0])
		for _, line := range lines[1:] {
			fmt.Fprintf(w, "    %s\n", line)
		}
	}
	for _, e := range list.Entries {
		stamp, stream := e.OpenedAt.Format(time.RFC3339), string(e.Workstream)
		switch e.Kind {
		case wire.InboxEscalation:
			fmt.Fprintf(w, "\n[%d] %s %s (%s)\n", e.Number, stamp, stream, e.Batch)
		case wire.InboxContested:
			fmt.Fprintf(w, "\n[contested] %s %s unit %s\n", stamp, stream, e.Unit)
		case wire.InboxAmendment:
			fmt.Fprintf(w, "\n[amendment] %s %s amendment %s\n", stamp, stream, e.Amendment)
		case wire.InboxDiscoveryQuestion:
			fmt.Fprintf(w, "\n[%d] %s %s discovery %s\n", e.Number, stamp, stream, e.Discovery)
		default:
			fmt.Fprintf(w, "\n[%s] %s %s\n", e.Kind, stamp, stream)
		}
		block("Question", e.Question)
		if e.Kind == wire.InboxDiscoveryQuestion {
			block("Criterion", e.Criterion)
			block("Conflict", e.Conflict)
		}
		block("Blocked", e.Blocked)
		if e.Kind == wire.InboxEscalation || e.Kind == wire.InboxDiscoveryQuestion {
			for i, option := range e.Options {
				block(fmt.Sprintf("Option %d", i+1), option)
			}
		} else if len(e.Options) > 0 {
			block("Options", strings.Join(e.Options, ", "))
		} else {
			block("Options", "none until what blocks it is resolved")
		}
		if e.Recommendation != "" && e.Kind == wire.InboxContested {
			block("Note", e.Recommendation)
		} else if e.Recommendation != "" {
			block("Recommendation", e.Recommendation)
		}
		for _, q := range e.Asked {
			block(fmt.Sprintf("Asked by %s as question %s", q.AskedBy, q.ID), q.Question)
		}
		switch e.Kind {
		case wire.InboxEscalation:
			block("Answer", fmt.Sprintf("osmia answer %d \"...\"", e.Number))
			if e.QuickReply != "" {
				block("Accept the recommendation", fmt.Sprintf("osmia answer %d --accept", e.Number))
			}
		case wire.InboxRatification:
			block("Decided on", fmt.Sprintf("spec.md revision %v and plan.json revision %v in packet revision %d", e.Answer.Body["spec"], e.Answer.Body["plan"], e.Revision))
			block("Answer", "osmia ratify "+stream)
		case wire.InboxContested:
			block("Answer", fmt.Sprintf("osmia contested %s %s <%s> \"...\"", stream, e.Unit, strings.Join(e.Options, "|")))
		case wire.InboxAmendment:
			block("Decided on", fmt.Sprintf("packet revision %d", e.Revision))
			block("Answer", fmt.Sprintf("osmia amendment %s %s <%s> [note]", stream, e.Amendment, strings.Join(e.Options, "|")))
		case wire.InboxDelivery:
			block("Decided on", fmt.Sprintf("final review %v (report revision %d) of commit %v", e.Answer.Body["review"], e.Revision, e.Answer.Body["commit"]))
			answer := fmt.Sprintf("osmia delivery %s, then osmia approve %s [description-file]", stream, stream)
			if e.Land != nil {
				answer += fmt.Sprintf("; or osmia land %s to approve and land it on the base branch", stream)
			}
			block("Answer", answer)
		case wire.InboxChecksChoice:
			block("Decided on", fmt.Sprintf("push %v (pull request #%v, commit %v)", e.Answer.Body["push"], e.Answer.Body["pull_request"], e.Answer.Body["pushed_commit"]))
			block("Answer", fmt.Sprintf("osmia checks %s keep-waiting, or osmia checks %s continue to continue the final review without check results for this push only", stream, stream))
		case wire.InboxRecovery:
			if m := e.Recovery; m != nil {
				block("Move", fmt.Sprintf("%s from %s (version %d) to %s, because %s", m.Subject, m.From, m.Version, m.Target, m.Reason))
			}
			block("Answer", recoveryAnswer(stream, e))
		case wire.InboxPublication:
			block("Publishing", fmt.Sprintf("owner approval %d", e.Revision))
			block("Answer", "none; fix the cause of the last failure and the service publishes on its next attempt")
		case wire.InboxDrift:
			block("Held", fmt.Sprintf("drift rebase %d", e.Revision))
			block("Answer", fmt.Sprintf("osmia rebase %s asks for another drift rebase; osmia send %s \"...\" asks the manager to hand it back with a note; or abandon the workstream", stream, stream))
		case wire.InboxBase:
			if len(e.Options) > 0 {
				block("Answer", fmt.Sprintf("osmia upstream %s %v moves it onto upstream; or osmia abandon %s \"...\"", stream, e.Answer.Body["base"], stream))
			} else {
				block("Answer", fmt.Sprintf("none while its base is unavailable; or osmia abandon %s \"...\"", stream))
			}
		case wire.InboxProjectCreation:
			if name, refused := e.Answer.Body["name"]; refused {
				block("Answer", fmt.Sprintf("none once the cause is fixed: the service creates %v (repository %v) under %v on its next pass; retry from the web inbox to try now", name, e.Answer.Body["repo"], e.Answer.Body["id"]))
			} else {
				block("Answer", fmt.Sprintf("osmia project create --id %v once the cause is fixed; the retry reuses only the repository this creation made", e.Answer.Body["id"]))
			}
		case wire.InboxLoop:
			block("Answer", fmt.Sprintf("osmia resume %s once you have looked at its status and feed", stream))
		case wire.InboxNotices:
			block("Answer", fmt.Sprintf("osmia send %s \"...\" once the cause is fixed; the held notices follow the manager's answer", stream))
		case wire.InboxDiscovery:
			block("Answer", fmt.Sprintf("osmia send %s \"...\" with your decision: assign it to a unit, decline it or keep it as a suggestion; the manager records it", stream))
		case wire.InboxDiscoveryQuestion:
			block("Answer", fmt.Sprintf("osmia answer %d \"...\"; only your ruling answers it, and the manager carries it out", e.Number))
		}
	}
}

func showLanding(w io.Writer, id config.WorkstreamID, landed wire.DeliveryLandResponse) {
	switch landed.Outcome {
	case wire.LandOutcomeLanded:
		fmt.Fprintf(w, "Landed workstream %s: the base branch was fast-forwarded to %s and the workstream is delivered\n", id, landed.Commit)
	case wire.LandOutcomeHeld:
		fmt.Fprintf(w, "The landing of workstream %s is held for now and nothing was pushed; it lands once the hold clears: %s\n", id, landed.Reason)
	case wire.LandOutcomeFellBack:
		fmt.Fprintf(w, "The upstream refused the push of %s, so it did not land. The draft pull request was marked ready for review and workstream %s is delivered: %s\n", landed.Commit, id, landed.Reason)
	case wire.LandOutcomeBaseMoved:
		fmt.Fprintf(w, "The base branch moved, so %s did not land. Workstream %s is rebased onto it and checked and reviewed again, and lands on the new commit by itself under your approval: %s\n", landed.Commit, id, landed.Reason)
	default:
		fmt.Fprintf(w, "The outcome of landing %s for workstream %s is not known yet; the service settles it against the base branch: %s\n", landed.Commit, id, landed.Reason)
	}
}

func recoveryLine(e wire.InboxEntry) string {
	if m := e.Recovery; m != nil {
		return fmt.Sprintf("%s from %s to %s (%s)", m.Subject, m.From, m.Target, m.Origin)
	}
	return e.Question
}

func recoveryAnswer(stream string, e wire.InboxEntry) string {
	if e.Unit != "" {
		return fmt.Sprintf("osmia recover %s %s approves exactly this move; it applies only while the subject is still in the state shown", stream, e.Unit)
	}
	return fmt.Sprintf("osmia recover %s approves exactly this move; it applies only while the subject is still in the state shown", stream)
}

func showCharterProposals(w io.Writer, list wire.CharterProposalsResponse) {
	if len(list.Proposals) == 0 {
		fmt.Fprintln(w, "Charter: no proposed rules are waiting for you")
		return
	}
	fmt.Fprintf(w, "Charter: %d proposed rules waiting; decide one with osmia charter <workstream-id> <question> ratify|decline\n", len(list.Proposals))
	for _, p := range list.Proposals {
		fmt.Fprintln(w)
		showCharterProposal(w, p)
	}
}

func showCharterProposal(w io.Writer, p wire.CharterProposalView) {
	fmt.Fprintf(w, "Question %s of %s, proposed %s: %s\n", p.Question, p.Workstream, p.ProposedAt.Format(time.RFC3339), p.State)
	number := "would be"
	if p.State == trace.CharterChartered {
		number = "is"
	}
	fmt.Fprintf(w, "  Rule: charter#%d %s: %s\n", p.Number, number, p.Rule)
	fmt.Fprintf(w, "  From: %s revision %d\n", p.Ruling, p.RulingRevision)
	lines := strings.Split(strings.TrimRight(p.OwnerResponse, "\n"), "\n")
	fmt.Fprintf(w, "  Your ruling: %s\n", lines[0])
	for _, line := range lines[1:] {
		fmt.Fprintf(w, "    %s\n", line)
	}
	if p.Decision != "" {
		fmt.Fprintf(w, "  Decision: %s%s\n", p.Decision, decidedByJev(p.DecidedBy))
	}
	if p.Note != "" {
		fmt.Fprintf(w, "  Note: %s\n", p.Note)
	}
	if p.Charter > 0 {
		fmt.Fprintf(w, "  Recorded in charter.md revision %d\n", p.Charter)
	}
	if p.Detail != "" {
		fmt.Fprintf(w, "%s\n", p.Detail)
	}
}

func facts(st wire.WorkstreamStatus) string {
	state := "not recorded"
	if st.State != nil {
		state = *st.State
	}
	out := fmt.Sprintf("state=%s open_questions=%d context_mode=%s workspaces=%s", state, st.OpenQuestions, st.ContextMode, st.Workspaces)
	if st.Archived {
		out += " archived=true"
		if st.ArchivedBy != "" {
			out += " archived_by=" + st.ArchivedBy
		}
	}
	return out
}

func progressLine(st wire.WorkstreamStatus) string {
	if st.Progress == nil {
		return ""
	}
	return st.Progress.Summary
}

func attention(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func handInKey() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "cli-" + hex.EncodeToString(b[:]), nil
}

func report(w io.Writer, err error, project bool) int {
	var api *wire.APIError
	if !errors.As(err, &api) {
		fmt.Fprintln(w, "invalid service response or internal failure; check service and client versions")
		return 1
	}
	code, msg := 5, "service operation failed; check service status"
	switch api.Code {
	case wire.NoProject:
		code, msg = 4, "no project is configured; add one with osmia project add"
	case wire.ProjectActive:
		msg = "a project is already active; remove it before adding another"
	case wire.NotFound:
		code, msg = 4, "project not found; check the project ID with status"
	case wire.Malformed:
		code, msg = 4, "request rejected; check client and service API versions"
	case wire.Validation:
		code, msg = 4, "invalid override; check target, role, profile and workstream IDs with status"
	case wire.Conflict:
		msg = "runtime conflict; restore externally edited state or restart the service"
	case wire.Unsupported:
		msg = "operation unavailable; use osmia --help for supported commands"
	case wire.RestartRequired:
		msg = "restart required; stop the service and run osmia serve again"
	case wire.Unavailable:
		code, msg = 3, "cannot reach service; run osmia serve with the same --root and check --socket and permissions"
	}
	if project && api.Code != wire.Unavailable && api.Code != wire.Malformed && api.Message != "" {
		msg = api.Message
	}
	fmt.Fprintf(w, "%s: %s\n", api.Code, msg)
	return code
}

func reportEngine(w io.Writer, err error) int {
	var api *wire.APIError
	if errors.As(err, &api) && api.Message != "" {
		fmt.Fprintln(w, api.Error())
		if api.Code == wire.Unavailable {
			return 3
		}
		return 5
	}
	return report(w, err, true)
}

func showEngine(w io.Writer, s wire.EngineStatus) {
	fmt.Fprintf(w, "Engine: mode=%s address=%s reachable=%t\n", s.Mode, s.Address, s.Reachable)
	if s.DockerHost != "" {
		fmt.Fprintf(w, "Docker host: %s\n", s.DockerHost)
	}
	fmt.Fprintf(w, "Version: %s configured=%s cli=%s mismatch=%t configured_mismatch=%t\n", s.Version, s.ExpectedVersion, s.CLIVersion, s.VersionMismatch, s.ConfiguredVersionMismatch)
	if s.CacheSizeBytes != nil {
		fmt.Fprintf(w, "Cache: %d bytes\n", *s.CacheSizeBytes)
	} else {
		fmt.Fprintln(w, "Cache: unknown")
	}
	if s.ReachabilityError != "" {
		fmt.Fprintln(w, s.ReachabilityError)
	}
}

func showBrief(w io.Writer, stream config.WorkstreamID, review int, b *wire.DeliveryBrief) {
	if b == nil {
		return
	}
	switch b.State {
	case wire.BriefRecorded:
		fmt.Fprintf(w, "Delivery brief for final review %d of %s:\n", review, stream)
		fmt.Fprintf(w, "%s\n", strings.TrimSpace(b.Text))
		if len(b.BeforeYouShip) > 0 {
			fmt.Fprintln(w, "Before you ship:")
			for _, item := range b.BeforeYouShip {
				fmt.Fprintf(w, "  - %s\n", item)
			}
		}
		for _, id := range b.Screenshots {
			fmt.Fprintf(w, "Screenshot: %s\n", wire.ImagePath(stream, id))
		}
	case wire.BriefWaiting:
		fmt.Fprintf(w, "Delivery brief for final review %d of %s: the manager is still writing it.\n", review, stream)
	default:
		fmt.Fprintf(w, "%s (final review %d of %s).\n", wire.NoBriefRecorded, review, stream)
	}
	fmt.Fprintln(w)
}

func showBriefEntry(w io.Writer, b *wire.FeedBrief) {
	fmt.Fprintf(w, "  Delivery brief for final review %d:\n  %s\n", b.Review, strings.TrimSpace(b.Text))
	for _, item := range b.BeforeYouShip {
		fmt.Fprintf(w, "  Before you ship: %s\n", item)
	}
	for _, s := range b.Screenshots {
		if s.Placeholder != "" {
			fmt.Fprintf(w, "  %s\n", s.Placeholder)
		} else {
			fmt.Fprintf(w, "  [image: %s]\n", s.URL)
		}
	}
}

func showFeed(w io.Writer, entries []wire.FeedEntry) {
	for _, e := range entries {
		fmt.Fprintf(w, "%s %s", e.At.Format(time.RFC3339), e.Kind)
		if e.Workstream != "" {
			fmt.Fprintf(w, " [%s]", e.Workstream)
		}
		fmt.Fprintln(w)
		if e.Kind == "image" && e.Image != nil {
			if e.Image.Placeholder != "" {
				fmt.Fprintf(w, "  %s\n", e.Image.Placeholder)
			} else {
				fmt.Fprintf(w, "  [image: %s]\n", e.Image.URL)
			}
		} else if e.Kind == "brief" && e.Brief != nil {
			showBriefEntry(w, e.Brief)
		} else if e.Kind == "transition" && e.Transition != nil {
			t := e.Transition
			from := t.From
			if from == "" {
				from = "none"
			}
			fmt.Fprintf(w, "  %s: %s -> %s%s\n", t.Subject, from, t.To, departedByJev(t.Departed))
		} else if e.Text != "" {
			fmt.Fprintf(w, "  %s\n", e.Text)
		}
	}
}

func readCharter(path string, stdin io.Reader, stderr io.Writer) (string, int) {
	var (
		data []byte
		err  error
	)
	if path == "-" {
		data, err = io.ReadAll(io.LimitReader(stdin, service.MaxHandedBytes+1))
	} else {
		var f *os.File
		if f, err = os.Open(path); err == nil {
			data, err = io.ReadAll(io.LimitReader(f, service.MaxHandedBytes+1))
			f.Close()
		}
	}
	switch {
	case err != nil:
		fmt.Fprintln(stderr, "cannot read the charter")
		return "", 1
	case len(data) > service.MaxHandedBytes:
		fmt.Fprintf(stderr, "the charter is larger than %d bytes; use a smaller charter\n", service.MaxHandedBytes)
		return "", 4
	case !utf8.Valid(data):
		fmt.Fprintln(stderr, "the charter is not UTF-8 text")
		return "", 4
	}
	return string(data), 0
}
