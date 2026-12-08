// Package config reads the service's configuration file. The file holds what
// the owner sets once: where the service listens, how much runs at once, the
// budgets of the stuck policy and how each role runs. Projects are registered
// through the API and stored with the factory's state.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/BurntSushi/toml"
)

// Duration is a Go duration written as a string, such as "45m".
type Duration time.Duration

// UnmarshalText parses a Go duration.
func (d *Duration) UnmarshalText(text []byte) error {
	parsed, err := time.ParseDuration(string(text))
	if err != nil {
		return err
	}
	if parsed < 0 {
		return fmt.Errorf("duration %s is negative", text)
	}
	*d = Duration(parsed)
	return nil
}

// MarshalText writes the duration the way it is read.
func (d Duration) MarshalText() ([]byte, error) { return []byte(time.Duration(d).String()), nil }

// D returns the duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// Config is the loaded configuration file.
type Config struct {
	Listen     Listen             `toml:"listen" json:"listen"`
	Capacity   Capacity           `toml:"capacity" json:"capacity"`
	Budget     Budget             `toml:"budget" json:"budget"`
	Shed       Shed               `toml:"shed" json:"shed"`
	Poll       Poll               `toml:"poll" json:"poll"`
	Profiles   map[string]Profile `toml:"profiles" json:"profiles"`
	Roles      map[string]Role    `toml:"roles" json:"roles"`
	Turns      map[string]Turn    `toml:"turns" json:"turns,omitempty"`
	Dagger     Dagger             `toml:"dagger" json:"dagger"`
	Jev        Jev                `toml:"jev" json:"jev"`
	Hearsay    Hearsay            `toml:"hearsay" json:"hearsay"`
	Notify     Notify             `toml:"notify" json:"notify"`
	Telemetry  Telemetry          `toml:"telemetry" json:"telemetry"`
	Transcribe Transcribe         `toml:"transcribe" json:"transcribe"`
	Kinds      Kinds              `toml:"kinds" json:"kinds"`
}

// Listen is where the service serves its API. Socket is a Unix socket path
// relative to the root. Web is an optional loopback host:port and Tailnet an
// optional tailnet hostname.
type Listen struct {
	Socket  string `toml:"socket" json:"socket"`
	Web     string `toml:"web" json:"web,omitempty"`
	Tailnet string `toml:"tailnet" json:"tailnet,omitempty"`
}

// Capacity bounds what runs at once across every project. Turns is the
// number of agent sessions, Checks the number of check runs and
// PerWorkstream the number of sessions one workstream may hold.
type Capacity struct {
	Turns         int `toml:"turns" json:"turns"`
	Checks        int `toml:"checks" json:"checks"`
	PerWorkstream int `toml:"per_workstream" json:"per_workstream"`
	// LocalSlots is how many sessions the service's own machine runs at
	// once. Unset, it runs up to Turns; 0 runs none there, so every session
	// goes to a connected client.
	LocalSlots *int `toml:"local_slots" json:"local_slots,omitempty"`
}

// Budget holds the limits of the stuck policy. Retries is how many times a
// failed turn or operation runs again, SendBacks how many times a unit
// returns to its builder, StallAfter how long a decision waits on the manager
// before it moves to the owner, and PerWorkstreamUSD the cost a workstream
// may reach; zero is no cost limit.
type Budget struct {
	Retries          int      `toml:"retries" json:"retries"`
	SendBacks        int      `toml:"send_backs" json:"send_backs"`
	StallAfter       Duration `toml:"stall_after" json:"stall_after"`
	PerWorkstreamUSD float64  `toml:"per_workstream_usd" json:"per_workstream_usd,omitempty"`
}

// Shed configures debate: the number of committee members and the cap on
// rounds.
type Shed struct {
	Committee int `toml:"committee" json:"committee"`
	MaxRounds int `toml:"max_rounds" json:"max_rounds"`
}

