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
| [kinds/feature](../internal/kinds/feature) | The feature kind: the plan format, the unit rows of the table, masons, checks, reviewers and landing. |
| [turns](../internal/turns) | Turn types, their protocol prompts, the one request builder, retries and the `Sessions` boundary to the machine that runs the model. |
| [sessions](../internal/sessions) | Sessions in a Docker Sandbox through agentcore: grants, the MCP endpoint that serves a turn's tools, and the policy check before a session runs. |
| [decide](../internal/decide) | The Jev step of a decision. |
| [scheduler](../internal/scheduler) | The one readiness check, capacity, running turns and operations, restart recovery and the timers of the stuck policy. |
| [server](../internal/server) | Composition, the board that reads are served from, and the API listed in `server.Routes`. |
| [checks](../internal/checks) | Running `dagger check` on an exported commit and reading a commit's check statuses from GitHub. |
| [workspace](../internal/workspace) | Service-owned Git: worktrees, snapshots, squashes, replays, signing and pushes. |
| [pulls](../internal/pulls), [issues](../internal/issues) | The GitHub API. |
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
read-only turn's view is an export of an exact commit. A mason's view is a
copy of its unit's worktree without version control metadata; when the session
ends the service copies the files back, snapshots them and records the
candidate commit. No session holds a version control tool or a delivery
credential.

## Packages waiting for the store

`internal/_port` holds packages that were written against the previous trace
store and do not build yet: the web page, the full check runner with smart
selection, clients on other machines, Hearsay, telemetry, the entity map and
the doctor. Go's tools skip the directory. A package moves back to `internal`
once it builds against `store` and `core`.
