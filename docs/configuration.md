# Configuration

The service reads `config.toml` in its root when the root holds one, and
otherwise `~/.config/osmia/config.toml`. The root defaults to
`~/.local/share/osmia`; every command takes `--root <dir>`. With neither file
the service runs with the defaults below. `osmia config validate --config
<file>` checks a file without starting anything. A key the file sets that the service does
not read is an error, so a typing mistake never passes silently.

The factory stores registered projects and their CI and telemetry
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
trace_reads = false        # let the team read test logs for verified CI statuses,
                           # in every project whose CI is dagger-cloud
builders = false           # give sbx builders access to the CLI-managed Dagger engine
docker_host = ""           # override DOCKER_HOST for this service or client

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

[transcribe]
url = ""                   # a Whisper-compatible transcription endpoint; empty turns dictation off
model = ""
api_key_env = ""

[telemetry]
endpoint = ""              # an OTLP/HTTP collector's base URL

[notify]
webhook = ""

[gitlab]
base_url = "https://gitlab.com" # instance-wide GitLab base URL every GitLab
                                # project uses; a self-managed instance instead
                                # of gitlab.com. GitLab is off, and GitLab
                                # projects wait, until GITLAB_TOKEN is set
log_reads = []                  # upstream paths of the projects whose failed
                                # job logs the team may read, such as
                                # ["group/subgroup/widgets"]
```

## GitLab

GitLab support is optional and additive: one instance serves GitHub and GitLab
projects at once, and each project selects its host ([Projects](#projects)).
A project lives on GitHub unless it is registered with the GitLab host, so
every existing project keeps working with no change.

`gitlab.base_url` is the instance-wide GitLab base URL every GitLab project
uses. It defaults to `https://gitlab.com`; set it to a self-managed GitLab
instance to use that instead. It must be an `https` URL without credentials,
query or fragment, or the service refuses to start and names the setting. An
empty value is refused too; leave the setting out to use the default.
Because one `GITLAB_TOKEN` serves every GitLab project, a single instance talks
to one GitLab deployment, so this base URL is set once for the whole service.

