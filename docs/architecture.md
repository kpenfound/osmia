# Architecture

Osmia is one long-running Go service. The command line and the web page call
its HTTP API, and agents reach it only through the tools of their turn. The
[design](design.md) defines the behaviour and the
[transition table](transitions.md) lists every state, move and decision. This
page says where each part lives.

## From a hand-in to a deleted workstream

```mermaid
flowchart LR
    Owner[Owner: CLI or web page] --> API[server]
    API --> Core[core applies the machine's table]
    Core --> Store[(store: one SQLite database)]
    Scheduler[scheduler] --> Turns[turns: agent sessions]
    Scheduler --> Ops[flow: operations]
    Turns --> Core
    Ops --> Core
    Store --> Board[server: the board]
    Board --> API
```

A write is one transaction that moves a subject, appends one history row and
runs the move's entry effect. An entry effect only queues turns, starts
operations and opens decisions. The scheduler runs those outside the
transaction, and their results come back as further transactions.

## Team records and recovery

A workgroup is the scope for the architect's thread, the versioned
`engineering.md` document and the correspondence in `team_messages`.
The manager and code turns read the same team records. The service
assembles `intent.md` from authoritative records rather than maintaining
another editable copy. One revision can compare and update multiple
members' document pins in a single store transaction. A plan-only draft
moves directly to applied through the transition table.

The store creates the mail table and indexes when it opens. Existing
documents, decisions and running work retain their authority. The
scheduler serializes architect turns by workgroup, including recovered
turns whose conversation name belongs to a member. It rechecks builder
placement at claim time. Consultations and their wakeups commit together.
A sender's key identifies one message, and only the recipient may record
its one answer. Investigations use stable assignment IDs and disposable
snapshots. Their reports identify the supplied commits separately from
what the builder says it tested.

## Packages

| Package | Owns |
| --- | --- |
| [machine](../internal/machine) | The transition table: subjects, states, moves, decisions, and the check that every state has an exit. It reads and writes nothing. |
| [store](../internal/store) | The database: current state rows, documents, history, stored bodies as files, and the queue of posts for Hearsay. Initiative feed events are history rows trimmed to 500 per initiative. |
| [initiative](../internal/initiative) | Initiative definitions, the advocate turn and its input tools, proposal and repeat checks, brief writing and the activity feed. The scheduler queues due activations and `flow` tracks suggestions through design and delivery. |
| [traces](../internal/traces) | Read-only queries for application spans in ClickHouse, scoped to a project's mapped services. |
| [core](../internal/core) | The only code that changes a subject's state. It applies the table to the store: `Transition`, `Open`, `Answer`, `Pass`, what blocks a subject and the stuck-policy sweep. |
| [flow](../internal/flow) | The spine: hand-in, drafting, debate, sealing, publication, final review, delivery, deletion, the manager's turn and tools, design sessions and the factory queue. It calls a kind through the `Kind` interface. |
| [kinds/feature](../internal/kinds/feature) | The feature kind: the plan format, the unit rows of the table, builder-reported verification, direct review and landing. At startup the kind moves pending candidates through the same table before scheduling resumes. |
| [kinds/hillclimb](../internal/kinds/hillclimb) | The Hill Climb kind: the climb spec, the climb rows of the table, running the evaluator's command, calibration and measured attempts. |
| [turns](../internal/turns) | Turn types, their protocol prompts, the one request builder, retries and the `Sessions` boundary to the machine that runs the model. |
| [sessions](../internal/sessions) | Sessions through agentcore, in the sandbox the machine's configuration names: grants, the MCP endpoint that serves a turn's tools, and the policy check before a session runs. `confined`, `sbx` and `none` each implement one small interface there. |
| [decide](../internal/decide) | The Jev step of a decision. |
| [fleet](../internal/fleet) | Placement of sessions on the local machine and on connected clients, the client protocol and `osmia client`. |
| [outbox](../internal/outbox) | Sending queued posts to Hearsay and the notification webhook. |
| [memory](../internal/memory) | The tools planning roles read Hearsay with. |
| [research](../internal/research) | The web search and page reader the service runs for sessions, and the choice of their provider. Exa is the one provider. |
| [telemetry](../internal/telemetry) | Exporting history rows as OpenTelemetry spans. |
| [web](../internal/web) | The page, a client of the API. |
| [tailnet](../internal/tailnet) | Serving the API on the owner's tailnet. |
| [scheduler](../internal/scheduler) | The one readiness check, capacity, running turns and operations, restart recovery and the timers of the stuck policy. |
| [server](../internal/server) | Composition, the board that reads are served from, and the API listed in `server.Routes`. Each route carries its contract: operation identifier, parameters, request body and success responses, with a named type for every JSON body. `server.BuildOpenAPI` turns a route list into the OpenAPI document. |
| [openapi](../internal/openapi) | Building an OpenAPI 3.1 document from described operations and the Go types their bodies encode and decode. It knows nothing about `server.Routes`. |
| [checks](../internal/checks), [checkselect](../internal/checkselect) | The `dagger` check runner and the `dagger-cloud` CI: selecting and running a project's Dagger checks on an exported commit, and reading the statuses Dagger Cloud posts on a commit from GitHub. |
| [workspace](../internal/workspace) | Service-owned Git: worktrees, snapshots, squashes, replays, signing and pushes. |
| [pulls](../internal/pulls), [issues](../internal/issues) | Pull requests, reviews, commit statuses, issue searches and discussions through the GitHub API. |
| [config](../internal/config) | The configuration file. |
| [sandbox](../internal/sandbox) | Building and checking the `osmia:latest` template of the `sbx` sandbox. |

