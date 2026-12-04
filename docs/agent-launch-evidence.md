# Agent launch evidence and admission seams

This investigation describes the assigned source snapshot at
`c7e616fa3ac8574206e2f26e5806c609361ae8ef`, before executable changes.
It serves the ratified "Wake agents only for actionable work" spec, revision 1,
and engineering plan revision 3. Proposed seams below are implementation guidance, not
claims that admission already exists. The selected project membership is unchanged.

## Evidence and method

Read the contributor rules, the current charter (revision 4), design sections
on workflow, questions, scheduling, durable threads and execution, the sealed
spec and both parts of plan revision 2. The factory catalog contains no earlier
unit reports or check results for this unit. The earlier inspection handles
named in the assignment are background citations; their bodies are not in the
factory catalog or project-context search. The findings here follow the files
in this view, including indirect callers, rather than treating those citations
as a complete inventory.

The source audit works in both directions:

- Enumerate production `EnqueueTurn` calls, `thread.Dispatcher` construction,
  `TurnOperation`, `Turns.Run`, `TurnRunner.Run`, executor calls and the
  final `session.Run`. Exclude tests and the explicitly named fixture packages.
- Follow each enqueue to its producer and durable task, then through scheduler,
  reconciler, specialized adapter, runner, isolation and local or remote executor.
- Audit direct Jev judgments separately: they do not use the agent turn queue.
- Read authoritative holds, failure policy, delivery claims and retirement
  alongside the watchdog rather than inferring liveness from a timestamp.

There are 40 production `EnqueueTurn` call sites in 26 files; these include
calls through the mason wrapper as well as its call into the repository.
The call-site index at the end accounts for all 40. Generic outbox delivery
is one launch producer with many upstream event writers; its assessment must
inspect each event's structured source, not interpret its body.

## Execution boundaries

| Boundary | Committed-source call chain | Admission implication |
| --- | --- | --- |
| Ordinary worker turns | `scheduler.Scheduler.Pass → Dispatch` (`internal/scheduler/scheduler.go:275,692`) publishes `thread-turn`; service staged/activity/abandonable adapters → configured `thread.Dispatcher.Apply → Runner.RunNext` (`internal/thread/dispatch.go:133`, `runner.go:79`). | Queue existence establishes acceptance, not present actionability. Read the authorizing task before dispatch and claim. |
| Manager, designer and session turns | `conversationPath.scan/queue/publish/holds` (`internal/service/conversation_path.go:93,241,335,503`) dispatch through a separate conversation reconciler. Local and shared adapters resolve `Options.Threads`; session messages can publish dispatch immediately. | Wire the common hook into the configured ordinary runner in `internal/service/enforcement.go:348`, including shared-manager factories. This path bypasses the workflow runner adapter. |
| Specialized workflow operations | `runnerAdapter.Apply` (`internal/service/runner_adapter.go:61`) selects draft, amendment draft/round/reply, shed round/reply/redraft, delta or final/delivery-review adapter. Each constructs a dispatcher with a service `ThreadRunner` and its own isolated `Turns`. | Hooking only `Options.Threads` misses these. The factory in `internal/service/retries.go:28` is the shared runner construction seam; family-specific task resolution still belongs at the producers/adapters. |
| Shared workgroup-spec draft | `ProjectSpecDraftPass → DraftProjectSpecIfReady → PrepareProjectSpecDraft → DispatchProjectSpecDraft` (`internal/lifecycle/workgroup_ratify.go:1034,257,319,701`). Direct dispatcher → service `ThreadRunner`. | This is outside `runnerAdapter` and can execute from the lifecycle pass. Preserve pinned draft inputs and group approval guards; wire it explicitly. |
| Each agent model attempt | `Runner.RunNext` claims; `Advise` runs at `runner.go:112`; `execute` places at `continuation.go:103`, then records an attempt and calls `r.Turns.Run` at `continuation.go:171`. Question/report/verdict/retry and memory wrappers delegate to isolation. `internal/isolation/turns.go:166` builds context, selects a client, acquires a workspace, builds a view and hosts tools, then calls `client.Run` at line 344. | Revalidate before advice, after placement, and inside every attempt loop. Workspace/client/view preparation can also wait after that check: use a final pre-start callback as well. `Advise` is an optional hook with no production assignment found in this snapshot; keep it behind admission. |
| Local actual invocation | `isolation.localClient.Run` (`internal/isolation/client.go:136`) → `coreadapter.TurnRunner.Run` (`execution.go:114`) → `Executor.Run` at line 150 → `CoreExecutor.Run` (`boundary.go:290`) → prepared engine `session.Run` at line 370. | Isolation preparation and the web-capability preparation fallback are not new workflow tasks. Refresh before the actual attempt after resource preparation; retain grants and cleanup. No agentcore modification is inherently required. |
| Remote actual invocation | `clientturns.remote.Run` (`internal/clientturns/remote.go:88`) saves a turn record and offers through `fleet.Registry.Offer` (`registry.go:616`). `Claim` at line 655 accepts. Client `handleOffer → runTurn → execute → session` (`internal/fleet/client/turn.go:102,167,235`) prepares files and calls `coreadapter.TurnRunner.Run` at line 267, then the same executor boundary. | Offer/acceptance and remote preparation are additional delay windows. Service admission must govern the final remote start through existing scoped transport, with cancellation/deferral when evidence changed. Checking only before `Runner.Place` or before sending an offer is insufficient. The client must not derive workflow truth from prompt text. |
| Reattached/captured completion | `clientturns.Dispatcher` bindings/reattach/result recovery → `thread.Runner.Adopt` (`runner.go:174`); dispatcher `Inspect/Apply` completes captured results and idempotent `Relay`. | Reattachment of an already running session and capture/settlement are effect reconciliation, not authorization for another session. Never suppress recorded effects or rerun them merely because their original task became obsolete. |
| Direct judgment model | `internal/jev/judge.go:222` `Evaluate` durably records cause/task/request identity, then invokes the pinned agentcore judge at line 292. Routing, gates, manager decisions, check selection and mason classification call it. | These calls bypass `thread.Runner`. A deterministic observer must establish an outstanding task before a judgment used to route a wake. Other concrete workflow judgments retain their existing gates and identities; see the judgment inventory. |

The service composes runner actions at `internal/service/service.go:1232`,
classifies concurrency at line 1277 and operation class at line 1291.
`CheckAction` uses a check runner, not an agent session. Seal, build, landing,
rebase, publication, polling and cleanup are Go effects; their resulting
conflict/repair/review tasks are included below. A check may ask Jev for check
selection, which is included separately.

## Producer and reason inventory

Ownership abbreviations refer to the ratified units: **E** evidence-admission,
**O** observation-producers, **C** conditional-follow-ups, **S** confirmed-stalls,
**L** launch-path-admission, **I** integrated-wake-behavior.
Plan revision 3 assigns planning-family portions of L to
`planning-task-admission`, shared-spec/delta portions to
`workgroup-task-admission`, and reusable final invocation transport to
`final-start-transport`. The assignment table below resolves those family
labels; E retains the shared contracts.

