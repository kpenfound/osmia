package coreadapter

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/agentcore/vcs"
	"github.com/kpenfound/osmia/internal/skills"
)

// Engine hands out the core enforcer that holds turns of one set of execution
// settings to their grants.
type Engine interface {
	Enforcer(ExecutionSettings) (agent.Enforcer, error)
}

// SkillSource is an Engine that prepares skills. SkillDirs are the
// directories its prepared skills live in, which a turn given skills is
// granted read-only.
type SkillSource interface {
	SkillDirs() []string
}

// SkillPreparing is an Engine that returns the prepared directory of each skill
// reference, in the order given. These are the directories a turn given the
// references may read, and they lie inside SkillDirs.
type SkillPreparing interface {
	SkillSource
	PrepareSkills(ctx context.Context, refs []string) ([]string, error)
}

// CoreEngine is the production Engine: every enforcer runs its turns with
// Runner.
type CoreEngine struct{ Runner agent.Runner }

var (
	_ Engine         = CoreEngine{}
	_ SkillSource    = CoreEngine{}
	_ SkillPreparing = CoreEngine{}
)

// SkillDirs are the runner's skill directories, or none when it has no skill
// preparer.
func (e CoreEngine) SkillDirs() []string {
	if e.Runner.Skills == nil {
		return nil
	}
	return e.Runner.SkillMountDirs
}

// PrepareSkills prepares refs with the runner's skill preparer, the one that
// prepares them for a session.
func (e CoreEngine) PrepareSkills(ctx context.Context, refs []string) ([]string, error) {
	if e.Runner.Skills == nil {
		return nil, unsupported("skills", "execution engine prepares no skills")
	}
	return e.Runner.Skills.Prepare(ctx, refs)
}

func (e CoreEngine) Enforcer(settings ExecutionSettings) (agent.Enforcer, error) {
	return NewEnforcer(e.Runner, settings)
}

// NewEnforcer builds the enforcer of a role's resolved execution settings.
// Host images and containers without images are refused. An sbx image is an
// optional agent-specific template. Prepare checks execution availability.
func NewEnforcer(r agent.Runner, settings ExecutionSettings) (agent.Enforcer, error) {
	if err := checkMode(settings); err != nil {
		return nil, err
	}
	switch settings.Mode {
	case agent.SandboxClaude:
		return agent.NewHostClaude(r), nil
	case agent.SandboxContainer:
		return agent.NewContainer(r, settings.Image), nil
	case agent.SandboxSbx:
		return agent.NewSbx(r, settings.Agent, settings.Image), nil
	}
	return agent.NewHostNone(r), nil
}

func checkMode(settings ExecutionSettings) error {
	switch settings.Mode {
	case agent.SandboxNone, agent.SandboxClaude:
		if settings.Image != "" {
			return unsupported("isolation mode", "a host session runs no image")
		}
		return nil
	case agent.SandboxContainer:
		if settings.Image == "" {
			return unsupported("container", "image is required")
		}
		return nil
	case agent.SandboxSbx:
		return nil
	}
	return unsupported("isolation mode", fmt.Sprintf("%q is not none, claude, container or sbx", settings.Mode))
}

// CoreExecutor binds one turn to a service-selected isolation and runs it
// through a core enforcer with grants built from that isolation alone: the
// view as the only mount besides the session's own directory, the service
// environment as the complete allowlist, role-selected native tools and scoped MCP servers, and no VCS. Before the turn runs, the prepared session's policy must
// match those grants and leave every Pinned directory unwritable.
//
// A turn granted Web whose backend or placement cannot hold it to its granted
// tools runs without Web instead of failing: when the engine refuses the grants
// as unsupported or not granted, or prepares a session whose policy matches the
// grants only once its web tools are set aside, that session is released unrun
// and the turn is prepared once more without Web. The reduced session must match
// the reduced grants exactly, the turn is told it has no web tools, and a turn
// whose session has run is never retried.
// The prepared turn's BeforeStart callback refreshes service authority after
// preparation and capability fallback, immediately before session invocation.
type CoreExecutor struct {
	Required Isolation
	Runner   Engine
	// Pinned are the directories of the revisions the view was made from.
	Pinned []string
}