// Poll holds how often the service looks at what it cannot be told about: a
// pull request's state and checks, and the upstream base branch.
type Poll struct {
	PullRequest Duration `toml:"pull_request" json:"pull_request"`
	Upstream    Duration `toml:"upstream" json:"upstream"`
	// ChecksGrace is how long after a push the service waits for a first
	// check status before it asks what to do.
	ChecksGrace Duration `toml:"checks_grace" json:"checks_grace"`
}

// Profile is a named way to run an agent: the backend program, its model and
// effort, and the profile to fall back to.
type Profile struct {
	Agent    string `toml:"agent" json:"agent"`
	Model    string `toml:"model" json:"model,omitempty"`
	Effort   string `toml:"effort" json:"effort,omitempty"`
	Fallback string `toml:"fallback" json:"fallback,omitempty"`
	// Timeout is how long one session may run. A session that runs past it
	// is stopped and counts as a failed attempt. Unset is
	// DefaultTurnTimeout.
	Timeout Duration `toml:"timeout" json:"timeout,omitempty"`
}

// Role binds a role to a profile, sizes its sandbox and names the skills
// every turn type of the role loads.
type Role struct {
	Profile string   `toml:"profile" json:"profile"`
	CPUs    int      `toml:"cpus" json:"cpus,omitempty"`
	Memory  string   `toml:"memory" json:"memory,omitempty"`
	Skills  []string `toml:"skills" json:"skills,omitempty"`
}

// Turn configures one turn type: the skills it loads beside its role's.
type Turn struct {
	Skills []string `toml:"skills" json:"skills,omitempty"`
}

// Dagger names the engine the service's checks run on. A builder's sandbox is
// given the same engine, with the Dagger CLI release Version, so it can run
// the project's checks while it builds. An empty Engine uses the Dagger CLI's
// own engine for checks and gives builders none.
type Dagger struct {
	Engine  string `toml:"engine" json:"engine,omitempty"`
	Version string `toml:"version" json:"version,omitempty"`
	// DockerHost is the Docker endpoint the service's Dagger CLI finds and
	// manages its engine through. It is passed to every Dagger command as
	// DOCKER_HOST. Empty leaves the service's own environment as it is.
	DockerHost string `toml:"docker_host" json:"docker_host,omitempty"`
}

// Jev configures the decision maker. APIKeyEnv names the variable that
// holds its API key; empty names the provider's default variable. With that
// variable unset, every decision goes to the manager or the owner.
type Jev struct {
	URL            string  `toml:"url" json:"url,omitempty"`
	Model          string  `toml:"model" json:"model,omitempty"`
	APIKeyEnv      string  `toml:"api_key_env" json:"api_key_env,omitempty"`
	Threshold      float64 `toml:"threshold" json:"threshold"`
	OwnerThreshold float64 `toml:"owner_threshold" json:"owner_threshold"`
	// CheckThreshold is the probability a check needs to be selected for a
	// change, and CheckFallbackPicks how many of the likeliest checks run
	// when none reaches it; zero then runs every check.
	CheckThreshold     float64 `toml:"check_threshold" json:"check_threshold"`
	CheckFallbackPicks int     `toml:"check_fallback_picks" json:"check_fallback_picks,omitempty"`
}

// Hearsay configures the optional decision memory. An empty URL turns it off.
// WorkSource is the hooks source the factory's own decisions are posted to
// and OwnerSource the one the owner's decisions are posted to.
type Hearsay struct {
	URL      string `toml:"url" json:"url,omitempty"`
	TokenEnv string `toml:"token_env" json:"token_env,omitempty"`
	// HooksURL is the base URL decisions are posted to, and
	// PublishTokenEnv the variable holding the publisher's token. Empty,
	// they are URL and TokenEnv.
	HooksURL        string `toml:"hooks_url" json:"hooks_url,omitempty"`
	PublishTokenEnv string `toml:"publish_token_env" json:"publish_token_env,omitempty"`
	WorkSource      string `toml:"work_source" json:"work_source,omitempty"`
	OwnerSource     string `toml:"owner_source" json:"owner_source,omitempty"`
	// Principal is the owner's Hearsay principal, and Agent and
	// AgentTokenEnv the agent identity roles read memory with. Without
	// them the service publishes decisions but gives roles no memory tools.
	Principal     string `toml:"principal" json:"principal,omitempty"`
	Agent         string `toml:"agent" json:"agent,omitempty"`
	AgentTokenEnv string `toml:"agent_token_env" json:"agent_token_env,omitempty"`
}