For every row, the required admission contract is **enqueue + execution +
each retry**: assess before creating a request/dispatch intent, refresh before
advice and each model attempt after waits, and retain the same logical task
identity across continuation/fallback/recovery. Captured effects reconcile first.
The "gap/owner" column assigns missing family policy or wiring; E supplies
the common mechanism throughout. Existing guards are evidence to reuse, not a
claim that all three admission points are complete.

### Owner input and manager observations

| Path and producer | Durable task, target, cause and evidence | Existing behavior and gap/owner |
| --- | --- | --- |
| Owner manager message: `Service.sendManager`, `internal/service/conversation.go:118,173` | Accepted request with owner actor, message identity and text; target is the resolved shared manager, with the addressed member in context; cause `owner-message`. | Explicit input is sufficient. E: preserve input and ownership through ordinary execution/recovery; do not demand stall confirmation. |
| Owner design message: `Controller.DesignMessage`, `internal/intake/design.go:535,592` | Owner request and designer thread; active design documents, selected project context, no pending design start. | Design lock and unfinished-turn/start-intent guards. E common execution; L safe recovery/legacy request resolution. |
| Owner session message: `sessionMessage`, `internal/service/session_chat.go:207,257` | Owner request, live session manifest/state/profile and prior session entries. | Session lock, not-ended and single-unfinished-turn guards; immediate `dispatchSessionTurn`, plus conversation scan recovery. E common admission, L continuation wiring. |
| Generic manager events: `events.Deliverer.Pass/deliver`, `internal/events/events.go:127,144,281` | Source outbox entry, source transition, event kind, claim/history and target manager. A question, current failure requiring a decision or authorized presentation can supply a reason; an event body alone cannot. | **Unconditional** for non-operation events after coalescing: `ProgressKind` merely waits longer. O must assess structured origins before delivery/routing and preserve concrete decisions. E durable reservation/settlement and final execution check. |
| Upstream notification sources of that event producer | Workflow starts/check passes/approval/landing/state changes (`execution/masons.go`, `unit_checks.go`, `reviewers.go`, `landing.go`, `intake/ws_route.go:436`); questions/rulings; draft/shed/amendment exhaustion or presentation; final review/brief/check-load failures; drift/dependency/overlap/budget/loop/charter/discovery/flake/recovery notices; owner-start title notice. Each reaches the same non-operation outbox filter in `events.go:178`. | O owns structured classification and consumption of routine automatically handled progress. Preserve current final-review delivery-brief task while that brief is needed. Failure notifications need a still-outstanding decision, not a fresh wake on every scan. `service/notify.go` is an outbound owner webhook ledger, not a model launcher. |
| External memory notification: `watchMemory → RecordMemoryWatch`, `internal/service/memory_watch.go:28`, `internal/trace/memory_watch.go:130` | Cursor and validated external handles are recorded; notices are fanned to non-session workstreams except abandoned ones. | **Observation-only gap**: any changed handle currently asks a manager to inspect whether action is needed. O must deterministically associate relevant structured evidence with an outstanding decision, or retain it as information/unknown without a turn. No model converts prose to a condition. |
| Direct change-impact acknowledgement: `ChangeNotice`, `internal/lifecycle/workgroup_change.go:710,731` | Shared change journal, change identity, current impact and owner approval state; turn `change-<id>-impact`. | Turn asks only to acknowledge an impact already visible in the conversation. O owns removal of acknowledgement-only wakes; if a distinct concrete presentation decision remains, identify it explicitly. Owner impact approval remains intact. |
| Project-creation refusal: `NotifyDesignCreationRefusal`, `internal/intake/design_creation.go:137,153` | Design-start intent and recorded creation-refusal transition; refusal identity deduplicates delivery. | Concrete operational issue may require owner action while creation retries automatically. O rechecks unresolved refusal/intent at enqueue and execution; resolved creation settles stale notices. |
| Explicit timed follow-up: `newFollowUpTool → recordFollowUp → followUps.stream/fire`, `internal/service/follow_up.go:198,321,400` | Current record has thread/member, free-text reason, due time and origin turn. ID is hash(thread, named member); fired turn is hash(record ID, revision). | **Unconditional**: `now >= Due` launches even for archived/retired targets (prompt merely reports that fact). C owns structured conditions, validation, cancellation/replacement/legacy disposition; E reason reservation; O delivery wiring. |
| Automatic no-work fallback: `runtimeControls.withQueuedWork`, `internal/service/queued_work.go:268` | Successful manager action/tool result with zero `queuedWork.Items`; free-text `autoFollowUpReason`. | **Unconditional timer chain**. C removes scheduling from this result and uses deterministic reassessment; queued-work display is not a liveness authority. |
| Unacted stall fallback and refires: `followUps.stream/refire`, `internal/service/follow_up.go:321,375` | Completed idle stall turn in 24-hour lookback without acted/watch marker; failed/interrupted fired turn; up to 3 refires at 5/10/20 minutes. | **Unconditional** absent a structured live decision. C owns removal of the fallback chain, safe legacy settlement and watch retry lifecycle; E/L preserve bounded origin identity rather than minting a new decision. |
| Workstream/unit stall notice: `stallWatch.Pass/workstream/assess/exit`, `internal/service/stall_watchdog.go:87,200,267,320` | Feature/unit state version, last progress and current turns/operations/cards/waits; router occurrence then notice then event turn. | Current scan uses timestamp windows; one scan can route to Jev. S owns complete two-scan confirmation/reset; O gates routing and delivery on that confirmed reason; E revalidates queued delivery. |
| Same/cross-repo change and pending project-amendment stall: `stallWatch.journal/change/changeExit`, `internal/service/stall_changes.go:114,173,256` | Workgroup change revision/state, shared delta turns; or structured pending project-amendment request with no change yet. Shared journal is read through `OpenWorkgroupAuthority`; a live member hosts routing today. | S must include active/queued work, owner/external/dependency/capacity waits and terminal handling, including early read failures. E/O must place shared confirmation/delivery identity in the owning trace. Current `changeOperations` scans only the observer project's statuses: it cannot certify absence of work in other member projects. |
| Routing effects and recovery cards: `Router.Route/apply/finishHeld/Recover`, `internal/router/router.go:201`, `apply.go:12,151`, `recover.go`; effects registered by `service.newRouter` | Exit subject/version/cause, legal targets, pinned authority or recorded judgment; route journal and effect transaction; recovery occurrence/card. | O prevents observation-only exits from reaching routing/advice models. Concrete workflow exits retain routing and legality. L follows committed effects that queue/restart tasks; E reason identity links route/decision/task. Preserve owner recovery approval and existing permissions. |

### Planning and revision tasks

