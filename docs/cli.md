# Command line

A project is exactly one repo with its own charter, settings and entities. A feature request runs as a workgroup across an owner-selected set of projects with one shared manager, one workgroup spec and one ratification. Each member has its own workstream, branch and pull request. The web project pane shows the group under every member's project, labelled by project name, with exploratory sessions outside workgroups.

The shared design's displayed name is **workgroup spec**. Stored paths such as `project-specs.json`, API fields such as `project_spec` and `project_spec_revision`, and the flag `--project-spec-revision` keep their names. The manager role follows the same rule: its stored identity and thread directories stay `chief_of_staff`, and its saved decision documents keep their `chief` keys (the shed `chief.json` and the contest `chief-…` paths and IDs). Its other stored names are the ruler name `chief of staff` (the `by` of the manager's move documents, contest rulings and drift handbacks), the drop cause `chief-drop` (of a dependency drop the manager asked for), the short key `chief` as the `by` of its follow-up records and climb steering notes and in the event IDs of its notices, and the router triggers `contest.chief_ruling` and `objection.chief_decision`. They are stored names, not display names. Role and decider values in the CLI's output say `manager`.

[Getting started](getting-started.md) walks through installing, configuring and
running `osmia` for the first time. To build from source instead, use
`go build -o osmia ./cmd/osmia` or `go install ./cmd/osmia`. A top-level
`config.toml` with profiles and no project is enough to start; see the
[configuration](configuration.md).

```sh
osmia doctor
osmia serve
# In another terminal:
osmia design open p_0123456789abcdef0123456789abcdef
osmia design list
osmia design send w_0123456789abcdef0123456789abcdef "Keep the public API compatible."
osmia design read w_0123456789abcdef0123456789abcdef
osmia design start w_0123456789abcdef0123456789abcdef
osmia status
osmia status w_0123456789abcdef0123456789abcdef
osmia trace w_0123456789abcdef0123456789abcdef
osmia trace w_0123456789abcdef0123456789abcdef criterion spec#1
osmia trace w_0123456789abcdef0123456789abcdef unit parser
osmia trace w_0123456789abcdef0123456789abcdef commit 0123456789abcdef0123456789abcdef01234567
osmia project add dagger --upstream dagger/dagger --fork kpenfound/dagger --clone ~/github.com/dagger/dagger
osmia project create "New project" --repo new-project --charter-file charter.md --description "What it is for"
osmia project memory p_0123456789abcdef0123456789abcdef
osmia project rebase p_0123456789abcdef0123456789abcdef
osmia rebase w_0123456789abcdef0123456789abcdef
osmia project remove p_0123456789abcdef0123456789abcdef
osmia project settings p_0123456789abcdef0123456789abcdef show
osmia project settings p_0123456789abcdef0123456789abcdef set clone=~/src/widgets
osmia edit charter p_0123456789abcdef0123456789abcdef
osmia handin p_0123456789abcdef0123456789abcdef design.md
osmia handin p_0123456789abcdef0123456789abcdef design.md --with p_1123456789abcdef0123456789abcdef
osmia edit spec w_0123456789abcdef0123456789abcdef
osmia edit plan w_0123456789abcdef0123456789abcdef --from plan.json
osmia handin p_0123456789abcdef0123456789abcdef small-fix.md --skip-debate
osmia handin p_0123456789abcdef0123456789abcdef dependent.md --base w_0123456789abcdef0123456789abcdef
osmia send w_0123456789abcdef0123456789abcdef "Start with the upload API."
osmia conversation w_0123456789abcdef0123456789abcdef
osmia inbox
osmia answer 1 "Resume uploads; never restart them."
osmia abandon w_0123456789abcdef0123456789abcdef "Superseded by the new upload design."
osmia shed object w_0123456789abcdef0123456789abcdef "The plan never names the retry budget."
osmia shed rule w_0123456789abcdef0123456789abcdef agent_committee_1-r1-1 dismiss "We accept the risk."
osmia shed overrule w_0123456789abcdef0123456789abcdef agent_committee_1-r1-2 "Ship it and note the risk."
osmia shed skip w_0123456789abcdef0123456789abcdef
osmia shed more w_0123456789abcdef0123456789abcdef 2
osmia shed redraft w_0123456789abcdef0123456789abcdef "Split the resume unit in two."
osmia ratify w_0123456789abcdef0123456789abcdef
osmia amendment w_0123456789abcdef0123456789abcdef 1
osmia amendment w_0123456789abcdef0123456789abcdef 1 approve "Checkpoints are what we meant."
osmia session open p_0123456789abcdef0123456789abcdef --profile default --title "Explore the upload API"
osmia session commit w_0123456789abcdef0123456789abcdef "Try batching the retries."
osmia session check w_0123456789abcdef0123456789abcdef
osmia session push w_0123456789abcdef0123456789abcdef
osmia session end w_0123456789abcdef0123456789abcdef
osmia pause all --reason "Away for the weekend"
osmia resume all
osmia profiles
osmia profiles set mason default
osmia profiles clear mason
osmia config
osmia config validate --config ./config.toml
osmia sandbox build
osmia sandbox check
osmia reload
osmia status --json
```

## Project previews

Ask the manager in the workstream conversation to show the built work. The manager
uses `inspect_code` at the member's committed feature head or unit candidate to
choose a Dagger Service and HTTP port, then supplies `call` and `port` to its
`preview` tool. The service captures one path and places an image in the feed.
`path` defaults to `/`; `timeout` defaults to `5m` and accepts `1m` to `30m`.
The port must be from 1 to 65535 and the path must start with `/`.

The argument list passes through unchanged without shell parsing. CLI options,
provider schemes, client environment names, escaping paths and symlinks, and
host-writing or interactive chain steps return limitations. Assignment values,
quote removal, comma-separated elements and whitespace are checked as Dagger
reads them. The checks fail closed; the manager can use module defaults or
explain a refused value. The capture accepts only a verified engine Service ID.

Previews need no per-project setup. `osmia feed` renders an image as `[image: URL]`, or an archived member's
placeholder after its image bytes have been removed.

## Design Sessions

`osmia design open <project-id>` opens a design conversation whose brief initially lists only that project. A brief without a list also means the session's project. The agent sees a catalog of all active project names, upstreams and in-brief status. Brief projects' charter and entity map are in context; other active projects' are files in its view. It is the `designer` role, on a design thread of its own. Its tools are exactly `file_read`, `read_repo`, `draft_brief` and `set_title`. It can read committed source in any active project, with no source writes, VCS or credential access. It works without Hearsay. Exploratory `osmia session` chats keep their separate writable worktrees.

Use `design send` and `design read` to discuss intent. The agent asks material readiness questions with recommended answers and collapses other assumptions on the web page. A direct owner request to add or remove a project confirms that change. An inferred change is raised as a readiness question and applied only after agreement. Optional `draft_brief.projects` replaces the list; omitting it keeps the current list. It must be nonempty, unique and active. Paused projects are allowed; the session's project can be removed while another remains.

The agent titles the session with `set_title` once its context is clear, and replaces the title when the subject changes materially. A title is one non-empty line of at most 200 characters under the status goal's identifier rules (no Osmia, backend or session IDs, hashes, model names, URLs, paths or branch names); a refused title records nothing and the turn continues. The latest title is the design's `title` in `design list`, `design read` and the status entry of the session, and a session without one is shown by its workstream ID. A title starts no work and does not change the brief, its revision or a pinned Start. `osmia design list` appends the title to each titled session's line. When Start completes, the manager gets one turn that titles the started work from the handed brief: it sets the work's status goal, which is the title the started workstream or workgroup shows from then on. That turn goes to the manager thread that continues the conversation: the session's own thread when its project is the sole selected project, and otherwise the workgroup's shared manager thread, whether several projects were selected or only one other project. A restarted or retried start does not send it twice, and it does not wait for `events.progress_window`.

`osmia design read <design-id>` prints `Title: …` when a title is set, then `Brief revision: N`, then `Projects:` with the ordered project IDs and `(home)` beside the session's project when listed, followed by brief text and the conversation. With `--json` it returns `design` (including `brief_revision`, `brief`, `projects` and, when set, `title`) and the conversation fields (`workstream` and `entries`) at the top level.

`osmia design start <design-id>` first reads the current brief, prints `Starting with:` followed by its revision and ordered project list, then sends that `brief_revision` to `POST /v1/design/{workstream}/start`. With `--json`, the starting list goes to stderr and stdout remains the API response. A stale pin returns `conflict` (exit 5) and starts nothing; read the brief before trying again. Start is also refused until a brief exists or while a turn is unfinished. The API pin is optional for direct clients, but CLI and web always send the revision they read.

The web's read-only **Brief** panel above Start shows the latest revision and project names with home marked; brief text is collapsed by default. It refreshes when a brief is recorded. The project list is not editable there: request changes in the conversation. Start sends the displayed revision, surfaces a conflict and refreshes the panel when the brief changed.

Start records the brief's ordered list as the owner's decision and allocates one member per project without an architect selection turn. The handed text, revision and list are durably bound through crashes and retries; recovery completes the exact start once or leaves it safely retryable with nothing allocated. The brief wins over its reference transcript. The conversation and shared manager stay at the session's project even when it is not a member. The shared manager opens a new thread from the brief and the design transcript; the design agent's thread is not continued. The original design ID continues to work for conversation, packet and ratification. One ratification approves the workgroup spec, graph and every slice; all members wait for seal completion. Project membership stays fixed until ratification; to change it, abandon and hand in again. Afterwards amend/cancel retain their existing behavior. Every member keeps its own delivery approval.

**Open a design session** uses `POST /v1/design`; the design read is `GET /v1/design/{workstream}`. All design commands support `--json`.

`osmia design destroy <design-id> [--json]` permanently removes an open design
session before a workgroup has been started from it. It removes its trace,
conversation, documents, any worktree, stored model-session and turn state, and
its one-workstream workgroup entry. This cannot be undone and keeps no archive
record or retained title. A running or starting turn, a workgroup start in
progress, or an already started design is refused with `conflict` (exit 5).
Unknown or already destroyed sessions return `not_found` (exit 4).
See [destroying sessions](running.md#destroying-sessions) for removal and
recovery details.

The owner API uses `POST /v1/design/{workstream}/destroy` and
`POST /v1/sessions/{workstream}/destroy`, with no request body. Both return
`{"project":"p_…","workstream":"w_…","destroyed":true}` on success and
the usual API error response on refusal. These controls are unavailable to
runtime agents. The [OpenAPI reference](openapi.json) describes both routes.

## Dependencies, delivery and retention

The architect's workgroup graph must be acyclic. A **contract** edge (the
preferred default) resolves when its interface is in the ratified workgroup
spec. A **hard block** starts no dependent unit before the upstream PR merges.
A **merge-order** edge allows parallel building, but keeps the dependent PR a
draft until the upstream merges. The service polls GitHub for merges; an
owner-recorded merge with `osmia merged` also counts. Merge is the only release
signal; tags, versions and agent completion do not release dependencies.

While waiting, dependent roles receive the upstream branch or commit. A
published dependent PR is a draft linking the upstream PR and stating the
dependency; approving **Mark ready for review** in the meantime is recorded but
leaves it a draft. When the merge is recorded, the dependent updates its
reference to the merged commit, repairs check or review failures within its
slice, re-runs final review and presents a fresh delivery approval before
the update is pushed and the PR is marked ready. No new owner-started
workstream is needed for that repair; only a design gap needs escalation.
Expected waits appear in status, such as `waiting on owner: repo-a#123 merge`,
and create no inbox entry or notification. An assembled workstream whose final
review waits because `osmia serve` was started without `GITHUB_TOKEN` shows
`waiting on owner: final review N waits for a GitHub credential: ...`: nothing
is pushed or opened until `serve` is restarted with the token.

When all unit cells are merged but necessary discoveries or pending amendments
hold assembly, the web pane shows `blocked`, the blocking work and a manager
attention item. The wait remains visible after the manager stops. An idle
workstream shows its actual next phase, such as assembly or final review, even
if an earlier manager message says units are running.