// Telemetry configures the export of history as OpenTelemetry spans. Endpoint
// is an OTLP/HTTP collector's base URL; empty exports nothing.
type Telemetry struct {
	Endpoint string `toml:"endpoint" json:"endpoint,omitempty"`
}

// Kinds holds the settings each workstream kind owns.
type Kinds struct {
	HillClimb HillClimb `toml:"hill-climb" json:"hill-climb"`
}

// HillClimb holds the Hill Climb kind's settings. CalibrationRuns is how many
// times the evaluator is measured to set the baseline, Repeats how many times
// an attempt is measured when its climb spec does not say, and
// MeasurementTimeout how long one run of the evaluator may take.
type HillClimb struct {
	CalibrationRuns    int      `toml:"calibration_runs" json:"calibration_runs"`
	Repeats            int      `toml:"repeats" json:"repeats"`
	MeasurementTimeout Duration `toml:"measurement_timeout" json:"measurement_timeout"`
}

// Transcribe configures dictation: a Whisper-compatible transcription
// endpoint the page's microphone sends recordings to. An empty URL turns it
// off.
type Transcribe struct {
	URL       string `toml:"url" json:"url,omitempty"`
	Model     string `toml:"model" json:"model,omitempty"`
	APIKeyEnv string `toml:"api_key_env" json:"api_key_env,omitempty"`
}

// Notify configures the webhook each new owner decision is posted to.
type Notify struct {
	Webhook string `toml:"webhook" json:"webhook,omitempty"`
}

// DefaultTurnTimeout is how long a session may run on a profile that sets no
// timeout of its own.
const DefaultTurnTimeout = 2 * time.Hour

// Roles lists the roles a configuration may bind.
var Roles = []string{"designer", "manager", "architect", "committee", "builder", "reviewer", "integrator"}

// Agents lists the backends a profile may name.
var Agents = []string{"claude", "codex"}

// Default returns the configuration of a file that sets nothing.
func Default() *Config {
	c := &Config{
		Listen:   Listen{Socket: "osmia.sock"},
		Capacity: Capacity{Turns: 4, Checks: 2, PerWorkstream: 3},
		Budget:   Budget{Retries: 3, SendBacks: 3, StallAfter: Duration(45 * time.Minute)},
		Shed:     Shed{Committee: 2, MaxRounds: 2},
		Poll:     Poll{PullRequest: Duration(10 * time.Minute), Upstream: Duration(6 * time.Hour), ChecksGrace: Duration(2 * time.Minute)},
		Profiles: map[string]Profile{"default": {Agent: "claude", Timeout: Duration(DefaultTurnTimeout)}},
		Roles:    map[string]Role{},
		Jev:      Jev{Threshold: 0.9, OwnerThreshold: 0.9, CheckThreshold: 0.5},
		Kinds:    Kinds{HillClimb: HillClimb{CalibrationRuns: 3, Repeats: 1, MeasurementTimeout: Duration(15 * time.Minute)}},
	}
	for _, role := range Roles {
		c.Roles[role] = Role{Profile: "default"}
	}
	return c
}

// Error is a configuration file that cannot be used: the field at fault and
// why. Its text never holds a value read from the file.
type Error struct {
	Path, Field, Problem string
}

func (e *Error) Error() string {
	if e.Field == "" {
		return fmt.Sprintf("%s: %s", e.Path, e.Problem)
	}
	return fmt.Sprintf("%s: %s %s", e.Path, e.Field, e.Problem)
}

// File is the name of the configuration file inside the root.
const File = "config.toml"

// Locate returns the configuration file a service on root reads: the file in
// the root when there is one, and otherwise osmia/config.toml under the
// user's configuration directory.
func Locate(root string) string {
	path := filepath.Join(root, File)
	if _, err := os.Stat(path); err == nil {
		return path
	}
	if dir, err := os.UserConfigDir(); err == nil {
		return filepath.Join(dir, "osmia", File)
	}
	return path
}