## The API description

An OpenAPI 3.1 document describes the HTTP API. The service serves it at
`GET /v1/openapi.json`, `osmia openapi` prints it without a running service
or a configuration file, and [openapi.json](openapi.json) is a committed copy
for citing the contract at a given commit. All three are generated from
`server.Routes` and the Go types the handlers decode and encode, so nobody
edits the document by hand. A struct field tagged `openapi:"nonempty"` is
described as holding at least one character, item or member, for a value the
handler refuses when it is empty. A field tagged `openapi:"nonnull"` excludes
null, as for a flake page that always returns an array. Routes can mark a
query parameter required and describe individual failure statuses using the
shared error reply. After changing a route, regenerate the committed
copy with:

```sh
go run ./cmd/osmia openapi > docs/openapi.json
```

A test fails when the committed copy differs from the generated document.

## Reads

`server` keeps the board in memory: every subject, open decision, active turn
and active operation as of one commit, and the factory queue in its order. It
rebuilds the board after each commit. `GET /v1/board`, `/v1/inbox` and
`/v1/health` copy a pointer and carry `as_of`, so they answer while a writer holds the database. History, documents
and stored bodies are read from a read-only connection one page at a time.

## Providers

Four parts have more than one provider. Each is chosen in one place and
reached through one interface, and nothing outside that place names a
provider.

| Part | Chosen by | Interface | Providers | Where the choice is made |
| --- | --- | --- | --- | --- |
| Sandbox | `sandbox.provider` per machine, plus an optional `sandbox.builder_host` for authorized builder assignments | `turns.Sessions` | `confined`, `sbx`, `none` | `sessions.New` |
| Hill Climb checks guardrail | the project's `checks` | `flow.Checks` | `agent` (no runner), `dagger` | `flow.Factory.ChecksOf` |
| CI | the project's `ci` | `flow.Statuses` | `none`, `dagger-cloud` | `flow.Factory.Statuses` |
| Web | `research.provider` | `turns.Research` | `agent`, `exa` | `research.New` |

`osmia serve` builds the check runners and the CI readers and hands them to
the service by name. A project may choose `agent`, `none` or one of those
names, and `flow.Factory.Settle` refuses any other.

## The agent boundary

