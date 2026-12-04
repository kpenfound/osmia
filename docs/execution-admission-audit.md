# Execution admission and interruption authority

This audit records the execution-family authority and interruption policy.
The launch inventory is [agent-launch-evidence.md](agent-launch-evidence.md).
The service check and independent review establish candidate validation.

## Hill Climb interruption handling

The interrupted branches are in `internal/execution/climb_host.go`:

- `ClimbHost.Mason` selects turns with `attemptTurns`, whose prefix contains
  the attempt number. An interrupted active mason first goes through
  `masons.RecoverView`. That path captures recoverable files and abandons the
  interrupted claim. Mason then reads the thread again. An accepted report
  takes precedence. A completed interrupted response is counted
  within `attemptTurns`. At `MaxRecoveries` it returns `NoCandidate` with a
  consecutive-interruption diagnostic; below the bound it enters `recoverTurn`.
- `ClimbHost.recoverTurn` copies the interrupted request, changes its turn and
  request IDs using the interrupted turn and sequence, attributes its cause
  to the response, reads the recorded changed paths, and enqueues recovery.
  It does not check `MaxRecoveries` or `InterruptedInARow`.
- `ClimbHost.Review` first abandons an interrupted active reviewer claim without
  a response, then rereads the thread. A recorded accepted verdict takes precedence, including an interrupted session.
  A completed interrupted response is counted within the attempt reviewer
  history. At `MaxRecoveries` it returns an unapproved `Review`, with the last
  turn and an explicit interruption diagnostic rather than a model verdict.
  Below the bound it calls `reviewers.Recover`.
- `reviewers.Recover` copies the original request, retains the exact candidate
  prompt, derives a recovery ID from the interrupted turn and sequence, and
  enqueues it. This helper does not enforce an interruption limit itself.

`cleanTurns` expressly excludes IDs containing `-recover-`. Increasing the
number of interrupted mason recoveries therefore does not consume the mason
clean-turn allowance. Reviewer recoveries contribute to the number of turns,
but a below-limit interrupted reviewer enters recovery before that number is
tested. Neither cap bounds a consecutive interruption chain.

The owning controller is `internal/climb/loop.go`:

- `Loop.Reconcile` requires a building feature and a climbing or concluding
  inner state. `begin` reads the sealed spec and requires an owner approval
  record. `refresh` checks amended spec authority between steps.
- `step` advances an open journal before considering a new attempt. `advance`
  discards pre-promotion work when the climb concludes or an amendment requires
  recalibration. A started journal calls `working`; a measured kept journal
  calls `measured`.
- `working` checks that the climb branch still matches the attempt's parent,
  opens its workspace, builds its brief and calls the host's Mason. Pending
  returns without recording an attempt result or advancing the journal phase.
- `measured` revalidates the retained candidate under the sealed rules, reads
  the exact candidate diff and calls Review. Pending also leaves the journal
  phase unchanged.
- `next` evaluates stop rules and the `Allow` callback before starting another
  journal. `stops` reads attempts, owner budget extensions and recorded stop
  decisions. The existing open-attempt path does not call `next` while either
  host keeps returning pending.

`NoCandidateStall` counts completed attempts without candidates. Pending
interruption recovery produces no such attempt. `maxSteps` bounds one reconcile
pass; another pass can revisit the same phase. Neither is an interruption
allowance. The `Allow` callback supplied by `internal/service/climb_loop.go`
uses `routeStops`; pause and budget gates remain authority to hold execution,
but do not establish a consecutive-interruption count.

A queued attempt turn that admission settles as suppressed has no response.
An in-place reseal does this: the climb journal and approval still authorize
the attempt, but the turn's delivery pinned the earlier seal. A turn counts as
unstarted when it is suppressed and none of its attempts reached a model; a
turn suppressed before a fallback, after an attempt that did start, is not
unstarted.

Mason and Review replace a suppressed last turn only when every turn of that
role in the attempt is unstarted. Mason then queues the attempt's first turn
again as `climb-mason-<n>-seal-<seal>` from the current mason bundle and brief;
Review queues `<reviewer>-review-seal-<seal>` for the same exact candidate.
Each replacement is a fresh root under current authority: it has no parent turn
and inherits no earlier review task, and its seal-numbered ID allows one
replacement per seal. Because nothing of that role ran before it, the
replacement takes over no executed history: its own interruptions, clean
endings and review turns count from the start, and `MaxRecoveries`
consecutive interruptions of the replacement and its recoveries still exhaust
recovery.

When a continuation, recovery or later review turn is suppressed after earlier
turns of the role ran, its original delivery is no longer current and is not
reissued under a new root. The host first takes a report or verdict that an
earlier turn recorded. Otherwise Mason ends the attempt without a candidate and
Review rejects the candidate, each naming the suppressed turn; the climb loop
records that outcome and its own stop rules decide whether another attempt
starts. No model starts for the suppressed turn and the original delivery keeps
the requests it had. Unstarted suppressed turns count toward neither the mason
clean-turn allowance nor the review-turn allowance.

## Suppressed first turns

A unit's first mason turn, and a climb attempt or review turn, can be settled
as suppressed before it starts. `masons.Resume` counts a first mason turn as
queued unless every first turn of the unit is unstarted and suppressed.
`masons.Enqueue` then queues `<first turn>-seal-<seal>` as a fresh root under
the current seal, so the unit does not stay implementing with nothing queued. A
first turn suppressed after one of its attempts started still counts as queued,
so it is not replaced with fresh retries. The climb host handles suppressed
turns as described above.

Reproductions, with fake providers and focused Dagger selections only:

- `TestSuppressedFirstMasonTurnIsReplacedUnderTheCurrentSeal` starts unit
  `resume`, reseals in place and runs the thread with a provider that fails the
  test if called. Without the repair, six mason passes across two repository
  reopens left the single suppressed turn and no replacement. With it, the
  same passes add exactly one replacement with a new turn, a new task and no
  parent. The replacement assesses actionable while the original task stays
  obsolete, and it runs with one model start; the unit stays implementing.
- `TestSuppressedClimbAttemptTurnIsReplacedUnderTheCurrentSeal` seeds a sealed
  Hill Climb workstream with an owner approval and attempt journal, queues the
  attempt's mason turn or review turn and reseals in place, so the journal
  stays authorized while the queued turn is suppressed. Without the repair,
  six `Mason` or `Review` calls across two reopens returned pending with one
  turn for both roles. With it, both roles add exactly one replacement, which
  assesses actionable and starts the model once with its own task.
- `TestSuppressedClimbRecoveryKeepsItsInterruptionBound` covers both roles. With
  two interruptions recorded and their second recovery suppressed by a reseal,
  six calls across two reopens end the role naming the suppressed recovery,
  add no turn, start no model and leave the original delivery with its root and
  two recoveries. With the replacement allowed for any suppressed turn, the same
  calls stayed pending behind a new first turn that reset the interruption
  count. A replaced first turn interrupted three times exhausts recovery at
  `MaxRecoveries`, with the replacement's delivery holding the replacement and
  its two recoveries.

Connected journeys run the configured service with fake agents: the real
producers, scheduler and thread dispatcher, the execution boundary and a full
service stop and start. The held turn waits at placement while the test
reseals, so admission settles it at the final start.

- `TestSuppressedFirstMasonTurnRecoversInTheRunningService` starts with the
  unit's first turn queued under the old seal. Across three passes, a full
  restart and three more passes, the suppressed turn starts no model, the one
  replacement starts once with one attempt and records the unit's report once,
  each delivery holds one request, and the original delivery stays obsolete.
  With `Queued` counting a suppressed first turn as queued, the replacement
  never appeared.
