# Configuration

The service reads `config.toml` in its root when the root holds one, and
otherwise `~/.config/osmia/config.toml`. The root defaults to
`~/.local/share/osmia`; every command takes `--root <dir>`. With neither file
the service runs with the defaults below. `osmia config validate --config
<file>` checks a file without starting anything. A key the file sets that the service does
not read is an error, so a typing mistake never passes silently.

Projects are not in the file. Register one with `osmia project add`; it is
stored with the factory's state.

```toml
[listen]
socket = "osmia.sock"      # Unix socket, relative to the root
web = ""                   # optional loopback host:port for the same API and the page
tailnet = ""               # optional hostname to join the tailnet as and serve the same on

[capacity]
turns = 4                  # agent sessions at once, across every project
checks = 2                 # unit check runs at once
per_workstream = 3         # sessions one workstream may hold
# local_slots = 0          # sessions on the service's own machine; unset is up to turns

[budget]
retries = 3                # times a failed turn or operation runs again
send_backs = 3             # times a unit returns to its builder
stall_after = "45m"        # how long a decision waits on the manager
per_workstream_usd = 0     # cost a workstream may reach; 0 is no limit

[shed]
committee = 2              # committee members in a debate round
max_rounds = 2             # debate rounds; 0 skips debate

[poll]
pull_request = "10m"       # how often a pull request and its checks are read
upstream = "6h"            # how often a feature branch is rebased onto upstream
checks_grace = "2m"        # wait for a first check status after a push

[dagger]
builders = false           # give a builder's sandbox the engine checks run on
docker_host = ""           # the service's DOCKER_HOST, so the Dagger
                           # CLI finds and manages its engine there

[profiles.default]
agent = "claude"           # claude or codex
model = ""
effort = ""
fallback = ""              # the profile a turn runs on when this one has no capacity
timeout = "2h"             # how long one session may run; a longer one is stopped and retried

[roles.builder]              # designer, manager, architect, committee, builder, reviewer, integrator
profile = "default"
cpus = 0                   # sandbox size; 0 and "" leave it to sbx
memory = ""
skills = []                # git references every turn type of the role loads

[turns.review-unit]        # any turn type
skills = []                # loaded beside the role's skills

[jev]
url = ""
model = ""
api_key_env = ""           # the variable holding the key; empty is the provider's default.
                           # Jev is off while that variable is unset
threshold = 0.9            # confidence a pick needs to decide
owner_threshold = 0.9      # the same for the owner's own decisions
check_threshold = 0.5      # probability a check needs to be selected for a change
check_fallback_picks = 0   # likeliest checks to run when none reaches it; 0 runs all

[research]
url = ""                   # the Exa API; empty is https://api.exa.ai
api_key_env = ""           # the variable holding the Exa key; empty is EXA_API_KEY.
                           # While it is unset, sessions use their agent's own web tools

[hearsay]
url = ""
token_env = ""             # the factory's own Hearsay token; required with url
source = ""                # the Hearsay source records are posted to and read from

[kinds.hill-climb]
calibration_runs = 3       # evaluator runs that set the baseline, 2 to 25
repeats = 1                # measurements per attempt when the climb spec sets none
measurement_timeout = "15m" # how long one evaluator run may take

[transcribe]
url = ""                   # a Whisper-compatible transcription endpoint; empty turns dictation off
model = ""
api_key_env = ""

[telemetry]
endpoint = ""              # an OTLP/HTTP collector's base URL

[notify]
webhook = ""
```

### Dagger for builders

Unit checks run on the engine the `dagger` CLI on the service's PATH manages:
a container named `dagger-engine-<release>` on the Docker endpoint in
`DOCKER_HOST`, which `dagger.docker_host` sets. Upgrading that CLI moves the
checks to the new release's engine with no configuration change.

With `dagger.builders = true`, each session that implements a unit gets the
same engine. The service starts the engine if it is down and forwards one
loopback port to it for that session, through `docker exec` on the engine's
container, so the service's machine needs a Docker CLI. The sandbox can reach
that port and nothing else of Docker. The sandbox's Dagger CLI is the
service's release; `osmia sandbox build` puts it in the template.