The service alone commits, rebases, signs and pushes project history.
Agents use Git only in disposable repositories the service prepares.
[workspace](../internal/workspace) verifies recorded commits and ancestry,
then fetches those commits by ID into a fresh shallow repository with no
remote, hooks, signing material or link to a service worktree.
[flow](../internal/flow/views.go) mirrors a builder's worktree files over an
index at `osmia-base`. Capture mirrors the final project files back, skipping
Git metadata and reference projects. A `.gitignore` inside the reference
directory excludes its contents even when the project allows selected file
types. The service snapshots only project files. When a Git session can fall
back to another profile, it gets a copy of the prepared view. Only builder
file edits carry over to the next session.
Final reviewers get a checkout at `osmia-reviewed` and the recorded base.
The team can also run an investigation in an exported directory whose
edits never enter capture. Git views for integration include sibling heads
in the excluded reference directory. Final reports distinguish the input
commits supplied by Osmia from integration claims made by the reviewer.
A direct follow-up can also have `osmia-previous`.

The turn type declares Git for implementation or command access for final
review. [sessions](../internal/sessions) checks the sandbox policy against
the grants. Under `confined` and `sbx`, reviewers run commands with writable
scratch and a read-only view. Codex requires `apply_patch` with its shell.
Only writable executable turns can receive the configured builder engine.
The scheduler reserves a compatible [fleet](../internal/fleet) slot before
it claims a turn and starts its clock. For `sbx`, a probe in the saved
template establishes Git support on each machine. The fleet sends
the disposable repository with the view and refuses Git metadata on return.
A reviewer returns only its report.

No session grant includes delivery credentials. Neither Osmia nor agentcore
can withhold credentials an operator-configured `sbx` proxy injects.
`none` enforces nothing. See [design section 12](design.md#12-security).

## Agentcore gaps

Capabilities Osmia needs that the pinned agentcore does not provide.

| Capability | Stand-in |
| --- | --- |
| Delivering an unsolicited team message into a running session through a provider-independent session API | The MCP endpoint signals new mail on tool responses. Participants read their durable inbox. The service checks affected results before acceptance. |
| Recognising registry pull limits in the output of a standalone `sbx create` | Agentcore exposes `ErrRegistryRateLimited` for its own creates. [sandbox](../internal/sandbox) checks the probe's output for HTTP 429 and registry pull limit messages before shortening diagnostics. |
| Counting a Jev request's tokens before sending it | [checkselect](../internal/checkselect) budgets one token per JSON byte of state and questions, batches the questions and checks the encoded body size. |
| Opting a single Jev request into long context | [decide](../internal/decide) supplies a System One HTTP transport through the shared judge's provider hook. It adds the opt-in header only for selection requests marked in their request context, including retries. |
| Listing what a prepared sandbox session will enforce before any request exists | `checkPolicy` in [sessions](../internal/sessions) compares the prepared session's policy with the turn's grant and refuses a mismatch. |
| The token usage of a session that agentcore ends without a result, such as one stopped by its context: the counts it reported before that end are lost | None. [sessions](../internal/sessions) counts the session as one whose usage is unknown, and telemetry exports it under `osmia.tokens_unreported`. |
| Running a plain command, not an agent, under a sandbox: agentcore's confiners and its Docker Sandbox runner start agents only | None. A Hill Climb evaluator runs on the service's machine outside every sandbox, and a feature builder reports verification in its implementation summary. The service cannot read the exit status of commands inside that session. |
| Holding a confined host session's network: Landlock and Seatbelt confinement cover files and executables | None. A `confined` session reaches the network. |
| The recorded Git replay tip in `ReplayStatus` and verification of picks before `Continue` | [workspace](../internal/workspace) reads `core-replay.json` before upgrade or resume. It checks the branch and replay tip, then verifies each pick's parent, author, author date and message against Git, including a pick committed before progress was saved. |
| Reporting a Git conflict interrupted before its paths were saved and checking markers before staging | [workspace](../internal/workspace) combines the recorded paths with unmerged index entries, saves them for the stopped pick and checks those files before calling `Continue`. |