| Path and producer | Durable task, target, cause and evidence | Existing behavior and gap/owner |
| --- | --- | --- |
| Initial/corrected/restarted draft: `Drafter.Reconcile/Request/Apply/Enqueue/Dispatch`, `internal/intake/architect.go:175,395,584,758,844` | Hand-in transition/document, feature `handed`, draft subject `drafting-n`, operation `DraftInput{Draft,Resume,Note}`; prior invalid/failed transition for correction; explicit owner/manager `RequestAgain` for a fresh bounded run. | L validates current draft/run and hand-in at request, enqueue and attempts; preserves `TransactWhileFeature`, question parking and captured output. Initial and corrected drafting are concrete tasks, not stalls. |
| Shed committee round: `Debate.Reconcile/Request/Apply/Member/Enqueue/Dispatch`, `internal/intake/shed.go:194,634,873,955,1104,1190` | Current shed state, round number, spec/plan revision pin, member identity, operation and earlier dissent. `in.MemberChain` follows question answers and continuations. | L rechecks feature/shed round and pins at all three points; reuse recorded contributions and parked-question state. Committee fanout dispatches members directly; the outer round has no role in `modelOperationRole`. Do not assume ordinary scheduler capacity checks establish its liveness. |
| Architect reply/redraft/correction: `RequestReply/RequestRedraft/ResumeAnswer → Replier.Apply → EnqueueReply/DispatchReply`, `internal/intake/shed_reply.go:151,160,191,329,738,796` | Round input, shed answering/redrafting state, standing objections or explicit redraft record, pinned revisions and validation problems from the prior draft. | L distinguishes reply, redraft and corrective redraft task identity, checks current round/pins and honors the existing redraft/attempt limits. Output validation helpers named `Judge` here are deterministic, not model calls. |
| Amendment draft: `AmendmentDrafter.Pass/Request/Resume/Apply/Enqueue`, `internal/intake/amendment_draft.go:85,137,156,280,378` | Filed amendment, filing seal and request; amendment subject `drafting`, operation with amendment ID/resume; original question chain when resumed. Both planned specs and climb-spec amendments use this producer. | L uses retirement, current filing seal/state and `WithTurnAdmission` at line 299. Current guard covers new enqueue/claim, not post-placement or retry refresh. |
| Amendment debate/reply: `AmendmentDebate.One/Start/Apply/RoundNumber/Reply`, `internal/intake/amendment_debate.go:211,262,362,385,479` | Amendment request/revision/round, proposed documents and sealed baseline; state `debating` or `answering`. Round calls `Debate.Member`; reply has its own dispatcher at line 580. | L retains `WithTurnAdmission` at lines 378/381, retirement and captured contribution recovery; makes all attempts use shared admission. |
| Amendment application and ruling: `Follow/EnqueueAmended/DeliverRuling`, `internal/intake/amendment_apply.go:319,375`, `amendment_decision.go:821`; workgroup application calls `EnqueueAmended` at `internal/lifecycle/workgroup_change_apply.go:629` | Approved application, affected unit and implementing transition, resealed spec/plan, or attributed ruling delivered to the original requester. Ruling ID is stable per amendment; drift mason is excluded and replaced reviewer work is skipped. | L rechecks application/unit/requester eligibility and current seal before enqueue and attempts. Generated `internal/followup` units are authorized workflow units, distinct from timed manager watches. |
| Shared workgroup spec/guarded contract draft | `PrepareProjectSpecDraft/RequestProjectSpecDraft/EnqueueProjectSpecDraft/DispatchProjectSpecDraft`, `internal/lifecycle/workgroup_ratify.go:319,657,745,701`; `internal/lifecycle/project_spec_guard.go` pins member inputs. | L checks shared host/task, all selected member revisions, guarded contract snapshots and no completed group approval. `ProjectSpecDraftInput` plus workflow transition are durable authority even without an outer runner operation. Supersede unpinned legacy queued output safely using existing `SupersedeUnpinnedProjectSpecDraft`. |
| Workgroup amendment delta draft/review/reply | `RequestChange` (`internal/lifecycle/workgroup_change.go:376`) or project amendment → `AdvanceChanges/QueueChangeTurn → DeltaRunner.Apply → RunChangeTurn` (`workgroup_change_turns.go:432,224,183,617`). | L checks shared `WorkgroupChange` ID/revision/attempt, phase, expected agent/tool, still-missing contribution and before snapshot. Source operation lives in a real member; the turn/contribution live in the shared trace. `DeltaTurnID` includes explicit retry attempt. Reject stale attempts/phase changes before turns start; do not infer authorization merely from a controller operation. |
| Question answers, including nested questions | `questions.Deliverer.Pass/Deliver` (`internal/questions/deliver.go:116,51`), configured by `intake.Answers`; common scheduler or family adapter consumes answer turn. | Question + ruling + original asking thread/turn/unit authorize `answer_<question>`. L checks still-eligible original task and preserves attribution in its member trace; E common execution. Reuse merged-unit skip, `SettleCommitteeAnswers` and `AskChain/Received` rather than cancelling every answer or requiring a new stall. |

### Implementation, review and recovery tasks