If settling a necessary discovery exceeds approved intent, the manager raises
a necessary work decision in the inbox and Conversation. Its card shows the
discovery, affected criterion, scope conflict, blocked outcome, options with
consequences and recommendation. Press **Use recommendation** or choose another
option to fill your answer, or write your own, then press **Answer** to record
your ruling. Selecting a recommendation or option alone does not submit it.
Only your explicit answer settles this owner question.
The manager receives your ruling and carries out the authorized disposition or
requests the required amendment. Answering removes the card; assembly still
waits until every blocking discovery and amendment is settled. The pane and card
refresh as these changes happen, without a page reload.

A workstream's pull request opens as a draft at assembly with no approval, and
every later commit of an assembled workstream is pushed to it without one; each
push is signed as the owner by the service. The owner's decision is **Mark
ready for review**, per workstream, of the description. A delivered
workstream's update after a drift refresh or a dependency merge needs its own
fresh approval before it is pushed. There is no group-wide delivery approval or
pre-authorized update. Final-review acceptance remains a separate gate. The
factory never merges a PR, releases it or pushes a base branch.
After each push the service reads no Dagger Cloud status for 2 minutes, then
reads the pushed commit's combined statuses at `pull_request_poll`. The result
comes from those statuses alone: the **Run Dagger Checks** status is the run and
the other statuses count its checks. A completed run that reports no checks or
has checks without a result is incomplete, never a pass, and a failure is rerun once with
`dagger cloud checks rerun --failed --pr <N>` (with `--org` from
`dagger.organization` for a project without a fork) and settled only by a posting made
after the rerun was requested. `osmia delivery` shows the result,
`osmia checks <workstream-id> keep-waiting|continue` answers a **Checks
missing** question about one push, and [the running guide](running.md#draft-pull-request-and-cloud-checks)
describes the whole flow.

The project pane shows planning, ready, building, paused, blocked (naming its
wait), PR open, delivered (merged) and cancelled. Stored workflow state
`delivered` also records a PR marked ready for review, so it alone does not prove merge.
A ready but unmerged PR keeps its member unresolved, just as a draft does.
Resolution requires cancellation/abandonment or delivery with an owner-recorded
merge or a recorded merged outcome matching the current publication's PR.
A closed but unmerged PR, an outcome for an earlier PR and delivery without
merge evidence remain unresolved. This includes one-member workgroups;
their delivery cleanup keeps its existing trigger, separate from resolution.
The service observes every delivered member's current PR at most once per
minute, including members without a same-repo base or downstream edges. A
matching merged or closed outcome stops observation. Failed lookups are
retried without recording an outcome; closed without merge remains unresolved.

On member resolution (merged or cancelled), its own slice, spec, plan and
workspaces leave active state and bundles. The workgroup spec remains active
for the shared manager and all unresolved members until every member resolves,
including a dependent waiting on or repairing after a merge. At both levels,
trace history is retained until archive. Archiving and eligible cleanup
of one terminal member preserve the survivor's original conversation and
workgroup spec across restart; missing live history yields a truthful error or
hold and does not count as a merge. Archive and cleanup never establish a merge
or resolve an unmerged publication.
An archived member without pinned merge or cancel evidence keeps the group
unresolved and its workgroup spec active; the pane shows **blocked** with a
missing-evidence diagnostic rather than **delivered (merged)**.

**Open question:** integration-gate edges await an owner ruling on how a combined
test of both branches runs. They are not supported and the architect must not
propose them.

## Amend and cancel

Send an amend or cancel request to the shared manager in any member's conversation,
including the original continued design chat:

```sh
osmia send <workstream-id> "Amend the workgroup: keep the API compatible and add resumable uploads."
osmia send <workstream-id> "Cancel this workstream; show the dependent impact."
osmia conversation <workstream-id>
```

The committee debates only the amendment delta. The manager presents one impact
summary; approve or reject it in the same chat. This is the amend's only owner
approval prompt; later approvals to mark a pull request ready remain per workstream.

| Item | Impact | Action |
| --- | --- | --- |
| Unit | Section unchanged | Preserve its state and commits |
| Unit | Completed, section changed | Revision unit with new commits on the same branch |
| Unit | Started or merged, section removed | Keep its state, workspace and records; revision unit removes its code |
| Unit | Not started, section removed | Removed, never started; revision unit as above |
| Unit | New section | New unit |
| Unit | Started, section added again | Return to implementing under the same identity |
| Unit | Merged, section added again | Revision unit with new commits on the same branch |
| Workstream | Not started | New slice and replan |
| Workstream | In progress | Pause at next unit boundary, then rework |
| Workstream | PR open | Same branch and PR; fresh review and individual delivery approval |
| Workstream | Merged | New follow-up workstream in the workgroup |

Contract sections cannot be changed inside a slice. Contract amendments cascade
along edges; reopened units queue behind their dependencies. Unaffected work
continues. Cancel can target one member or the entire group. Its impact summary
includes dependent cancellation or re-planning, and at cancel time asks whether
open PRs are closed or left as drafts. Merged work is never reverted; undoing it
is a new request. Stops occur at whole-unit boundaries, with unlanded work kept
on unit branches. Pending approved operations retain their exact pins through
archive and restart. An archived member never holds up a change for the
others: its slice is frozen, a delta that changes it is refused with a reason
naming it, and it receives no effect while the survivors' change applies.
These conversation controls do not introduce a separate `cancel` command.

## Projects and workgroups

Existing non-session workstreams belong to workgroups through their existing manager threads; exploratory sessions keep their separate kind and thread. See [configuration](configuration.md#workgroups-at-startup).

Use `project add` for each repo and hand-in project lists for coordinated work.

## Commands and flags

- `serve [--detach] [--root PATH]` validates and starts the service. Detached
  mode waits for readiness and appends output to the private root `service.log`.
  `stop` requests local shutdown over the Unix socket. SIGINT and
  SIGTERM drain requests and release ownership and the socket. A live owner is
  refused; a provably stale socket is recovered automatically. The service
  runs the architect, committee and manager turns in each role's
  configured sandbox. A startup failure prints no detail; run `doctor`.
- `client --server URL --mode kitchen [--capacity N] [--dir PATH]` connects a
  kitchen through the same machine identity, with a default active-order capacity
  of one and no worker slots. Its durable transport journals receipts and buffered
  observations separately from chef directories. Execution recovery must be
  attached before dispatch; this command alone does not prepare or launch a chef.
  Connectivity loss and client interrupts preserve local work. See
  [client machines](running.md#client-machines) for contact and receipt semantics.
- `client --server URL --slots N [--dir PATH]` runs model sessions on this
  machine in worker mode for the server at URL, which is the server's tailnet API. It runs on
  Linux and macOS, in the foreground only, and takes flags only: it reads no
  config file, has no profile settings and has no background or detached mode,
  so `--detach`, `--background`, `--config` and the like are refused with a
  message that says it runs in the foreground. Osmia ships no unit files for it;
  keep it running with the machine's own tools. `--slots` is how many turns the
  machine runs at once, whatever the role. `--dir` is where the client keeps its
  cached clones, its session directories and any view or result the server has
  not yet answered for; it defaults to `osmia-client` in the user's data
  directory. The client checks each profile the server hands it with the tool
  checks `doctor` runs, reports which it can and cannot run with the fix for
  each missing tool, and checks again when the server reloads. It builds each
  turn's view from a cached clone fetched over the server's read-only git route,
  runs the session with this machine's own provider login (`sbx login`,
  `sbx secret set`) and Dagger setting (`DAGGER_CLOUD_TOKEN`, or
  `_EXPERIMENTAL_DAGGER_RUNNER_HOST`), forwards the sandbox's tool calls to the
  server, and sends back the result and the finished view. It writes no trace
  records and exports no telemetry; it logs to stderr only. The first Ctrl+C or
  SIGTERM drains it: it takes no new turns, keeps its connection, lists the turns
  still running and exits once their results are sent. A second Ctrl+C cancels the
  running sessions and still sends each mason's files. When the connection drops
  the client keeps its sessions running for the lease's grace window of about two
  minutes and reattaches them by turn ID; after that it cancels them and keeps each
  mason's files on disk, trying again until the server answers accepted, already
  recorded or superseded. [Client machines](running.md#client-machines) covers
  setting a machine up: joining the tailnet, the provider login and Dagger
  setting each machine keeps for itself, and keeping the client running with the
  machine's own tools. Placement, resumed turns and the drain are described there
  and in [configuration](configuration.md#top-level-configtoml).
- `doctor [--json] [--root PATH]` checks what `serve` needs; see
  [doctor](#doctor).
- `status` shows health, loaded configuration digest/root, each configuration
  file on disk against the loaded configuration as `config` prints it, the
  active projects and repos
  and their trace paths (or that none is configured), its charter state (rule
  count, recorded revision and numbering diagnostics), diagnostics, the last failed reload (`Last reload failed at
  <time>: <file>: <field>: <reason>`) until a reload succeeds, effective
  runtime controls and the project's
  context mode (`file`, a normal mode), with
  `budget.per_day` today's known spend against it (`Daily budget: USD <spend>
  of USD <limit> spent on <day>`, marked `at least` with the count of attempts
  whose cost is unknown), today's
  provider usage (`Provider usage on <day>:`,
  then per provider `<provider>: USD <spend> known spend`, marked `at least`
  like the daily budget, with `Limit: <status> kind=<kind> until <time>` or
  `until cleared` while a usage limit is in force (the provider `sbx` is
  Docker Hub's pull rate limit, which holds every sbx role, and `Paused:` lists
  them), `Fallback: <role> runs
  <profile> in place of <configured>` and `Paused: <role> has no fallback
  available` for the roles the limit affects, and an `unattributed:` line for
  costs no attempt names a provider for), the
  capacity (`Capacity (per workstream <n>):`, then
  `<role>: <used> of <limit> slot(s) in use`, with `, <n> waiting` appended when work
  waits, for mason, reviewer, committee, checks and manager (the factory-wide
  `capacity.manager` pool of background manager turns, whose waiting
  entries are the queued turns, oldest first), and `<role>: <used> in use, unbounded (no factory-wide
  limit; at most one turn per workstream)` for the architect, which
  no configuration setting limits, each followed by `Waiting: <workstream> turn <turn> of <agent>
  (<reason>)` or `Waiting: <workstream> unit <unit> (<reason>)` for the work
  waiting for a slot; a turn waiting for the client that holds its saved session
  names it, `(client <client>)`, and one that no connected client can run says
  `no-client`), then `Clients:` with the local client and each connected client:
  `<name> (<tailnet node ID>): <used> of <slots> slot(s) in use`, `, lease healthy` or
  `, lease late` with when the lease ends, and `, draining`, each followed by
  `Takes no new turn: <reason>` when it takes none (draining, no slots, every slot
  taken, no report yet, or can run no profile, which lists what is missing and
  the fix), `Running:` for each turn on it, `Can run:` and `Cannot run:` for its
  profiles with the `Missing:` item and its fix, `Skips fallback:` for each
  fallback profile it cannot run, and `Failed:` for the latest turns that failed
  on it, such as a turn that failed for want of a provider login; the local
  client reads `no slot limit` until `capacity.local_slots` sets one), each
  role and profile whose latest turn attempts failed with infrastructure
  failures (`Infrastructure failures: <role> on profile <profile> failed <n>
  time(s) in a row; last at <time>: <failure>`, naming the clients the failed
  attempts ran on as `on client <client>`), the
  workspace backend new workstreams get
  (`Workspaces: setting=<setting> new_workstreams=<backend> jj=<version>`,
  `none` when `workspaces = "jujutsu"` finds no supported `jj`, which a
  diagnostic explains), then each
  workstream with its state, open question count, context mode and workspace
  backend (`workspaces=git` or `workspaces=jujutsu`), its latest
  drift rebase (`Drift: rebase <n> <outcome> at <time>`) once it has one, a
  `hill-climb` workstream's one-line climb summary (`Progress: 14 attempts ·
  attempt 15 measuring · best −18.4%`), and the
  manager's goal and attention (`Attention: none` when nothing needs
  you), or `no status yet`. The overview leaves archived workstreams out;
  `osmia status <workstream-id>` still shows an archived one. Open owner gates
  appear under the workstream even before a status is written. Write the charter with
  `osmia edit charter`; see [charter](charter.md).
- `status <workstream-id>` shows one workstream of the active project: the same
  facts, the same `Progress:` line for a `hill-climb` workstream and owner gates, its latest drift rebase with its reason and one
  `Moved:` line for each of its upstream moved events, then `Units:` with one line per unit of the sealed plan or follow-up and its state
  and the latest available card (headline, happened and any owner action) beneath it; the service fits a mason's card rather than refusing its report, so a unit whose mason gave a card that did not fit shows the shortened card, or none
  once the workstream is building, and for a landed unit its commit on the
  feature branch, the reviewed candidate and base with the approval that
  landed it, and the criteria it meets, then the full status (goal, attention, note, one line per active
  agent, and when it was written), or `Status: none yet` before the manager
  writes one. `Live agents:` below the narrative lines shows each active
  or parked turn's role, optional unit, state, RFC 3339 start time, elapsed
  seconds, effective profile, optional attempt number and `resume` or `replay`
  path, and a parked question's trace number. A workstream the project does not hold fails with
  `not_found` (exit 4); with no project configured it fails with `no_project`
  (exit 4).
- `trace <workstream-id> [unit <id>|criterion <spec#n>|commit <full-sha>]`
  walks the active project's durable trace through the service API. With no
  selector it lists sealed revisions, criteria, units and delivery. Selectors
  show revision identifiers, provenance, evidence and explicit gaps. `--json`
  returns the complete typed response. Delivered and abandoned workstreams
  remain readable. A missing selector returns `not_found` (exit 4); malformed
  input returns `validation` (exit 4). A ratification, ruling or other decision
  Jev made carries `jev` as its `decided_by` and names its judgment; the
  command prints it as `(decided by Jev)` after the decision. A transition in a
  unit's history carries `decided_by`, `judgment` and `default_to` when the
  transition router chose it; the command prints `(decided by Jev)` after a
  transition on which Jev departed from the default state, and after no other:
  a followed default, a fallback, a move an owner or one of Jev's gate decisions
  authorised and a reviewer's verdict print nothing extra.
- `send <workstream-id> <message>` sends a message to the workstream's shared workgroup manager.
  The message is one argument; quote it. The service records it
  before answering, and the output names the message's turn ID and its state
  (`queued`). The manager answers it as its next turn, after any turn
  already running. A message to an abandoned workstream is recorded but never
  answered; the next service start completes it as cancelled and
  `conversation` lists it as `failed`. An empty message, or a workstream the active project does
  not hold, fails with `validation` (exit 4); with no project configured it
  fails with `no_project` (exit 4).
- `conversation <workstream-id>` lists the owner's messages to its
  workgroup's shared manager and its final responses, oldest first. Each
  entry shows when it was sent or answered, who wrote it, its turn ID and the
  turn's state (`queued`, `running`, `done` or `failed`), then its text
  indented. It fails like `send`.
- `inbox` lists every owner decision waiting for you across the workstreams
  across active projects, oldest first: escalated questions, owner questions
  about necessary discoveries, ratification packets, contested units, amendments presented on the current seal, held drift rebases,
  **Mark ready for review** decisions, **Checks missing** questions, final
  reviews whose pull request checks did not complete, failing publications,
  parked bases, notices held from
  the manager and loop guard pauses. The service retires undecided
  amendments when the sealed spec or plan moves past their filing seal; the
  owner receives no card for them, even before the retirement pass runs.
  Questions escalated together are one entry, headed by its inbox number, when
  it was escalated, its workstream and batch; any other entry is headed by its
  kind, when it opened, its workstream and its unit or amendment. Each shows
  the question (the manager's rephrasing of an escalation, the
  service's statement of any other decision), what is blocked, the options
  (`none until what blocks it is resolved` for a ratification packet an
  objection blocks), the recommendation when there is one and each escalated question as its asker
  put it. Then it shows the revision the decision is taken on (the packet
  revision and the spec and plan revisions it names, the amendment packet
  revision, or the final review, report revision and commit) and the command
  that answers it: `answer`, with `answer <number> --accept` when there is a
  quick reply, `ratify`, `contested`, `amendment`, or `delivery` then
  `approve` (or `land` on a project that lands). A marking ready that the service holds because it was started
  without `GITHUB_TOKEN` is listed as soon as it is asked for: nothing is
  pushed or asked of GitHub until you restart `serve` with the token, you mark
  the pull request ready on GitHub yourself, or you merge the branch into
  upstream yourself and record it with `merged`. Any other failing publication
  is listed once three attempts in a row have failed: its question carries the last failure, such as GitHub's
  refusal with the token permissions it asks for, and it says when the next
  attempt runs. It takes no answer; fix the cause and it leaves the inbox once
  an attempt succeeds. A final review whose pull request checks did not complete
  three times in a row is listed with the last failure and when the statuses are
  read next; it takes no answer, and it leaves the inbox once a run completes. A
  held drift rebase, whose conflict resolution review
  sent back `shed.max_bounces` times, or whose drift mason or reviewer turn
  failed or ended without a verdict, is answered with `rebase`, which
  asks for another, or by asking the manager with `send` to hand it
  back with a note its drift mason and reviewer receive; it leaves the inbox
  once either is recorded.
  A parked base is a workstream whose base workstream, or an ancestor of it,
  was abandoned or lost its branch; nothing of it runs but the manager
  and the check of its base. When its own base was abandoned it is answered
  with `upstream`; otherwise it leaves the inbox once the base is available
  again, or you abandon the workstream.
  Notices are held once the manager's turns delivering them failed five
  times in a row; `send` a message once the cause is fixed, and they follow
  its answer. A loop guard pause, set when a workstream ran
  `loop.max_sessions` sessions without progress, is answered with `resume`.
  An owner question about a necessary discovery is raised by the manager when
  approved intent cannot settle the discovery. It is headed by its inbox
  number, when it was raised, the member workstream and the discovery, and
  shows the decision, the criterion the discovery serves, the conflict with
  approved intent, what is blocked, each option with its consequences and the
  manager's recommendation. It is answered with `answer`; the manager receives
  your ruling and carries it out, and the discovery leaves the inbox when you
  rule. Decided entries, superseded packet revisions and entries of an
  abandoned workstream are left out. Without a project or a trace the inbox is
  empty.

  Jev decides some of these gates itself. When a ratification, an amendment
  that changes the approved intent, an escalated question, an escalated
  contested unit or an escalated objection reaches its gate, the service asks
  Jev once, in a worker of its own, with what the card shows and only the
  options that need none of your words: `ratify`; `approve` or `reject`; one of
  the options the manager wrote; `review`; `dismissed` or `overruled`.
  When Jev's confidence reaches `jev.decision_threshold` its pick is recorded as
  the decision, with Jev as its actor and a link to its judgment, the flow
  continues as if you had chosen it and the entry never reaches the inbox.
  Reading the inbox, the status or the open decisions never asks Jev and never
  records a decision; they leave out a gate while its judgment is pending. When
  Jev answers below the threshold, defers or falls back, the entry reaches you
  as usual and is not judged again; its recommendation is Jev's pick with its
  confidence (the entry's `jev` field) when Jev gave one, and the manager's
  when it did not. A confident pick the service cannot carry out, such
  as a ratification of a plan that stopped validating, also leaves the entry
  with you, showing Jev's judgment. Your own decisions (the delivery card,
  charter proposals and conflicts between charters, a project that needs no
  change, a presented cancellation and your own objections) are sent to Jev the
  same way and are binding at `jev.owner_threshold` instead; `charter` and
  `delivery` label a decision Jev made "decided by Jev". An option that needs
  words is sent only when the manager already wrote them. An owner question
  about a necessary discovery is never sent to Jev: only your ruling answers
  it.
- `answer <inbox-number> <ruling>` records your ruling on an inbox entry. The
  ruling is one argument; quote it. The service records it before answering;
  the manager then rephrases it for every asker of the entry, whose
  threads resume with it as their next turn. The number is the one `inbox`
  shows; it stays the entry's number for the life of the project. A number
  that is not a positive integer is a usage error (exit 2). An empty ruling or
  a number no entry carries fails with `validation` (exit 4); with no project
  configured it fails with `no_project` (exit 4). An entry that already has a
  ruling, or belongs to an abandoned workstream, fails with `conflict`
  (exit 5) and records nothing. While several projects are active, inbox
  numbers are counted per project: `answer` finds the project whose open
  escalation or discovery question carries the number, and when more than one does it fails with
  `validation` (exit 4), listing them; `--project <project-id>` names the
  project to answer in, with or without `--accept`. A ruling on an owner
  question about a discovery reports the discovery instead of questions, and
  the manager receives it as its next event turn to carry out; answering again
  with the same text records nothing new.
- `answer <inbox-number> --accept` records the entry's eligible `quick_reply`
  as your ruling through the same path. When the entry has no eligible quick
  reply, or the inbox lists no escalation with that number because it is
  already ruled, belongs to an abandoned workstream or does not exist, it
  fails with `validation`
  (exit 4), explains that you must give a ruling explicitly, and records
  nothing. A number that is not a positive integer, or a ruling given as well,
  is a usage error (exit 2). The inbox JSON response includes
  `quick_reply` for clients to inspect before offering acceptance.
- `charter` lists the charter rules the manager proposed from your
  rulings that wait for your decision, oldest first: the workstream and
  question, the rule and the number it would take, the ruling it comes from
  and your words in it. `charter <workstream-id> <question>` shows one
  proposal in any state; once it is `chartered` it shows the number the rule
  took and the charter revision that records it.
  `charter <workstream-id> <question> <ratify|decline> [note]` decides it.
  `ratify` has the service append the rule to your `charter.md` as its next
  number, under a `## Standing rulings` heading and with the source ruling in a
  comment, and every later bundle on the project carries it as a notice; an
  edit you save to the charter meanwhile is recorded, not overwritten.
  `decline` changes nothing but the proposal. The note is optional and is one
  argument; quote it. Deciding again the same way prints the recorded
  decision; deciding the other way fails with `conflict` (exit 5), as does a
  proposal of an abandoned workstream. An unknown proposal fails with
  `not_found` (exit 4). You can also tell the workstream's manager your
  decision with `send`.
- `contested <workstream-id> <unit> <review|revise> <note>` records your
  direction for a contested unit shown by `status`. Quote the required note.
  The workstream's manager rules on a contest first when it is
  confident, and raises the rest to your inbox with its findings; you can
  rule on any contested unit yourself.
  `review` requests another reviewer verdict on the same candidate; `revise`
  returns the findings and your note to the mason. For a mason contest,
  `status` shows whether the mason gave up or exhausted the clean-turn bound, which
  counts the continuations after turns that ended without an accepted report;
  only `revise` is accepted, resuming its thread in the existing workspace
  with a fresh clean-turn allowance. Neither decision approves a unit.
- `move <workstream-id> <sketched|in-shed|ratified|building|assembled|delivered|abandoned> <note>`
  moves a workstream the state machine left stuck or wrong. Quote the
  required note. Before ratification, `sketched` asks the architect for a
  redraft with your note once debate has concluded, `in-shed` asks for one
  more round of debate, and `ratified` ratifies the latest ratification
  packet; `abandoned` abandons the workstream with your note as the reason.
  Those are the same actions as `shed redraft`, `shed more`, `ratify` and
  `abandon`, with the same refusals. `assembled` asks for a fresh final review
  of the branch as it is, which the reader receives with your note: use it
  after a final review failed or the branch changed under it. It moves a
  `building` workstream whose units have all merged, reruns the review of an
  `assembled` one, and returns a `delivered` workstream whose pull request is
  open to final review. `building` reopens an `assembled` workstream, or a
  `delivered` one whose pull request is open, on its existing feature branch.
  It stays building until a revision filed after the move is decided and its
  units land, or until you move it to `assembled`, and its final review then
  runs again. The open pull request is updated only after that final review
  and your approval of marking it ready. `delivered` returns a reopened workstream to
  delivered while its feature branch is still what its open pull request
  carries. A workstream whose pull request is merged or closed, or whose merge
  you recorded with `merged`, does not reopen. A move the workstream's state
  refuses, or one made while its publication is in flight, fails with
  `conflict` (exit 5). The manager proposes a move to `building` or
  `assembled`, and the router commits it by default. A redraft (`sketched`),
  another round (`in-shed`) and a return to `delivered` leave the workstream
  where it is by default, and Jev may depart from that. A proposal for a
  gate (`ratified`, `abandoned`) waits on a card for you; the manager tells you
  what it did or points to the card. After three final reviews with blocking findings,
  the default is that reopening is yours to decide: a proposal to reopen leaves
  the workstream where it is and tells you, unless Jev departs from that default
  at the strict bar and records why.
- `move <workstream-id> <unit> <planned|ready|implementing|checking|reviewing|approved|contested> <note>`
  moves a unit the state machine left stuck or wrong. The unit must
  not have merged: it is planned, ready, implementing, checking, reviewing, approved,
  waiting or contested. Quote the required note. `implementing` gives the mason
  a turn with your note and a fresh clean-turn allowance in its existing
  workspace; `checking` runs the checks again on the recorded candidate;
  `reviewing` has the reviewer review the recorded candidate again with your
  note; `approved` records your approval of the recorded candidate, which the
  foreman lands; `contested` holds the unit in your inbox. Moving a unit to the
  state it is in restarts that stage. A unit that has not started moves only
  to `ready` (once every unit it depends on has merged; moving a ready unit to
  `ready` kicks it) or to `planned` (while one has not). A unit the foreman is
  landing or rebasing fails with `conflict` (exit 5), as does a started unit
  moved to `ready` or `planned`, an unstarted one moved to a state of started
  work, a merged unit, or a unit that is no longer in the plan; an unknown unit
  fails with `not_found` (exit 4). A plan that cannot be read fails with
  `internal`, and the service log has the cause. The manager
  moves units on your behalf too, within the limit it shares with its
  contested rulings, and moves a unit when you ask it to with `send`.
- `abandon <workstream-id> <reason>` abandons a workstream of the active
  project that is neither delivered nor abandoned. The reason is one argument;
  quote it. The service records the move to `abandoned` with you as actor and
  your reason, cancels the workstream's running turns (their recorded work is
  kept), completes its queued turns as cancelled, and runs no turn of the
  workstream again, including after a restart. The trace, `handed/` and every
  branch stay. Once its turns are done, the service removes the workstream's
  workspaces, committing each unmerged unit's files to that unit's branch
  first, and its session directories, agent transcripts included. `status`
  then shows the state `abandoned`. An empty reason, or a workstream the
  active project does not hold, fails with `validation` (exit 4); a delivered
  or already abandoned workstream fails with `conflict` (exit 5).
- `rebase <workstream-id>` asks for a drift rebase of one `building` or
  `assembled` workstream, or a delivered workstream with an open pull request,
  that is not paused, whatever its project's
  `upstream_rebase` cadence: the foreman fetches upstream, or the base
  workstream's branch, and rebases the feature branch and every unit in flight
  onto it. The command returns once the request is recorded and names the
  drift rebase that answers it (`Drift rebase <n> requested for workstream
  <workstream>`). Asking again before that drift rebase starts names the same
  one. The foreman runs it on the project's lander once no landing or other
  drift rebase holds it; follow it with `status <workstream-id>`. A request
  also resumes a workstream whose drift rebase is held. A workstream that is
  not eligible for drift, or is paused, fails with `conflict` (exit 5) and
  why. The web page offers the same as Check for drift in a building or
  assembled or delivered workstream's menu. Drift checks for delivered PRs run only
  on request; workgroup merge detection still polls GitHub for dependencies. A changed branch passes conflict
  resolution and final review, then asks for fresh owner approval before
  updating the existing remote branch and PR. An unchanged branch needs no
  approval or push; closed or merged PRs cannot be updated. The workstream
  stays delivered. `project rebase` asks the same of every eligible
  workstream of a project.
- `checks <workstream-id> keep-waiting|continue` answers the `Checks missing`
  inbox entry the manager opened when a push's Dagger Cloud check
  results did not appear (or the project has no Cloud Checks). `keep-waiting`
  leaves the watch of the pull request's statuses running and records no
  result. `continue` lets the final review of that pushed commit start
  without check results; the final read is told that no check results exist
  and that you chose to continue. The answer applies to the push the entry
  names only: when a later push supersedes it the entry closes, and the
  command fails with `conflict` (exit 5) instead of applying to the new push.
  Only you can give the answer; the manager cannot.
- `recover <workstream-id> [unit-id] [--json]` approves the move of the
  `Approve this recovery move` inbox entry of that workstream (of that unit,
  when the workstream has several): a stall that neither Jev nor the manager
  cleared, or a move that belongs to you. The entry shows the exact
  move (the subject, the state and version it was read at, the target and
  why), and the command submits that move and nothing else. The router
  applies it as a pinned owner decision with its usual effects, records you
  as the decider and asks Jev nothing. The move applies only while its
  subject is still in the state the entry shows: when it has moved on, the
  command fails with `conflict` (exit 5) and the entry closes. The entry of a
  unit that is no longer in the plan closes too. With no entry open the command
  fails; with several open and no unit named it lists them
  and approves none.
- `upstream <workstream-id> <base-workstream-id>` continues a workstream
  parked on its abandoned base from upstream instead. The base is the
  abandoned workstream the inbox entry names. The service fetches the
  project's base branch and checks that it already holds the changes of the
  base the workstream builds on: merging the commit of the base the feature
  branch was last rebased onto, or the base's branch before the workstream is
  sealed, into upstream must be clean and change nothing, so squash and
  rebase merges count. It then records upstream as the workstream's base and
  releases the park, with you as actor, and the workstream's next drift
  rebase replays its own commits onto upstream and moves its seal there. The
  output names the upstream commit and the integrated base commit. A
  workstream that is not parked, whose base is another workstream or is not
  abandoned, or whose base's changes upstream lacks or conflicts with, fails
  with `conflict` (exit 5) and stays parked.
- `archive <workstream-id>` permanently archives delivered or abandoned work.
  The archived list retains its title, ID, outcome, archive time and, where one
  exists, its delivery link (the pull request URL, or the recorded upstream
  commit for an owner-recorded merge); `status <workstream-id>` marks it
  `archived=true` and names who archived it, `archived_by=owner` or
  `archived_by=manager`. The manager archives a delivered
  workstream by itself when its own pull request merges, so you rarely need
  to; the owner's archive stays available for every terminal workstream, and an
  archive that exists is never replaced, so `archive` on a workstream the manager
  archived changes nothing and reports the manager. The service
  then deletes the workstream's own independent
  storage, its dedicated trace repository and its temporary workspaces,
  including handed inputs, decisions, turns and complete check output, from
  disk. It does not rewrite or prune any Git history. The archive record
  remains in `runtime.json`, and target-repository branches remain. Archive
  pins `resolution_evidence` as `merged`, `cancelled` or `unresolved`, and
  `resolved` is true only with merged or cancelled evidence. Archive
  cannot be undone; `unarchive` returns a conflict. A repeated archive request
  changes nothing. Other states fail with `conflict` (exit 5); abandon the
  workstream first. Archived workstreams receive the same one-time
  cleanup automatically, with their title, outcome and delivery link filled in
  while the trace is still present. Cleanup is deferred, with a logged reason,
  while the workstream has unfinished turns, pending or unacknowledged
  operations or a temporary workspace still being cleaned, or while a retained
  workstream depends on it as a base; failures are retried, and an interrupted deletion
  is resumed, not mistaken for a live trace. The web archived list distinguishes
  pending cleanup from a deleted trace.
- `shed object <workstream-id> <argument>` adds your own objection to the
  current round of a workstream's debate. The argument is one argument; quote
  it. It is recorded as yours, stands in the dissent record and blocks, and the
  architect answers it in its reply to the round. Dismiss it with `shed rule`
  when it is settled.
- `shed rule <workstream-id> <objection-id> <sustain|dismiss> [note]` rules on
  one objection that stands. `sustain` makes it block whatever its kind, until
  its member concedes it after a redraft; `dismiss` records your disposition
  and it blocks no longer. The note is optional and is one argument; quote it.
  An objection that does not stand fails with `not_found` (exit 4).
- `shed overrule <workstream-id> <objection-id> [reason]` overrules one
  objection that stands, charter vetoes included: your disposition is recorded
  against the revision the documents are at, the objection stays in the dissent
  record and blocks no longer. Use it at the decision point, where `shed rule`
  is for settling an objection while debate runs. The reason is optional and is
  one argument; quote it. An objection that does not stand fails with
  `not_found` (exit 4).
- `shed skip <workstream-id>` skips debate for a `sketched` or `in-shed`
  workstream. No further committee or architect turn starts; the workstream
  still needs your ratification of the spec and the plan. A running round,
  reply or redraft, and a debate already skipped, fail with `conflict`
  (exit 5): a turn already dispatched runs to its record, so the skip waits for
  it.
- `shed more <workstream-id> <rounds>` asks for that many further rounds once
  debate has concluded, between 1 and `shed.max_rounds`; what you ask for is
  what runs, and it replaces the cap. Debate resumes from the conclusion. A
  debate still running or never concluded fails with `conflict` (exit 5), a
  count out of range with `validation` (exit 4), and a count that is not a
  number is a usage error (exit 2).
- `shed redraft <workstream-id> <note>` sends the spec and the plan back to
  the architect once debate has concluded. The note is what to change and is
  one argument; quote it. The architect writes the redraft, and debate resumes
  with one round that reads it. A debate still running or never concluded, a
  skipped one, and a conclusion you have already asked a redraft for fail with
  `conflict` (exit 5); an empty note fails with `validation` (exit 4).
- `packet <workstream-id> [--json]` reads the ratification packet, including the
  workgroup spec and the revision pins required for approval.
- `ratify <workstream-id> [--project-spec-revision N --spec-revision N --plan-revision N]` ratifies the spec and plan of a one-member workgroup
  in the shed. For a cross-project workgroup it covers the shared workgroup spec,
  graph and every slice and plan in the packet, with the same command and
  `POST /v1/ratify/{workstream}` request shape. Invalid graphs or incomplete
  member coverage are refused before writes. Interrupted sealing reconciles
  from the exact approved pins; all members remain effectively pending and
  unable to build or release contract edges until every pinned seal completes.
  Read `osmia packet <workstream-id>` first. Shared workgroup approval requires
  its displayed `--project-spec-revision`, `--spec-revision` and
  `--plan-revision` pins; without them the command shows the current revisions,
  asks you to read the packet and records nothing (exit 5). Stale pins are
  refused. A one-member packet without a shared spec is read and pinned by the
  command as usual. No separate graph approval is required.
  Ratification is refused, with every reason listed, when an objection still
  blocks and you have not overruled it, when the plan does not validate, when
  the revisions are not the current ones, and when the workstream is not in the
  shed: all `conflict` (exit 5). What passes records your approval of those
  revisions, which asks the service to seal them: it fetches upstream, records
  the seal and the plan's footprints, creates the feature branch in its own
  workspace on your clone and moves the workstream to `ratified`, then to
  `building` with the state of each unit of the plan recorded. The command
  prints the recorded detail, which says the sealing is asked for. Ratifying
  revisions you have ratified already records nothing while their sealing is
  asked for, pending or running, and says which; once it has failed, the same
  command asks for the sealing again, which is how you retry one after putting
  right what failed it. A workstream with no packet yet fails with `not_found`
  (exit 4).
- `amendment <workstream-id> <n>` shows amendment `n` of a building or
  assembled workstream: its state, the debate round it reached, the packet the
  manager presented (when available) with its revision, and the latest
  decision with its actor, labelled `(decided by Jev)` when Jev made it.
  `amendment <workstream-id> <n> <approve|reject|round|overrule|withdraw> [note]`
  decides it. Cards recommend `approve` or `do not approve yet` using these
  amendment decisions; ratification packets still recommend `ratify`.
  The command reads the packet first and decides exactly that
  revision, so a packet presented again since is refused. `approve` versions
  the proposed spec and/or plan and reseals; it is refused while a charter
  veto, size or acceptance objection stands. `overrule` approves over the
  objections that stand and records them. `reject` leaves the sealed spec and
  plan in force. `round` asks the committee for one more bounded debate round,
  up to `shed.max_rounds` rounds in all, after which the manager
  presents the amendment again. The requester receives your ruling as its next
  turn and the unit it parked resumes its stage. The note is optional and is
  one argument; quote it. Deciding the same packet revision again the same way
  prints the recorded decision; another decision on it, an amendment that is
  not presented, and a refused approval fail with `conflict` (exit 5).
  `withdraw` ends an amendment that has not been presented yet, whatever
  drafting or debate state it is held in, such as a debate round that cannot
  finish. It needs no packet, cancels the amendment's queued turns, leaves the
  sealed spec and plan in force and delivers the ruling to the requester like
  a rejection. A presented amendment is rejected instead. An
  unknown amendment fails with `not_found` (exit 4). You can also tell the
  workstream's manager your decision with `send`.
  While building or assembled, the service retires every undecided amendment
  whose sealed spec or plan no longer matches its filing seal, including one
  still being drafted or debated. The owner receives no card and makes no
  decision. The recorded rejection names the service, its reason and the
  replacing seal. The requester receives one ruling and its waiting unit
  resumes; the manager is notified that the change can be filed again
  against the current seal if still needed. Retirement changes no sealed
  documents and survives restarts without another decision or ruling.
  Approval and overrule of a stale request are refused. An upstream base
  move alone retires nothing; current-seal options and gates stay in force.
- `delivery <workstream-id>` shows an assembled workstream's final report and
  the **Mark ready for review** decision about its draft pull request.
  It starts with the manager's delivery brief for that review: the
  brief's text, each **Before you ship** item and a link (the image's path on
  the service) per screenshot, or "No brief was recorded for this review", or a
  line saying the manager is still writing it. The `brief` field of
  `--json` carries the same with a `state` of `waiting`, `recorded` or
  `none_recorded`, and `feed` lists the brief as its own `brief` entry. Then it
  shows the report's summary, blocking then advisory findings, a `Checks:` line
  with the recorded Dagger Cloud check result of the reviewed commit (passed,
  failed with the failed checks, or did not complete; flaky checks that passed
  their rerun are named; `checks` in `--json`), and every criterion with the
  merged units that serve it, unserved first. It then shows the delivery
  commits, the drafted pull request description that marking it ready
  publishes, any approved description, and the pushes: the branch, commit and
  pull request of the latest one. Once decided it says that the pull request was
  marked ready for review, that it stays a draft until its merge-order
  dependency merges, or that you marked it ready on GitHub yourself. For a
  delivered workstream it shows the report, the approved description and the
  pull request it was delivered as, the merge you recorded with `merged`, or,
  for a workstream the service landed on the project's base branch, the landing
  (the base branch, the commit it was fast-forwarded from and to, and who
  decided; `landing` in `--json`) instead of a merge or a ready pull request.
- `approve <workstream-id> [description-file] [--accept]` approves marking the
  draft pull request ready for review for the presented final report, with the
  drafted description, or the file's text instead. The service puts that
  description, with the brief's **Before you ship** items, on the open draft,
  marks it ready and moves the workstream to `delivered`. It opens no pull
  request and pushes nothing. Jev may approve the delivery card first, at
  `jev.owner_threshold`; `delivery` then shows the approved description as
  decided by Jev. A report with blocking
  findings or an unserved criterion is approved only with `--accept`, which
  accepts them as they are; the approval records what it accepted. The delivery
  commits were signed and pushed when the draft opened, and their messages cannot
  be edited. A report with blocking findings approved without `--accept`, a
  presentation that changed (a newer push or brief, for example) and a delivered
  workstream fail with `conflict` (exit 5); read `delivery` again. After a
  marking was refused, approving again asks for another. While a merge-order
  dependency has not merged the approval is recorded and the pull request stays a
  draft.
- `land <workstream-id> [--accept]` is **Approve and land** for a project whose
  `delivery` is `jev`: it approves the presented final report and lands the
  workstream, with the same pinned review, report revision, commit and draft
  hash as `approve`, whether or not Jev is configured. Where `approve` marks the
  draft pull request ready, `land` has the service fast-forward the project's
  base branch to the signed commit of the current push, which checks must have
  passed on. It makes no merge commit, calls no merge API and keeps the feature
  branch. `--accept` accepts blocking findings as they are, as for `approve`.
  The output says what happened: landed (the base branch is at the commit and
  the workstream is delivered), held (the router holds the landing, nothing was
  pushed and it lands once the hold clears), fell back (the upstream refused the
  push, so the draft pull request was marked ready for review and the workstream
  delivered, with a notice saying why it did not land), base moved (the
  workstream is rebased, checked and reviewed again, and the service lands the
  new commit on its own under your approval, with no second approval and no new
  card unless the new review leaves blocking findings to you or a landing gate
  no longer holds) or not yet known (the service settles it against the fetched base
  branch). None of them raises another delivery card. A project that delivers by
  pull request, a presentation that changed, blocking findings without
  `--accept`, checks that did not pass on the pushed commit and a hard-block or
  merge-order dependency that has not merged fail with `conflict` (exit 5)
  and push nothing. `delivery` shows `Landing:` when the project offers it, and
  `Jev recommends:` when Jev recommended a route.
- `decline <workstream-id>` declines the pull request of a `hill-climb`
  workstream that kept no attempt, which holds only the evaluator and the files
  it reads. `delivery` offers it for that workstream beside `approve`, and the
  inbox card lists `decline` among its options. The service closes the draft
  pull request with a comment and ends the workstream as `concluded`, no
  improvement. That state is terminal and is not an abandonment: the workstream
  archives like a delivered one, and nothing is cancelled. Declining pins the
  final review you read, so a report that changed fails with `conflict` (exit 5);
  read `delivery` again. A workstream of another kind, and a climb that kept an
  attempt, fail with `conflict` too: a climb that kept an attempt is delivered
  with `approve`, and a workstream you do not want is abandoned. Declining twice
  is the same decision.
- `merged <workstream-id>` records an assembled workstream delivered because
  you merged its feature branch into upstream yourself, outside the factory.
  The service fetches the project's base branch and checks that it already
  holds the changes of the feature branch tip: merging the tip into upstream
  must be clean and change nothing, so fast-forward, merge, squash and rebase
  merges count. It then records the merge in `final/merge.json` and moves the
  workstream to delivered, with you as actor. It pushes nothing and opens no
  pull request, and needs neither a final review nor a delivery approval. The
  output names the upstream commit and the branch tip it holds. A publication
  waiting for `GITHUB_TOKEN` is refused in the same step and leaves the inbox.
  A workstream that is not assembled, whose feature branch upstream lacks or
  conflicts with, or whose publication the service could still carry out
  fails with `conflict` (exit 5) and stays assembled. The web page offers the
  same as Record my merge upstream in an assembled workstream's menu.
- `edit charter <project-id> [--from FILE]`, `edit spec <workstream-id>
  [--from FILE]` and `edit plan <workstream-id> [--from FILE]` edit the
  project's charter, or a workstream's spec or plan before ratification. The
  command reads the latest revision and opens it as `charter.md`, `spec.md` or
  `plan.json` in a new temporary directory with `$VISUAL`, or else `$EDITOR`,
  attached to the terminal. With `--from` it reads the edited content from
  that file instead and opens no editor. Without `--from` and with neither
  variable set it fails with exit 4 and asks you to set `EDITOR` or use
  `--from`; an unreadable `--from` file is exit 2, and an editor that exits
  with an error is exit 1 and keeps the file. Unchanged content prints `No
  changes.` and sends nothing. Otherwise the command saves the content as your
  next revision of the one it read and prints the new revision number
  (`Recorded spec.md revision 3.`); the next round debates an edited spec or
  plan. The spec and the plan are one draft: editing one sends the other
  unchanged at its current revision, and a draft that does not validate is
  refused with `validation` (exit 4), naming the problems, and records
  nothing. A revision recorded since the command read it fails with
  `conflict` (exit 5), as does a spec or plan that is already ratified. On
  either failure the edited file is kept and its path printed: run the
  command again with `--from <that path>` to retry against the latest
  revision. A successful save removes the temporary directory. The web page
  edits the same documents through the same API.
- `project add <name> --upstream OWNER/REPO [--fork OWNER/REPO] --clone PATH
  [--base-branch NAME]` registers a project with the running service: it
  validates the request, generates the project ID, stores the project's first
  settings in the [project store](configuration.md#the-project-registry-and-settings-store),
  creates the trace repository with a charter
  template and an entity map seeded from the clone's tracked files as its
  first revision, adds the ID to the store's project registry and activates the
  project without a restart. It writes neither the top-level `config.toml` nor
  any project file. The service then re-seeds the entity map by itself, from
  CODEOWNERS and the directory structure of the upstream default branch, when
  an architect draft starts and again before a sealing resolves footprints; it
  records a new revision only when the map changes. The clone path is made
  absolute by the client and must be an existing local Git repository outside
  the Osmia root; nothing is written to it. The output names the project ID,
  the trace path and the next step: writing the charter with
  `osmia edit charter <project-id>`. Registration starts no agent turn and
  requests no other work. Adding a
  project while others are active is supported with a separate clone. Repeating
  an active project's exact registration returns it again.


- `project create <name> --repo NAME --charter-file PATH|- [--description TEXT]
  [--public] [--id PROJECT-ID]` creates a project from nothing: a new GitHub
  repository under `[projects] repo_owner`, cloned into `[projects] clone_dir`
  as `<clone_dir>/<repo>` and registered like `project add`. `<name>` is the
  project's display name, `--repo` the repository name, `--description` its
  one-line description (at most 350 characters) and `--charter-file` the
  charter, read from a file or from standard input with `-`, which becomes the
  project's first charter revision. The repository is private unless `--public`
  is given, and it is initialised with only GitHub's README.

  Before anything is recorded or created the command refuses, with a message
  that names the cause, when creation is off (`projects.repo_owner` or
  `projects.clone_dir` is not set), `GITHUB_TOKEN` is not set in the service's
  environment, the token's account is not `repo_owner` (case-insensitive), the
  repository name is invalid or already exists under `repo_owner`, or
  `<clone_dir>/<repo>` already exists.

  The command first asks the service for a creation identity, which is the
  project ID the project will have, and sends it with the request. The service
  saves the creation plan under that identity in the registration journal
  (`project-add.json`) before it writes to GitHub, then creates the repository
  with `POST /user/repos`, records the repository's identity as soon as GitHub
  answers, clones it from the SSH URL GitHub returned, makes sure `main`
  holds the README commit and is the repository's default branch, registers the
  project and removes the journal. When GitHub initialised the repository on
  another branch, the README commit is pushed to `main` and `main` is made the
  repository's default branch; the account's own default-branch preference is
  not changed, and the original branch is left in place. The clone's
  `main` tracks `origin/main`.

  Clone and push use the host's own git and SSH configuration, with
  `GITHUB_TOKEN` removed from the environment of every git command the
  creation runs; the token is used only for GitHub's API. Nothing deletes a
  repository.

  An interrupted creation is finished by running the command again with
  `--id <project-id>`: the service finishes the same creation, reusing the
  repository only when the saved plan records the repository identity GitHub
  returned for this creation's own create call, and never sending a second
  create for one plan. The error of an unfinished creation names the identity.
  A creation that cannot go on without the owner reports why:

  - a clone failure names the host git credential as the likely cause; fix it
    and run the command again with `--id`;
  - when a repository named `<repo_owner>/<repo>` exists and the plan holds no
    evidence that this creation made it (it appeared before the create was
    sent, GitHub refused the create because the name is taken, the create's
    outcome is unknown, or its identity differs from the recorded one), or
    GitHub's answer named another repository, the creation stops because the
    repository's ownership could not be established. Nothing is cloned,
    registered or adopted. Rename or remove the other repository on GitHub,
    then run the command again with `--id`.

  `project create --id PROJECT-ID` alone finishes the creation already planned
  under that identity, reusing only the repository that creation made; it is
  also what an inbox entry for a stuck creation asks you to run, whether a
  design Start, the CLI or the API began it, and a Start goes on to allocate
  its workgroup once the creation completes.

  While a creation is pending, `project add` and other creations are refused
  and name it. The API is `POST /v1/projects/create` with `POST
  /v1/projects/create/identity` to reserve the identity and `GET
  /v1/projects/create/{id}` to read it back: not started, pending with the
  step reached (`planned`, `repository_created`, `cloned`, `main_ready`) and
  why it is stuck, or complete with the registered project, which stays
  complete after the journal is removed.

- `project rebase <repo-id>` asks for a drift rebase
  of every `building` or `assembled` workstream of that active repo that is
  not paused, whatever its `upstream_rebase` cadence. The command returns once
  the request is recorded and lists each covered workstream with the number of
  the drift rebase that answers it (`Covered: <workstream> drift rebase <n>`),
  and each skipped workstream with why (`Skipped: <workstream>: <reason>`). The
  foreman runs the drift rebases on the project's lander once no landing or
  other drift rebase holds it; follow them with `status`. A request also
  resumes a workstream whose drift rebase is held. A project ID that is
  not the active project fails with `not_found` (exit 4).
- `project remove <project-id>` takes the active project off the project
  registry and closes its runtime state. It writes neither the top-level
  `config.toml` nor any project file; the project's stored settings stay in the
  store. Removal is refused while it
  has any unresolved member in any workgroup. Its trace repository, every
  workstream's own trace repository and the clone are kept. Adding the same
  upstream again afterwards creates a new project ID and new trace
  repositories; see [configuration](configuration.md#project-registration).
  With `[hearsay.publish]` configured, removal also commits the project's
  removal and its pending Hearsay records in the retained trace without
  contacting Hearsay, and the service posts them afterwards; see
  [Hearsay integration](hearsay.md#project-removal).
- `project settings <project-id> show`, `project settings <project-id> set
  NAME=VALUE...` and `project settings <project-id> clear NAME...` are the
  offline repair of a registered project's [stored
  settings](configuration.md#repairing-stored-settings). Use them when the
  stored settings no longer load, for example because the project's `clone` is
  now a regular file, so that `osmia serve` refuses to start. They work with the
  service stopped, need no socket and take no `--socket`. While a service owns
  the root, or holds the project's trace, they refuse with exit 1, write nothing
  and point to the Settings page and `PUT /v1/projects/config/<project-id>`;
  stop the service with `osmia stop` to use them.
  - `show` prints the current stored revision's number and every setting with its
    value, marking a setting the revision leaves out `(default)`. A revision that
    does not load prints the loader's error and its stored text instead, and the
    command still exits 0. `--json` prints the revision, its `pin` and the
    `settings` (`name`, `value`, `default`), or the `error` and `stored` text.
  - `set` takes one or more `NAME=VALUE` arguments, where NAME is a setting of
    the [project's settings](configuration.md#reading-and-saving-a-projects-settings)
    or `hearsay_entities.<local entity id>` for one entity-map entry. `clear`
    takes names alone and removes those settings, so the default or inherited
    value applies again; an entity entry is cleared as
    `hearsay_entities.<local entity id>`. Whole numbers are written bare
    (`capacity.git_operations=4`) and booleans as `true` or `false`.
  - An edit applies the same validation as a settings save, edits the stored
    text the way a save does, and records the result as a new revision. It can
    replace a revision that does not load, provided the edited result loads.
    A refused edit prints `invalid settings: <error>; nothing was written`, with
    the error naming the setting as a save's refusal does, and exits 1. A
    successful edit prints `Project <id>: recorded settings revision <n> (it
    replaces revision <m>). The service uses it when it starts.` With `--json`
    it prints `project`, `revision`, `previous` and `pin`.
  - The command reads only the top-level file and the project store. It never
    changes the project registry or the top-level file. A project that is not on
    the registry is refused. A command line that is not one of the
    three forms, or a project ID that is malformed, exits 2.
- `handin <project-id> <path|issue-url|-> [--with PROJECT-ID]... [--base WORKSTREAM] [--kind KIND] [--skip-debate]` hands one input to the selected
  projects and creates one member per project in a shared workgroup,
  in state `handed`, with the document as its brief. The input is a file
  (made absolute by the client and read by the service), a GitHub issue URL
  (`https://github.com/OWNER/REPO/issues/NUMBER`, fetched by the service), or
  `-` for stdin (read by the client, at most 512 KiB of UTF-8 text; the client
  refuses larger or non-UTF-8 stdin itself with exit 4, before sending a
  request, and that message has no `validation:` prefix). The service records
  the input in the workstream's trace as its handed document. The output names
  the workstream ID, its state and the recorded source. The client sends a new
  idempotency key with each command, so a request the API retries creates one
  workstream, and running the command again creates another. A project whose
  charter has no rules fails with `charter_empty` (exit 4), naming the project
  and the `osmia edit charter` command that writes it. A project ID that is not the active project
  fails with `not_found` (exit 4). An unreadable, empty, non-UTF-8 or oversized
  input, or a URL of another shape, fails with `validation` (exit 4); an issue
  the service cannot fetch fails with `internal` (exit 5). A refused hand-in
  creates nothing. Repeat `--with <project-id>` to add members in argument order;
  the positional project is home for the shared manager and conversation. The API
  accepts an ordered `projects` list, with `project` as a one-element shorthand.
  The web form offers a multi-select of every active project. Go refuses empty
  or duplicate lists and inactive projects; paused projects are allowed. A single-project hand-in keeps ordinary drafting and ratification.
  Several projects allocate and join one member each without a model selection
  turn, and get a workgroup spec, contracts, graph, slices and plans with one
  all-member ratification. The architect escalates a judgment that a project
  needs no change and cannot drop it. Each member's slice, plan and units obey
  its own charter; the workgroup spec and contracts obey all member charters.
  Use `<project>/charter#n` for another project's rule and `charter#n` for the
  member's own. Charter conflicts go to the owner and cannot be dismissed by
  the manager; amendments are decided in the project whose rule they change.
  The project set is fixed until ratification. To choose a different set,
  abandon and hand in again; afterwards amend/cancel behave as usual. Every
  member gets the immutable input, and the original conversation continues as
  the one shared manager thread. Allocation and join recover without duplicate
  members. `--base` must name a workstream in a selected project and applies
  only to that project's member.

  `--kind` names the workstream kind and defaults to `feature`. The service
  records the kind once, in the commit that creates the workstream; the API
  field is `kind` on the hand-in request. A kind the service does not register
  fails with `validation` (exit 4) and a reason that lists the registered kinds,
  and so does a hand-in that breaks the kind's limits, such as several projects
  or a `--base` for a kind that has none. Handing in again under the same key
  with another kind fails with `conflict`. A recorded kind never changes. See
  [Workstream kinds](design.md#56-workstream-kinds).

  With `--skip-debate` the hand-in skips debate, for small work: once the
  architect's draft is
  valid, the workstream enters the shed without a committee, no round runs, and
  the spec and the plan wait for your `ratify`. The output then ends with
  `Debate: skipped; ratify the spec and the plan once they are drafted`.
  The skip applies to every selected member. Each member still needs its own
  final-review acceptance and its own approval to mark its pull request ready.
- `pause <all|project-id|workstream-id> [--hard] [--reason TEXT]` stores an
  owner-attributed pause; the default mode is soft. A soft pause holds new work
  and lets running turns finish; `--hard` also stops the turns running in its
  scope, which continue after `resume`. The
  status and command output show each pause's source, reason and UTC set time.
- `resume <all|project-id|workstream-id>` clears that scope's pause. Parent pauses
  still apply; all effective pauses are displayed.
- `priority set <workstream-id>...` stores the ordered list of the project the
  workstreams belong to; while several projects are active the project is
  found from the first workstream.
  The manager sets the same list when you ask it to in a message.
  `priority clear` removes that preference; while several projects are active
  it fails with `validation` (exit 4) and lists the active project IDs. Both,
  and `pause`/`resume` of a workstream, need an active project and say so
  otherwise; a workstream's pause names the project that holds it, and a
  workstream in no active project fails with `not_found` (exit 4).
- `profiles` displays every role's effective binding and its source
  (`configuration` or `owner_override`), plus runtime diagnostics. `status`
  shows the same profile information.
  `profiles set <role> <profile>` overrides a binding.
  `profiles clear <role>` restores its configured default.
- `config` shows the loaded configuration's digest and root, then one line
  comparing the top-level file on disk with the loaded configuration
  (`Config file: <path>: unchanged`, `changed`, or
  `invalid: <field>: <reason>`; see [disk drift](running.md#disk-drift)),
  the registry's projects in registry order with the settings each runs with
  (`Registered project: <id> (<name>) upstream=… clone=… base_branch=…`),
  the configuration diagnostics and the last failed reload. Reading it applies
  nothing; `reload` does. It takes no argument.
- `config validate [--config <path>]` checks one top-level configuration file
  offline, under the rules `osmia serve` applies when it loads that file. It is
  the check a deployment tool can run before it hands a file to the service; see
  [validating a configuration offline](configuration.md#validating-a-configuration-offline).
  - **Which file.** With `--config <path>`, that file. Without it, the file the
    root resolves to: `~/.config/osmia/config.toml` (or under
    `$XDG_CONFIG_HOME`), or `<root>/config.toml` with `--root`. `--config`
    wins over `--root`. A relative path resolves against the working
    directory.
  - **Exit 0** when the file is valid. It prints `<path>: valid` to stdout.
  - **Exit 1** when the file is invalid or unreadable. Stdout is empty and
    stderr carries the loader's error, naming the file and the field as
    `<path>: <field>: <reason>`, or `<path>: cannot be read`. The error never
    quotes a value from the file; wrong-typed values and malformed TOML name
    the key and the line, never the text.
  - **Exit 2** for a usage error: an unknown argument, a duplicate `--config`,
    `--json`, `--socket`, or an invalid root.
  - **Offline.** It does not contact the service and needs no socket or running
    service. It reads only the top-level file: no project file, no project
    store, no trace, no runtime state. It creates no file or directory, the root
    included, and makes no network call. It never reads the value of an
    environment variable a setting names (`cloud_compute_token_env`, `headers_env`,
    `api_key_env` and the like), so it passes whether or not the variable is
    set. It does not check the host, such as whether a clone exists or a port is
    free.
- `config probe-engine [--config <path>] [--docker-host <address>]` loads the
  same candidate file as `config validate` and runs the managed engine's
  read-only container inspection. A missing or stopped container passes;
  daemon connection, permission and malformed-response errors fail with the
  redacted cause. It creates no container or root and does not contact the
  running service. Cloud and other non-managed modes need no Docker probe.
  `--docker-host` supplies the host explicitly without changing the process
  environment. Exit 0 means the probe passed, 1 means loading or probing failed,
  and 2 means invalid arguments. This checks startup prerequisites, not Cloud
  authentication, provider credentials or engine protocol compatibility.
- `sandbox build` builds the `osmia:latest` [sbx template](configuration.md#docker-sandboxes-sbx)
  and `sandbox check` reports whether the template saved now can run Fable 5.2.
  Both run on the host that owns the sbx templates, as the user that runs
  Osmia. They are offline: no service, socket, root, configuration file or
  secret is read, and they take no flag. They find `sbx` (and, for `build`,
  `dagger`) on `PATH` and exit 1 naming the tool when one is missing. On
  failure they print one line on stderr, `osmia sandbox <command>: <reason>`;
  progress goes to stdout, and on success they exit 0. Exit 2 is a usage
  error. A reason never contains a secret value.
  - **`sandbox build`** does what `scripts/build-sandbox.sh` does, with every
    one of its verifications: `sbx` and `dagger` are on `PATH`; the host's
    Dagger release is read, installed in the template and verified there;
    Docker Engine and the Docker CLI are removed; Codex is at least 0.136.0;
    Claude Code is installed; and a probe finds no Docker Engine as root and as
    the agent user. It saves `osmia:latest` only when all of them pass. A
    refused build and a build whose save fails exit 1 with the reason and leave
    the template saved before in place. The build creates, stops and removes
    only its own temporary sandbox, named `osmia-build-` and eight hex digits,
    so sandboxes already running from an earlier template are not disturbed.
    It takes up to an hour and gives up after that; a typical build takes a few
    minutes.
  - **`sandbox check`** exits 0 only when the saved `osmia:latest` exists and its
    Claude Code is 2.1.321 or later, the first release that runs Fable 5.2.
    Otherwise it exits 1 with the reason: no saved template, a Claude Code
    older than 2.1.321, or a version it cannot read. It judges the template
    saved now and nothing else. It creates a short-lived sandbox named
    `osmia-check-` and eight hex digits from the template, runs
    `claude --version` in it and removes it, and it keeps no record of any
    build. A template replaced by `scripts/build-sandbox.sh`, a removed
    template and a template saved by an earlier build are each judged on what
    is saved. A build that failed and left a healthy template in place
    leaves the check passing. It takes seconds to a minute and gives up after
    five minutes, so a deployment tool can use it as a health check.
- `reload` asks the service to [reload its configuration](running.md#reload)
  and prints `Configuration reloaded: <digest>`, followed by `Restart required
  to apply: <settings>` when the file changes settings that only a restart
  applies. A reload reads only the top-level file. A file that fails
  validation fails with `validation` (exit 4), naming the file and field; the
  loaded configuration stays in force. It never adds or removes a project and
  does not apply a stored revision of a project's settings.
- `session open <project-id> --profile <name> [--title TEXT]` opens a
  [session](design.md#68-sessions): a direct chat with one agent on its own
  worktree, outside the rest of the factory. `--profile` is required and
  must be one the service already runs mason turns on for the project; an
  unknown profile fails with `validation` (exit 4), recording nothing, and
  a project ID that is not a registered project fails with `not_found`
  (exit 4). The output names the
  session's workstream ID, its fixed profile, its branch and the base
  commit its worktree starts from (the project's default branch head at
  opening time). Sending the agent a message is not a command; it happens
  through the web page or the API.
- `session commit <session-id> <message>` commits every current change in
  the session's worktree onto its branch under your message, which is one
  argument; quote it. The output names the commit the branch now points at.
  It is refused, recording nothing, while the agent is mid-turn or the
  session has ended (`conflict`, exit 5), and on an empty message or a
  worktree with nothing to commit (`validation`, exit 4). The client sends a
  new request key with each command, so a request the API retries produces
  one commit rather than a second one.
- `session check <session-id>` checks the session's latest commit. With
  Jev configured, it runs the same smart-check selection a unit's own check run
  uses, scoped to what changed between the session's starting commit and its
  head; without Jev's API key, or when Jev does not select, it runs the full
  `dagger check` the service runs before each unit's review. The output names the run number, the checked commit,
  whether the run was smart or full (with its selected checks when smart),
  its status and exit code. Only one check per session runs at a time; a
  second request while one is still running, or one sent after the session
  has ended, fails with `conflict` (exit 5).
- `session push <session-id>` pushes the session's branch to the project's
  remote under its own branch name, using credentials the service holds. It
  never pushes to the default branch, never forces and never opens a pull
  request. It is refused, recording nothing, when the remote branch carries
  commits the session branch does not reach, or once the session has ended:
  both `conflict` (exit 5).
- `session end <session-id>` ends a session. It is refused while the agent
  is mid-turn (`conflict`, exit 5). Once ended, the worktree and the agent's
  stored context are released and the output shows the session's state as
  `ended`; its branch, commits, chat and trace stay readable, and every
  later message, commit, check and push against it fails with `conflict`
  (exit 5).
- `session destroy <session-id> [--json]` permanently removes an exploratory
  session, open or ended, without needing to end it first. It removes the
  trace (chat, thread, documents and check records), any worktree, stored
  model-session and turn state, and the local `osmia/session/<id>` branch,
  including unpushed commits. It cannot be undone and keeps no archive record
  or retained title. Pushed branches stay on the remote; destroy never pushes
  or changes remote branches, pull requests or issues. A running or starting
  turn or a commit, check, push or end still in progress is refused with
  `conflict` (exit 5), changing nothing. Ordinary workstreams, workgroups,
  started designs cannot be destroyed. Unknown
  or already destroyed sessions return `not_found` (exit 4). Both destroy
  commands print a short confirmation, or with `--json` the API response:
  `project`, `workstream` and `destroyed: true`.
- A session ID is the workstream ID `session open` returned; a session ID
  not held by any registered project, or the workstream it names is not a
  session, fails with `not_found` (exit 4). Destroy refuses an existing
  non-session target with `conflict` (exit 5).

Every command accepts `--root PATH`, defaulting to `~/.local/share/osmia` with
its top-level file at `~/.config/osmia/config.toml` (see
[root and identity](configuration.md#root-and-identity)). An explicit root holds
its own `config.toml`. Flags may occur
before or after positional arguments; value flags also accept `--flag=value`.
Duplicate and unknown flags are errors, except repeatable `--with` on `handin`. `--help` prints the supported syntax.
`--version` prints the stamped [release](release.md) version and commit and
exits 0 without contacting the service; like `--help`, it takes precedence
over a command.

Clients connect to `osmia.sock` under the root. If configuration specifies another
socket name, pass `--socket PATH` to each client command; relative paths resolve
against the root. For example, with `listen.socket = "local.sock"`:

```sh
osmia status --socket local.sock --json
```

Clients never load configuration, runtime, trace or project files. They obtain
the active project and effective values over HTTP using the service client.
Four commands are offline and take no socket: `config validate`,
`project settings`, `sandbox build` and `sandbox check`.
Changing socket configuration requires restarting the service and updating the
client's `--socket` argument.

Project and workstream arguments are persistent IDs (`p_` or `w_` followed by
32 lowercase hexadecimal digits), not display names. Workstream IDs must be known
to the service's record repository. The standalone entry point does not
discover workstreams. The runtime commands store controls. A pause holds new
worker turns in its scope while manager turns still run; priority orders
which workstream starts units and takes freed turn slots first.

## Output and exit codes

All client commands accept `--json`. Status returns an object with `health`,
`configuration`, `runtime` and `status` API responses, where `status` lists
every workstream with its full status (`null` before
the first) and each role's effective profile and source;
`status <workstream-id>` returns that workstream's status response; profiles returns the runtime
response; `config` returns the API's configuration response; `reload` returns the API's reload response: `digest` and
`restart_required`. `abandon` returns the API's abandon response: `project`,
`workstream`, `state` and `reason`. `send` returns the accepted message entry and `conversation` the
API's conversation response.
`inbox` returns the API's inbox response and `answer` its answer response.
Mutations return `mutation` (the API acknowledgement) and `runtime`
(the subsequent effective-state response). Project commands return the API's
project response: the project view (ID, name, upstream, fork, clone, base
branch and trace path) and `next_step`. `handin` returns the API's
hand-in response: `project`, `workstream`, `state`, `source`, and
`skip_debate` when the hand-in skipped debate. `edit` has no JSON output. Output is one JSON value plus
newline, without progress text. Profile map keys are sorted in human output and
JSON. The responses are separate API requests, not an atomic snapshot.

Human mutation output identifies the affected scope and prints effective controls,
including defaults after clearing overrides. If the mutation succeeds but reading
the effective state fails, stderr says it was acknowledged; inspect status before
retrying. Failures leave stdout empty and write actionable diagnostics to stderr.
Raw configuration/parser and server error text is omitted from failure messages.
Project, hand-in, edit, abandon, single-workstream status, send, conversation, inbox, answer and reload failures print the service's
message, which names the field, project or workstream ID or path at fault and
never raw file contents.

| Exit | Meaning |
| --- | --- |
| 0 | Success, help, or clean foreground cancellation |
| 1 | Invalid API response, local output or unexpected client failure, an `edit` editor that exited with an error, or a failed `doctor` check |
| 2 | Invalid command, flags, arguments or root, or an unreadable `edit --from` file |
| 3 | Missing socket, connection failure or unavailable service |
| 4 | API malformed-input or validation rejection (including an `edit` draft that does not validate), no project is configured, unknown project or workstream, stdin over the hand-in limit or not UTF-8, or `edit` without `--from` while neither `VISUAL` nor `EDITOR` is set |
| 5 | API conflict (including abandoning a delivered or abandoned workstream, or an `edit` of a revision that has since changed or a ratified draft), project already active, unsupported operation, restart required or internal failure |
| 6 | Foreground startup failure, including ownership conflict, or a failure that stopped a running service |

For exit 3, start the service and verify matching root/socket and permissions.
For exit 6 at startup, run `osmia doctor`, which names the cause and its fix. Do not delete a
live-owned socket. For exit 6, the cause differs by how `serve` was invoked.
The `serve --detach` launcher reports a child that never became ready as
human-readable text on the terminal that started it, one line naming the
cause after the time it happened, with credentials in URLs and the
`GITHUB_TOKEN` value redacted. A foreground `osmia serve`, or the detached
child itself stopping after it started, reports its own failure as an
error-level record in its [structured log](running.md#service-log) — its own
standard error, or `service.log` for the detached child — with the same
redaction. Unsupported responses identify unavailable operations; restart-required
responses instruct the operator to stop and start the service.

Detached management, install/upgrade commands and completion are
unavailable; the service serves the [page](running.md#web-page) with the
inbox, answered inline, the active work, each workstream's conversation and
the controls. The command examples in
the design describe the eventual product; this reference lists the implemented
surface.

`project memory <project-id>` prints a read-only Hearsay setup export as JSON:
the four configuration fragments (`files`), the paired `work_source` and
`owner_source`, the `publisher` agent, the owner `principal` and the project's
`hearsay_scope` entity id. The fragments define a `work` source and its owner
source, both posted to only by the publisher agent as an attributor, the
principals, and an authority policy that ratifies documents and decisions from
the owner source only. Ids come from `[hearsay.publish]` and `[hearsay]` when
set. The command uses the local configuration and contacts no memory service.
Merge and validate the fragments when configuring Hearsay; see
[memory setup](hearsay.md#prepare-hearsays-configuration).

A hand-in's `--base <workstream-id>` selects an available feature on the same
repo. That workstream's project must be selected, and only its member inherits
the base. Dependent requests
open in the push repository. After the dependency integrates,
delivery maintenance requires a fresh review and owner approval before opening
the upstream request, or retargeting the existing request when no fork is
configured. Publication relationships remain in the trace.

When `fork` is omitted, Osmia pushes its feature branch to `upstream` and
opens the draft pull request there against `base_branch`. A fork equal to upstream
(case-insensitive) is normalized to omission. The clone can have just an
`origin` remote matching upstream. Existing configurations with a separate
fork continue to push there. Osmia never pushes to the configured base branch
or merges the pull request.

For dependent workstreams without a fork, the pull request initially targets
the parent's feature branch. After the parent integrates, fresh review and
owner delivery approval authorize retargeting that same pull request to the
project's base branch with the approved description. Interrupted updates are
reconciled against the recorded request before retrying.

## Doctor

`osmia doctor` checks what `osmia serve` needs and what turns need once it
runs, without a service, and prints what it found grouped by area. It reads
the root and the configuration directly, the way `serve` does.

| Group | Checks |
| --- | --- |
| `root` | The root is a writable directory, or does not exist yet; whether a service owns it; `service.log`, when present, is a private regular file; the socket is free or stale. |
| `config` | The top-level `config.toml` loads and validates; every registered project's stored settings load (see [the project store](configuration.md#the-project-registry-and-settings-store)); `listen.web`, when set, can be bound; Jev's API key, named by `jev.api_key_env`, is set (the service starts without it, but Jev is then unconfigured, every judgment falls back and every check runs, so the check fails); the sandbox memory the `sbx` roles could hold at once fits the host's memory (a warning when it does not; see below). |
| `toolchain` | `git`; `jj`, required for `workspaces = "jujutsu"` and a warning for `auto`; every agent a role's profile or fallback chain names; `docker` with its daemon answering, when a role uses `sandbox = "container"`; `sbx`, when a role uses `sandbox = "sbx"`; `dagger`, which reviewer checks run, as a warning; the configured Dagger engine’s reachability, version, host CLI release mismatch and cache size where available. |
| `projects` | Per project: the clone is a Git work tree; it has a remote naming the upstream, which answers and has the base branch; with a fork, a remote naming the fork, which answers. |
| `github` | `GITHUB_TOKEN` is set, as a warning, and GitHub accepts it; it can read each project's upstream and fork. |
| `state` | Per project: the trace opens; `runtime.json` opens. |

A failure (`✗`) is something that stops the service from starting or its work
from running. A warning (`!`) will probably bite but stops nothing. Every
warning and failure prints its fix on the next line. Configuration errors name
the file and field, never a value read from the file. Engine reachability and
release mismatches are warnings. An unset `[dagger].version` expects the host
CLI release. Cache size is reported as unknown when the engine or CLI cannot
expose it. Doctor names the Docker host for managed and explicit container
engines, omitting URL user information, or reports a conflict between
`DOCKER_HOST` and a named `DOCKER_CONTEXT`. Doctor probes engines without
restarting or pruning them.

When a role uses `sandbox = "sbx"`, doctor adds a `sandbox memory` check. It
estimates the memory the sandboxes could hold at once: each of the mason,
reviewer and committee pools counts `capacity.masons`, `capacity.reviewers` or
`capacity.committee` sandboxes of its role's `memory`, and the architect
counts once, since it has no factory-wide limit and runs one
turn per workstream (the manager and foreman count once each too, when
they use `sbx`). A role without `memory` counts at `sbx`'s default, half the
host's memory between 512 MiB and 32 GiB. Only `sbx` roles count. When the
total exceeds the host's memory the check is a warning, never a failure, whose
detail states the estimate and these assumptions and whose fix is to set
`memory` in `[roles.<role>]` or lower the capacity; otherwise it passes. See
[Sandbox size](configuration.md#sandbox-size). The check is a warning too
when doctor cannot read the host's memory.

Doctor reads the registry and each project's stored settings; a project whose
stored settings do not load fails with the setting named and the offline repair
command. Doctor never writes the top-level file.

Checks that need something an earlier check found missing are left out: with
no root only the toolchain and GitHub checks run, and with a configuration
that does not load neither do the project checks. While a service owns the
root, the `state` checks and the `listen.web` check are left to it; `osmia
status` reports them. Otherwise doctor holds the root's ownership lock while it
runs and opens each trace the way `serve` does and completes a trace
publication a stopped service left unfinished.

```
$ osmia doctor
root
  ✓ root directory                              /home/kyle/.local/share/osmia
  ✓ ownership lock                              no service owns this root
  ✓ socket                                      /home/kyle/.local/share/osmia/osmia.sock is stale; serve removes it

config
  ✓ config.toml                                 /home/kyle/.config/osmia/config.toml (2 profiles)
  ✓ project p_0123456789abcdef0123456789abcdef  widgets (acme/widgets)
  ✓ jev                                        Jev is configured with OPENROUTER_API_KEY set for ~typesafe/jev-latest

toolchain
  ✓ git                                         /usr/bin/git (git version 2.50.1)
  ! jj                                          jj is missing: exec: "jj": executable file not found in $PATH; new workstreams use Git worktrees
      → install jj 0.45.0 or later for Jujutsu workspaces, or set workspaces = "git"
  ✓ claude                                      /usr/local/bin/claude (2.1.251 (Claude Code))
  ✓ dagger                                      /usr/local/bin/dagger (dagger v0.20.5)

projects
  ✓ widgets clone                               /home/kyle/src/widgets
  ✗ widgets upstream                            remote "origin" has no branch main
      → set base_branch to a branch of acme/widgets with osmia project settings p_0123456789abcdef0123456789abcdef set base_branch=BRANCH while the service is stopped

github
  ✓ GITHUB_TOKEN                                authenticates as kyle
  ✓ widgets acme/widgets                        readable by kyle

state
  ✓ widgets trace                               /home/kyle/.local/share/osmia/projects/p_0123456789abcdef0123456789abcdef (3 workstreams)
  ✓ runtime.json                                /home/kyle/.local/share/osmia/runtime.json

16 checks: 14 passed, 1 warnings, 1 failed
```

`--json` prints the checks as a JSON array of `group`, `name`, `status`
(`pass`, `warn` or `fail`), `detail` and `remediation`. Doctor exits 1 when a
check failed and 0 when only warnings are present.

## Dagger engine

`osmia engine status|restart|prune [--json]` uses the running service's loaded
`[dagger]` configuration. Status reports the mode, address, reachability, running
and configured versions, any mismatch with the host CLI, the Docker host for
managed and explicit container engines (without URL user information), and cache size when
available. Status works in every engine mode. The web Settings view's Dagger engine section shows the same
status and offers restart and prune, with the service’s refusal reason when an
action cannot run. Each unit, final and session check entry in the owner’s feed
links to its Dagger Cloud trace when the run recorded one.

Restart recreates the managed engine at the configured version and preserves
its named cache volume. Prune clears reclaimable cache entries. Both actions
apply only to `engine = "managed"`. While a check run or a Dagger-enabled mason
turn is active, they report temporarily unavailable and name the work blocking
them. Retry after that work settles. New checks and Dagger turns wait while an
idle engine is being restarted or pruned.

Startup and reload only create a missing managed engine or start a stopped
one. A running engine keeps its version across reloads; status reports a
configuration mismatch until an idle `osmia engine restart` applies the new
version.

`osmia feed <workstream-id|workgroup-id> [--json]` reads the feed for a
workstream, exploratory session or shared workgroup conversation. A transition
prints as `subject: from -> to`, followed by `(decided by Jev)` only when Jev
departed from the default state; `--json` carries its `decided_by`, `judgment`,
`default_to` and `departed` fields. Image entries
print an `[image: URL]` placeholder. An archived member's image reference prints
`image removed when <member> was archived`; its image is no longer available.

## Prepare and repair a kitchen home

Use the client entry locally, or through existing SSH access. Choose a persistent
absolute home separate from your account home. Prefer a location outside personal
and repository instruction ancestors. The command prints the designated home and
refuses symlinks in its destination ancestors, tool directories, launchers and
known configuration/auth destinations. On macOS, use a direct path such as
`/private/...` when `/var` is a system symlink.

```sh
osmia client kitchen prepare --home /srv/kitchen-home
osmia client kitchen prepare --home /srv/kitchen-home --workdir /srv/project --json
osmia client kitchen shell --home /srv/kitchen-home
ssh -t kitchen-machine osmia client kitchen shell --home /srv/kitchen-home
```

To connect from this environment through the existing client family, use the
server address reachable from the kitchen machine:

```sh
osmia client kitchen shell --home /srv/kitchen-home -- osmia client --server https://osmia.example.ts.net --mode kitchen --capacity 1 --dir /srv/kitchen-home/client
```

Keep the same home and client directory on reconnect. The web page's Kitchens
section generates these commands from your chosen paths and address, and shows
reported capability repair reasons separately from last contact and execution
observations. An empty capability report means preparation is not reported,
rather than successful. Run local preparation for the resolved home and
redacted diagnostics. A successful local inventory does not establish approved
skills synchronization or launch admission.

The path must be writable by the local account. No service connection or service
configuration is needed for these commands. `prepare` returns 0 when both CLI
control and local login checks pass, 1 when preparation needs repair, and 2 for
invalid arguments. `--workdir` checks the effective configuration and known
instruction locations for an existing directory; without it, inspection uses
the designated home. The JSON report separates control support, authentication,
capability observations and instruction locations. It contains no environment
dump, authentication file contents, account identity, signing key or raw probe
output. CLI versions are parsed as version numbers only.

`prepare` is rerunnable. It creates tool/configuration directories and reserves
`.kitchen-env/bin/claude` and `.kitchen-env/bin/codex` as launch wrappers. It does
not replace existing configuration, auth, notes, caches, native sessions, skills
or order clones. A conflicting or interrupted launcher is a visible repair
failure. Inspect and move only the conflicting reserved launcher aside, then
rerun preparation. Moving the installed `osmia` executable also requires
regenerating these launchers; keep the executable at a stable path. Repair never
removes shared or order state.

The repair shell is bash without startup files, starts in the designated home,
and accepts an optional command after `--`. Leads and ordinary same-backend and
cross-backend helpers use the same environment and PATH wrappers. Wrappers
recheck the effective CLI controls and login in their actual working directory
before executing a chef command. They leave ordinary CLI maintenance commands
such as login and version inspection available during repair. For example:

```sh
osmia client kitchen shell --home /srv/kitchen-home -- claude auth login
osmia client kitchen shell --home /srv/kitchen-home -- codex login
osmia client kitchen prepare --home /srv/kitchen-home
```

Missing, expired or unverifiable login holds execution, not order hand-in. Login
status is what the local CLI reports; it does not establish successful token
refresh, model access or future validity. No supported shared model login or
concurrent refresh arrangement is assumed. Use each CLI's normal local login
inside this environment. There is no personal-home copy, auth-file link or
server-delivered credential.

The environment fixes `HOME`, `CODEX_HOME`, `CLAUDE_CONFIG_DIR`, XDG configuration,
cache/data/state locations, git global config, GitHub config, Docker config and
GnuPG home. It removes inherited startup redirects, provider/API credentials,
model configuration and service variables. It preserves absolute PATH entries,
locale/terminal and proxy settings, useful version-manager locations,
`SSH_AUTH_SOCK`, same-machine keyring/session access and standard local
`GH_TOKEN`/`GITHUB_TOKEN` credentials when supplied. Their values are never included
in the report. Git/GitHub/signing/Docker probes describe observed capabilities;
they do not push, publish, sign or launch a model. Configure any missing identity,
credentials or signing setup normally in the repair shell.

Claude Code major version 2, at least 2.1.63, must advertise strict MCP and
settings controls. Launches use `--strict-mcp-config`, an empty `--mcp-config`,
`autoMemoryEnabled: false`, `CLAUDE_CODE_DISABLE_AUTO_MEMORY=1` and
`ENABLE_CLAUDEAI_MCP_SERVERS=false`. Known administrator-managed MCP/settings files
hold preparation for inspection because policy can override local defaults.
Codex must support `--config` and `mcp list --json`; launches apply
`mcp_servers={}`. An effective nonempty or uninspectable server list holds
preparation, including when a configuration layer merges servers despite that
override. Inspect `codex mcp list` in the affected project, repair its
local/project/administrator configuration, and rerun preparation. Existing MCP
configuration is never silently deleted. Unsupported required controls keep
preparation incomplete.

Codex helper directory selections through `--cd PATH` or `-C PATH`, including
equals and attached short forms, resolve to one existing directory. Inspection
and execution both run there. Use only one directory selection per invocation.
Profile switches (`--profile`/`-p`), configuration overrides (`--config`/`-c`)
and feature overrides (`--enable`/`--disable`) hold execution because their
effective MCP settings cannot be verified by the kitchen probe. Omit those
switches, configure the selected project's defaults in the repair shell, and
rerun preparation with `--workdir` set to that project. Arguments after `--`
remain ordinary CLI input.

Repository and ancestor instructions remain effective. Reports list known home,
repository, ancestor and administrator discovery locations with presence or
inspection status, including legacy/bundled skills locations and plugin
configuration. Custom instruction files, hooks, plugins and remote/administrator
policy need local inspection; this is not an exhaustive account of every
instruction a CLI may load. Configuration separation is not filesystem or OS
isolation. Absolute executable paths, explicit overrides and login shells can
bypass the PATH wrappers. Keep ordinary helper launches on the supplied PATH.

The real skills supplier and executable installer are absent. The implemented
consumer and controlled connected journeys do not establish end-to-end
operational readiness. Supplier delivery and the installed-machine walkthrough
are deferred to the [supplier follow-up](kitchen-skills-supplier.md#deferred-delivery-and-ownership);
every new chef remains held until compatible approved preparation completes
and is validated.

A successful home diagnostic is neither skills synchronization nor a stored
readiness certificate. Before a new chef, the runtime must use this environment,
check the actual launch directory, apply current admission controls and require
the separate approved skills synchronization. Home preparation does not create
notes, a hidden preparation agent, an app setup order or a mandatory setup gate.

Repository checks exercise fake CLIs and local directories through Dagger. They
do not establish installed-machine compatibility or credentials. On the intended
machine, record CLI versions, rerun inspection in each project directory, repair
both logins, inspect known instruction sources, and check ordinary lead/helper
discovery for all four backend combinations. Verify keyring refresh,
git/GitHub/signing and Docker access locally before relying on them. Any live
model or publication walkthrough needs its own authorization; it has not been
performed by repository tests. The memory and MCP controls are described in
[Claude memory](https://code.claude.com/docs/en/memory),
[Claude CLI reference](https://code.claude.com/docs/en/cli-reference) and the
[Codex configuration reference](https://developers.openai.com/codex/config-reference/).

[Codex kitchen conversations](kitchen-codex.md) describes supported backend
releases, native continuation, observation and accounting limits, and the
installed-machine capability walkthrough. Codex leads and PATH helpers use a
shell policy that preserves prepared home/tool paths and clears startup
redirects even when CLI configuration tables contain older override entries.