`gitlab.log_reads` lists the projects whose failed CI job logs the team may
read ([Reading verification evidence](#reading-verification-evidence)). It is
empty by default, so no log is read. Each entry is the full path of a project's
upstream, such as `group/subgroup/widgets`, in any letter case. It covers jobs
in the project's fork too. The service refuses to start on an entry that is not
such a path, for example a URL. Restart the service after a change.

Osmia sends the token only to that address. When GitLab redirects a merge
request, review, issue, CI status or job log request to another scheme, host or port,
Osmia refuses the redirect and the request fails with an error that says so.
Redirects within the address are followed. Git fetches and pushes for a GitLab
project follow no redirects, so set `gitlab.base_url` to the address the
instance itself answers on, not to one that redirects to it.

Set the credential in `GITLAB_TOKEN` in the service's environment, mirroring
`GITHUB_TOKEN` ([Environment](#environment)). The service reads it at startup,
registers it for redaction and removes it from its environment so no session
inherits it. With `GITLAB_TOKEN` unset, no GitLab project can be registered,
and GitHub keeps working. GitLab projects that are already registered wait
untouched until the service starts with the token set again: Osmia leaves their
repositories, remotes and workspaces alone, sends no request for them, and holds
their work and any work that reads them without spending retries. The service
logs each waiting project and its host at startup.
`osmia doctor` reports `GITLAB_TOKEN` as an optional capability beside the
required `GITHUB_TOKEN`.

### GitLab token access

Create the token with the `api` scope. GitLab documents it as read and write
access to the API that also permits pulling and pushing over HTTPS
([personal access tokens](https://docs.gitlab.com/user/profile/personal_access_tokens/)).
The `write_repository` scope covers only Git, and the service also writes merge
requests through the API.

The token can do only what its user's role in each project allows
([roles and permissions](https://docs.gitlab.com/user/permissions/)):

| Project | Role | What the service does there |
| --- | --- | --- |
| The one it pushes to: the fork when set, the upstream otherwise | Developer | Fetches, pushes the feature branch, opens and updates the merge request, and reads pipeline and commit statuses, jobs and job logs. |
| A private upstream, when a fork is set | Reporter | Fetches, and reads issues, commit statuses, jobs, job logs and merge requests. |

Job logs are read only for a project in `gitlab.log_reads`, and the `api` scope
already covers them. GitLab shows the log of a job that ran with
[debug logging](https://docs.gitlab.com/ci/variables/variables_troubleshooting/)
only to a user with the Developer role or higher in the project it ran in, so
such a job in the upstream needs that role there.

The advocate's `reviews` input reads the upstream's merge requests with their
discussions, reviewers and approvals. It writes nothing, and needs no more than
the access above. If any of these reads is refused, the advocate is told that
reviews are unavailable and why.

GitLab lets users create, edit and close their own merge requests in a project
that accepts contributions from external members, so delivering through a fork
does not need the Developer role on such an upstream. By default only
Maintainers and Owners can push to a protected branch, which matters when
`delivery` is `"jev"` and a workstream lands on the base branch.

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
and the variables `env` lists. An entry that ends in `*` lists every variable
with that prefix. Both providers refuse version control variables such as
`GITHUB_TOKEN` and `GITLAB_TOKEN` in `env`, and any pattern that matches one,
such as `GITLAB_*`. Git sessions start with system and global Git
configuration disabled.

`none` is for a machine where the agents are already trusted with everything
on it. Nothing selects it for you. While any machine runs it, the page shows
"No sandbox" in its top bar, the Running panel names the machine, and `GET
/v1/health` reports `sandbox` as `none`.

### Dagger for builders

With `dagger.builders = true`, which needs `sandbox.provider = "sbx"`, each
session that implements a unit receives the address and release of the
Dagger engine managed by the host CLI. The service or client forwards one
loopback port to the engine container for that session using `docker exec`.
The grant gives the builder access to that engine port only. Reviewers
receive no engine grant. The engine container is privileged, so grant access
only to builders trusted with the engine and its shared cache.

Builder hosts need the released Dagger v1.0.0 CLI and engine and a Docker
CLI. Confirm the versions on the service and on every builder-enabled
client. Run the commands as the account that runs Osmia, with the same
`PATH` and Docker settings. If the machine sets `dagger.docker_host`, set
`DOCKER_HOST` to that endpoint for the manual probe. Otherwise use the
process's inherited Docker settings. Leave `DAGGER_ENGINE`,
`DAGGER_CLOUD_ENGINE` and `_EXPERIMENTAL_DAGGER_RUNNER_HOST` unset for
the CLI-managed builder route.

```sh
dagger version
dagger -m core api call version
```

The CLI should report `v1.0.0` and the engine should report
`v1.0.0+fdc58037`. The engine probe can start the engine on the selected
Docker endpoint. After verifying the template, run `osmia doctor` with the
service or client's environment and `--root` to confirm Osmia can reach the
engine and run `docker exec` in `dagger-engine-v1.0.0`.

### Build and verify the sbx template

On each machine that runs `sbx` sessions, use the service or client's
`sbx` account to build its local `osmia:latest` template. The released
Dagger v1.0.0 CLI must be on that command's `PATH`. Rebuild when moving to
v1.0.0, when the host CLI or an agent changes, or when the saved template
lacks the required tools. Use
`osmia sandbox build` or [`scripts/build-sandbox.sh`](../scripts/build-sandbox.sh).
Both install the host's Dagger release and require the guest to report the
same release before saving. For an Apiary-managed service, the
`osmia-sandbox` job builds the template before `osmia` starts.

Run `osmia sandbox check` to probe the saved template for Claude Code and
Git. Before using Dagger-enabled builders, also confirm that a fresh guest
from that template reports `v1.0.0`. Choose an unused sandbox name for the
probe and remove it when finished.

```sh
if sbx create --name osmia-template-verify --skills off --template osmia:latest claude; then
    sbx exec osmia-template-verify dagger version
    sbx rm --force osmia-template-verify
fi
```

### Reading verification evidence

`check_evidence` lists the CI checks on pushes recorded on a member of the
requesting team. Listing needs no setting. Reading a log does, because a log can
hold private data. Only enable log reads where the team may read CI logs: secret
filtering cannot identify all private data.

| Project's CI | What is listed | What a log read returns | Turned on by |
| --- | --- | --- | --- |
| `dagger-cloud` | The commit's statuses on GitHub | One named test's output from a Dagger Cloud check | `dagger.trace_reads = true`, for every `dagger-cloud` project of the service. It needs `DAGGER_CLOUD_TOKEN`. |
| `gitlab-ci` | The commit's jobs and statuses on GitLab, in the project's fork and upstream | The end of a failed job's whole log | The project's upstream in `gitlab.log_reads`, for that project alone |

Neither setting turns on the other. Both are read when the service starts, so
restart it after a change. A log read returns at most 64 KiB, with known secrets
and text shaped like a credential removed, and says when it is an excerpt.

**Dagger Cloud.** The service verifies the GitHub status author and repository,
and runs `dagger trace` itself, which needs the released Dagger v1.0.0 CLI.
`DAGGER_CLOUD_TOKEN` is removed from the environment before sessions start.

**GitLab.** The list gives each job's name, state, id, project and link, with
failing jobs first. The team names a failed or canceled job by its name or id.
When the same name failed in both the fork and the upstream, only the id will do.
When a name ran in several of a project's pipelines for the commit, only its
newest job is listed. The list covers the pipelines on the pushed commit, and not
merged results pipelines or merge trains: their jobs are not listed, and their
logs cannot be read. [Projects](#projects) says what follows for a project that
uses them.

GitLab keeps one log for a job and none for a single test, so the team gets the
job's log even when it names a test, and the reply says so. It is the end of the
log, because a job fails at its end. Terminal colours are removed. A check that
an outside service or a trigger job reports has no job log on GitLab. A log that
was erased, is missing or is empty, a refused token and a missing permission each
give a reason. So does a log over 128 MiB, or one that cannot be read within 30
seconds.

To turn it on, list the upstream and restart the service:

```toml
[gitlab]
log_reads = ["group/subgroup/widgets"]
```

The `api` scope covers these reads. [GitLab token access](#gitlab-token-access)
gives the roles, including the one a job with debug logging needs.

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
`review-conflict` and `review-final`.

## Environment

| Variable | Use |
| --- | --- |
| `GITHUB_TOKEN` | Git uses this token over HTTPS. Grant read access to each upstream and fork, including private repositories, and push access to the fork when set or to the upstream otherwise. The service also needs to open and update pull requests and read check statuses. Without a token, public fetches can still work and nothing is pushed. |
| `GITLAB_TOKEN` | Optional. The same for projects that select the GitLab host: Git uses it over HTTPS against `gitlab.base_url`, and the service opens and updates merge requests and reads pipeline statuses, CI jobs, the logs of failed jobs in projects that `gitlab.log_reads` lists, issues, and the reviews and comments on the upstream's merge requests for the advocate. Grant it the `api` scope, read access to each upstream and fork, including the upstream's merge requests with their discussions, reviewers and approvals, and push access as above ([GitLab token access](#gitlab-token-access)). Unset, GitLab support is off, existing GitLab projects wait untouched until it is set again, and GitHub still works ([GitLab](#gitlab)). |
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
| `ci` | `dagger-cloud`, `gitlab-ci`, `off` | Each project's `ci`. `off` when no project names one. |
| `delivery` | `github`, `gitlab`, or both, `off` | Each host a token credentials: `GITHUB_TOKEN` for `github`, `GITLAB_TOKEN` for `gitlab`. |
| `web` | `agent`, `exa` | `research.provider`. |
| `jev` | `on`, `off` | Jev's API key. |
| `memory` | `hearsay`, `off` | `[hearsay]`. |
| `telemetry` | `otlp`, `off` | `telemetry.endpoint`. |
| `dictation` | `on`, `off` | `transcribe.url`. |
| `notify` | `webhook`, `off` | `notify.webhook`. |

## Projects

In the web Projects view, use the **Register a project** form for a GitHub
or GitLab repository. **Repository host** is GitHub unless you choose GitLab,
which needs `GITLAB_TOKEN` set; the form says when it is not. For **CI on
push**, choose `dagger-cloud` for a GitHub project or `gitlab-ci` for a GitLab
project to wait for statuses on the pushed commit. The default is `none`. A
blank base branch uses `main`. Builders choose and run targeted checks
independently of CI.

| Setting | Values | Meaning |
| --- | --- | --- |
| `ci` | `none`, the default | Skip the wait for statuses on the pushed commit. |
| | `dagger-cloud` | The service waits for Dagger Cloud statuses on the pushed commit before final review or reuse of the direct review. When none arrives within `poll.checks_grace`, a decision asks whether to keep waiting or continue without them. |
| | `gitlab-ci` | For a GitLab project, the service waits for GitLab pipeline and commit statuses on the pushed commit, reporting none, pending, passed or failed as `dagger-cloud` does for GitHub. For a project with a fork it reads both the fork and the upstream project, because GitLab may run the pipeline in either. It reads the pipelines on the pushed commit, and does not see merged results pipelines or merge trains, as described below. It needs `GITLAB_TOKEN` set. |

**Merged results pipelines and merge trains.** `gitlab-ci` reads the pipelines on
the pushed commit. GitLab runs
[merged results pipelines](https://docs.gitlab.com/ci/pipelines/merged_results_pipelines/)
and [merge trains](https://docs.gitlab.com/ci/pipelines/merge_trains/) on a
temporary merge commit instead, so Osmia does not see them. Their jobs are
neither waited for nor listed as verification evidence. For a project that uses
them:

- When nothing else ran on the pushed commit, the decision that opens after
  `poll.checks_grace` asks whether to keep waiting or continue without checks.
- When another pipeline did run on the pushed commit, only that one is judged.

`osmia project add <name> <owner/repo>` registers a repository. On GitLab the
repository is a `namespace/project` path, which may nest groups.
Add `--fork` with a path of the same form when you deliver through a fork and `--base` for a
base branch other than `main`. Use `--ci` to set CI on push.

A project's CI must fit its repository host: a GitHub project uses `none` or
`dagger-cloud`, and a GitLab project uses `none` or `gitlab-ci`. Registering a
project with a CI of the other host, or changing its CI to one, is refused with
a message naming the valid choices. A project stored with such a CI keeps it,
and its other settings can still be edited, until you change its CI.

```sh
osmia project add widgets acme/widgets --ci dagger-cloud
```

A project's repository host is chosen at registration, with **Repository host**
in the form, `--host` in the CLI or `host` in the API: `github`, the default, or
`gitlab`. GitLab needs `GITLAB_TOKEN` set and uses the instance-wide
`gitlab.base_url` ([GitLab](#gitlab)); an unknown value is refused
with a message naming the valid choices, as an unknown `ci` is. A project
registered with no host is a GitHub project and behaves exactly as before. The
host is a registration-time choice: neither `osmia project set` nor the page
changes it.

```sh
osmia project add widgets group/subgroup/widgets --host gitlab
```

`POST /v1/projects` requires `name`, `upstream` and `base_branch`. Use
`owner/repository` names for `upstream` and the optional `fork`; on GitLab these
are `namespace/project` paths, which may nest groups, such as
`group/subgroup/widgets`. Give the path alone, without the host or a `.git`
suffix. The optional `host` selects the repository host (`github` by default,
or `gitlab`). Set `delivery` to `"jev"` to let a workstream land on the base
branch of a project without a fork.

Use the pencil on a project to edit the same settings you choose at
registration. The disk saves and the × cancels. The identifier, repository
host and upstream are fixed. While a workstream exists, its fork, base branch and delivery
policy are locked so an edit cannot redirect a push or authorize a landing.
Choose **Pull request** or **Jev** for delivery. A fork always uses a pull
request. Enter one telemetry service per line. Select native environments
only for projects you trust on those hosts.

CI changes apply to the next push. You can also set CI from the CLI:

```sh
osmia project set widgets --ci none
```

`PATCH /v1/projects/{id}` takes a project identifier or name. Omitted
fields keep their values. Set `fork` or `delivery` to an empty string to
clear it. The editor sends the project's `updated` timestamp as `if_updated`
to avoid overwriting another edit.

`osmia serve` gives a stored project without a CI setting `dagger-cloud`, or
`none` if the project is on GitLab.
Registration always records a CI setting.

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
upstream, fork, base branch, CI and telemetry services. `osmia project list`
also shows the repository host.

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

Restart the client and open **Projects**. The service remembers the last
native environment advertised by each worker, including its own worker
`local`. A disconnected worker stays listed as offline. Reconnecting
without native support removes that option. The service needs no list of
worker names. The client and service must both support builder identities.

Under **Builder environments**, select the workers this project may use
and save. Discovery grants no permission. A grant binds the worker name,
platform, environment and builder ID. The API accepts `builder_hosts` as
a list of exact records from the board's `builder_hosts` map; an empty list
revokes all native placements. Assignments name the worker. Osmia checks
the current grant at assignment and claim. Running sessions keep their
sandbox.

A native worker keeps a random installation identifier in `builder-id`
under its Osmia data root. Do not copy this file to another machine.
The displayed fingerprint combines that identifier with the worker's
sandbox configuration. Reinstalling with a fresh root or changing the
configured host grants requires fresh approval. Updating the binary alone
does not. The fingerprint distinguishes installations; it does not
authenticate a client. Only allow trusted machines on the private fleet.

The host prefix is `darwin/`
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
builders no engine, whatever the service's file says. With it true,
verify the client's CLI and the engine on its Docker endpoint. Rebuild and
verify its template before using builders. See [Dagger for builders](#dagger-for-builders).

`osmia client` reads the environment it is started in and no environment
file. Start it from a shell or a unit that sets what it needs, such as
`DOCKER_HOST`.