| Path and producer | Durable task, target, cause and evidence | Existing behavior and gap/owner |
| --- | --- | --- |
| Unit initial implementation / missing first enqueue | `masons.start/Resume/Enqueue`, `internal/execution/masons.go:717,776,851`. | Sealed unit assignment, dependencies/footprints, ready→implementing transition and workspace/base; request cause is that transition. L validates unit/current assignment and actual outstanding implementation, preserving dispatch deferrals and existing gates. |
| Clean clarification / missing or refused done / bounded continuation | `masons.Classify` (`masons.go:271`), `continueEnding` (`turn_endings.go:111`). | Original response, classification or concrete done-refusal/failure, absence of report/question, current unit/reset ruling, `MaxCleanTurns`. L records this as continuation of the unit task and response, never a fresh indefinite reason. No speculative manager check-in is needed. |
| Contested-unit revise / reviewer send-back / check failure | `resumeMasonRuling` (`masons.go:359`), `reviewers.resumeFindings/enqueueFindings` (`reviewers.go:939,950`), unit route/move effects. | Attributed contest ruling/reset turn or exact review/check candidate and findings plus move back to implementing. L checks current ruling/application and candidate, current bounce bound and queued replacement; ordinary worker dispatcher executes. |
| Unit review / stale review refresh / review ruling | `reviewers.one/RefreshReview/Recover`, `internal/execution/reviewers.go:311,883,553`; reviewer and unit route controllers. | Current reviewing state, candidate/base/spec/plan/charter identity, applicable check run and reviewer verdict/ruling documents. A changed candidate makes the prior review obsolete, not an authorization to approve it. L verifies again at enqueue/attempt; preserve exact-candidate checks and stale-review limits. |
| Unit conflict resolution / marker reminder | `foreman.Resolve → masons.enqueueResolve/remind`, `internal/execution/rebasing.go:292,323,382`. | Recorded unit rebase, onto/base/candidate and conflicted paths; reminder keyed by completed response/sequence and remaining markers, bounded by clean turns. L checks current rebase and implementing task after waits; preserve service-owned replay/capture first. |
| Feature/upstream drift repair / review / send-back / marker continuation | `Drifter.Resolve/MasonDone/Follow/Reviewed`, `internal/lifecycle/drift_resolution.go:389,561,616,648`. | Drift operation and journal (drift, conflict round/stop, candidate, review, outcome), original response and markers/findings; shared ordinary worker thread dispatcher runs the turns. L checks exact current drift stage and candidate, not just generic `DriftDocument` cause. Preserve max recoveries, bounce/marker bounds, held drift and explicit handback authority. |
| Hill Climb attempt / continuation / review | Climb controller → `ClimbHost.Mason/Review/enqueueFirst/enqueueContinuation/recoverTurn/enqueueReview`, `internal/execution/climb_host.go:215,343,297,313,322,413`. | Approved climb spec, phase and attempt journal number/parent/candidate; report hypothesis/change/effect, evaluator/check evidence and retained-candidate review. L includes these specialized tasks even though they enqueue ordinary mason/reviewer turns. Preserve their existing clean-turn/review bounds; audit interrupted recovery against the existing owning controller, do not invent a new allowance. |
| Final read / delivery-maintenance read: `FinalReviewer.Pass/Request/Apply/Read/Enqueue/Dispatch`, `internal/delivery/final_review.go:179,437,669,823,975,1028`; `deliveryReviewAction` selects maintenance. | Assembled or eligible delivered-maintenance task; review number; governing seal/spec/plan/charter/move/base/edge versions; recorded rebase; exact reviewed and pushed commit; checks or explicit owner continuation. | L refreshes review task and pins after publication/status/placement waits and before each attempt. `Apply` checks before those waits; `Read` can run later. Preserve recorded rebase/publication/check/report effects: a signed/pushed commit can be a legitimate successor of the original branch identity. Final rebase conflicts produce failure/repair decisions, not a hidden foreman agent. |
| Service restart / lost client / resumable session / fallback | `recoverSessions/recoverThread/recoverContinuations/recoverContinuation`, `internal/service/recovery.go:23,48,265,280`; `masons.recoverTurn` at line 493; `reviewers.Recover` at line 553; specialized adapter loops; `thread/continuation.go:77`. | Follow the original task through response cause, question chain and continuation suffix; reconcile held remote result/view, captured turn/tools and operation outcome before creating another attempt. L owns producer/adapter wiring; E owns common per-attempt refresh. Reuse original delivery identity, counters and pinned inputs; do not reset retry bounds via a new reason. |
| Hard-pause continuation | `Service.continueStopped`, `internal/service/pause.go:251`, called by specialized loops and unit/drift controllers. | Explicit stopped response and original task; deterministic continuation ID from original turn/sequence. L rechecks original outstanding task after pause clears; stopped continuations remain inside the existing attempt policy. |

## Direct judgment inventory

Jev is an actual model boundary even when no agent thread starts.

| Producer | Concrete authority / reuse | Gap owner |
| --- | --- | --- |
| `Router.choose → Judge.DecideTransition → Evaluate`, `internal/router/router.go:270,334`, `internal/jev/transition.go:289` | Current exit subject/version/cause, legality and route occurrence; route journal reuses decisions and recovers unapplied effects. | O admits observation-derived exits deterministically before any judgment. L preserves concrete workflow transitions and revalidates their task on retry. |
| `gateWorker.handle → Judge.Decide`, `internal/service/gates.go:127,163` | Open typed owner gate, occurrence, current `g.Decision/State`; existing binding/fallback lookup prevents a repeated judgment. Owner-only kinds are excluded. | L audits freshness after worker semaphore waits and applies through existing gate authority. E supplies shared task assessment, not replacement gate semantics. |
| Manager `decide`, `internal/service/decide.go:140` | Validated kind/subject/occurrence, investigated state and options; `jev.Require` reads same-occurrence result before outcome tools. | L retains authorized tool work and stale-subject checks; E ensures an obsolete observation never starts its enclosing manager turn just to ask this question. |
| `checks.Select → prefilterChecks → Evaluate`, `internal/checks/selection.go:107,142,180,208,231` | Current check task/candidate, diff, check listing and stage request identity; selection has deterministic full-check fallback. Used by unit/session/climb check paths. Current final Cloud-status stage does not ask smart selection. | L audits this auxiliary workflow model boundary under the current check task. Read/list/unknown state is not evidence for a manager wake. |
| `Runner.settle → judgeClassification → Evaluate`, `internal/thread/runner.go:142`, `jev_classification.go:46,71` | Actual completed mason response and tool counts lacking accepted done/ask; judgment keyed to request and exact classification input. | E must avoid classification of a synthetic admission suppression; L preserves classification of genuine executed outcomes and bounded continuation decisions. |

`Judge.Evaluate` records a start before provider execution, reuses final
records, bounds interrupted attempts, and returns fallback on failures;
its core call permits at most two requests with configured timeout
(`internal/jev/judge.go:215-292`). The provider dependency remains pinned.
These workflow judgments must not become an evaluator for watch prose.
Transcription, browser previews, check commands and external memory reads do
not themselves start agent sessions; optional external services are evidence
providers, not admission authorities.

## Retry admission details

The common runner sets `TurnRetries=2` (`internal/service/retries.go:13`).
`RetryAdapter.Decide` (`internal/coreadapter/operations.go:28`) retries
infrastructure failures only when no durable tool records exist
(`r.Records == 0`), excludes cancellation/unsupported boundaries, and then
uses the configured fallback. The runner tracks tried profile names to avoid
cycles. Provider usage limits can select an available fallback; a registry
limit suppresses fallback. Rejected resume replays only when the attempt
did no work. All of these loop edges need the same live task assessment,
without losing their effect and retry distinctions.

Planning interruption attempts use `MaxTurnAttempts=3`
(`internal/intake/staging.go:23`), with separate draft-run, round and reply
limits. Hard-stop continuations stay inside the existing attempt accounting.
Unit/drift recovery has `MaxRecoveries=3`; behavioral continuations have
`Mason.MaxCleanTurns`, review/check send-backs and marker reminders use their
own existing bounds. Manager/designer/session restart continuation uses the
recovery-chain counter in `service/recovery.go:295`. Follow-up refires and
event redelivery have different bounds (3 and 5) and cannot become fresh
logical deliveries merely to escape them.

There is a specific recovery-policy gap to audit in L: Hill Climb's
`ClimbHost.Mason` and `Review` branch on `interrupted` before their clean
turn/review-attempt caps, and their recovery enqueues do not test
`MaxRecoveries`. The enclosing climb has budgets and current-phase checks,
but these are not evidence of the ordinary consecutive-interruption bound.
L must keep these retries tied to the outstanding climb task and use the
existing applicable recovery policy, or report a policy question before
adding an allowance. Do not certify a bound from a helper's name alone.