func (e CoreExecutor) Check(ctx context.Context, iso Isolation, settings ExecutionSettings) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !reflect.DeepEqual(iso, e.Required) {
		return unsupported("isolation", "turn differs from service grant")
	}
	if e.Runner == nil {
		return unsupported("execution engine", "no core runner supplied")
	}
	if err := checkMode(settings); err != nil {
		return err
	}
	if len(settings.Mounts) != 0 || len(settings.Domains) != 0 {
		return unsupported("execution overrides", "extra mounts and network domains are not granted")
	}
	if err := checkDagger(iso, settings); err != nil {
		return err
	}
	for _, ref := range settings.Skills {
		if _, err := skills.Parse(ref); err != nil {
			return unsupported("skills", err.Error())
		}
	}
	if !iso.DenyVCS || !iso.DenyInheritedEnvironment || !iso.DenyDeliveryCredentials {
		return unsupported("isolation", "mandatory denials are missing")
	}
	if len(iso.Credentials) != 0 {
		return unsupported("credentials", "unresolved references are not permitted")
	}
	if iso.Workspace.Access != ReadOnly && iso.Workspace.Access != ReadWrite {
		return unsupported("workspace", "invalid access")
	}
	if iso.Workspace.Access == ReadOnly && (iso.Capabilities.WriteFiles || iso.Capabilities.Execute || iso.Capabilities.Network) {
		return unsupported("read-only role", "write, execute and fetch are forbidden; only web search is permitted")
	}
	if iso.Workspace.Access == ReadWrite && !iso.Capabilities.WriteFiles {
		return unsupported("workspace", "writable mount requires a file-write grant")
	}
	if err := turnEnvironment(iso.Environment, settings); err != nil {
		return err
	}
	if settings.DaggerAgent != nil {
		if err := e.checkDaggerAgent(settings); err != nil {
			return err
		}
	}
	return validateFileTree(iso.Workspace.Directory, settings.RunsDagger())
}

var environmentName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func turnEnvironment(env map[string]string, settings ExecutionSettings) error {
	public := maps.Clone(env)
	if settings.DaggerCloudTokenEnv != "" {
		if public[DaggerEngineEnvironment] != "cloud" || public[DaggerCloudTokenEnvironment] == "" {
			return unsupported("environment", "a Dagger Cloud turn needs DAGGER_ENGINE=cloud and its token")
		}
		if strings.ContainsRune(public[DaggerCloudTokenEnvironment], 0) {
			return unsupported("environment", "NUL value")
		}
		delete(public, DaggerEngineEnvironment)
		delete(public, DaggerCloudTokenEnvironment)
	}
	return PublicEnvironment(public)
}

func checkDagger(iso Isolation, settings ExecutionSettings) error {
	if settings.DaggerCloudTokenEnv != "" {
		switch {
		case settings.Dagger != nil:
			return unsupported("dagger", "a turn runs on a host engine or on Dagger Cloud, not both")
		case settings.Mode != agent.SandboxSbx:
			return unsupported("dagger", "only an sbx sandbox runs Dagger")
		case !iso.Capabilities.Execute:
			return unsupported("dagger", "Dagger requires an execution grant")
		case !environmentName.MatchString(settings.DaggerCloudTokenEnv):
			return unsupported("dagger", "the Dagger Cloud token must be named by an environment variable")
		}
		return nil
	}
	d := settings.Dagger
	if d == nil {
		return nil
	}
	if settings.Mode != agent.SandboxSbx {
		return unsupported("dagger", "only an sbx sandbox is given the Dagger engine")
	}
	if !iso.Capabilities.Execute {
		return unsupported("dagger", "the Dagger engine requires an execution grant")
	}
	if err := agent.CheckDaggerEngine(d.Engine); err != nil {
		return unsupported("dagger", err.Error())
	}
	if err := agent.CheckDaggerVersion(d.Version); err != nil {
		return unsupported("dagger", err.Error())
	}
	return nil
}

// PublicEnvironment admits only literal public locale settings and a service-
// generated scoped MCP token. It never reads or expands process environment.
func PublicEnvironment(env map[string]string) error {
	for key, value := range env {
		if strings.ContainsRune(value, 0) {
			return unsupported("environment", "NUL value")
		}
		switch key {
		case "LANG", "LC_ALL", "TZ", TokenEnvironment:
		default:
			return unsupported("environment", "variable is not on the service allowlist")
		}
	}
	return nil
}