// Load reads the configuration a service on root uses.
func Load(root string) (*Config, error) { return LoadFile(Locate(root)) }

// LoadFile reads a configuration file. A file that does not exist gives the
// defaults. A key the file sets that this build does not read is an error.
func LoadFile(path string) (*Config, error) {
	c := Default()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	md, err := toml.Decode(string(data), c)
	if err != nil {
		return nil, &Error{Path: path, Problem: "is not valid TOML"}
	}
	if unknown := md.Undecoded(); len(unknown) != 0 {
		return nil, &Error{Path: path, Field: unknown[0].String(), Problem: "is not a setting"}
	}
	for _, role := range Roles {
		if _, ok := c.Roles[role]; !ok {
			c.Roles[role] = Role{Profile: "default"}
		}
	}
	return c, c.validate(path)
}

func (c *Config) validate(path string) error {
	fail := func(field, problem string) error { return &Error{path, field, problem} }
	for name, value := range map[string]int{"capacity.turns": c.Capacity.Turns, "capacity.checks": c.Capacity.Checks, "capacity.per_workstream": c.Capacity.PerWorkstream, "shed.committee": c.Shed.Committee} {
		if value < 1 {
			return fail(name, "must be at least 1")
		}
	}
	for name, value := range map[string]int{"budget.retries": c.Budget.Retries, "budget.send_backs": c.Budget.SendBacks, "shed.max_rounds": c.Shed.MaxRounds, "jev.check_fallback_picks": c.Jev.CheckFallbackPicks} {
		if value < 0 {
			return fail(name, "must not be negative")
		}
	}
	climb := c.Kinds.HillClimb
	switch {
	case climb.CalibrationRuns < 2 || climb.CalibrationRuns > 25:
		return fail("kinds.hill-climb.calibration_runs", "must be from 2 to 25")
	case climb.Repeats < 1 || climb.Repeats > 25:
		return fail("kinds.hill-climb.repeats", "must be from 1 to 25")
	case climb.MeasurementTimeout.D() < time.Minute || climb.MeasurementTimeout.D() > 24*time.Hour:
		return fail("kinds.hill-climb.measurement_timeout", "must be from 1m to 24h")
	}
	if c.Budget.PerWorkstreamUSD < 0 {
		return fail("budget.per_workstream_usd", "must not be negative")
	}
	for name, value := range map[string]float64{"jev.threshold": c.Jev.Threshold, "jev.owner_threshold": c.Jev.OwnerThreshold, "jev.check_threshold": c.Jev.CheckThreshold} {
		if value <= 0 || value > 1 {
			return fail(name, "must be above 0 and at most 1")
		}
	}
	if c.Dagger.Engine != "" && c.Dagger.Version == "" {
		return fail("dagger.version", "is required with dagger.engine: a builder's sandbox installs this Dagger CLI release")
	}
	if c.Hearsay.URL != "" && (c.Hearsay.WorkSource == "" || c.Hearsay.OwnerSource == "" || c.Hearsay.TokenEnv == "") {
		return fail("hearsay", "needs token_env, work_source and owner_source with url")
	}
	for name, p := range c.Profiles {
		field := "profiles." + name
		if p.Timeout == 0 {
			p.Timeout = Duration(DefaultTurnTimeout)
			c.Profiles[name] = p
		}
		known := false
		for _, agent := range Agents {
			known = known || p.Agent == agent
		}
		if !known {
			return fail(field+".agent", "must be claude or codex")
		}
		if p.Fallback != "" {
			if _, ok := c.Profiles[p.Fallback]; !ok {
				return fail(field+".fallback", "names no profile")
			}
		}
	}
	for name, r := range c.Roles {
		known := false
		for _, role := range Roles {
			known = known || name == role
		}
		if !known {
			return fail("roles."+name, "is not a role")
		}
		if _, ok := c.Profiles[r.Profile]; !ok {
			return fail("roles."+name+".profile", "names no profile")
		}
		if r.CPUs < 0 {
			return fail("roles."+name+".cpus", "must not be negative")
		}
	}
	return nil
}