## Shared wait and failure authorities

| Classification | Authoritative source and facts | Consequence for assessment |
| --- | --- | --- |
| Running, queued, captured, interrupted | `trace.Threads/Thread/QueuedTurn`, claim service-session identity, response, attempts and completed time (`internal/trace/threads.go:575`); active reconciler attempts (`internal/trace/attempts.go`), operation records and client holds. | A legitimate old queued/running request remains explained. Distinguish a live claim from an interrupted claim; captured work requires settlement, never another model merely to inspect it. |
| Operation retries and terminal give-up | `reconcile.StatusOf`, `GiveUpLimit.Reached` (`internal/reconcile/bounded.go:52,89`), operation `RetryAt`, result/ack history; adapter `Bound/Failing/GiveUp`. `Controller.Pass/start/reconcile` (`controller.go:251,348,438`) checks retry time, hold, limit, ownership, then Inspect before Apply. | Five failures alone do not end a bounded operation: both failure count and first-failure window must hold, and GiveUp reconciles its effect. Retry backoff and terminal recovery are explained. Do not give generic unbounded runner operations a fabricated give-up policy. |
| Scheduler capacity, queue and placement | `scheduler.Pool.TryReserve`, in-flight accounting, `Scheduler.refusal/roleRefusal/inFlightTurn/next` (`scheduler.go:623`); dispatch reservations and `fleet.Placement.Take/Begin/Room`. | Zero slots, per-workstream cap, priority, reservations and client waits are legitimate waits. Read the same pool/placement facts instead of aging them into stalls. |
| Specialized role reservations | `modelOperationLimit/reserveModelOperation` (`internal/service/model_operations.go:29,75`), committee admissions for final reads; `reservationWaitPass/Fate` (`reservation_waits.go:12,33`). | Distinguish pending reserved work from no work. Reservation span telemetry is a display/recovery aid; live pool/operation state owns admission. Model-operation role lookup does not include shed/amendment rounds, deltas or direct shared-spec drafting. Their direct active turns remain authoritative; do not invent reservation evidence for these paths. |
| Manager slots and FIFO | `conversationPath.holds/pendingConversation`; `managerGate.hold/limit`, `managerSlotPool.admit`, `managerOwnerStarted` (`internal/service/manager_slots.go:234,250,261,322`). | Manager slot wait and an earlier queued turn explain inactivity. Preserve owner-input ancestry and existing exemptions; settling obsolete predecessors must release FIFO blockage. |
| Unit dependencies / entanglement | Current sealed plan plus follow-up units, merged dependencies, footprint/entity resolution; `plan.DecideStart`, `dispatchPass.Deferral` (`internal/execution/dispatch.go:97`), `CurrentDeferral` requires matching state version. | Read actual blockers and dispatch reason (pause, blocked, entangled, workstream cap, priority, capacity). A stale display deferral is not authority. |
| Cross-workstream / cross-repo dependency waits | `BaseWaiting`, base records, `EdgeWaiting/EdgePublicationWait/EdgeObservationAt` (`internal/lifecycle/edges.go:84,183,244`), current approved graph and waivers, `dependency_exits.go`; group approval and pending join bindings. | Unresolved hard-block/base/merge-order waits and already-handled ended-upstream decisions are explained. Read owning member evidence across projects. A missing required read is unknown, not proof of dead upstream. |
| Owner decisions and unanswered questions | `intake.OpenDecisions/HeldGates/Gates`, inbox/escalated questions, ratification/group approval, intent amendments, delivery, drift/recovery/contest cards; unit's named waiting question in `execution/unit_questions.go`. | Owner gates, status attention that still identifies an outstanding owner action, and open questions are waits. An answer is work only while its original task can use it. Preserve owner-only approval and per-member publication gates. |
| Pause and hard stops | `Service.effective/pausing/held/holdingCause` (`internal/service/pause.go:123-238`), runtime effective provider/registry limits, daily budget and loop guard; router `Stops/Paused`. | Read effective current pause/limit state. Existing `HeldByOther` conflates missing credentials, unavailable role, joining and read failure; it cannot justify an actionable stall without resolving the underlying authority. |
| External waits | Publication credentials, GitHub/Cloud statuses and rerun records; `WaitingChecksError.Next`, exact push/commit, incomplete-check delay and owner choice (`internal/delivery/final_checks.go:143,164,221,275`); network poll cadence and dependency integration observations. | Missing/pending statuses, bounded external retries, credential repair and a known persistent-failure diagnostic are explained or unknown as appropriate. Never use the lack of a fresh local timestamp to bypass these controllers. |
| Engine/workspace contention | Check slots (`internal/service/check_slots.go`), engine maintenance admission (`engine_gate.go:83,115`), workspace lock/recovery state and reconciler `attemptFailure`. | A reserved check, engine maintenance, clone lock contention or recoverable capture/view wait explains lack of progress. Keep recovery-failure classification and existing diagnostics. |
| Known turn failure handling | `execution.Exhausted/contestFailure/contestInterrupted` (`turn_failures.go:20,55,100`), `MaxRecoveries=3`, clean-turn/bounce/review caps; draft/shed/final attempt limits and drift held outcomes. | These failures already have recovery/contest/refusal/owner routes. A watch cannot silently reopen them or reset their counters. |
| Retirement and terminal state | Feature/unit state, runtime archive binding, shared member lifecycle, withdrawn/rejected/superseded amendments and change state/phase; archive resolution evidence. | Settle irrelevant queued deliveries/watches durably. Terminal workflow state is task-specific: delivered maintenance can still be authorized by an outstanding dependency/update task. |

The current watchdog does **not** implement this shared authority:
`scheduler.Explain` and `Operation.Explains`
(`internal/scheduler/stall.go:85,135`) age out turns and operations and use
only a failure-count limit. `operationFacts`
(`internal/service/stall_watchdog.go:734`) drops `FirstFailure`, `RetryAt`,
boundedness, active ownership, reservation and external-wait distinctions.
The change watchdog has an even narrower snapshot. E should expose the
authoritative classifications; S owns complete scan composition and confirmation.
Neither should create a second workflow state machine.

Completeness includes failures before a target is assembled: discovery, status,
inbox, member resolution, graph, journal, turn and operation reads. The watchdog
currently returns early on several such reads (`stall_watchdog.go:92-102`,
`stall_changes.go:94-126`). S must clear relevant prior confirmations on those
failures, not retain one successful scan and count the next success as successive.

## Trace ownership, deduplication and retirement

For ordinary/same-repository workgroups, `ManagerHost/ManagerThread` resolves
one host and `EnqueueTurn` rewrites a member address to it
(`internal/trace/threads.go:526`). For cross-repository workgroups,
`lifecycle.ManagerRepository` (`internal/lifecycle/workgroup_manager.go:21`)
opens the original workgroup trace, returns its host and a separate live
bundle member, and validates retired bindings. `OpenWorkgroupTrace` and
`OpenWorkgroupAuthority` keep group decisions outside member repositories.
`WorkgroupProjectID` is only an ID transform; it does not prove that authority exists.