- `TestSuppressedClimbTurnsRecoverInTheRunningService` runs a climb to owner
  approval and holds attempt 1's turn. When the first mason or review turn is
  held, the climb runs exactly one replacement, keeps the attempt and records
  one attempt, with one request per delivery. When a continuation or second
  review turn is held after a turn ran, the attempt is discarded naming the
  suppressed turn, no replacement is queued, the suppressed turn starts no
  model and the original delivery keeps its two requests. Each of these holds
  across a full restart. With the replacement allowed for any suppressed turn,
  both held-after-a-turn cases queued a new first turn.

## Existing bounded recovery policy

`internal/execution/turn_failures.go` defines `MaxRecoveries = 3` and
`InterruptedInARow`. Ordinary unit mason and reviewer controllers call
`contestInterrupted` before creating further recoveries. At the limit the
unit enters a contest without offering another automatic retry. The climb
attempt's transient unit is not an ordinary sealed-plan unit:
`masons.ReadSealed` loads the climb evaluator plan and generated follow-up
units, while `ClimbHost` and the loop own attempt journals.

Drift imports the same limit through `internal/lifecycle/contracts.go` and
uses its own held-drift handling. Manager, designer and session restart
continuations check the same count in `Service.recoverContinuation` in
`internal/service/recovery.go`.

Within one turn, `internal/coreadapter/operations.go` permits infrastructure
retry only without durable tool records and excludes cancellation. The service
sets `TurnRetries = 2` in `internal/service/retries.go`. That policy bounds
attempts within a request; copying a completed interrupted request into another
recovery request is outside that bound.

The recorded controller audit established that the interruption branches lacked
a bound; clean-turn caps and owning-loop stops did not supply one. The manager's
answer to question 4 maps the established `MaxRecoveries` policy to both roles.
The initial completed interruption counts: `n >= 3` stops automatic recovery.
The history is scoped to the current attempt, and reservation or restart does
not reset it. An intervening clean turn starts a distinct interruption chain.

The manager selected the existing exhaustion outcomes. Mason returns
`NoCandidate`; the loop discards that attempt with `CauseNoCandidate`. Review
returns an unapproved `Review` with explicit interruption notes and last-turn
attribution; the loop discards the candidate with `CauseRejected`. Neither
outcome claims that an interrupted model found a defect. Both retain the prior
best, then use the existing stop and budget decisions before another attempt.
No new ordinary-unit contest, recovery mechanism, owner permission or retry
allowance is introduced.

Effect reconciliation precedes this check. A surviving mason view is captured
before history is reread. Accepted report and verdict outcomes remain usable
when their session was interrupted, including at the threshold. Captured
responses awaiting completion remain pending; the shared Runner reconciles
them before any admission for a new invocation. Unknown admission does not
count as an interruption.

## Delivery identity required by execution producers

`trace.Repository.ReserveTaskDelivery` in `internal/trace/admission.go` records
one trace-owned delivery. It preserves producer request and turn IDs and
generates hash-derived IDs only when the producer omits them. Execution
controllers maintain structured authority under producer-defined IDs:

| Consumer | Authoritative ID use |
| --- | --- |
| Unit implementation | `masons.Queued` searches for `MasonTurnID(unit)` to avoid a duplicate initial implementation. |
| Unit review | `reviewers.StoredResult` accepts the exact `ReviewTurnID(unit, state.Version)` or its recovery descendants. |
| Hill Climb mason | `attemptTurns` selects `climb-mason-<attempt>-` descendants; `cleanTurns` distinguishes recovery IDs. |
| Hill Climb review | `ClimbHost.Review` selects the attempt review prefix and derives its next bounded turn from that history. |
| Recovery | `InterruptedInARow` uses the recovery marker to keep counting the same chain. `recoverContinuation` derives and checks the next request ID before enqueue. |

Each reservation retains its original request and distinct continuations.
A continuation carries the same task reference and names a completed parent
response from that delivery. Captured parents must finish reconciliation before
reservation accepts a continuation. Competing roots, task references and sibling
continuations cannot rebind the accepted identity. Historical reservations keep
their accepted hash-derived request. The shared Runner and final-start callback
carry the reference through execution; family adapters add no transport.

## Execution-family connections

| Task | Authority and execution connection |
| --- | --- |
| Unit implementation, review, conflicts, contests, send-backs, check failures and clean continuations | `execution.Controller.TaskForTurn/ObserveTask` pins the sealed assignment, assignment transition, phase and exact review candidate. Conflict tasks also pin the outstanding rebase, base, destination, snapshot, report and paths. Mason and reviewer producers use the service reservation callback. An amended assignment can queue while its revised dependencies are pending; the common Runner rechecks the scheduler's assignment gate before each model attempt, after placement and preparation. Recovery and continuations retain the parent's reference. |
| Climb implementation and review | The execution resolver checks the owner approval, approval epoch, current inner state, sealed spec, attempt journal, phase and candidate. The host preserves attempt-defined turn IDs and original delivery ancestry. |
| Feature/upstream drift | The lifecycle resolver pins the outstanding drift operation, resolution/review round, phase, upstream commit, candidate and seal. Its producers use the same service reservation callback. |
| Final and delivery-maintenance reads | The delivery resolver pins the requested review and its exact governing input. Recorded final reports reconcile before another start. Each member's continuations retain its original delivery. |
| Amended implementation and requester rulings | Amended producers supply the bundle's seal/spec/plan pins. Rulings read the recorded decision, application, original requester, conversation epoch and current unit/candidate authority. Workgroup rulings read the original shared change journal, requester wait and decision or failure attempt. Settlement restores the parked phase before enqueue and retries a missing enqueue after restart. A replaced reviewer candidate receives no ruling turn. |
| Explicit owner input and conversation recovery | Owner producers pin the request and conversation epoch. Restart and hard-pause descendants preserve their reference; legacy descendants resolve their original recorded request and retire with its conversation. Their producer requires a completed parent and rechecks its authority before enqueue. Legacy unit/drift authority with insufficient pins defers; final reads use structured operation pins. |
| Routing, gates, manager decisions, check selection and genuine mason classification | Judgment records retain their existing task/cause/input and occurrence identity. Service-owned refresh callbacks run before each provider invocation, including internal retries. Unknown authority retains a deferred judgment without inventing a result; actual interrupted attempts remain counted across request-detail changes within an occurrence. |

Execution-family answer continuations resolve the recorded asking turn and its
original delivery. A delivered answer can run in the phase preserved by the
existing question wait while the unit still records that wait. Question-chain
eligibility and orchestration remain with the planning family.

Obsolete final readers settle their operation without a final report. Deferred
readers retain the admission disposition, and already captured reports reconcile
before another start.

The common Runner and final-start transport carry these references and refresh
callbacks. The family adapters add no executor, isolation, fleet or publication
mechanism. Planning question orchestration, shared-workgroup task resolution and
notification relevance remain with their assigned families.

## Reserving and replaying producer requests

Execution, planning and workgroup producers use the same
`TaskAdmission.Reserve` and `TaskAdmission.Enqueue` API. The port's resolver
reads the family's owning authority. The producer supplies its pinned request
ID and TurnID before reservation, including shared-spec `input.Turn` and
delta `DeltaTurnID`. Reservation retains the first accepted request, including
its cause, prompt, profile and ancestry.

A root producer uses the returned reservation for enqueue:

```go
func enqueueRoot(ctx context.Context, port service.TaskAdmission, task admission.Task, req trace.TurnRequest) (trace.QueuedTurn, error) {
    reserved, err := port.Reserve(ctx, task, req)
    if err != nil {
        return trace.QueuedTurn{}, err
    }
    return port.Enqueue(ctx, reserved.Reference)
}
```

These examples use the existing `internal/service`, `internal/admission`
and `internal/trace` packages and `context`. They assume the producer has
already applied its existing authorization and recovery gates.

