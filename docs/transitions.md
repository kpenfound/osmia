# Transition table

This page lists every subject, its states, the legal moves between them and the decisions that block them. It is the data behind [design section 4](design.md#4-the-state-core). `internal/machine` holds the same rows, and its checks fail when a non-terminal state lacks an exit the manager may take. The owner may take every manager move.

## How to read a row

| Column | Meaning |
|---|---|
| From, To | States of the subject. `*` means any non-terminal state. |
| Who | Who may ask for the move: `service` (code reacting to a recorded result), `manager`, `owner`. The owner may take every manager move. Jev takes a move only by answering a decision. |
| Requires | What must hold at the moment of the move. |
| On entry | What the service does when the subject enters the target state. |

A move into the state a subject is already in restarts that stage. Every manager or owner move takes a note, which the next turn of that stage receives.

Requirements shared by all moves of a subject are listed once above its table.

## Workstream

All moves require that no operation of the workstream is running, except the move that operation's result causes.

| From | To | Who | Requires | On entry |
|---|---|---|---|---|
| (none) | handed | owner | Projects are active. Kind is registered. | Queue a `draft` turn. |
| (none) | ratified | owner | The work is for one project and is to be built directly: a design session started it without asking for a plan, or a hand-in asked for it. Its kind has a direct form. | Record the brief as the spec and a one-unit plan, then seal and create the feature branch. |
| handed | sketched | service | The architect's documents validate for the kind. | Queue the first `debate` round, or open `shed-outcome` when debate is skipped. |
| sketched | in-shed | service | A debate round is queued. | Run `debate` and `debate-reply` turns up to the round cap, then open `shed-outcome`. |
| handed, sketched, in-shed | handed | manager | | Queue a `draft` turn with the note. |
| in-shed | in-shed | manager | | Queue one more debate round. |
| sketched, in-shed | ratified | owner | `ratify` decision answered ratify, for every member of the workgroup. | Start the seal operation: record the seal, resolve footprints, create the feature branch. |
| ratified | ratified | manager | | Start the seal operation again. |
| ratified | building | service | Every member's seal operation succeeded. | Hand the workstream to its kind's step function. |
| building | building | manager | | Hand the workstream to its kind's step function again. |
| building | assembled | service | The kind reports the build complete. | Rebase, sign, push, open or update the draft pull request. Wait for configured CI. Reuse the approval for direct work, even without a verdict. For planned work and Hill Climb, queue `review-final`. |
| building | assembled | manager | The kind reports nothing left in flight. | As above. |
| assembled | assembled | manager | | Republish the current branch with the same CI wait and the same rule for direct approval or final review. |
| assembled | assembled | service | A rebase finished. | Run the assembled entry again. |
| assembled, delivered | building | service | A revision was applied, or a rebase changed the branch. | Hand back to the kind's step function. |
| assembled, delivered | building | manager | The pull request is open. Something of the plan is still to build. | As above. |
| assembled | delivered | owner | The final review or owner approval covers the recorded change. A workstream this one was built on top of has merged. | Put the approved text on the pull request, opening with what has to merge first when an edge of the workstream is waiting, and mark it ready. |
| delivered | assembled | manager | The pull request is open. | Run the assembled entry again. |
| building, assembled, delivered | gone | service | The pull request merged or closed, upstream already holds the branch's changes, or the kind ended the work. | Delete (design section 8.4). |
| `*` | gone | owner | | Cancel turns, release capacity, delete. |

The manager's exit from every state is one of the manager rows above or `ask`, which opens an owner decision. Abandoning is owner-only: the manager asks for it.

## Unit (kind `feature`)

Review and landing require a recorded candidate. The manager and owner wait for a running landing to finish. The builder chooses targeted checks and reports verification during implementation. Neither a passing result nor self-review is required.

At startup the service routes units in `checking` as it would a completed implementation. Planned units found in `reviewing` go to `approved`. The transition cancels queued and interrupted work and discards its unfinished results. Completed records keep their meaning. Open decisions on units that stay in place keep their answerer and authority. The service removes obsolete moves and offers review only for direct candidates.

| From | To | Who | Requires | On entry |
|---|---|---|---|---|
| (none) | planned | service | The unit is in the applied plan. | |
| planned | ready | service | Every unit it depends on has merged, and so has every project it names in `after`. | |
| planned | ready | manager | Every unit it depends on has merged, and so has every project it names in `after`. | |
| ready | planned | manager | | |
| ready | implementing | service | Readiness check passes (footprints, capacity, pause, budget). | Queue an `implement` turn. |
| implementing, checking | approved | service | Planned candidate recorded. | Start landing. |
| implementing, checking | reviewing | service | Direct candidate recorded. | Queue the direct final review (`review-unit`). |
| reviewing | reviewing | service | The direct candidate changed during review. | Queue review of the current candidate. |
| reviewing | approved | service | Satisfactory verdict, review limit reached or work became planned. | Record findings left open at the limit. Start landing. |
| reviewing | implementing | service | Findings with review and send-back allowance left. | Queue `implement` with the findings. |
| approved | implementing | service | Landing conflicts. | Queue `implement` with the conflicting paths. |
| approved | merged | service | Landing succeeded. | Advance the workstream. |
| implementing, checking, reviewing, approved | implementing | manager | | Queue `implement` with the note. An owner send-back resets the allowances. |
| implementing, checking, reviewing, approved | reviewing | manager | Direct work only. | Queue `review-unit` with the note. |
| approved | approved | manager | | Retry landing. |
| implementing, checking, reviewing | approved | owner | | Record owner approval for this candidate, keep its review findings open if any, and start landing. |
| planned, ready, implementing, checking, reviewing | removed | service | An applied revision dropped the unit. | |
| removed | planned | service | An applied revision added the unit again. | |

`merged` and `removed` are terminal for the stuck policy. When the send-back budget is spent, the service opens `unit-stuck` instead of moving the unit.

## Revision

A revision can change the plans or specs of several members together. A charter revision concerns one project.

| From | To | Who | Requires | On entry |
|---|---|---|---|---|
| drafting | applied | service | The validated draft changes only plans. | Apply all affected plans and reconcile units atomically. |
| (none) | drafting | manager or service | The owner, manager or consulting architect calls `revise` with the reason. The workstream is ratified. | Record who opened it. Name the revision "Revision of" its workstream. Queue a `draft-revision` turn with the brief and who opened the revision. |
| drafting | debating | service | The architect's draft validates and is recorded: it carries a title of one line of at most 120 characters, which renames the revision, and, when it changes the spec, a list of each spec change with what it rests on. The draft changes the spec or the charter, and `shed.max_rounds` is above zero. | Queue one `debate-revision` round with the brief. |
| drafting, debating | proposed | service | The architect's draft validates and is recorded, with its title and, when it changes the spec, its list of spec changes. Debate, if any, ended. | Open `intent-revision` for a spec or charter change. |
| drafting, debating | drafting | manager or service | | Queue the `draft-revision` turn again with the note. |
| proposed | drafting | owner | `revision` or `intent-revision` answered redraft. Jev may request this on `intent-revision` at the owner threshold. | Queue the `draft-revision` turn again with the brief, any owner note or attribution to Jev, the proposed draft and its standing objections. Version nothing. |
| proposed | applied | manager | `revision` answered approve. The revision changes only plans. | Version the documents. Add, change and remove units. |
| proposed | applied | owner | `revision` or `intent-revision` answered approve. | As above. |
| proposed | rejected | manager | `revision` answered reject. The revision changes only plans. | |
| proposed | rejected | owner | `revision` or `intent-revision` answered reject. | |
| drafting, debating, proposed | withdrawn | manager | | Cancel its turns. Void its decision. |

`applied`, `rejected` and `withdrawn` are terminal. An assembled workstream left without work, decisions, dependencies or a live external wait gets a `stalled` decision even if the service watches its pull request. Only a delivered workstream can wait on the pull request watcher alone. While an `intent-revision` decision is open on a revision, every option on it is the owner's, so the manager can neither move the revision to applied or rejected nor withdraw it.

## Rebase

One per live feature branch at a time. Scheduled by the project's `upstream_rebase`, by the assembled entry and by the owner.

| From | To | Who | Requires | On entry |
|---|---|---|---|---|
| (none) | rebasing | service | The schedule is due for a building workstream, or publishing found a conflict with upstream. | Start the rebase operation. |
| (none) | rebasing | owner | | Start the rebase operation. |
| rebasing | rebasing | manager | | Start the rebase operation again. |
| rebasing | done | service | The rebase was clean. | |
| rebasing | conflicted | service | The rebase stopped on conflicts. | Queue a `resolve-conflict` turn. |
| conflicted | reviewing | service | The resolution is recorded. | Queue a `review-conflict` turn. |
| reviewing | done | service | The verdict is satisfactory. | Move the branch to the resolved commit. |
| reviewing | conflicted | service | The verdict has findings. Send-back budget remains. | Queue a `resolve-conflict` turn with the findings. |
| reviewing | done | owner | | Accept the resolution over the reviewer's findings: move the branch to the resolved commit. |
| conflicted, reviewing | conflicted | manager | | Queue a `resolve-conflict` turn with the note. |
| conflicted | conflicted | service | The next commit of the rebase conflicts too. | Queue a `resolve-conflict` turn. |
| rebasing, conflicted, reviewing | skipped | manager | | Drop the rebase in progress and leave the branch on its current base until the next schedule. |

`done` and `skipped` are terminal.

## Edge

A dependency of one workstream on another, in the same project or across projects.

| From | To | Who | Requires | On entry |
|---|---|---|---|---|
| (none) | waiting | service | The ratified workgroup spec, or the hand-in's base, names the edge. | |
| waiting | satisfied | service | The upstream workstream's pull request merged. | Record the merge commit on the dependent. |
| waiting | dropped | manager | | Record the reason on the dependent. |

A dependent whose upstream ended without merging gets `edge-ended`.

## Design session

A design subject is a design session while it is `open`, and a queued design while it waits in the factory queue as `proposed` or `ready`.

| From | To | Who | Requires | On entry |
|---|---|---|---|---|
| (none) | open | owner | The project is active. | |
| (none) | proposed | service | The proposal has a brief that is not blank, a title that is one line of 1 to 200 characters once trimmed, and registered projects, each named once. A kind it names is registered, and a kind that works in exactly one project names one. A choice of no plan names one project and a kind with a direct form for this brief. | Place the item behind every queued design. |
| open | ready | owner | The session has a brief that is not blank, its revision is the one the owner saw, and the owner chose whether it is planned. A choice of no plan names one project and a kind with a direct form for this brief. Its kind and projects pass the hand-in's rules. | Place the item behind every queued design. Keep the session's conversation with the item as its design transcript. |
| proposed | ready | owner | Its kind and projects pass the hand-in's rules. | |
| open | started | owner | The brief is not blank, and its revision is the one the owner saw. | Create the workgroup and its members in `handed`, or in `ratified` for a direct one, with identifiers taken from the design's, which no hand-in key produces. A session's conversation becomes the workgroup's design transcript. |
| ready | started | owner | The starter named the brief revision they saw, and it is the item's current one. | As above, with the plan choice the item was queued with. The transcript kept when the item was queued becomes the workgroup's design transcript. |
| ready | started | service | Fewer workgroups are active than `capacity.min_active_workgroups`, the factory is not paused, no ready item is ahead of it in the queue, and the service named the item's current brief revision. | As above. A refused start opens `queue-blocked` on the item, and nothing behind it starts by itself. |
| open, proposed, ready, started | gone | owner | | Delete. |
| started | gone | service | The workgroup it started was deleted. | Delete. |

`started` is reached from `ready` by starting the item from the queue, and from `open` by starting a session's brief at once. Redesign is two moves in one transaction: the item moves to `gone`, which deletes its history, conversation, stored replies and kept transcript, and a new session is created `open` with the queued brief as its revision 1, its title, projects, kind and plan choice. A started session is deleted with its workgroup. While an item waits in the queue its brief does not change: the designer's `draft_brief` writes only an open session's brief, and the owner's document writes refuse a queued design's brief. No owner write reaches a design's transcript, which only the service writes, so a start hands on the transcript kept at queueing and a proposal has none.

## Turns and operations

Turns and operations are not moved by people. They have one shared lifecycle, and their outcomes cause the `service` rows above.

| Subject | States | Failure handling |
|---|---|---|
| turn | queued, running, done, failed, cancelled | A failed turn is retried within its retry budget. A spent budget opens `work-stuck` on the turn's subject except for an initiative. |
| operation | pending, running, succeeded, failed | Before each retry the service checks what the last attempt already did. A spent budget opens `work-stuck`. |

An initiative is a project schedule, not a subject with moves. Each activation uses the turn lifecycle. Its `advocate` can submit one proposal through the design row `(none) → proposed` or record a quiet outcome. A session ending without an outcome or a turn exhausting its retries records `failed` and opens no decision. Deletion cancels queued and running turns. The schedule runs from the last activation start, independent of its outcome.

## Decisions

A decision moves `open -> answered`, or `open -> void` when its subject moves or is gone, or when the cause it names is gone while its subject stays where it is (`stalled`, `queue-blocked`). `owner-question` and `budget` stay open through a move of their subject. `budget` blocks every subject of the workstream or project it names; every other decision blocks only its own subject. Passing a decision changes its answerer and keeps it open. Every chain ends with the owner, who may answer any open decision.

Jev is asked first only where the options are fixed. "Owner threshold" means Jev's pick must reach the separate owner threshold.

| Decision | Opened when | Subject | Answerers | Options and effect |
|---|---|---|---|---|
| `storage-repair` | A project's storage upgrade cannot copy or verify required Git state. | Project | owner | Retry upgrade. Startup retries automatically. Work that needs the repository stays held until verification succeeds. |
| `question` | A worker calls `ask`. | The asker's unit or workstream | architect for technical questions, then manager, then owner | A written answer: the asker gets a turn with it. Or pass to the owner. |
| `owner-question` | The manager calls `ask`. | Workgroup or member | owner | A written answer: the manager gets a turn with it. |
| `shed-outcome` | Debate ended or was skipped. | Workgroup | manager | Recommend ratification, with the manager's summary for the owner as its text: opens `ratify` with the standing objections and what ratifying spends. Redraft: handed. Another round: in-shed. A pass to the owner carries the manager's summary. |
| `ratify` | `shed-outcome` recommended ratification. It carries the standing objections and what ratifying spends whoever recommended it. Its recommendation is the recommending answer's text: the manager's summary when the manager recommended ratification, the owner's words or none when the owner did, never the summary of a pass. | Workgroup | Jev at owner threshold, then owner | Ratify: every member still in planning to ratified. Redraft: those members to handed. Another round: those members to in-shed. |
| `revision` | A plan-only decision is already open at startup. | Revision | Jev, then manager, whose pass to the owner carries its summary | Approve: applied. Reject: rejected. Redraft, owner only, with optional text: drafting. |
| `intent-revision` | A revision of a spec or a charter reached `proposed`. It carries as departures each spec change the architect's account labels as resting on neither the brief nor the owner, and each objection on the brief's grounds. | Revision | Jev at owner threshold unless Jev already requested a redraft on this revision, then manager for a summary only, then owner | Approve: applied. Reject, owner only: rejected. Redraft, Jev without text or owner with optional text: drafting. |
| `unit-stuck` | A unit's send-back budget is spent. | Unit | Jev, then manager | Any manager move of the unit, a revision, or pass to the owner. |
| `work-stuck` | A turn's or operation's retry budget is spent. | The turn's or operation's subject | manager | Retry, any manager move of the subject, or pass to the owner. |
| `stalled` | A subject meets none of the conditions in design section 4.5. Withdrawn when it meets one again. | The subject | manager, then owner after `stall_after` | Any legal move of the subject, each labelled with what it starts. |
| `final-outcome` | The branch review or direct approval is recorded. Direct work shows a satisfactory verdict, findings at the review limit, or owner approval over findings or without a verdict. The card lists open findings on the landed candidate. | Workstream | Jev, then manager. Only the owner decides after two rounds. Direct rounds reuse the approval and add no review. The two-round limit carries across plan revisions. | Deliver: opens `deliver` with the manager's brief. Revise: opens a revision. Republish the branch (`review`) returns to assembled. |
| `deliver` | `final-outcome` answered deliver. | Workstream | Jev at owner threshold, then owner | Mark ready: delivered. Land, offered on a project with `delivery = "jev"` while no edge of the workstream is waiting: fast-forward the base branch. Revise: opens a revision of the plan. |
| `checks-missing` | No check status arrived for the current push of a project that names a CI. | Workstream | manager, then owner | Keep waiting or request a rerun if the service supports it. Only the owner can continue without results. Continuing reuses the approval for direct work and starts final review for planned work and Hill Climb. |
| `budget` | A workstream reaches its budget of hours or of money. | Workstream | owner | Raise the budget, in dollars, hours or both. Pause. Abandon. |
| `edge-ended` | An upstream workstream ended without merging. | Edge | Jev, then manager | Drop the edge. Keep waiting for a new upstream. Pass to the owner. |
| `queue-blocked` | Refill's start of the first `ready` design in the queue is refused. Withdrawn when the design starts, leaves the queue, or its start no longer fails. While the design is the first `ready` one, a new reason withdraws it and opens one for that reason, also while the factory is paused or at its minimum. | The queued design | owner | Pause the factory: the factory pauses as the pause switch does, and the design stays queued, `ready` and in its place. |
| kind decisions | A kind opens its own. | Workstream | As the kind declares | As the kind declares. |

## Rows a kind adds: `hill-climb`

The kind replaces the unit table with one inner subject, `climb`.

| From | To | Who | Requires | On entry |
|---|---|---|---|---|
| (none) | evaluator | service | The workstream entered building. | Queue a `climb-evaluator` turn. |
| evaluator, calibrating, awaiting-approval | evaluator | manager | | Queue a `climb-evaluator` turn with the note. |
| evaluator | calibrating | service | The evaluator turn ended. | Measure the baseline at least twice. |
| calibrating | calibrating | manager | | Measure again. |
| calibrating | awaiting-approval | service | Repeated measurements differ by less than the improvement an attempt must reach. | Open `climb-approval`. |
| awaiting-approval | climbing | owner | `climb-approval` answered approve. | Queue a `climb-attempt` turn. |
| climbing | climbing | service | An attempt was measured and no stop rule fired. | Queue the next `climb-attempt` turn. |
| climbing | climbing | manager | | Queue a `climb-attempt` turn with the note. |
| climbing | concluded | service | The attempt limit, the target or the plateau was reached. | The workstream moves to assembled. |
| climbing | concluded | manager | | As above. |

`concluded` is terminal.

| Decision | Opened when | Answerers | Options and effect |
|---|---|---|---|
| `climb-approval` | Calibration finished. | owner | Approve: climbing. Rework: evaluator. |
| `climb-metric` | Repeated measurements differ too much to climb on. | manager, then owner | Any manager move of the climb. |

## Where today's states go

Every state or holding mechanism in the current factory maps to a row above.

| Today | Here |
|---|---|
| Unit `waiting` | An open `question` on the unit. |
| Unit `contested` | An open `unit-stuck` or `work-stuck` on the unit. |
| Amendment states (presented, approved, rejected, resealed, unapplied, ruled) | Revision states. |
| Workgroup change states (presenting, presented, held, failed) and the change boundary | Revision states. Cancelling a member is abandoning it. |
| Charter proposal states | A revision of the charter. |
| Discovery dispositions and discovery questions | `revise`, or `ask`. |
| Final-review triage | `final-outcome` answered revise. |
| Seal prepared, group approval pending | Workstream `ratified`, which waits on every member's seal operation. |
| Drift states (held, carrying, replayed, skipped) and drift handback | Rebase states. |
| Publication pushing and opened | The publish operation. |
| Landing route held and pending | The `deliver` decision's land option and its operation. |
| Own pull request outcome and coverage records | The pull request's observed state on the workstream row. |
| `concluded` and `abandoned` | `gone`. |
| Archive and cleanup states | Deletion. |
| Loop guard pause, recovery card, stall exit, follow-up watch | `stalled`, `work-stuck` and `budget`. |
| Dependency waiver | Edge `dropped`. |
| Base workstream (`--base`) | An edge inside one project. |
| Climb `held-broken-metric`, `held-too-noisy` | `climb-metric`. |
| Entity map and resolved footprints | A unit's footprint is a list of path globs. |
| Exploratory sessions, previews, the verification lever, the error reporter | Not part of the factory. |
| Checks choice | `checks-missing`. |