The live leader drives the shared conversation scan
(`internal/service/conversation_path.go:382,435`); it does not take ownership
of the manager history. `events.Options.ManagerTarget` resolves delivery to
that shared thread while source outbox acknowledgement remains with the member.
Follow-up lifecycle is already stored alongside that manager thread. Keep
watch lifecycle, confirmation/decision delivery identity and reservation in
their owning trace, with explicit source-project/member references. Do not
copy them into each member or move them when a leader is archived.

Reuse these mechanisms with their limits:

- `EnqueueTurn` serializes under the trace lock, fixes sequence/profile and
  returns the same identical request; a differing request for the same turn
  conflicts. `RecordDocumentsWith` and workflow `ExpectedVersion` support
  durable compare-and-write. A read-then-write check outside that lock is not
  a concurrent reservation.
- `WithTurnAdmission` checks a workflow subject/state under that same lock at
  new enqueue/claim (`internal/trace/turn_admission.go`). Replays and captured
  completion are deliberately possible. Extend/reuse the principle for
  reason/evidence identity; it is not a final execution check.
- `scheduler.Dispatch` derives stable dispatch IDs from agent/turn and records
  the cause request in a workflow transaction. Router `OccurrenceKey`,
  journals and `Recover` reuse a decided occurrence and finish effects.
  Relevant evidence must drive the identity; scan time, elapsed minutes,
  unrelated trace revisions and bookkeeping must not.
- Event outbox claim/history, deterministic `events.TurnID(token)`,
  `turnStates` recovery ancestry, acknowledgement and retry/held policy
  (`internal/events/events.go:319-478`) reconcile delivery. They do not by
  themselves deduplicate one decision across newly minted tokens. A crash
  between claim and enqueue also needs stable reason reservation recovery;
  the current deliverer explicitly forbids concurrent instances on one trace.
- Timed follow-ups use stable thread/member identity, revision-derived firing,
  acted markers and fired-before/after-enqueue reconciliation
  (`internal/service/follow_up.go:79-169,375-431`). Preserve historical records;
  legacy prose has no executable meaning. C owns structured safe conversion or
  obsolete explanation, without a conversion turn.
- `CancelQueuedTurn` (`threads.go:821`) selects an unclaimed/unattempted request
  atomically. `CancelThreadTurns/CancelUnitTurns` preserve current live claims
  and captured responses. `CancelReturnedTurn` at line 832 requires the
  caller's current claim token after its runner returned. Use that distinction
  for post-placement suppression; cancellation of an active claim by an
  observer would violate ownership.
- `SettleCommitteeAnswers` (`internal/intake/committee_answers.go:29`) cancels
  answers from concluded/ratified/decided rounds before later turns.
  `RetireStaleAmendment/RetiredTurns/AmendmentRetirementOutcome`
  (`internal/intake/amendment_retire.go:18,82,69`) preserve history, retire
  superseded requests and settle their operations without another session.
- `DeltaRunner.Load/Inspect/Apply` distinguishes retired dispatch controller,
  live turn and captured contribution (`workgroup_change_turns.go:64-221`).
  Retirement cancels the member's intent, not the shared decision.
  `SupersedeUnpinnedProjectSpecDraft` (`project_spec_guard.go:167`) is a useful
  legacy-task pattern. Group retirement/member lifecycle avoids reopening
  deleted history to fabricate evidence.
- Remote returned views/results are saved durably and adopted once.
  `clientturns.Dispatcher` holds/reattaches before lost-client recovery;
  late results are superseded. Preserve that before reasoning about retry.
  No new reason grants permission to redo an already running/captured effect.

## Proposed shared contract and wiring

E owns a service-supplied deterministic assessment with four dispositions:
pending (valid but no required action), actionable (current concrete task or
outstanding decision), obsolete (settle), and unknown (defer with diagnostic).
Carry completeness, evidence references/versions and next observation time.
Keep task authorization distinct from readiness: a capacity or owner/external
wait does not destroy the task, and a deadline only permits observation.

A reason needs the owning trace/host, target project/workgroup/member/unit or
typed task, cause/origin request or transition, required task/decision identity
and relevant evidence version. Keep logical delivery separate from execution
attempts. Existing workflow task identity is sufficient evidence: no two-scan
requirement for owner input, initial/corrected planning, implementation,
reviews, answers or approved recovery.

Use one narrow assessment/admission port at these stages:

1. At the producer, read authoritative structured facts and reserve the logical
   delivery with trace compare-and-write before enqueue/operation publication.
   Recover a reserved-but-not-enqueued delivery using the same turn identity.
2. At dispatcher/runner entry, settle obsolete predecessors before claiming the
   intended next turn. Unknown leaves it recoverably pending; it must not be
   recorded as an infrastructure failure that consumes retries.
3. Before advice and after placement/capacity, refresh the same reason.
   The per-attempt loop must refresh on normal resume, rejected-resume replay,
   same-profile retry and fallback, including each specialized factory.
4. At the final isolated local/remote start, revalidate after preparation waits.
   Keep callbacks service-owned; transport only opaque task/delivery references
   and use current scoped transport/claim/cancellation machinery, not a new
   public API or a prompt-driven client workflow evaluator.
5. On obsolete work after a claim, let its owning invocation produce a durable
   recoverable suppression and settle/ack its operation. Do not feed a
   synthetic "successful mason turn" into classification/report/send-back logic.
   Preserve captured results, then continue to later valid work.
6. On retry, resolve parent response, question and continuation chains back to
   the same original task and delivery. Refresh evidence without extending any
   existing attempt/fallback/bounce/recovery allowance. Reconcile tool
   deliveries, views, reports, checks and publication first.

L supplies family resolvers and producer hooks for the task inventory. O
supplies event/routing relevance and delivery connections; C owns watch
predicates/lifecycle; S owns complete stall scans/confirmation. I verifies
the real service path with fake agents, counting queue entries, routing/advice
requests and backend invocations. Observation adapters must read existing
controllers' authority, not mutate workflow or add permission.

## Specialized admission ownership

One common `Runner` attempt hook reduces repetition, but it does not supply
task authority for these independently persisted families. Plan revision 3
assigns each coherent family separately, with reusable transport independent
of the family resolvers. The L labels in the inventory resolve as follows.