The engine's container is privileged and its cache is shared with the
service's checks, so a builder that has it is trusted with both. `osmia
doctor` reports whether the engine is reachable. A remote client forwards the
engine from its own machine, as [Clients](#clients) describes.

## What each budget does

A failed turn or operation runs again until `retries` is spent. A unit whose
checks fail or whose reviewer has findings returns to its builder until
`send_backs` is spent. Either one then opens a decision for the manager, and a
decision the manager leaves for `stall_after` moves to you
([design](design.md#45-one-stuck-policy)). A unit the manager sends back
from that decision gets one more round: its next send-back opens a decision
whose every option is yours. Sending the unit back yourself gives it its
`send_backs` again.

## Check selection

With Jev on, the service selects the checks a unit's change can affect in
three steps: which top-level collections of checks it can affect at all, how
finely each kept collection's checks need telling apart, and a ranking of the
checks that remain. Every check runs instead when Jev is off, when the
project's checks cannot be listed, when the change or the remaining checks do
not fit one request, when the ranking falls back, and when nothing is
selected and `check_fallback_picks` is 0. A failed breadth or depth step
keeps what the step before it left.

## Capacity limits and fallbacks

When a session cannot run because its provider's usage limit or rate limit
was reached, the turn runs at once on the profile's `fallback`, and on that
profile's own fallback after it. With no fallback left, the turn waits
until the limit lifts and spends no retry.

## Skills

A skill is named by a git reference, `<url>[@<ref>][#<sub/dir>]`. Skills under
`[roles.<role>]` load on every turn type of the role, and skills under
`[turns.<type>]` load on that turn type as well. The turn types are `design`,
`manage`, `draft`, `debate`, `debate-reply`, `draft-revision`,
`debate-revision`, `implement`, `review-unit`, `resolve-conflict`,
`review-conflict`, `review-final`, `climb-evaluator` and `climb-attempt`.

## Environment

| Variable | Use |
| --- | --- |
| `GITHUB_TOKEN` | Opening and updating pull requests and reading their check statuses. Without it nothing is pushed. |
| The variable `jev.api_key_env` names | Jev's API key. |
| The variable `research.api_key_env` names, `EXA_API_KEY` by default | The Exa API key behind `web_search` and `web_read`. Without it the turn types that have web access are granted their agent backend's own web tools. |

## What is on

`GET /v1/health` lists what each part of the factory runs on, under
`components`, and the Projects view of the page shows the same list. A part
the service runs without is `off`.

| Part | Values | Set by |
| --- | --- | --- |
| `sandbox` | `sbx` | Always Docker Sandboxes. |
| `checks` | `dagger` | Always the project's Dagger checks. |
| `delivery` | `github`, `off` | `GITHUB_TOKEN`. |
| `web` | `exa`, `agent` | The Exa key; without it, the agent backend's web tools. |
| `jev` | `on`, `off` | Jev's API key. |
| `memory` | `hearsay`, `off` | `[hearsay]`. |
| `telemetry` | `otlp`, `off` | `telemetry.endpoint`. |
| `dictation` | `on`, `off` | `transcribe.url`. |
| `notify` | `webhook`, `off` | `notify.webhook`. |

## Projects

`osmia project add <name> <owner/repo> <clone>` registers a project, with
`--fork owner/repo` when you deliver through a fork and `--base` for a base
branch other than `main`. The API's `POST /v1/projects` also takes
`delivery` (`"jev"` lets a workstream land on the base branch of a project
without a fork) and `flake_fixes`.

`osmia project list` shows every project with its identifier, repository,
clone and base branch.

`--id` registers the project under an identifier it already has. Hearsay
holds a project's memory under its identifier, so a project registered again
on a fresh root keeps its memory only when it keeps its identifier. Planning
turns read the entity `work:<source>:<project id>`, and Hearsay's configuration
must let the factory's agent read and post to that source.

## Clients

Another machine runs sessions for the service with
`osmia client --server <url> --slots <n>`. The service places a new session
on whichever machine has a free slot and sends a session that resumes a saved
one back to the machine that holds it.

A client needs `sbx`, the sandbox template (`osmia sandbox build`), and the
agent programs with their logins. The service sends the role, profile, skills
and prompt with each session, so none of those are configured on the client.

A client reads one table of its own configuration file, `[dagger]`.
[client.toml](client.toml) is that file, ready to copy to
`~/.config/osmia/config.toml`. The service's `[dagger]` settings do not reach
a client: a client whose file leaves `dagger.builders` false gives its
builders no engine, whatever the service's file says. With it true, the
client needs the Dagger and Docker CLIs, and its builders use the engine on
the client's Docker endpoint, which is a different engine and cache from the
one the service runs unit checks on. `osmia doctor` on the client reports
whether that engine is reachable.

`osmia client` reads the environment it is started in and no environment
file. Start it from a shell or a unit that sets what it needs, such as
`DOCKER_HOST`.