func validateFileTree(dir string, repository bool) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return unsupported("workspace", "requires a canonical absolute directory")
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if resolved != dir {
		return unsupported("workspace", "symlinked workspace root")
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return unsupported("workspace", "not a directory")
	}
	root := filepath.Join(dir, ".git")
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dir {
			return nil
		}
		if repository && (path == root || strings.HasPrefix(path, root+string(filepath.Separator))) {
			if path == root && !entry.IsDir() {
				return unsupported("workspace", "the view's repository is not a directory")
			}
			if !entry.IsDir() && !entry.Type().IsRegular() {
				return unsupported("workspace", "symlinks and special files are not permitted")
			}
			return nil
		}
		switch strings.ToLower(entry.Name()) {
		case ".git", ".jj", ".hg", ".svn":
			return unsupported("workspace", "VCS metadata is not permitted")
		}
		if !entry.IsDir() && !entry.Type().IsRegular() {
			return unsupported("workspace", "symlinks and special files are not permitted")
		}
		return nil
	})
}

func (e CoreExecutor) Run(ctx context.Context, req agent.Request, settings ExecutionSettings) (result *agent.Result, err error) {
	if err := e.Check(ctx, e.Required, settings); err != nil {
		return nil, err
	}
	iso := e.Required
	if req.SessionDir == "" {
		return nil, unsupported("execution request", "session directory is required")
	}
	if settings.DaggerAgent != nil {
		result, err := e.runDaggerAgent(ctx, req, *settings.DaggerAgent)
		return result, refusal(err)
	}
	var skillDirs []string
	if len(req.Profile.Skills) != 0 {
		if source, ok := e.Runner.(SkillSource); ok {
			skillDirs = source.SkillDirs()
		}
		if len(skillDirs) == 0 {
			return nil, unsupported("skills", "execution engine prepares no skills")
		}
		for _, dir := range skillDirs {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, err
			}
		}
	}
	grants, err := coreGrants(iso, req.SessionDir, settings, req.Profile.Agent, req.Profile.MCP, skillDirs)
	if err != nil {
		return nil, err
	}
	engine := e.Runner
	if req.Workspace == nil || req.Workspace.Directory() != iso.Workspace.Directory || req.Workspace.VCS() != nil ||
		len(req.VCSEnv) != 0 || len(req.VCSContainerEnv) != 0 || len(req.VCSContainerPath) != 0 || len(req.ContainerEnv) != 0 || !slices.Equal(req.Profile.Skills, turnSkills(settings, req.Profile.Agent)) || req.Profile.ContainerUseEnvironment != "" || !reflect.DeepEqual(req.Profile.Dagger, settings.Dagger) || req.HostMCP != nil ||
		len(req.Profile.SandboxDomains) != 0 || req.Profile.Sandbox != settings.Mode || req.Profile.SandboxImage != settings.Image || req.Profile.SandboxCPUs != settings.CPUs || req.Profile.SandboxMemory != settings.Memory ||
		!maps.Equal(req.Env, iso.Environment) || !slices.Equal(req.Profile.AllowedTools, allowedTools(req.Profile.Agent, slices.Collect(maps.Keys(req.Profile.MCP)), iso.Capabilities.Tools, len(req.Profile.Skills) != 0)) ||
		(req.Grants != nil && !reflect.DeepEqual(*req.Grants, grants)) {
		return nil, unsupported("execution request", "request widens the service boundary")
	}
	for _, endpoint := range req.Profile.MCP {
		parsed, parseErr := url.Parse(endpoint.URL)
		if parseErr != nil || parsed.Host == "" || parsed.User != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || endpoint.Type != "http" || endpoint.Command != "" || len(endpoint.Args) != 0 || len(endpoint.Env) != 0 || len(endpoint.EnvVars) != 0 || len(endpoint.Headers) != 0 || endpoint.BearerTokenEnv != TokenEnvironment || req.Env[TokenEnvironment] == "" {
			return nil, unsupported("MCP", "only service-authenticated HTTP endpoints are permitted")
		}
	}
	if err = os.MkdirAll(req.SessionDir, 0o700); err != nil {
		return nil, err
	}
	if iso.Workspace.Access == ReadOnly {
		scratch := filepath.Join(grants.Mounts[1].Path, scratchDirectory)
		if err = os.Mkdir(scratch, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		req.Workspace = vcs.Directory(scratch)
		req.Prompt = viewLocation(iso.Workspace.Directory) + "\n\n" + req.Prompt
	}
	settings.Agent = req.Profile.Agent
	if settings.Agent == "" {
		settings.Agent = agent.AgentClaude
	}
	full := attempt{iso, grants}
	var reduced *attempt
	if iso.Capabilities.Web {
		reducedIso := iso
		reducedIso.Capabilities.Web = false
		reducedGrants, grantErr := coreGrants(reducedIso, req.SessionDir, settings, req.Profile.Agent, req.Profile.MCP, skillDirs)
		if grantErr != nil {
			return nil, grantErr
		}
		reduced = &attempt{reducedIso, reducedGrants}
	}
	session, fallback, err := e.prepare(ctx, engine, full, reduced, settings)
	if fallback {
		full = *reduced
		req.Prompt = WebUnavailable + "\n\n" + req.Prompt
		session, _, err = e.prepare(ctx, engine, full, nil, settings)
	}
	if err != nil {
		return nil, err
	}
	req.Grants = &full.grants
	defer func() { err = errors.Join(err, session.Release(context.WithoutCancel(ctx))) }()
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if err = refreshStart(ctx); err != nil {
		return nil, err
	}
	result, err = session.Run(ctx, req)
	return result, refusal(err)
}