| Assignment | Outcome and boundary | Shared dependency |
| --- | --- | --- |
| planning-task-admission | Initial/corrected/restarted drafts, shed/reply/redraft, planned-spec or climb-spec amendment draft/debate/reply; question-chain eligibility, ancestry, retirement and captured contributions. Questions use the original task's execution or workgroup resolver. | E contracts and common hook; final-start-transport; execution/workgroup task resolvers. |
| workgroup-task-admission | Direct pinned workgroup-spec and guarded-contract drafts; delta phases/attempts; original shared trace ownership, member/controller retirement and cross-project recovery. | E contracts and common hook; final-start-transport; existing selected-member and approval gates. |
| launch-path-admission | Unit/climb implementation and review, amended work and requester rulings, conflict/drift, final/delivery read, owner/designer/session tasks and continuations, auxiliary concrete workflow judgments; authoritative Hill Climb interruption-policy audit. | E contracts and common hook; final-start-transport. Exposes execution task truth for nested questions. |
| final-start-transport | Opaque task/delivery propagation through isolation, preparation and local/remote invocation; final refresh on resume/replay/retry/fallback; claim-aware settlement and captured/reattached effect reconciliation. | E owns the single task-reference, callback, identity and suppression/defer contracts; family units supply resolvers. |
| integrated-wake-behavior | Delivered family/common/transport coverage and end-to-end verification, including the Hill Climb audit and any necessary policy decision. | All assigned family and transport outcomes; observation delivery integration. |

O retains notification/routing relevance and watch/stall delivery connections.
Shared interfaces and settlement semantics stay in E. Unknown authority
defers without infrastructure retry consumption; obsolete work settles without
a synthetic mason success. Transport asks the service-owned resolver for a
decision and does not reconstruct workflow policy on the client.

Discovery `discovery-addd82255e0228f81fb44b8acc0b75b21539b557d75c1116089c29807f606b6c`
tracks required delivered coverage. Plan approval alone does not complete it.
I owns final completion after the three family groups and final-start transport
are delivered and verified, including any necessary policy decision from L's
source-backed Hill Climb interruption audit. No missing agentcore capability
has been established: the observed seams are owned by Osmia.

## Call-site coverage index

Each entry maps production enqueue call lines to the rows above. Paths are
relative to the repository; line numbers refer to this source snapshot.

| Source file | Enqueue lines and producer |
| --- | --- |
| `internal/delivery/final_review.go` | 1022: final/delivery reader `Enqueue` |
| `internal/events/events.go` | 281: generic event `deliver` |
| `internal/execution/climb_host.go` | 310, 319, 336, 446: first attempt, continuation, recovery, review |
| `internal/execution/masons.go` | 343, 388, 527, 868, 873: clarify, contest ruling, recovery, initial enqueue, repository wrapper |
| `internal/execution/rebasing.go` | 355, 421: conflict resolution, marker reminder |
| `internal/execution/reviewers.go` | 456, 561, 1003: review, recovery, findings/check send-back |
| `internal/execution/turn_endings.go` | 161: missing/refused done continuation |
| `internal/intake/amendment_apply.go` | 403: amended implementation |
| `internal/intake/amendment_debate.go` | 555: amendment architect reply |
| `internal/intake/amendment_decision.go` | 867: requester ruling |
| `internal/intake/amendment_draft.go` | 398, 415: climb/planned amendment draft variants |
| `internal/intake/architect.go` | 796: initial/corrected draft |
| `internal/intake/design.go` | 592: owner design input |
| `internal/intake/design_creation.go` | 153: creation-refusal manager notice |
| `internal/intake/shed.go` | 1136: committee member |
| `internal/intake/shed_reply.go` | 779: architect reply/redraft |
| `internal/lifecycle/drift_resolution.go` | 578, 639, 670, 699: drift resolution, continuation/reminder, review, review recovery |
| `internal/lifecycle/workgroup_change.go` | 731: impact acknowledgement |
| `internal/lifecycle/workgroup_change_turns.go` | 664: delta draft/review/reply |
| `internal/lifecycle/workgroup_ratify.go` | 756: shared workgroup-spec draft |
| `internal/questions/deliver.go` | 82: answer |
| `internal/service/conversation.go` | 173: owner manager input |
| `internal/service/follow_up.go` | 421: due/refired manager follow-up |
| `internal/service/pause.go` | 263: stopped continuation |
| `internal/service/recovery.go` | 307: manager/designer/session restart continuation |
| `internal/service/session_chat.go` | 257: owner session input |

## Delivered coverage of the inventory

This section maps the inventory above onto the admission paths and focused
tests that now exist in the repository. The rows follow the producers of the
call-site index; their enqueue lines have since moved, so each row names the
current admission entry point instead. Every test uses fake agents and
providers and runs only under Dagger.

