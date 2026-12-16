# Configuration

The service reads `config.toml` in its root when the root holds one, and
otherwise `~/.config/osmia/config.toml`. The root defaults to
`~/.local/share/osmia`; every command takes `--root <dir>`. With neither file
the service runs with the defaults below. `osmia config validate --config
<file>` checks a file without starting anything. A key the file sets that the service does
not read is an error, so a typing mistake never passes silently.

Projects are not in the file. Register one with `osmia project add`. The
factory stores the project, its checks, CI and telemetry mapping with its
state ([Projects](#projects)).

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
min_active_workgroups = 0  # workgroups kept active by starting ready designs from the queue; 0 starts none

[budget]
retries = 3                # times a failed turn or operation runs again
send_backs = 3             # times a unit returns to its builder
stall_after = "45m"        # how long a decision waits on the manager
reviews = 2                # reviews a unit gets; it lands after the last with its findings open
per_workstream_usd = 60    # what a planned workstream may cost before you are asked; 0 is no limit
per_workstream_hours = 8   # how long its sessions and operations may run before you are asked; 0 is no limit
direct_usd = 20            # the same for work built straight from its brief
direct_hours = 2

[shed]
committee = 2              # committee members in a debate round
max_rounds = 2             # debate rounds; 0 skips debate

[poll]
pull_request = "10m"       # how often a pull request and its checks are read
upstream = "6h"            # how often a feature branch is rebased onto upstream
checks_grace = "2m"        # wait for a first check status after a push

[sandbox]
provider = "confined"      # what this machine's sessions run in: confined, sbx or none
read = []                  # confined: further paths a session may read, such as toolchains
write = []                 # confined: further paths a session may write, such as caches
env = []                   # confined and none: further variables a session is started with

[dagger]
builders = false           # give a builder's sbx sandbox the engine Dagger checks run on
docker_host = ""           # the service's DOCKER_HOST, so the Dagger
                           # CLI finds and manages its engine there

[profiles.default]
agent = "claude"           # claude or codex
model = ""
effort = ""
fallback = ""              # the profile a turn runs on when this one has no capacity
timeout = "2h"             # how long one session may run; a longer one is stopped and retried

[roles.builder]              # advocate, designer, manager, architect, committee, builder, reviewer, integrator
profile = "default"
cpus = 0                   # size of an sbx sandbox; 0 and "" leave it to sbx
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
provider = "agent"         # where sessions get the web: agent, their own web tools,
                           # or exa, the service's search and page reader
url = ""                   # exa: the Exa API; empty is https://api.exa.ai
api_key_env = ""           # exa: the variable holding the key; empty is EXA_API_KEY.
                           # The service does not start while that variable is unset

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

## Reading application spans

To let initiatives read application spans, configure the ClickHouse HTTP
endpoint and [map each project](#projects) to its `service.name` values.
This optional section is independent of `[telemetry]`, which exports
Osmia's history.

```toml
[telemetry_read]
url = "http://127.0.0.1:8123"
database_env = "CLICKHOUSE_DATABASE"
user = "osmia_reader"
password_env = "CLICKHOUSE_READER_PASSWORD"
```

Set `CLICKHOUSE_DATABASE` to the database that holds the OpenTelemetry
Collector's `otel_traces` table and `CLICKHOUSE_READER_PASSWORD` to the
reader's password in the environment of `osmia serve`. The password variable
must be separate from the database variable and must not appear in
`sandbox.env`. The service reads both variables at query time. Give the user
`SELECT` on that table.
The service sends read-only queries and puts the credentials in HTTP
headers. Use HTTPS for a remote server.

Without the section, either variable or a project mapping, the service
reports telemetry as unavailable without contacting ClickHouse.

## Sandbox

`sandbox.provider` chooses what holds the sessions that run on this machine.
Each machine reads its own: the service's file decides for the service's
machine and a client's file for that client.

| Provider | A session can | Needs |
| --- | --- | --- |
| `confined`, the default | Read and write its view, read its skills, read and write the agent's own files (`~/.claude` and `~/.claude.json` for Claude, `~/.codex` for Codex) and the paths `read` and `write` add, read the system's own directories, and use the network. It can run no version control executable. | Linux 6.2 or later with Landlock, or macOS. The agent programs installed and logged in for the service's user. |
| `sbx` | Reach its view and its skills inside a Docker Sandbox, and the network through the sandbox's proxy, which holds the agent's login. | `sbx`, signed in, and the template `osmia sandbox build` saves. |
| `none` | Do anything the service's user can: read every file, use Git and its credentials, use the network. | Nothing. |

The service refuses to start on a machine that cannot provide the sandbox its
file names, and says why. It never falls back to another sandbox. `osmia
doctor` runs the same check.

A confined session reaches the system's own directories and nothing of the
home directory beyond the agent's files. A builder that runs a project's
tests needs the project's toolchain, so list what lives outside the system
directories:

```toml
[sandbox]
read = ["/usr/local/go", "~/.nvm"]
write = ["~/go/pkg/mod", "~/.cache/go-build"]
env = ["GOPATH"]
```

The same goes for an agent program that is installed outside the system
directories and loads more than its own executable, such as one that runs on a
Node.js under the home directory: add what it loads to `read`.

A path that starts with `~/` is under the home directory. A listed path the
machine does not have fails the start. Each session gets a temporary directory
of its own in `TMPDIR`.

A session's environment is built from names. Under `confined` and `none` it
holds `PATH`, `HOME`, the agent's own credential variables when they are set,
and the variables `env` lists. Under `confined`, a file whose `env` lists a
version control variable such as `GITHUB_TOKEN` is refused at the start.

`none` is for a machine where the agents are already trusted with everything
on it. Nothing selects it for you. While any machine runs it, the page shows
"No sandbox" in its top bar, the Running panel names the machine, and `GET
/v1/health` reports `sandbox` as `none`.

### Dagger for builders

A project whose checks are `dagger` is checked on the engine the `dagger` CLI on the service's PATH manages:
a container named `dagger-engine-<release>` on the Docker endpoint in
`DOCKER_HOST`, which `dagger.docker_host` sets. Upgrading that CLI moves the
checks to the new release's engine with no configuration change.

With `dagger.builders = true`, which needs `sandbox.provider = "sbx"`, each
session that implements a unit gets the same engine. The service starts the engine if it is down and forwards one
loopback port to it for that session, through `docker exec` on the engine's
container, so the service's machine needs a Docker CLI. The sandbox can reach
that port and nothing else of Docker. The sandbox's Dagger CLI is the
service's release; `osmia sandbox build` puts it in the template.

The engine's container is privileged and its cache is shared with the
service's checks, so a builder that has it is trusted with both. `osmia
doctor` reports whether the engine is reachable. A remote client forwards the
engine from its own machine, as [Clients](#clients) describes.

## What each budget does

A unit gets `reviews` reviews: a full one, and a follow-up after each
send-back. After the last it lands whatever the verdict, with that review's
findings recorded as open for the final reviewer, or for you at delivery on
work built straight from its brief.

A workstream's sessions and operations may run for `per_workstream_hours` and
it may cost `per_workstream_usd`, or `direct_hours` and `direct_usd` when it is
built straight from its brief. The limits are taken when building starts. The
hours are run time from then: each session and each operation of the service,
such as a check run, adds how long it ran, so two sessions that run for an
hour at once add two hours. Time the workstream waits, for a slot, for an
answer or for a pull request's checks, adds nothing. Reaching either holds the work and asks
you to raise the budget, pause or abandon. A raise is dollars, hours or both:
`40`, `6h`, or `40 6h`.

The workstream cost and dollar budget include the amounts Claude reports and
estimates for Codex sessions. When a turn succeeds or exhausts its retries,
Osmia counts each session once, including retries and fallbacks.

Codex estimates are not invoiced spend. The Osmia binary running the session
uses the OpenAI rates in Catwalk's embedded catalog. Agentcore matches the
exact model ID Codex returns, using the
profile model only if Codex omits it. It prices uncached input, cache reads
and output (including reasoning). If the model, any rate or usage is missing,
the session runs without adding a cost. Osmia keeps any reported tokens.

Osmia never fetches prices at runtime. Rates can lag behind provider prices.
To refresh them, update the `charm.land/catwalk/v3` dependency, rebuild Osmia
and redeploy the service and every fleet client that runs sessions.

A failed turn or operation runs again until `retries` is spent. A unit whose
checks fail or whose reviewer has findings returns to its builder until
`send_backs` is spent. Either one then opens a decision for the manager, and a
decision the manager leaves for `stall_after` moves to you
([design](design.md#45-one-stuck-policy)). A unit the manager sends back
from that decision gets one more round: its next send-back opens a decision
whose every option is yours. Sending the unit back yourself gives it its
`send_backs` again.

## Check selection

Selection belongs to the `dagger` check runner. With Jev on, the service
selects the checks a unit's change can affect in three steps: which top-level collections of checks it can affect at all, how
finely each kept collection's checks need telling apart, and a ranking of the
checks that remain. Every check runs instead when Jev is off, when the
project's checks cannot be listed, when the change or the remaining checks do
not fit one request, when the ranking falls back, and when nothing is
selected and `check_fallback_picks` is 0. A failed breadth or depth step
keeps what the step before it left.

## Keeping workgroups active

`capacity.min_active_workgroups` is how many workgroups the service keeps
active by itself. A workgroup is active while any of its workstreams is in a
state before `delivered`, including one held by its budget or waiting on a
decision, and one sent back from `delivered` to an earlier state. It counts
once however many projects it spans. Whenever the factory is not paused and
fewer workgroups than this are active, the service starts the first `ready`
design in the factory queue, as if you had started it from the brief revision
it holds. It passes over proposals, which keep their places, and starts one
design at a time until the minimum is active or no ready design is left. It
also does this when the service starts and when the factory resumes.

If the first ready design cannot start, for example because one of its
projects was unregistered after it was queued, the service starts nothing
behind it and it keeps its place. You get a `queue-blocked` decision that names
the design and the reason. Its one option pauses the factory and leaves the
design where it is. You need not answer it: it is withdrawn once the design
starts, leaves the queue or can start again, and the queue view lets you
redesign it, move another ready design in front of it or start it yourself.

The default, 0, starts nothing by itself. A negative value is refused. The
setting limits nothing that runs: you can start any ready design yourself
however many workgroups are active.

## Capacity limits and fallbacks

When a session cannot run because its provider's usage limit or rate limit
was reached, the turn runs at once on the profile's `fallback`, and on that
profile's own fallback after it. With no fallback left, the turn waits
until the limit lifts and spends no retry.

## Skills

A skill is named by a git reference, `<url>[@<ref>][#<sub/dir>]`. Skills under
`[roles.<role>]` load on every turn type of the role, and skills under
`[turns.<type>]` load on that turn type as well. For example, an advocate loads
skills from `[roles.advocate]` and `[turns.initiative]`.
The turn types are `initiative`, `design`,
`manage`, `draft`, `debate`, `debate-reply`, `draft-revision`,
`debate-revision`, `implement`, `check-unit`, `review-unit`, `resolve-conflict`,
`review-conflict`, `review-final`, `climb-evaluator` and `climb-attempt`.

## Environment

| Variable | Use |
| --- | --- |
| `GITHUB_TOKEN` | Git uses this token over HTTPS. Grant read access to each upstream and fork, including private repositories, and push access to the fork when set or to the upstream otherwise. The service also needs to open and update pull requests and read check statuses. Without a token, public fetches can still work and nothing is pushed. |
| The variable `jev.api_key_env` names | Jev's API key. |
| The variable `research.api_key_env` names, `EXA_API_KEY` by default | The Exa API key behind `web_search` and `web_read`, read when `research.provider` is `exa`. |
| The variable `telemetry_read.database_env` names | ClickHouse database for application spans. |
| The variable `telemetry_read.password_env` names | Password for `telemetry_read.user`. Keep it out of `sandbox.env`. |

Osmia creates a bare repository for each project at
`<root>/repositories/<project ID>.git` and keeps its worktrees under
`<root>/workspaces/<project ID>/`. It manages the remotes and passes the
token to Git per command. Git fails without prompting if access is denied.

Managed fetches, remote branch lookups and pushes use HTTPS and ignore
system and global Git configuration, including URL rewrites, proxy settings
and custom CA paths. The service host must be able to reach GitHub with
its default network and certificate settings. Osmia removes `insteadOf`
and `pushInsteadOf` rules from the managed repository's own Git config
when it reconciles remotes. It leaves the service user's files alone.

Configure `user.name`, `user.email` and `user.signingKey` in the service
user's Git configuration. Set `gpg.format` to match the key (for example,
`ssh` for an SSH key). The signing program must be able to use the key
without a prompt. Delivery signs each commit with these settings.

### Automatic storage upgrade

At startup Osmia upgrades projects registered with a checkout in place.
No configuration change or new registration is needed. It copies the
project's Git state, including unpublished work, staged edits, interrupted
replays and signing records. It preserves the checkout's effective Git
identity and signing settings where they differ from the service user's.
This includes separate author and committer names and email addresses.
Delivery uses the Git user name and email for sign-off. Keep the signing
key and program available to the service.

See **Projects**, `osmia project list` or the project’s `data.storage` on
`GET /v1/board`. The `state` field has three values.

| State | What to do |
| --- | --- |
| `upgrading` | Leave the checkout in place. Osmia holds work that uses the repository until verification finishes. Other projects keep running. |
| `needs_repair` | Follow `decision` to the inbox for the path and repair. Restore the checkout there, including its Git metadata and any missing workspaces under `<root>/workspaces/<project ID>`. If Osmia cannot verify ownership of a branch and it is yours, rename or remove it in the checkout. You can abandon a named workstream you no longer need. Choose **Retry upgrade** or run `osmia answer <decision> retry`. Startup also retries unfinished upgrades. |
| `managed` | The project uses Osmia's storage. After an upgrade, `message` says the old checkout is no longer used and may be removed. Personal branches and edits stay in the old checkout. |

## What is on

`GET /v1/health` lists what each part of the factory runs on, under
`components`, and the Projects view of the page shows the same list. A part
the service runs without is `off`.

| Part | Values | Set by |
| --- | --- | --- |
| `sandbox` | `confined`, `sbx`, `none` | `sandbox.provider` of the service's machine. `GET /v1/clients` gives each connected client's. |
| `checks` | `agent`, `dagger`, or both | Each project's `checks`. With no project, what a new one gets. |
| `ci` | `dagger-cloud`, `off` | Each project's `ci`. `off` when no project names one. |
| `delivery` | `github`, `off` | `GITHUB_TOKEN`. |
| `web` | `agent`, `exa` | `research.provider`. |
| `jev` | `on`, `off` | Jev's API key. |
| `memory` | `hearsay`, `off` | `[hearsay]`. |
| `telemetry` | `otlp`, `off` | `telemetry.endpoint`. |
| `dictation` | `on`, `off` | `transcribe.url`. |
| `notify` | `webhook`, `off` | `notify.webhook`. |

## Projects

`osmia project add <name> <owner/repo>` registers a GitHub repository.
Add `--fork owner/repo` when you deliver through a fork and `--base` for a
base branch other than `main`. The Projects view also defaults to `main`.

`POST /v1/projects` requires `name`, `upstream` and `base_branch`. Use
`owner/repository` names for `upstream` and the optional `fork`. Set
`delivery` to `"jev"` to let a workstream land on the base branch of a
project without a fork.

Each project chooses its checks and CI:

| Setting | Values | Meaning |
| --- | --- | --- |
| `checks` | `agent`, the default | An agent session runs the project's own tests on each unit's candidate and reports the commands it ran with their exit codes. The service takes the report as the check result and marks it as an agent's. It needs nothing installed beyond what the project's tests need. |
| | `dagger` | The service runs the project's Dagger checks itself and reads their exit status. The project needs a Dagger module whose `dagger check` passes at the root of the repository, and the service's machine needs the `dagger` CLI. |
| `ci` | `none`, the default | Nothing is waited on after the push: the final review starts at once and is told that nothing checked the pushed commit. |
| | `dagger-cloud` | The final review waits for the statuses Dagger Cloud posts on the pushed commit. When none arrives within `poll.checks_grace`, a decision asks whether to keep waiting or continue without them. |

Set them when you register a project, or change them afterwards. A change
applies to the next check run and the next push:

```sh
osmia project add widgets acme/widgets --checks dagger --ci dagger-cloud
osmia project set widgets --checks agent --ci none
```

`PATCH /v1/projects/{id}` does the same with `checks` and `ci`, and takes
the project's identifier or its name.

`osmia serve` gives a project whose stored record names no checks `dagger`,
and one that names no CI `dagger-cloud`. Every project registered through
the command line or the API names both.

The telemetry mapping limits reads to spans whose `ServiceName` matches
one of the project's `service.name` values. Names must be distinct, non-blank
and each on one line. Set the whole list with comma-separated names or
clear it with an empty string:

```sh
osmia project set widgets --telemetry-services widgets-api,widgets-worker
osmia project set widgets --telemetry-services ""
```

`PATCH /v1/projects/{id}` accepts
`{"telemetry_services":["widgets-api","widgets-worker"]}`. An empty list
clears the mapping. Omitting the field keeps it. A project without a mapping
cannot read any spans.

`osmia project list` and the Projects view show every project's identifier,
upstream, fork, base branch, checks, CI and telemetry services.

`--id` registers the project under an identifier it already has. Hearsay
holds a project's memory under its identifier, so a project registered again
on a fresh root keeps its memory only when it keeps its identifier. Planning
turns read the entity `work:<source>:<project id>`, and Hearsay's configuration
must let the factory's agent read and post to that source.

## Clients

Another machine runs sessions for the service with
`osmia client --server <url> --slots <n>`. The service places a new session
on whichever machine has a free slot and sends a session that resumes a saved
one back to the machine that holds it. A turn stays queued while the
machines' slots together are full, so a running turn is one a machine is
running.

A client needs the agent programs with their logins and whatever its sandbox
needs ([Sandbox](#sandbox)). The service sends the role, profile, skills and
prompt with each session, so none of those are configured on the client.

A client reads two tables of its own configuration file, `[sandbox]` and
`[dagger]`. [client.toml](client.toml) is that file, ready to copy to
`~/.config/osmia/config.toml`. The service's settings in those tables do not
reach a client. A client tells the service which sandbox it runs, and the
page shows it beside the machine. A client whose file names no sandbox runs
`confined`, and one that cannot provide its sandbox does not start. Likewise
for the engine: a client whose file leaves `dagger.builders` false gives its
builders no engine, whatever the service's file says. With it true, the
client needs the Dagger and Docker CLIs, and its builders use the engine on
the client's Docker endpoint, which is a different engine and cache from the
one the service runs unit checks on. `osmia doctor` on the client reports
whether that engine is reachable.

`osmia client` reads the environment it is started in and no environment
file. Start it from a shell or a unit that sets what it needs, such as
`DOCKER_HOST`.