Repeated root reservation returns the original `reserved.Request`, even
when observation has rebuilt prompt text or selected another profile. After a
reserve-before-enqueue restart, `port.Recover(ctx, stream)` reads the owning
trace's reservations and refreshes each reserved request before enqueue.
`port.Enqueue(ctx, reserved.Reference)` selects the reserved root.
It does not reconstruct a request from a task hash. Consumers without pinned
IDs receive generated hash identity; historical reservations retain the request
originally accepted in their trace.

An authorized continuation supplies its own producer IDs in `next`, preserves
the completed parent's response as its cause, and reserves against the
original delivery's task:

```go
func enqueueContinuation(ctx context.Context, port service.TaskAdmission, parent trace.QueuedTurn, next trace.TurnRequest) (trace.QueuedTurn, error) {
    original, err := port.Store.TaskDelivery(parent.Request.Task)
    if err != nil {
        return trace.QueuedTurn{}, err
    }
    next.Task = original.Reference
    next.Cause = parent.Response.ID
    reserved, err := port.Reserve(ctx, original.Task, next)
    if err != nil {
        return trace.QueuedTurn{}, err
    }
    return port.Enqueue(ctx, reserved.Reference, next.TurnID)
}
```

The continuation producer calls this only after reconciling live or captured
effects, completing the parent response and applying its existing recovery or
continuation bound. It supplies the existing causal depth and any pinned
operation metadata in `next`. The optional TurnID argument selects that
reserved descendant; omitting it selects the root. `reserved.Request` always
names the root, and `reserved.Requests()` includes the distinct descendants.
A descendant cannot introduce a new task identity, replace its cause with the
root cause, or reset interruption, clean-turn, retry or fallback counts.

Reservation rejects conflicting bindings and a second distinct successor for
the same parent response. It does not grant a retry allowance. Enqueue and
every new invocation refresh the original family authority through the common
Runner and final-start transport. Unknown observations remain deferred without
an infrastructure retry; obsolete requests settle without a synthetic response.

## Climb amendment authority and restart evidence

The protected-fixture journey
`TestAnAmendmentThatAddsAProtectedFixtureMidClimbEndsTheOpenAttemptOnceRecalibratesAndSurvivesRestarts`
exercises a calibration-dependent amendment while attempt 2's measurement is
held. Its authority checkpoints log the recorded seal, spec, calibration,
approval, approval epoch, inner state and open journal, alongside the original
requester and ruling task references. They read durable records without
changing the clock, workflow or evaluator results.

The checks-4 record
(`units/launch-path-admission/checks-4-output.txt`, revision 1, lines 6602 onward)
contains the isolated failure: the amendment pass repeatedly reports
`ruling asking turn is unavailable`. The fixture named manager turn
`events_1` without recording that turn. That unsupported requester is the
earliest demonstrated defect. Missing historical authority correctly remains
unknown; an owner actor on another request cannot supply it.

The fixture records `request_events_1` / `events_1` through
`enqueueOwnerTask`, which reserves explicit owner-input authority before
enqueue. The amendment retains its manager requester, original turn, cause,
citations and filing seal. Requester-ruling admission reads that recorded
origin and the decision/application through `observeRulingTask`.
It does not infer historical task pins from current state.