| Producer (index file) | Current admission entry | Focused coverage |
| --- | --- | --- |
| Generic event delivery (`events/events.go`) | `Options.Enqueue` → `enqueueNotification`; reservation by structured origin; legacy prose settles obsolete | `notification_admission_test.go` (outstanding decisions only, concurrent observers, legacy settlement, shared manager, failure bounds across restart, unknown evidence), `notification_workflow_test.go`, `stall_notification_refresh_test.go` |
| Change-impact acknowledgement (`lifecycle/workgroup_change.go`) | No longer enqueued; a historical `change-<id>-impact` turn assesses obsolete because the impact is already presented | `TestOwnerInputRetainsAuthorityAcrossNotificationNames` |
| Creation refusal (`intake/design_creation.go`) | `NotifyCreationRefusal` → `enqueueNotification` with the refusal task | `TestQueuedCreationRefusalSettlesWhenRegistrationProgresses` |
| Owner manager, design and session input (`service/conversation.go`, `intake/design.go`, `service/session_chat.go`) | `enqueueOwnerTask` | `TestConfiguredConversationDispatcherRefreshesOwnerAuthority`, `TestLegacyOwnerContinuationResolvesOriginalRequestAndRetiresWithConversation`, `TestSessionRecoveryWithMissingAncestryDoesNotDispatchAcrossRestart` |
| Manager watch (`service/follow_up.go`) | `followUps` observe → `port.Reserve`/`port.Enqueue` with the watch task | `follow_up_test.go` (structured watches, deadlines, replacement, cancellation, unknown retries, restart, concurrency, retirement, infrastructure retries), `follow_up_decision_test.go`, `legacy_watch_recovery_test.go`, `TestWatchAndNotificationShareOneOutstandingDecision`, `TestWatchRegisteredDuringADeliveredNoticeWakesOnceWhenItsBlockerClears`, `TestWatchFromADeliveredNoticeWakesOnceInTheRunningService` |
| Stall notices (`service/stall_watchdog.go`, `stall_changes.go`) | Confirmed stall → notification admission | `stall_confirmation_test.go`, `TestConfirmedStallRoutesThroughNotificationAdmission` |
| Unit first turn, clarification, contest ruling, recovery (`execution/masons.go`) | `masons.EnqueueTurn` → `enqueueExecution` with seal, spec and plan pins | `execution_admission_test.go`, `execution_continuation_admission_test.go`, `mason_continuation_progress_test.go`, `TestSuppressedFirstMasonTurnIsReplacedUnderTheCurrentSeal`, `TestSuppressedFirstMasonTurnRecoversInTheRunningService` |
| Missing or refused done (`execution/turn_endings.go`) | Continuation on the original delivery | `TestUnknownMasonContinuationDoesNotBlockAnotherAuthorizedProducer`, `TestAnsweredExecutionContinuationRetainsOriginalTaskAndBounds` |
| Conflict resolution and marker reminder (`execution/rebasing.go`) | `enqueueTurn` → execution admission | `TestConflictAdmissionPinsTheOutstandingRebaseAfterPreparation`, `marker_reminder_admission_test.go` |
| Unit review, recovery, send-back (`execution/reviewers.go`) | `enqueueTurn` with the candidate pin | `reviewer_settlement_test.go`, `TestExecutionAssignmentWaitsBeforeEachModelStart` |
| Hill Climb attempt, continuation, recovery, review (`execution/climb_host.go`) | `EnqueueTurn` with the climb journal pin | `TestClimbAdmissionRequiresRecordedCompatibleApprovalAndJournalAcrossRestart`, `climb_interruption_test.go`, `TestInterruptedLegacyDriftAndClimbProducersDeferAcrossReopen`, `TestSuppressedClimbAttemptTurnIsReplacedUnderTheCurrentSeal`, `TestSuppressedClimbRecoveryKeepsItsInterruptionBound`, `TestSuppressedClimbTurnsRecoverInTheRunningService` |
| Amended implementation (`intake/amendment_apply.go`) | `EnqueueExecution` with seal, spec and plan pins | `TestExecutionAssignmentWaitsBeforeEachModelStart` (amended assignment) |
| Requester ruling (`intake/amendment_decision.go`) | `EnqueueRuling` | `TestAmendmentRulingWithoutRecordedRequesterDefersWhileOwnerWorkRuns`, `TestWorkgroupRulingRecoversEnqueueAndRefreshesItsJournal` |
| Drafts, committee members, replies, amendment drafts and debate replies (`intake/architect.go`, `shed.go`, `shed_reply.go`, `amendment_draft.go`, `amendment_debate.go`) | `enqueuePlanning` | `planning_task_admission_test.go`, `planning_settlement_test.go`, `TestRetiredAmendmentOperationsSettleAndLaterAmendmentProgresses` |
| Answers (`questions/deliver.go`) | The family enqueue passed to `Deliver` | `TestAnswerAdmissionDefersOnlyTheIneligibleQuestion`, `TestWaitingUnitReceivesItsAnswerUnderItsOriginalTask`, `TestCommitteeAnswersRetireAtFinalStartWithOriginalAttribution` |
| Drift repair, review and recovery (`lifecycle/drift_resolution.go`) | `enqueueDrift` → execution admission | `TestInterruptedLegacyDriftAndClimbProducersDeferAcrossReopen`, `TestInterruptedDriftRebaseRecoversWithoutReplayingAgain` |
| Shared workgroup-spec draft and deltas (`lifecycle/workgroup_ratify.go`, `workgroup_change_turns.go`) | `EnqueueWorkgroup` with the shared task | `workgroup_admission_test.go`, `delta_intent_admission_test.go`, `workgroup_recovery_admission_test.go`, `workgroup_legacy_admission_test.go` |
| Final and delivery-maintenance read (`delivery/final_review.go`) | `EnqueueTask` with the final task | `final_task_admission_test.go`, `TestSuppressedFinalReaderSettlesWithoutAReport` |
| Hard-pause continuation (`service/pause.go`) | `enqueueContinuation` on the stopped turn's delivery | `TestHardPauseContinuationKeepsItsTaskAndStartsOnlyWhileCurrent` |
| Restart continuation (`service/recovery.go`) | `enqueueContinuation` | `legacy_watch_recovery_test.go`, `TestLegacyOwnerContinuationResolvesOriginalRequestAndRetiresWithConversation` |

The final start is shared by every row: `thread/final_start_test.go`,
`isolation/admission_test.go`, `clientturns/*admission_test.go`,
`fleet/client/admission_test.go` and `TestRemoteFinalAdmissionUsesServiceAuthorityOverTheScopedClaim`
cover the refresh after placement and preparation, retries, fallback and
remote claims. The direct judgments are covered by
`TestJudgmentRetryRefreshesAuthorityAndKeepsOccurrenceAcrossRestart`,
`TestJudgmentOccurrenceKeepsInterruptionBoundWhenRequestDetailsChange`,
`TestGateWorkerRefreshesStateAndSourcesBeforeProviderAndRetry` and
`TestGateRetiredDuringJudgmentPreventsItsProviderRetry`. Routing reaches a
judgment only after notification or stall admission, as in
`TestQueuedStallRouteRefreshesBeforeJudgment`. Classification runs only on an
executed response, because a suppressed turn records no response.

The Hill Climb interruption audit is settled by the effect-first mapping in
[execution-admission-audit.md](execution-admission-audit.md#hill-climb-interruption-handling):
Mason and Review stop at `MaxRecoveries` consecutive interruptions. A
suppressed first mason turn, and a suppressed climb turn of a role none of whose
turns has started, are replaced once per seal; a climb turn suppressed after
earlier turns of its role ran ends that role instead of being replaced, so no
interruption count is reset. See
[Suppressed first turns](execution-admission-audit.md#suppressed-first-turns).

Most rows are covered by component and provider tests that call the owning
controller, host or runner directly over a real repository, reopening it for
restart. The connected running-service journeys, which drive the configured
producers, scheduler, thread dispatcher and execution boundary through a full
service stop and start, are the three named above for the delivered-notice
watch, the suppressed first mason turn and the suppressed climb turns, together
with the provider units' running-service journeys. This mapping records where
coverage exists; it does not by itself complete the inventory or close the
assigned discoveries, which stay open until the integrated candidate has passed
service checks, independent review and landing.

The provider units' recorded limitations are unchanged and remain open: the
archive-cleanup and owner-survivor continuation timeouts, intermittent
notification and question failures, failed, isolated-pass, rerun-only and
truncated check history, and the joined flake run named in the planning report.

## Verification

The launch investigation changes no production executable code, schema,
prompt, project membership or runtime configuration. Source evidence comes
from the assigned snapshot; admission behavior belongs to dependent units.

The executable Dagger test double invokes its one helper test with explicit
`-test.shuffle=off` so test-runner seed output cannot precede its JSON metadata.
The surrounding suites retain their shuffle defaults and assertions. Focused
Dagger checks cover selected-link delivery, late-refusal fallback and collection
selection. No live model, factory or publication is used.

Performed checks: complete production enqueue enumeration and file-count audit;
dispatcher/runner/executor and direct-judgment reverse call-site searches;
manual producer-to-authority/recovery trace; comparison of watchdog facts with
scheduler/reconciler policies; source-reference and index consistency check.
Runtime behavior and the proposed admission contract remain for dependent
units and their focused Dagger checks. The service owns the full check gate.
