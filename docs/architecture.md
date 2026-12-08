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

## Packages

| Package | Owns |
| --- | --- |
| [machine](../internal/machine) | The transition table: subjects, states, moves, decisions, and the check that every state has an exit. It reads and writes nothing. |
| [store](../internal/store) | The database: current state rows, documents, the append-only history, stored bodies as files, and the queue of posts for Hearsay. |
| [core](../internal/core) | The only code that changes a subject's state. It applies the table to the store: `Transition`, `Open`, `Answer`, `Pass`, what blocks a subject and the stuck-policy sweep. |
| [flow](../internal/flow) | The spine: hand-in, drafting, debate, sealing, publication, final review, delivery, deletion, the manager's turn and tools, and design sessions. It calls a kind through the `Kind` interface. |
| [kinds/feature](../internal/kinds/feature) | The feature kind: the plan format, the unit rows of the table, builders, checks, reviewers and landing. |
| [kinds/hillclimb](../internal/kinds/hillclimb) | The Hill Climb kind: the climb spec, the climb rows of the table, the evaluator, calibration and measured attempts. |
| [turns](../internal/turns) | Turn types, their protocol prompts, the one request builder, retries and the `Sessions` boundary to the machine that runs the model. |
| [sessions](../internal/sessions) | Sessions in a Docker Sandbox through agentcore: grants, the MCP endpoint that serves a turn's tools, and the policy check before a session runs. |
| [decide](../internal/decide) | The Jev step of a decision. |
| [fleet](../internal/fleet) | Placement of sessions on the local machine and on connected clients, the client protocol and `osmia client`. |
| [outbox](../internal/outbox) | Sending queued posts to Hearsay and the notification webhook. |
| [memory](../internal/memory) | The tools planning roles read Hearsay with. |
| [telemetry](../internal/telemetry) | Exporting history rows as OpenTelemetry spans. |
| [web](../internal/web) | The page, a client of the API. |
| [tailnet](../internal/tailnet) | Serving the API on the owner's tailnet. |
| [scheduler](../internal/scheduler) | The one readiness check, capacity, running turns and operations, restart recovery and the timers of the stuck policy. |
| [server](../internal/server) | Composition, the board that reads are served from, and the API listed in `server.Routes`. |
| [checks](../internal/checks), [checkselect](../internal/checkselect) | Selecting and running a project's Dagger checks on an exported commit, running a Hill Climb evaluator, and reading a commit's check statuses from GitHub. |
| [workspace](../internal/workspace) | Service-owned Git: worktrees, snapshots, squashes, replays, signing and pushes. |
| [pulls](../internal/pulls), [issues](../internal/issues) | Pull requests, commit statuses and issue text through the GitHub API. |
| [config](../internal/config) | The configuration file. |
| [sandbox](../internal/sandbox) | Building and checking the `osmia:latest` sandbox template. |

## Reads

`server` keeps the board in memory: every subject, open decision, active turn
and active operation as of one commit. It rebuilds the board after each
commit. `GET /v1/board`, `/v1/inbox` and `/v1/health` copy a pointer and carry
`as_of`, so they answer while a writer holds the database. History, documents
and stored bodies are read from a read-only connection one page at a time.

## The agent boundary

A session gets a directory of files, its skills and one MCP endpoint. A
read-only turn's view is an export of an exact commit. A builder's view is a
copy of its unit's worktree without version control metadata; when the session
ends the service copies the files back, snapshots them and records the
candidate commit. No session holds a version control tool or a delivery
credential.

## Agentcore gaps

Capabilities Osmia needs that the pinned agentcore does not provide.

| Capability | Stand-in |
| --- | --- |
| Listing what a prepared sandbox session will enforce before any request exists | `checkPolicy` in [sessions](../internal/sessions) compares the prepared session's policy with the turn's grant and refuses a mismatch. |
| Pointing a sandbox's Dagger CLI at its engine with `DAGGER_ENGINE` | agentcore sets the deprecated `_EXPERIMENTAL_DAGGER_RUNNER_HOST`, which the CLI still reads. The address is a port agentcore opens for the session, so Osmia cannot set the variable itself. |
| Recognising the Dagger CLI a sandbox template already has | agentcore reads `dagger version` in a format the CLI no longer prints, so it installs the CLI in the sandbox at the start of every session that gets the engine. |