func refusal(err error) error {
	for _, refused := range []error{agent.ErrUnsupported, agent.ErrNotGranted, agent.ErrNoGrants, agent.ErrPolicyChanged} {
		if errors.Is(err, refused) {
			return fmt.Errorf("%w: %w", ErrUnsupported, err)
		}
	}
	return err
}

const WebUnavailable = "Web search and page fetching are not available on this turn: the execution environment could not keep it to its granted tools with them. Work without them, and cite no URL you did not read."

type attempt struct {
	iso    Isolation
	grants agent.Grants
}

func (e CoreExecutor) prepare(ctx context.Context, engine Engine, att attempt, reduced *attempt, settings ExecutionSettings) (session agent.Session, fallback bool, err error) {
	web := reduced != nil
	enforcer, err := engine.Enforcer(settings)
	if err != nil {
		return nil, web && agentRefusal(err), refusal(err)
	}
	session, err = enforcer.Prepare(ctx, att.grants)
	if err != nil {
		return nil, web && agentRefusal(err), refusal(err)
	}
	policy := session.Policy()
	if err = checkPolicy(policy, att.iso, settings, att.grants, e.Pinned); err != nil {
		if web {
			policy.Tools = withoutWebTools(policy.Tools, settings.Agent)
			fallback = checkPolicy(policy, reduced.iso, settings, reduced.grants, e.Pinned) == nil
		}
		if releaseErr := session.Release(context.WithoutCancel(ctx)); releaseErr != nil {
			return nil, false, errors.Join(err, releaseErr)
		}
		return nil, fallback, err
	}
	return session, false, nil
}

func agentRefusal(err error) bool {
	return errors.Is(err, agent.ErrUnsupported) || errors.Is(err, agent.ErrNotGranted)
}

func withoutWebTools(tools []string, backend string) []string {
	if tools == nil {
		return nil
	}
	web := webTools(backend)
	return slices.DeleteFunc(slices.Clone(tools), func(name string) bool { return slices.Contains(web, name) })
}

const scratchDirectory = "work"

func viewLocation(view string) string {
	return fmt.Sprintf("Your view is the read-only directory %s. The paths your instructions name are relative to it. You start in a separate, empty scratch directory.", view)
}