The [focused Dagger authority trace](https://dagger.cloud/kpenfound/traces/f998a244b4e76c9298c16080eb26c69d)
records these transitions. The ruling starts with cause
`amendment-1-decided-1` and pins decision revision 1, original
`request_events_1` revision 1, requester epoch 0 and seal 2. Its root task
reference and pins survive the fixture restart. The trace records its
interrupted status after restart; this journey establishes ruling admission
and retained attribution, not successful manager consumption of that ruling.


| Checkpoint | Seal / spec | Calibration spec | Approval spec / epoch | Attempt and owning state |
| --- | --- | --- | --- | --- |
| Before amendment | 1 / 1 | 1 | 1 / 1 | Attempt 2 is captured, with journal spec 1 / epoch 1; measurement is held. |
| Amendment applied while measurement is held | 2 / 2 | 1 | 1 / 1 | Attempt 2 retains its original journal; the safe phase boundary is outstanding. |
| Measurement released | 2 / 2 | Recalibration begins | 1 / 1 | Attempt 2 records one discarded result with cause amended; the branch retains attempt 1's kept commit. |
| Restart during recalibration | 2 / 2 | 2 | 1 / 1 | Awaiting approval, with no open attempt; baseline 90 and the added protected path are recorded. |
| Restart while awaiting approval | 2 / 2 | 2 | 1 / 1 | No new attempt or evaluator call; the retired card is rejected. |
| Explicit owner approval | 2 / 2 | 2 | 2 / 2 | Climbing resumes under the renewed approval. |
| Later authorized work completes | 2 / 2 | 2 | 2 / 2 | Attempt 3's protected mutation is refused before measurement; attempt 4 keeps with the preserved parent and best. |

All original journey assertions remain: one amended terminal result, one move
to recalibration, the retained commit and prior best, protected-copy restoration,
both restart boundaries, rejection of the retired card, explicit renewed owner
approval, original mason turn identities and exactly nine evaluator calls.

The primary-metric sibling validates the same recalibration seam. The in-place
limit/check siblings exercise a different permitted authority state. Their
recorded failure diagnostics showed seal 2 / spec 2, approval spec 1 / epoch 1,
and a started attempt journal at spec 2 / epoch 1. The owning climb controller
retains approval and calibration for these changes, as required by
[the climb amendment design](design.md). Rejecting every approval/spec revision
difference at execution admission incorrectly suppressed that authorized work.

`execution.ObserveTask` uses `climb.Drift` over the recorded pinned and sealed
specs, with configured defaults, for both approval and journal compatibility.
Calibration-dependent differences are obsolete. Missing spec history is unknown.
In-place differences retain approval and epoch. Current seal, spec, plan,
journal phase, parent, candidate and epoch remain task evidence, so an existing
delivery cannot silently adopt a changed seal or journal. Fresh producer
authority and all owning-controller gates still apply.

`TestClimbAdmissionRequiresRecordedCompatibleApprovalAndJournalAcrossRestart`
checks both mason and reviewer admission after trace reopen: compatible
in-place history, unavailable approval/journal spec history, superseded
approval/journal calibration, and a mismatched approval epoch. Invalid history
creates no queued worker or model attempt; later explicit owner work executes
once through the common Runner and final-start callback.
`TestAmendmentRulingWithoutRecordedRequesterDefersWhileOwnerWorkRuns`
checks missing-origin deferral before and after reopen, including after later
owner input has executed. These controls complement the running-service
amendment journeys rather than deriving missing origins from current state.

The bounded investigation identifies a fixture construction defect and a
localized compatibility defect at the existing execution resolver. Neither
requires another provider, transport contract, retry allowance or owner policy.
The separate archive symptom retains its failure diagnostics and unresolved
cause; these amendment results do not establish an archive repair. Service
validation, independent review of the candidate and normal landing remain
required before dependent integration or discovery closure.

## Legacy recovery and historical queues

A legacy follow-up without structured decision evidence is obsolete before a
new continuation is enqueued. Its completed response, request, original cause,
session result and completion time remain authoritative history. A historical
continuation already present in the queue still reaches Runner admission and
settles as suppressed, with no response, claim, infrastructure attempt, advice,
model invocation or outcome relay. Reopening the trace and repeating
reconciliation preserve that settlement. A later explicit owner request retains
its own delivery and runs exactly once.

The checks-5 record
(`units/launch-path-admission/checks-5-output.txt`, revision 1, lines 4456–4473)
reports `TestLegacyWatchRecoveryCannotStartAnotherModel` failing at the
pre-enqueue recovery check with
`execution admission: legacy follow-up has no structured decision evidence`.
The exact quoted Dagger check reproduced that failure. The fixture required a
new continuation for an obsolete task before testing Runner admission. The
regression separates new recovery rejection from historical queue compatibility;
the historical queue is recorded directly through the trace fixture, without
giving the legacy task live authority.

A separate component reproduction,
`TestRecoveryAdmissionDoesNotAbortThreadRestart`, established a production
handling defect. Both its obsolete and unknown cases reached
`recoverThread -> recoverContinuations -> recoverManager -> recoverContinuation`
and returned an admission block. The unknown case reported
`continuation ancestry is unavailable`. Propagating these typed dispositions
through thread recovery aborts service startup in `Start`, before later valid
owner work can proceed. Manager and session recovery treat a typed admission
block as no new turn; other errors still propagate. The completed parent stays
unchanged and unknown authority remains available for reassessment without an
infrastructure retry. Direct producer calls retain their typed block, so this
handling grants neither task authority nor another retry.

Focused Dagger race evidence covers repeated trace reopen and recovery for both
dispositions, exact captured-parent preservation, durable historical suppression,
zero model/advice/relay calls for obsolete work, and exactly one later owner
execution. The valid interrupted-watch recovery control retains the same
logical delivery and its three-interruption bound. Startup recovery and
hard-pause preservation controls pass through their existing service seams.
The session control exercises missing ancestry through `recoverSession`,
preserves history across reopen and counts a later explicit owner start through
the final-start callback. These component checks complement the running-service
startup positive control; they do not replace the service check gate.

The lifecycle interrupted-ruling/archive-cleanup failure in checks-5 passed the
service's isolated rerun. Its failed-run evidence and the separate unresolved
archive diagnostics remain retained. No archive repair is established by the
legacy recovery evidence.

## Gate judgment freshness

The gate worker rereads the current gate, its decision, state and source revisions
before each provider invocation, including a provider retry. A missing gate or
changed state or sources suppresses the judgment. Unreadable authority defers
without a recorded fallback or binding result. Owner decisions and owner-only
gates retain their existing authority. Recorded results reconcile before a new
provider invocation.

Gate fixtures register complete immutable gate values before dispatch. The
concurrency provider identifies its slow request from that registered state;
the worker snapshot and the authoritative read therefore describe the same task.
`TestGateWorkerOneHangingGateDoesNotHoldUpAnother` exercises provider entry,
nonblocking coalesced wakes, a binding fast decision while the slow request is
pending, and the slow request's timeout fallback with no application. Its timeout
and success predicates match the production judgment contract.

`TestGateWorkerRefreshesStateAndSourcesBeforeProviderAndRetry` checks missing
gates, changed state, changed source revisions, unreadable gates and unreadable
state before an initial invocation and after a failed provider invocation.
Repeated worker restart cannot invoke or apply those judgments. Restored readable
authority resumes deferred work once; later current gates remain executable when
an earlier snapshot is stale. The judgment occurrence controls cover trace reopen,
recorded-result reuse and interruption accounting across changed request details.
These component controls complement the running-service interrupted-judgment
journey and the owner-only climb approval control.

## Interrupted workspace copies

A surviving turn view belongs to its original request, thread and claim.
`masons.RecoverView` adopts that view and settles the interrupted claim before
any decision to retry. Missing or obsolete task authority prevents another model
attempt; it does not prevent recovery of files already owned by that claim.

`TestJujutsuInterruptedCopyRecoversFromTurnView` records an explicit historical
request directly through the trace fixture. It carries no live task reference.
The unit's current phase makes that request obsolete; the drift has no recorded
resolution authority and remains unknown. Neither state authorizes a new session.
Historical setup is appropriate here because the scenario starts with files
already produced by an interrupted turn, without a current implementation or
drift-resolution task. Current producers use reservation and family admission.

Both journeys kill a real child after mirroring and before snapshot, retain the
checkpoint, reopen the trace, roll back the incomplete copy, and adopt the
surviving view through repeated recovery. They verify exact request and claim
preservation, original response attribution, unchanged prior history and reserved
deliveries, interrupted settlement and checkpoint cleanup. Another reopen and
completed-turn replay preserve that settlement without advice or a model call.
`TestTaskDeliveryRejectsCopiedTargetsAcrossRestart` checks changed agent,
thread and unit targets with both original and copied request IDs. Reservation
and enqueue reject them before and after reopen, leave the original reservation
unchanged and keep its request claimable exactly once. Separate reservation
controls reject unreserved IDs and retain distinct authorized descendants on
their original delivery; claim controls prevent foreign-token settlement.

## Validation boundary

The interruption conclusions come from the branches, their owning loop,
recovery helpers and retry adapter. The reservation repair preserves identity;
the separate question-4 engineering decision supplies the climb exhaustion
mapping. There is no outstanding owner policy decision in that mapping.
Pause, approval, amendment, budget and genuine clean-turn/review gates retain
their own authority.

Focused Dagger race checks cover producer IDs, generated and historical
reservations, concurrent competing bindings, captured-parent reconciliation,
continuation commit interruption and reserve-before-enqueue restart recovery.
Service fixtures cover obsolete candidate suppression without a response,
original delivery and interruption counts across trace reopen, dependency waits with unchanged request identity, post-placement
and post-preparation invalidation, and the climb attempt loop. Conflict coverage
changes the outstanding rebase during preparation while preserving the unit phase,
suppresses the stale request and admits the successor rebase. Legacy conversation
coverage defers captured parents before completion and refuses recovery after
conversation retirement before creating a request. The interruption
journeys exercise both existing discard outcomes and prior-best preservation,
and accept reports, verdicts and captured file effects at the threshold.
Auxiliary judgment checks refresh current authority before provider retries;
a deferred judgment retains its occurrence and actual interrupted-attempt count.
The service check and independent candidate review remain separate gates.

## Archive cleanup checkpoint evidence

The checks-8 captured failure is
`TestDesignProductionLifecycleInterruptedRulingAndRelay/manager-relay-member`
at the cleanup wait. The owner-ruling stage passed in that service run. Earlier
archive failures and their isolated passes remain evidence of an unresolved
intermittent failure. A cleanup timeout alone does not identify a failed
eligibility guard.

`newLifecycleDesignFixture` connects the cleanup gate's failure diagnostic to
live service repositories. The interrupted-ruling journey also captures a
failure at a later survivor boundary before stopping the service. Each fixture
captures at most once, with a five-second read limit and 256,000-byte
output bound. Reads record archive and runtime diagnostics, clock and engine
starts, activity, member and shared-host threads, request/task/delivery pins,
claims, attempts, responses, operation results and acknowledgments, questions,
original batch/ruling links, workflow states, retained bases and workspace
presence. Read errors remain diagnostic output; they do not replace the
original assertion. Diagnostics neither run cleanup nor reopen a member trace.
The shared host is acquired through the service's existing manager repository
handle and released after reading.

The bounded local investigation on 2026-12-02 used fake providers through
Dagger from the preserved view:

- The first diagnostic build failed because the runtime snapshot's second
  return value was treated as an error instead of diagnostics. Correcting that
  reader allowed the journey to execute.
- The exact quoted checks-8 check failed in 5m39s, at a different boundary:
  `owner-ruling-member` reached cleanup but timed out waiting for the survivor
  continuation at the retained boundary. `manager-relay-member` passed. The
  then-connected cleanup-only callback did not run at this later boundary;
  the check output truncated the existing workflow dump. That run does not
  establish the cause of either timeout.
- With failure capture also connected before journey teardown, the identical
  check passed both stages in 30.5s. There was no production behavior change.
- `dagger check --progress=report --env=flake
  --go-package=internal/lifecycle
  --go-test=TestDesignProductionLifecycleInterruptedRulingAndRelay` passed
  five iterations, ten stage outcomes, in 41.3s.
- The same selection with `--env=race` passed both stages in 59.3s.

These fourteen passing stage outcomes do not establish a repair. No failing
archive snapshot has been captured by the connected diagnostics. The missing
evidence is the failed live archive's Busy/Pending/acknowledgment and workspace
or dependency facts together with the interrupted relay and shared-host
settlements. Without it, the first incorrect authority or settlement decision
cannot be distinguished from a fixture ordering defect. A coordinated failing
run with this capture, or equivalent retained live-state evidence, is required
before choosing a behavioral correction. Cleanup guards, admission, retry
bounds, original timing, clock and journey assertions remain intact.

Dagger staticcheck passed, and the Dagger test runtime reported no gofmt
differences for the three diagnostic fixture files. These checks validate the
instrumentation; they do not supply the missing failing live-state snapshot.


## Final-read prompt fixture authority

The checks-9 failure is
`TestTheFinalReviewersPromptListsTheUnionOfTheMapsFlowsOnceEachInReadmeOrderAndTellsItToRunThemWithVerify`.
The exact focused Dagger check reproduced
`verify_measure_test.go:102: execution admission: requested final read moved on`
in 31.8 seconds. The factory retains the original output in
`units/launch-path-admission/checks-9-output.txt`, revision 1, lines 1953–1979.

The earliest incorrect construction is the prompt fixture's enqueue of review
3 without a requested review. Its delivery setup merges both units, assembles
the branch and seeds a historical report. It does not establish a requested
read. Updating the branch and assigning a review number supplies no workflow
authority. The request input also contains only Review and Commit; the family
resolver checks the report's governing pins. The observed rejection occurs at
the requested-review check, before the governing-input comparison. This
evidence establishes an invalid fixture, not a production rejection of an
authorized final read.

The prompt fixture uses the existing controller to assemble the two merged
units without seeding a completed report. After each caller's branch changes,
`FinalReviewer.Request` creates the outstanding operation and requested state.
The fixture decodes that operation, checks the report against all its governing
pins, and uses its review number and operation identity for enqueue. All three
`sweepPrompt` callers use this setup. Their original predicates remain intact:
the once-only flow union in README order, feature commit, verify instructions,
malformed-map and unlisted-flow diagnostics, unreadable-list note and
disabled-verification behavior. No production hook, gate or timing changes.

Focused service controls exercise the same requested-read producer and the
common Runner with a fake transport that invokes the final-start callback.
They count trace requests, actual starts and recorded reports:

| Authority at execution | Requested-read requests | New starts | Final reports | Durable settlement |
| --- | --- | --- | --- | --- |
| Current requested read | 1 | 1 | 1 | One completed response and one attempt; repeated enqueue and recovery keep the original delivery. |
| Report already committed | 1 | 0 | 1 | Suppressed without a response or attempt; the existing report remains. |
| Candidate changes inside transport preparation before final-start refresh | 1 | 0 | 0 | One suppressed preparation attempt, with admission recorded and no infrastructure failure class or retry. |
| Legacy final read whose original operation is unavailable | 1 separate historical request | 0 | 0 | Unknown, with no response, completion or attempt; the later valid read in the same thread can execute. |
| Unrequested review, stale charter pins or candidate changed before enqueue | 0 | 0 | 0 | Obsolete before reservation; no task delivery or turn is created. |

The first four rows are checked through two trace close/reopen cycles, rebuilt
Runner/port instances and repeated delivery recovery. The current-read case
also starts and stops the full service before reopening again. Its engine
records zero new sessions; the original request, reference, response, single
report and unknown historical turn survive. These are component and service
recovery controls with fake providers, not live model or publication tests.
The initial negative-fixture run rejected its member-name ThreadID as an
invalid queued turn. The fixture uses the recorded thread identity.

The identical exact failing check passed after correction in 46.3 seconds.
The three prompt cases and focused final-read, owner, unknown, delayed-start,
effect-first suppression and retry controls passed together in normal mode
(12 checks, 18 outcomes, 34.4 seconds) and race mode (12 checks, 18 outcomes,
46.5 seconds). The selected command is:

```sh
dagger check --progress=report \
  --go-package=internal/service --go-package=internal/delivery \
  --go-package=internal/thread \
  --go-test=TestTheFinalReviewersPromptListsTheUnionOfTheMapsFlowsOnceEachInReadmeOrderAndTellsItToRunThemWithVerify \
  --go-test=TestTheFinalReviewersPromptOfAProjectWithoutTheSettingHasNoSweep \
  --go-test=TestASweepWhoseLeverListCannotBeReadIsStillGivenWithANote \
  --go-test=TestFinalReadAdmissionKeepsUnknownHistoryQuietAndDeliversCurrentWorkOnceAcrossReopen \
  --go-test=TestFinalReadRejectsUnrequestedAndStaleInputBeforeEnqueue \
  --go-test=TestConfiguredConversationDispatcherRefreshesOwnerAuthority \
  --go-test=TestUnknownTurnAdmissionSurvivesServiceRecovery \
  --go-test=TestExecutionAuthorityInvalidatedAfterPlacementOrPreparationStartsNoSession \
  --go-test=TestTaskAdmissionObservesAuthorityBeforeReservationAndEnqueue \
  --go-test=TestSuppressedFinalReaderSettlesWithoutAReport \
  --go-test=TestAdmissionFinalStartDeferralConsumesNoInfrastructureRetry \
  --go-test=TestAdmissionUnknownDoesNotBlockLaterValidTurn
```

The race invocation adds `--env=race` to that command.
`dagger check --progress=report 'dag+check://?check=lint&staticcheck-project=.'`
passed in 1 minute 37 seconds. Dagger's test runtime ran `gofmt -d` on
`internal/service/verify_measure_test.go` and
`internal/service/final_task_admission_test.go` with no differences.

Checks-9 passed the interrupted-ruling lifecycle journey. That is
non-reproduction, not an archive-cleanup or survivor-continuation repair.
The archive checkpoint above retains both earlier timeout findings and the
unavailable/truncated failing-state evidence. This prompt-fixture checkpoint
does not repeat that investigation or settle either finding.


## Continuation producer ancestry and unavailable historical authority

`enqueueAuthorizedTask` resolves a continuation before constructing a root task.
`trace.Repository.TaskOrigin` follows completed response links and recorded
answered-question links to the original request. It checks project, workstream,
agent, thread, unit, delivery consistency and cycles. A captured response whose
turn is unfinished must reconcile before it can authorize a descendant.
Question links require the recorded asker, original request, ruling and answered
state; this lookup does not decide question eligibility or replace its owner.
The existing family resolver decides whether the original pinned task remains
outstanding.

Execution and drift producers record `ParentTurn` alongside the existing response
cause for new continuations. Missing or inconsistent parent evidence defers rather
than authorizing a root from current assignment or seal state. Historical requests
without this optional field resolve through their recorded links. Replay returns
the reserved request, including an older reservation that lacks the optional
parent metadata, without rewriting it. The shared reservation validates indirect
completed ancestry atomically for a distinct descendant on the same delivery.
Pinned IDs, generated IDs, cause, depth, task pins and first-writer authority retain
their existing contracts.

The same ancestry lookup precedes pinned execution admission, so an already
queued request with newly constructed pins cannot hide an unknown original.
The mason pass collects typed admission deferrals and reports them after
processing later units. It neither falls through to first-turn construction nor
abandons later authorized producers because an earlier recovery is unknown.
Effects and captured results still reconcile through the existing owning paths.

The finite reproduction on 2026-12-02 exercised the real interrupted mason pass:

```sh
dagger check --progress=report --go-package=internal/service \
  --go-test=TestInterruptedLegacyUnitProducerCannotReserveCurrentAssignment
```

The baseline failed in 30.6 seconds with
`legacy recovery producer acquired current authority: <nil>`. The completed
interrupted parent had no task reference. The first incorrect decision was the
producer helper falling through from that parent to `TaskForTurn` and reserving
current assignment evidence for a new root. This is a production authority defect,
separate from the final-review and amendment requester fixture findings.
The identical command passed after the ancestry correction in 30.5 seconds.
The final selection below retains that test and extends its assertions through
reconciliation, reopen, full service restart and later valid work.

Observed controls count additions relative to each fixture's existing history:

| Control | Reservations, queued requests, starts and effects |
| --- | --- |
| Unpinned interrupted unit | Zero new reservations, recovery requests, starts or attempts through repeated passes, reopen and service restart; a later current request adds one delivery, one request, one start and one response. |
| Unpinned interrupted drift and climb | Each real Follow/Mason producer adds zero reservations, requests or attempts through two reopen cycles; its later current task starts once and records one response. The original interruption count remains one. |
| Answered current task | Real Ask, AnswerQuestion and Deliver establish the task-less answer parent. Its execution continuation adds no delivery, keeps the original task and exact pins, and starts once. Three later simulated interruptions retain that delivery and count one, two and three through reopen. The four distinct descendants remain reserved once each. |
| Stale, missing-parent and unpinned answered origin | Zero new deliveries or reserved descendants. Old assignment pins stay obsolete; unavailable origin stays unknown. |
| Captured parent and inconsistent ancestry | A captured unfinished effect remains present. Captured, missing-parent, target and delivery mismatches add no request, reservation or attempt. Completing the captured parent permits one descendant start on its original delivery. |
| Cyclic historical ancestry | Zero new reservations, requests or attempts across repeated producer calls. |
| Previously queued conversion | An existing descendant with fresh pins and an unpinned original remains unknown with zero starts, attempts or response. A later authorized request in the same thread executes once. |
| Later authorized unit producer | Repeated full mason passes defer the unknown first unit, queue the second unit's recovery once on its original delivery, retain the deferred diagnostic, and permit exactly one later start and response. |

During fixture construction, checks rejected an invalid Scope field, a response
whose timestamp preceded its claim, an outbox event without a body and a drift
record without its numbered workflow state. These were corrected at their setup
sources. The existing above-bound climb fixture also needed its explicit parent
updated with its response cause. Its counts, outcomes, clock, restart sequence
and assertions remain intact. A later-producer fixture uses the actual
`MasonTurnID` required for producer lookup. A typed unknown admission error is an
expected recoverable result; the controls inspect its settlement and count no
infrastructure attempt.

The final focused fake-provider Dagger selection passed 29 checks and 46 outcomes
normally in 53.0 seconds and with `--env=race` in 1 minute 37 seconds:

```sh
dagger check --progress=report --go-package=internal/service --go-package=internal/trace --go-package=internal/thread \
  --go-test=TestInterruptedLegacyUnitProducerCannotReserveCurrentAssignment \
  --go-test=TestInterruptedLegacyDriftAndClimbProducersDeferAcrossReopen \
  --go-test=TestAnsweredExecutionContinuationRetainsOriginalTaskAndBounds \
  --go-test=TestExecutionProducerWaitsForCapturedEffectsAndRejectsUnavailableParents \
  --go-test=TestExecutionProducerDefersCyclicHistoricalAncestry \
  --go-test=TestQueuedExecutionCannotReplaceUnknownOriginalAuthority \
  --go-test=TestUnknownUnitRecoveryDoesNotBlockAnotherAuthorizedProducer \
  --go-test=TestExecutionRecoveryKeepsOriginalDeliveryAndInterruptionCount \
  --go-test=TestHistoricalHashedDeliveryQueuesItsDistinctRecovery \
  --go-test=TestExecutionAuthorityInvalidatedAfterPlacementOrPreparationStartsNoSession \
  --go-test=TestExecutionAdmissionSuppressesAnObsoleteCandidateWithoutAResponse \
  --go-test=TestLegacyExecutionWithoutPinsDefersWhileAuthorizedSuccessorRuns \
  --go-test=TestConflictAdmissionPinsTheOutstandingRebaseAfterPreparation \
  --go-test=TestClimbInterruptionsExhaustWithoutAnotherTurnAcrossRestart \
  --go-test=TestClimbAcceptedEffectsWinAtTheInterruptionThreshold \
  --go-test=TestConfiguredConversationDispatcherRefreshesOwnerAuthority \
  --go-test=TestAmendmentRulingWithoutRecordedRequesterDefersWhileOwnerWorkRuns \
  --go-test=TestFinalReadAdmissionKeepsUnknownHistoryQuietAndDeliversCurrentWorkOnceAcrossReopen \
  --go-test=TestTheFinalReviewersPromptListsTheUnionOfTheMapsFlowsOnceEachInReadmeOrderAndTellsItToRunThemWithVerify \
  --go-test=TestTaskDeliveryConcurrentReservationAndRestart \
  --go-test=TestTaskDeliveryPreservesProducerPinsAndRejectsRebinding \
  --go-test=TestTaskDeliveryGeneratedAndHistoricalReservationsKeepTheirRequest \
  --go-test=TestTaskDeliveryContinuationReconcilesCapturedParentBeforeReservation \
  --go-test=TestTaskDeliveryContinuationCommitInterruptionRecoversAncestry \
  --go-test=TestTaskDeliveryCompetingBindingsHaveOneWinner \
  --go-test=TestTaskDeliveryRejectsCopiedTargetsAcrossRestart \
  --go-test=TestAdmissionDeferralPreservesRetryBudgetAcrossRestart \
  --go-test=TestAdmissionFinalStartDeferralConsumesNoInfrastructureRetry \
  --go-test=TestAdmissionUnknownDoesNotBlockLaterValidTurn
```

The exact protected-fixture amendment/restart journey also passed in 56.6 seconds:

```sh
dagger check --progress=report --go-package=internal/service \
  --go-test=TestAnAmendmentThatAddsAProtectedFixtureMidClimbEndsTheOpenAttemptOnceRecalibratesAndSurvivesRestarts
```

Staticcheck passed in 48.1 seconds through the existing Dagger lint check.
Dagger's test runtime formatted the fourteen affected Go files with `gofmt`.
No host Go tests, live model sessions, publication or full service-gate rerun was
performed. Earlier local fixture failures and the passing narrower controls are
construction evidence; the final normal/race selection validates the complete
revision.

Both archive-cleanup and owner-survivor continuation timeouts remain unexplained.
The intermittent notification-test finding also remains unresolved. Earlier failed
and isolated-pass evidence and missing or truncated failed-state facts retain
their limits. This checkpoint did not rerun the archive investigation, change
cleanup eligibility, claim a timeout repair or close the identity discovery.
The full execution/reservation, amendment requester/approval, final-review prompt,
interruption-bound and connected diagnostic candidate remains preserved. Provider
service validation, independent review of the exact candidate, landing and
dependent workspace refresh remain required; shared-workgroup partial work and
separate notification ownership remain intact.


## Mason continuation deferral and later progress

The mason pass treats typed admission dispositions as a deferral of the affected
unit. It retains the diagnostic until the pass has processed later eligible
units. The unit remains in flight and counts toward its workstream's implementing
capacity, without consuming a model slot for an unqueued continuation. A unit
already counted in flight is counted once. Genuine errors return immediately.
The pass never falls through to first-turn construction after admission defers a
continuation.

This handling covers classification clarification, refused or missing reports,
interrupted recovery, requester rulings, bounce/send-back findings, report
collection reminders and initial-turn resume at their existing producer calls.
The owning producers retain their clean-turn, contest, recovery and effect
reconciliation decisions. Admission, task ancestry, delivery reservation and
final-start transport keep their existing contracts.

The finite pass-level reproduction on 2026-12-02 used the real Classify and
continueEnding producers, each ahead of a current unit with an interrupted turn:

```sh
dagger check --progress=report --go-package=internal/service \
  --go-test=TestUnknownMasonContinuationDoesNotBlockAnotherAuthorizedProducer
```

Before the pass correction, all four cases failed in a 39.2-second run with
`unknown continuation blocked later authorized producer: turns=1`. Admission
correctly returned Unknown before reservation for the unpinned original. The
earliest incorrect decision was the pass returning that diagnostic immediately,
before processing the later unit. Classify's receipt was already recorded; the
continuation and original parent were unchanged. The same pass repeated the
early exit for refused and missing reports. This is a production liveness defect,
separate from ancestry substitution or invalid requester/final-read fixtures.

With the correction, the exact command passed four outcomes in 37.9 seconds.
The controls cover claims_done, asked_in_prose, a refused report and a timed-out
turn without a report, all below the existing clean-turn bound. Each runs
repeated passes, reopens the trace twice, executes the later authorized recovery,
reconciles its accepted report, restarts the full service and runs further passes.

| Observation relative to setup | Deferred unit | Later authorized unit |
| --- | --- | --- |
| New logical deliveries | 0 | 0; original delivery reused |
| New continuation reservations | 0 | 1 distinct descendant |
| New requests and producer enqueues | 0 | 1 |
| New model starts | 0 | 1 |
| New attempts and infrastructure retries | 0 and 0 | 1 successful attempt and 0 retries |
| Accepted-report workflow effects | 0 | 1 transition caused by the recovery response |

The assertions preserve the deferred unit's complete original turn history,
response, tool-count evidence, completion, attribution and attempt records.
Classification receipt version and notice count remain one for each classified
case. The later descendant keeps its original delivery, task evidence, parent
and response cause, with a distinct producer request and turn identity. Reopen
and service restart add no duplicate starts or report effects.

Fixture construction first exposed a fake engine's string-valued start log and
a response timestamp preceding its claim. Those setup errors were corrected.
After later work could execute, an assertion incorrectly treated the presence
of a retry-decision record as retry consumption. The assertion checks the
decision's retry and failure values plus the actual attempt count. These setup
and assertion findings are distinct from the demonstrated pass-level failure.

The final focused fake-provider selection passed 34 checks and 55 outcomes
normally in 33.9 seconds and under the race detector in 58.9 seconds. It covers
the four continuation cases, interrupted-recovery progress, unknown/stale
ancestry, captured effects, historical and atomic reservation compatibility,
current owner/workflow and final-read positives, final-start deferral, retry
budgets, pause snapshots, dependency/entanglement ordering and clean-turn and
send-back bounds:

```sh
dagger check --progress=report \
  --go-package=internal/service --go-package=internal/trace \
  --go-package=internal/thread --go-package=internal/execution \
  --go-test=TestUnknownMasonContinuationDoesNotBlockAnotherAuthorizedProducer \
  --go-test=TestUnknownUnitRecoveryDoesNotBlockAnotherAuthorizedProducer \
  --go-test=TestInterruptedLegacyUnitProducerCannotReserveCurrentAssignment \
  --go-test=TestInterruptedLegacyDriftAndClimbProducersDeferAcrossReopen \
  --go-test=TestAnsweredExecutionContinuationRetainsOriginalTaskAndBounds \
  --go-test=TestExecutionProducerWaitsForCapturedEffectsAndRejectsUnavailableParents \
  --go-test=TestExecutionProducerDefersCyclicHistoricalAncestry \
  --go-test=TestQueuedExecutionCannotReplaceUnknownOriginalAuthority \
  --go-test=TestExecutionRecoveryKeepsOriginalDeliveryAndInterruptionCount \
  --go-test=TestHistoricalHashedDeliveryQueuesItsDistinctRecovery \
  --go-test=TestExecutionAuthorityInvalidatedAfterPlacementOrPreparationStartsNoSession \
  --go-test=TestExecutionAdmissionSuppressesAnObsoleteCandidateWithoutAResponse \
  --go-test=TestLegacyExecutionWithoutPinsDefersWhileAuthorizedSuccessorRuns \
  --go-test=TestClimbInterruptionsExhaustWithoutAnotherTurnAcrossRestart \
  --go-test=TestClimbAcceptedEffectsWinAtTheInterruptionThreshold \
  --go-test=TestConfiguredConversationDispatcherRefreshesOwnerAuthority \
  --go-test=TestAmendmentRulingWithoutRecordedRequesterDefersWhileOwnerWorkRuns \
  --go-test=TestFinalReadAdmissionKeepsUnknownHistoryQuietAndDeliversCurrentWorkOnceAcrossReopen \
  --go-test=TestTaskDeliveryConcurrentReservationAndRestart \
  --go-test=TestTaskDeliveryPreservesProducerPinsAndRejectsRebinding \
  --go-test=TestTaskDeliveryGeneratedAndHistoricalReservationsKeepTheirRequest \
  --go-test=TestTaskDeliveryContinuationReconcilesCapturedParentBeforeReservation \
  --go-test=TestTaskDeliveryContinuationCommitInterruptionRecoversAncestry \
  --go-test=TestTaskDeliveryCompetingBindingsHaveOneWinner \
  --go-test=TestAdmissionDeferralPreservesRetryBudgetAcrossRestart \
  --go-test=TestAdmissionFinalStartDeferralConsumesNoInfrastructureRetry \
  --go-test=TestAdmissionUnknownDoesNotBlockLaterValidTurn \
  --go-test=TestMasonAdmissionUsesOnePauseSnapshotForSlotsAndDecisions \
  --go-test=TestNextReadyFollowsTheDependencyOrder \
  --go-test=TestNextReadySkipsEntangledUnits \
  --go-test=TestStartOrderIsPriorityThenRoundRobin \
  --go-test=TestTheCleanTurnLimitSetsTheDefaultOfAnEndingWithoutAReport \
  --go-test=TestTheSendBackCountSetsTheDefaultOfAFailedCheckRun \
  --go-test=TestTheFinalReviewersPromptListsTheUnionOfTheMapsFlowsOnceEachInReadmeOrderAndTellsItToRunThemWithVerify
```

The race invocation uses the identical selection with `--env=race`.
Staticcheck passed in 34.8 seconds:

```sh
dagger check --progress=report 'dag+check://?check=lint&staticcheck-project=.'
```

Dagger formatted both affected Go files. No host Go tests, live providers,
publication, full gate rerun or archive investigation was performed. The only
supporting delta is the pass handling, the producer regression test and this
audit entry. All preceding execution/reservation, family/final-start, amendment
requester/approval, interruption-bound, final-read and diagnostic work remains
preserved.

Both archive-cleanup and owner-survivor continuation timeouts and intermittent
notification failures remain unresolved with their original failed, isolated-pass,
rerun-only, canceled, truncated and unavailable-state limitations. The three
checks-11 rerun-only tests establish no repair. The identity discovery remains
assigned. Shared-workgroup partial work and its approved restart, separate
notification ownership and all fresh service-validation, exact-candidate review,
normal landing and dependent-refresh prerequisites remain intact.

## Marker-reminder ancestry and report collection

A marker reminder names the completed report response as its cause and that
response's request turn as its parent. It retains the task reference, logical
delivery and historical evidence of that request, with its own reminder request
and turn IDs. The original parent mismatch check remains strict. A reminder
cannot recover missing authority from the current seal or assignment.

The finite report-hook reproduction uses a real feature-branch change, rebase
operation and conflicted unit workspace. The conflict-resolution root is
claimed, reopened and abandoned; the real mason pass produces its recovery.
A fake provider completes that authorized recovery with an accepted done report
while the actual workspace still carries markers. Report collection reaches
the marker producer through `finishReport`.

The earliest demonstrated divergence was in `remind`: copying the completed
recovery request retained its predecessor's parent turn while setting the cause
to the recovery's response. `TaskOrigin` correctly rejected that inconsistent
pair before reservation. The localized producer correction sets
`ParentTurn = done.Request.TurnID` alongside `Cause = done.Response.ID`.
The shared origin resolver, reservation and admission rules are unchanged.

The exact focused command failed before the correction in 37.1 seconds at the
first real reminder, with:

```text
execution admission: task continuation parent is unavailable or mismatched
```

```sh
dagger check --progress=report --go-package=internal/service \
  --go-test=TestMarkerRemindersFollowTheCompletedRecoveryOnItsOriginalDelivery
```

The complete regression's resolve and exhaust-and-reset cases passed that
selection in 42.7 seconds. Each uses repeated real mason passes, repository
reopen and a full service restart with the pending reminder held by an explicit
soft pause. The pause is cleared before the reminder executes. The restart
adds zero model starts. Completed responses, effects, attempts, task evidence
and attribution remain equal through reconciliation.

| Observed work after the conflicted resolution root | Resolve | Exhaust and owner reset |
| --- | --- | --- |
| Original-delivery descendant reservations and enqueued requests | 3: recovery and two reminders | 4: recovery and three reminders |
| Further logical deliveries | 0 | 1 recorded owner revision |
| Descendants of the owner revision | 0 | 1 reminder |
| Model starts and successful attempts | 3 | 6 |
| Infrastructure retries | 0 | 0 |
| Accepted resolved-report transitions | 1 | 1 |

The default marker allowance is three. At exhaustion, repeated passes leave the
unit contested without another request or start. The supported
`RecordContestedRuling` owner action records the reset at the last completed
turn. The owner revision and its reminder use that newly authorized task, and
the original delivery's evidence and bounded descendants remain intact.
Resolving the markers permits one report transition to checking.

Repeated proposed reminders with the copied predecessor still fail Unknown
before reservation. Correctly linked stale reminders after report acceptance
fail Obsolete without a request, start, retry or changed delivery. A cancelled
pass returns the genuine context error. The focused selection retains real
unknown legacy producers followed by valid work, captured-effect settlement,
historical/atomic reservations, scheduling and admission controls.

The regression's restart setup exposed two fixture issues after the production
failure was corrected: writing through a closed runtime store, and retaining
the stopped service's cached pause after clearing its persisted record. The
fixture opens the supported runtime store and supplies the cleared store to the
stopped service before routing the explicit owner reset. The closed-store run failed in 36.3 seconds with
`openat runtime.json: file already closed`. After opening the persisted store,
the resolve case passed in 1 minute 28 seconds. The added reset case exposed
the cached pause in a 31.4-second run, reported by the owner-ruling route as
`conflict: unit already has a ruling`. Supplying the reopened cleared store
allowed the complete two-case selection to pass in 42.7 seconds. These are
fixture-construction results, separate from the exact production red.

Neither setup
correction changes production pause policy or any existing journey predicate.

The nearby request-copy recovery producers in masons, reviewers and climb
already pair response causes with their completed request's parent turn.
Clarification and refused/missing-report producers construct the same pair.
No other production correction was demonstrated at this seam.

The final focused selection passed 32 checks and 51 outcomes normally in
38.6 seconds and under the race detector in 1 minute 36 seconds. Staticcheck
passed in 41.8 seconds. The normal selection is:

```sh
dagger check --progress=report \
  --go-package=internal/service \
  --go-package=internal/trace \
  --go-package=internal/thread \
  --go-package=internal/execution \
  --go-package=internal/executionjourney \
  --go-test=TestMarkerRemindersFollowTheCompletedRecoveryOnItsOriginalDelivery \
  --go-test=TestUnknownMasonContinuationDoesNotBlockAnotherAuthorizedProducer \
  --go-test=TestUnknownUnitRecoveryDoesNotBlockAnotherAuthorizedProducer \
  --go-test=TestInterruptedLegacyUnitProducerCannotReserveCurrentAssignment \
  --go-test=TestInterruptedLegacyDriftAndClimbProducersDeferAcrossReopen \
  --go-test=TestAnsweredExecutionContinuationRetainsOriginalTaskAndBounds \
  --go-test=TestExecutionProducerWaitsForCapturedEffectsAndRejectsUnavailableParents \
  --go-test=TestExecutionProducerDefersCyclicHistoricalAncestry \
  --go-test=TestExecutionRecoveryKeepsOriginalDeliveryAndInterruptionCount \
  --go-test=TestHistoricalHashedDeliveryQueuesItsDistinctRecovery \
  --go-test=TestExecutionAdmissionSuppressesAnObsoleteCandidateWithoutAResponse \
  --go-test=TestConflictAdmissionPinsTheOutstandingRebaseAfterPreparation \
  --go-test=TestRebaseConflictGoesToTheMasonAndNeverToTheReviewer \
  --go-test=TestRebaseConflictRemindersAreBoundedByCleanTurns \
  --go-test=TestConcurrentRebaseWaitsForItsResolutionBeforeRemindingTheMason \
  --go-test=TestTaskDeliveryConcurrentReservationAndRestart \
  --go-test=TestTaskDeliveryPreservesProducerPinsAndRejectsRebinding \
  --go-test=TestTaskDeliveryGeneratedAndHistoricalReservationsKeepTheirRequest \
  --go-test=TestTaskDeliveryContinuationReconcilesCapturedParentBeforeReservation \
  --go-test=TestTaskDeliveryContinuationCommitInterruptionRecoversAncestry \
  --go-test=TestTaskDeliveryCompetingBindingsHaveOneWinner \
  --go-test=TestAdmissionDeferralPreservesRetryBudgetAcrossRestart \
  --go-test=TestAdmissionFinalStartDeferralConsumesNoInfrastructureRetry \
  --go-test=TestAdmissionUnknownDoesNotBlockLaterValidTurn \
  --go-test=TestMasonAdmissionUsesOnePauseSnapshotForSlotsAndDecisions \
  --go-test=TestNextReadyFollowsTheDependencyOrder \
  --go-test=TestNextReadySkipsEntangledUnits \
  --go-test=TestTheCleanTurnLimitSetsTheDefaultOfAnEndingWithoutAReport \
  --go-test=TestClimbInterruptionsExhaustWithoutAnotherTurnAcrossRestart \
  --go-test=TestClimbAcceptedEffectsWinAtTheInterruptionThreshold \
  --go-test=TestAcceptedOwnerRequestUsesWorkflowAdmissionGate \
  --go-test=TestFinalReadAdmissionKeepsUnknownHistoryQuietAndDeliversCurrentWorkOnceAcrossReopen
```

The race invocation uses the identical selection with `--env=race`.
Staticcheck used:

```sh
dagger check --progress=report 'dag+check://?check=lint&staticcheck-project=.'
```

Dagger formatted the affected Go sources. No host tests, live providers,
publication, full gate rerun or archive investigation was performed.

The full preserved execution/reservation candidate remains present. Both
archive-cleanup and owner-survivor continuation timeouts, all intermittent
notification failures, checks-12's initial flake, original failed and
isolated-pass evidence, rerun-only passes, and canceled/truncated/unavailable
state limitations remain unresolved. These checks establish no repair of those
findings. The identity discovery stays assigned. Shared-workgroup partial work
and its approved restart, separate notification ownership and provider
validation, independent exact-candidate review, normal landing and dependent
service refresh remain required.
