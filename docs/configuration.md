# Configuration

The service reads `config.toml` in its root when the root holds one, and
otherwise `~/.config/osmia/config.toml`. The root defaults to
`~/.local/share/osmia`; every command takes `--root <dir>`. With neither file
the service runs with the defaults below. `osmia config validate --config
<file>` checks a file without starting anything. A key the file sets that the service does
not read is an error, so a typing mistake never passes silently.

The factory stores registered projects and their checks, CI and telemetry
settings with its state. Register a project in the web Projects view or
with `osmia project add` ([Projects](#projects)).

```toml
[listen]
socket = "osmia.sock"      # Unix socket, relative to the root
web = ""                   # optional loopback host:port for the same API and the page
tailnet = ""               # optional hostname to join the tailnet as and serve the same on

[capacity]
turns = 4                  # agent sessions at once, across every project
checks = 2                 # must be positive for compatibility, has no effect
per_workstream = 3         # sessions one workstream may hold
# local_slots = 0          # sessions on the service's own machine; unset is up to turns
min_active_workgroups = 0  # workgroups kept active by starting ready designs from the queue; 0 starts none

[budget]
retries = 3                # times a failed turn or operation runs again
send_backs = 3             # send-backs for direct review or conflict resolution
stall_after = "45m"        # how long a decision waits on the manager
reviews = 2                # reviews before a direct unit lands with open findings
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
cloud_fallback = false     # retry likely local infrastructure failures on Dagger Cloud
trace_reads = false        # let the team read test logs for verified CI statuses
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
check_long_context = false # enable only if the provider supports long context for selection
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
| `confined`, the default | Access its view according to the turn, read its skills, read and write the agent's own files (`~/.claude` and `~/.claude.json` for Claude, `~/.codex` for Codex) and the paths `read` and `write` add, read the system's own directories, and use the network. The operating system denies version control executables on turns without Git access. | Linux 6.2 or later with Landlock, or macOS. The agent programs installed and logged in for the service's user. |
| `sbx` | Reach its view and its skills inside a Docker Sandbox, and the network through the sandbox's proxy, which holds the agent's login. | `sbx`, signed in, and the template `osmia sandbox build` saves. |
| `none` | Do anything the service's user can: read every file, use Git and its credentials, use the network. | Nothing. |

Agents use Git only in disposable repositories the service prepares for
feature implementation and final review. The service alone commits, rebases,
signs and pushes project history. Install Git on the machine for host
sessions. `osmia sandbox build` provides Git in the `sbx` template and
`osmia sandbox check` verifies it. Rebuild a template that lacks Git.

A feature builder can edit the view and run Git commands. The service
takes back only project files, discarding the disposable Git state. Direct
and shared final reviewers have a shell, writable scratch and a read-only
view under `confined` and `sbx`. They return only a report and never get
the builder's Dagger engine. Other read-only turns have no shell.

Keep service repositories, keys and delivery credentials out of sandbox
paths and proxy settings. Neither Osmia nor agentcore can withhold
credentials an operator-configured `sbx` proxy injects. For turns without
Git, `sbx` shadows version control executables by name on PATH.
`none` enforces nothing.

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
and the variables `env` lists. Both providers refuse version control variables
such as `GITHUB_TOKEN` in `env`. Git sessions start with system and global
Git configuration disabled.

`none` is for a machine where the agents are already trusted with everything
on it. Nothing selects it for you. While any machine runs it, the page shows
"No sandbox" in its top bar, the Running panel names the machine, and `GET
/v1/health` reports `sandbox` as `none`.

### Dagger for builders

For Hill Climb guardrails with `checks = "dagger"`, the service runs checks
on the engine its `dagger` CLI manages,
a container named `dagger-engine-<release>` on the Docker endpoint in
`DOCKER_HOST`, which `dagger.docker_host` sets. Upgrading that CLI moves the
checks to the new release's engine with no configuration change.

Set `dagger.cloud_fallback = true` only if **all** projects checked by the
service with Dagger may send code to Dagger Cloud and incur charges. The
service needs `DAGGER_CLOUD_TOKEN` and the configured Jev API key at startup.
It removes the token from its environment before starting sessions and
supplies it only to the retrying CLI. Use a CLI that supports `--engine=cloud`.
Leave engine selectors and Dagger session variables unset. The service treats
an explicit engine or an existing session as outside its local engine.
`dagger.docker_host` can still point at another machine.

After a nonzero check exit, Jev sees the check address, engine and up to 16 KiB
of failure output. Only a high-confidence
infrastructure diagnosis (at least 0.9 for a host capability, resource or
engine failure) sends the failed command to Cloud. A command can cover a
collection or the entire suite. Conversation reports the retry and its result,
with a trace link when the CLI prints a Dagger Cloud trace URL.
The workgroup's `check-notice` events hold separate output references for
each engine. This setting does not change builders or PR CI.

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

### Reading verification evidence

`check_evidence` lists CI statuses for pushes recorded on a member of the
requesting team. Set `dagger.trace_reads = true` on the service to allow
a named test's log from a Dagger Cloud check. This requires
`DAGGER_CLOUD_TOKEN` independently of Cloud fallback. The service verifies
the GitHub status author and repository, runs `dagger trace` itself and
returns a redacted excerpt of at most 64 KiB. Only enable it where the
team may read CI logs. Secret filtering cannot identify all private data.
The token is removed from the environment before sessions start.

## What each budget does

On direct work, `reviews` limits the full review and any follow-ups.
After the last review the unit lands with outstanding findings recorded
for you at delivery. Planned work gets a final review of the assembled
branch. A builder's checks and optional self-review use session time and
cost, but spend no reviews or send-backs.

A workstream's sessions and operations may run for `per_workstream_hours` and
it may cost `per_workstream_usd`, or `direct_hours` and `direct_usd` when it is
built straight from its brief. Zero means unlimited. The dollar limit applies
during planning too. When building starts, each limit you haven't set or
removed takes its configured value. Run hours start then. Each session and
operation, such as a landing, adds how long it ran. Two sessions that run
for an hour at once add two hours. Waiting for a slot, an answer or a pull
request's checks adds nothing. Reaching either limit holds the work and asks
you to raise the budget, pause or abandon. Give the new totals in dollars,
hours or both, such as `40`, `6h` or `40 6h`.

To change a budget before it runs out, message the workgroup's manager on
the page or use `osmia say`. For example, this sets two new totals for widgets.

```sh
osmia say <workgroup> 'Set widgets to $100 and 8 hours'
```

You can lower either limit to any positive value above usage, remove either
limit or ask the manager to choose increases based on the work left. You can
name several projects or all of them. Each keeps its own limits. A change
leaves omitted limits, usage and running work alone. If a project is already
on budget hold, answer its decision instead.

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

A failed turn or operation runs again until `retries` is spent. Before the review limit,
findings on direct work return the unit to its builder until
`send_backs` is spent. Either one then opens a decision for the manager, and a
decision the manager leaves for `stall_after` moves to you
([design](design.md#45-one-stuck-policy)). A unit the manager sends back
from that decision gets one more round: its next send-back opens a decision
whose every option is yours. Sending the unit back yourself gives it its
`send_backs` again.

## Check selection

Feature builders choose targeted checks during implementation. Only the
Hill Climb `checks` guardrail uses the project's runner. With Jev on, the
`dagger` runner asks which top-level checks to keep (breadth), how finely
to divide each collection (depth) and which remaining links to run (ranking).
All three stages ask for every check the change can affect, regardless of CI.

Osmia computes the diff locally. Jev receives only each changed path and its
added and removed line counts from that diff. The patch stays out of selection.
Each question describes a listed link or collection, with its filters and
the module and check descriptions Dagger reports. A link can stand for several
listed items. Missing descriptions leave the link to judge. The climb
supplies neither a project charter nor a spec for selection.

Osmia limits a stage to 1,024 questions. It can group listed items under
their existing parent filters to fit the ranking. It estimates an upper bound
of one token per UTF-8 byte of JSON for the state and each question, including
its ID, instructions, criteria and enclosing braces. This deliberately
overcounts text where one token represents several bytes. An ordinary request
allows 64,000 tokens total and 32,000 for the state with any one question.
When only the total would overflow, Osmia splits the questions across
requests with identical state and combines their answers.

Set `check_long_context = true` under `[jev]` only when the configured provider
supports it. Questions that exceed the ordinary limit with their state can
then use 262,000 tokens for both limits. Only those selection requests and
their retries send `TypeSafe-Danger-Zone-Long-Context: true`. Every body must
fit 32 MiB. If a stage still cannot fit, Osmia drops the descriptions
and tries again. Paths, counts, links and
guidance stay.

A failed batch fails its stage. Failed breadth keeps the full listing. Failed
depth keeps the finest links left by breadth. Jev off, a failed initial
listing, an oversized ranking, a refused request at ranking or an unusable
ranking answer means every check runs. When no check reaches
`check_threshold`, `check_fallback_picks` chooses that many of the likeliest
checks, or all checks at zero.

The result's `selection_details` records omissions and fallback reasons. The
check event and reviewer see them too. Only a subset sets the event's
`selected` flag and gets a `selection` note, including on a flake. A subset
says nothing about whether other checks pass or CI runs them.

When selected links require separate Dagger commands, each attempt stops at
the first failing command. Osmia retries once from the start. Passing that
retry counts as a flaky pass. The note names the links reached on either
attempt, including those in a failing command, and counts each listed check
once. It separately lists any selected links that neither attempt reached.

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

If a session hits a provider usage or rate limit before the service accepts
a report, the turn switches to the profile's `fallback` at once. A registry
pull limit at the session's Git probe or sandbox creation has the same
effect. Each fallback follows the same rule. With none left, the turn
waits until the reported reset time, or fifteen minutes if there is no
future reset time. Neither fallback nor waiting spends a retry.

A builder's fallback gets its project files with fresh Git metadata and
the same comparison revisions. A reviewer returns only a report. Its
fallback starts from the reviewed files.

After the service accepts a report, a limit on any profile ends the turn
with that report. There is no fallback, wait or retry. For a writable
view, the service must also keep the files from that same session.
Remote clients return the files before reporting success or a limit.
If the files cannot be returned or kept, the attempt fails without a
fallback. The turn's history gives the reason and a retry starts without
the report.

## Skills

A skill is named by a git reference, `<url>[@<ref>][#<sub/dir>]`. Skills under
`[roles.<role>]` load on every turn type of the role, and skills under
`[turns.<type>]` load on that turn type as well. For example, an advocate loads
skills from `[roles.advocate]` and `[turns.initiative]`.

For work built straight from its brief, the unit reviewer also writes the pull
request. That review loads `[turns.review-final]` skills after `[roles.reviewer]`
and `[turns.review-unit]`, skipping references already loaded. On planned work
only the final review loads the additions from `[turns.review-final]`.

The turn types are `initiative`, `design`,
`manage`, `consult`, `investigate`, `draft`, `debate`, `debate-reply`, `draft-revision`,
`debate-revision`, `implement`, `review-unit`, `resolve-conflict`,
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

In the web Projects view, use the **Register a project** form. Choose
**Hill Climb checks** to set `checks` and **CI on push** to set `ci`.
The choices are independent. To wait for Dagger Cloud without a service
runner for Hill Climb, leave **Hill Climb checks** at `agent` and select
`dagger-cloud` for **CI on push**. A blank base branch uses `main`.

The `checks` setting selects the service runner for the Hill Climb checks
guardrail. Feature builders choose and run their own targeted checks with
either setting. The `ci` setting controls the wait after a push.

| Setting | Values | Meaning |
| --- | --- | --- |
| `checks` | `agent`, the default | No service runner. A Hill Climb requiring the checks guardrail needs a runner such as `dagger`. |
| | `dagger` | The service runs the project's Dagger checks itself and reads their exit status. The project needs a Dagger module whose `dagger check` passes at the root of the repository, and the service's machine needs the `dagger` CLI. |
| `ci` | `none`, the default | Skip the wait for statuses on the pushed commit. |
| | `dagger-cloud` | The service waits for Dagger Cloud statuses on the pushed commit before final review or reuse of the direct review. When none arrives within `poll.checks_grace`, a decision asks whether to keep waiting or continue without them. |

`osmia project add <name> <owner/repo>` registers a GitHub repository.
Add `--fork owner/repo` when you deliver through a fork and `--base` for a
base branch other than `main`. Use `--checks` and `--ci` to set the same
values from the command line.

```sh
osmia project add widgets acme/widgets --checks agent --ci dagger-cloud
```

`POST /v1/projects` requires `name`, `upstream` and `base_branch`. Use
`owner/repository` names for `upstream` and the optional `fork`. Set
`delivery` to `"jev"` to let a workstream land on the base branch of a
project without a fork.

The Projects view displays the saved choices after registration. To change
an existing project's settings, use `osmia project set`. Changes apply to
the next check run and the next push.

```sh
osmia project set widgets --checks agent --ci none
```

`PATCH /v1/projects/{id}` does the same with `checks` and `ci`, and takes
the project's identifier or its name.

`osmia serve` gives a project whose stored record names no checks `dagger`,
and one that names no CI `dagger-cloud`. Registration stores both settings.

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

## Native builder assignments

An SBX worker can offer one additional confined builder environment. On
that worker, set the capability name under `[sandbox]`:

```toml
[sandbox]
provider = "sbx"
builder_host = "ios"
```

On the service, authorize a worker, environment and project together:

```toml
[builder_hosts.simulator]
worker = "mac"
environment = "darwin/ios"
upstream = "acme/widgets"
```

Use the connected client's name or `local` for the service. Worker names
are trusted identities on the private fleet. The host prefix is `darwin/`
for Seatbelt or `linux/` for Landlock. The name describes the facilities
the operator has provisioned. The worker checks confinement and Git, not
the availability of a particular simulator runtime. Verify the toolchain
under that policy with an investigation. A busy worker waits; a missing
worker does not authorize another environment.

Native assignments use the worker's confined host grants, including
`sandbox.read`, `sandbox.write` and `sandbox.env`. They do **not** provide
SBX network isolation or SBX engine forwarding. Do not authorize a host
for a project that needs those restrictions or whose credentials or
checkout would be exposed. The manager or architect chooses a named
placement for a builder's unit or investigation, with a reason. A running
session cannot switch. Other roles keep the worker's normal sandbox.

## Clients

Another machine runs sessions for the service with
`osmia client --server <url> --slots <n>`. The service places a new session
on whichever machine has a free slot and sends a session that resumes a saved
one back to the machine that holds it. A turn stays queued until a compatible
slot is free. Waiting for a Git slot costs no run hours or retries and does
not start the session timeout.

A client renews its lease even while all its slots are occupied or a
sandbox probe is running. Renewal leaves its slots and sessions in place
and takes no new work. After two minutes without contact the service treats
the client as gone and retries its turns.

On connect a client reports whether it supports disposable Git repositories.
The local client checks at service startup when it has slots. Each machine
runs `git --version` on the host for `confined` and `none`, or in a temporary
sandbox from the saved template for `sbx`. If a registry pull limit blocks
the probe, the machine retries automatically until the probe succeeds or
reports another failure. It can run other turns in the meantime. Git turns
require a successful probe. If Git is missing or the template is unusable,
the machine logs the reason. After installing Git or rebuilding the template,
restart the service or client on that machine to check again.
The machine checks again before starting each Git session. The service sends
the repository with the view and refuses Git metadata in a returned view.

Run the same Osmia version on the service and its clients. Both ends of a
turn transfer symbolic links as links, including the exact target text.
Targets must be relative and stay inside the view. A link to a missing
file inside the view is allowed. A client and service that disagree about
the archive format can fail a turn or lose links.

A client needs the agent programs with their logins and whatever its sandbox
needs ([Sandbox](#sandbox)). The service sends the role, profile, skills and
prompt with each session, so none of those are configured on the client.

A client reads two tables of its own configuration file, `[sandbox]` and
`[dagger]`. [client.toml](client.toml) is that file, ready to copy to
`~/.config/osmia/config.toml`. The service's settings in those tables do not
reach a client. A client reports its platform, Osmia version and commit, Git capability,
default sandbox and any additional builder environment. These identify
the worker, not the version of a deployment under test. The page shows
the default sandbox beside the machine. A client whose file names no sandbox runs
`confined`, and one that cannot provide its sandbox does not start. Likewise
for the engine: a client whose file leaves `dagger.builders` false gives its
builders no engine, whatever the service's file says. With it true, the
client needs the Dagger and Docker CLIs, and its builders use the engine on
the client's Docker endpoint, which is a different engine and cache from the
one the service uses for Hill Climb checks. `osmia doctor` on the client reports
whether that engine is reachable.

`osmia client` reads the environment it is started in and no environment
file. Start it from a shell or a unit that sets what it needs, such as
`DOCKER_HOST`.