func coreGrants(iso Isolation, sessionDir string, settings ExecutionSettings, backend string, servers map[string]agent.MCPEntry, skillDirs []string) (agent.Grants, error) {
	mode := settings.Mode
	access := agent.ReadOnly
	if iso.Workspace.Access == ReadWrite {
		access = agent.ReadWrite
	}
	session, err := filepath.Abs(sessionDir)
	if err != nil {
		return agent.Grants{}, err
	}
	grants := agent.Grants{
		Env:    slices.Sorted(maps.Keys(iso.Environment)),
		Tools:  nativeTools(backend, iso.Capabilities, len(skillDirs) != 0),
		Mounts: []agent.Mount{{Path: iso.Workspace.Directory, Access: access}, {Path: session, Access: agent.ReadOnly}},
	}
	if access == agent.ReadOnly {
		grants.Mounts = append(grants.Mounts, agent.Mount{Path: filepath.Join(session, scratchDirectory), Access: agent.ReadWrite})
	}
	for _, dir := range skillDirs {
		dir, err := filepath.Abs(dir)
		if err != nil {
			return agent.Grants{}, err
		}
		grants.Mounts = append(grants.Mounts, agent.Mount{Path: dir, Access: agent.ReadOnly})
	}
	if settings.Dagger != nil {
		grants.DaggerEngine = settings.Dagger.Engine
	}
	if settings.RunsDagger() {
		grants.Mounts[0].EmptyRepository = true
	}
	for _, server := range slices.Sorted(maps.Keys(servers)) {
		grants.Tools = append(grants.Tools, "mcp__"+server)
		if mode == agent.SandboxSbx {
			endpoint, err := url.Parse(servers[server].URL)
			if err != nil {
				return agent.Grants{}, unsupported("MCP", "invalid sandbox endpoint")
			}
			host := endpoint.Hostname()
			ip := net.ParseIP(host)
			port, err := strconv.Atoi(endpoint.Port())
			if (host != ContainerHost && host != "localhost" && (ip == nil || !ip.IsLoopback())) || err != nil || port < 1 || port > 65535 {
				return agent.Grants{}, unsupported("MCP", "sandbox endpoint requires a host loopback address and explicit port")
			}
			grants.HostServers = append(grants.HostServers, agent.HostServer{Name: server, Port: port})
		}
	}
	return grants, nil
}

func checkPolicy(p agent.Policy, iso Isolation, settings ExecutionSettings, grants agent.Grants, pinned []string) error {
	if p.DaggerEngine != grants.DaggerEngine || !slices.Equal(p.HostServers, grants.HostServers) {
		return unsupported("session policy", "host services differ from the grants")
	}
	if settings.Mode == agent.SandboxSbx && p.Agent != settings.Agent {
		return unsupported("session policy", "sandbox agent differs from the resolved backend")
	}
	if p.Sandbox != settings.Mode || p.Image != settings.Image {
		return unsupported("session policy", fmt.Sprintf("sandbox %q with image %q differs from the role's", p.Sandbox, p.Image))
	}
	view := iso.Workspace.Directory
	if !p.Reads(view) || p.Writes(view) != (iso.Workspace.Access == ReadWrite) {
		return unsupported("session policy", "view access differs from the grant")
	}
	for _, mount := range grants.Mounts {
		if !p.Reads(mount.Path) || p.Writes(mount.Path) != (mount.Access == agent.ReadWrite) {
			return unsupported("session policy", "mount access differs from the grant")
		}
	}
	for _, dir := range pinned {
		if p.Writes(dir) {
			return unsupported("session policy", "pinned revision "+dir+" is writable")
		}
	}
	if p.VCS {
		return unsupported("session policy", "VCS is granted")
	}
	for _, name := range agent.VCSExecutables {
		if !slices.Contains(p.DeniedExecutables, name) {
			return unsupported("session policy", "VCS executable "+name+" is not denied")
		}
	}
	if p.Tools == nil || !slices.Equal(p.Tools, nativeTools(settings.Agent, iso.Capabilities, len(turnSkills(settings, settings.Agent)) != 0)) {
		return unsupported("session policy", "built-in tools differ from the role grant")
	}
	var servers []string
	for _, tool := range grants.Tools {
		if server, ok := strings.CutPrefix(tool, "mcp__"); ok {
			servers = append(servers, server)
		}
	}
	if !slices.Equal(p.MCPServers, servers) {
		return unsupported("session policy", "MCP servers differ from the granted ones")
	}
	return nil
}

// CheckResume asks the execution engine whether the saved session is available
// and compatible. It reads no transcript and launches nothing. An engine without
// this capability selects owned-log replay.
func (e CoreExecutor) CheckResume(ctx context.Context, previous, next Profile, session BackendSession) error {
	if previous.Backend == agent.AgentDagger || next.Backend == agent.AgentDagger {
		return unsupported("resume", "Dagger turns replay service-owned history")
	}
	checker, ok := e.Runner.(ResumeChecker)
	if !ok {
		return unsupported("resume", "execution engine cannot verify saved session compatibility and availability")
	}
	return checker.CheckResume(ctx, previous, next, session)
}
