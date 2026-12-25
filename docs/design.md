# Osmia design

A personal software factory for feature work on repositories you own or contribute to. You hand it a feature. It plans the work, builds and reviews it and gives you one branch and one pull request under your name. It asks you when a decision is yours and otherwise leaves you alone.

This document is the source of truth for current product behaviour. An issue describes an outcome and never overrides it. [Osmia v3](osmia-v3.md) describes the workgroup's engineering model and authority boundaries.

## 1. The spine

Every workstream follows one path.

```
design -> handed -> sketched -> in-shed -> ratified -> building -> assembled -> delivered -> gone
```

1. **Design.** You talk a feature through with the designer in a design session. The session produces a brief and a list of projects. The designer starts with the session's project and can open any other registered project to read its code at its upstream base. It may name a project in the brief only after opening it, so which projects the work touches is settled from the code. It is told every registered project's upstream, repository host, CI setting and fork, open or not, and what is known of the running factory (section 6.1). A project that cannot be read is reported as unread, and the designer says so. You start the brief at once, or queue it to start later (section 1.2).
2. **Hand-in.** Start turns the brief into a workgroup with one workstream per project, whether you start a session's brief or a design from the queue. A file, an issue link or a paragraph can be handed in directly without a session. Work a design session starts for one project is built straight from its brief, and skips steps 3 to 5 (section 1.1).
3. **Sketch.** The architect drafts a spec (what must be true, as numbered criteria) and a plan (units of work with acceptance, dependencies and footprints).
4. **Shed.** The committee argues against the spec and plan. The architect answers. Rounds are capped. When debate ends, the manager recommends ratification, a redraft or another round.
5. **Ratify.** You approve the intent. The service records the seal and creates the feature branch.
6. **Build.** Builders work in dependency order and in parallel where footprints allow. Each builder runs targeted checks and reports verification. Planned units go straight to landing. Direct work gets its sole review before landing.
7. **Assemble.** The service rebases the branch, signs it, pushes it and opens a draft pull request. For planned work, one reviewer reads the whole branch against the spec.
8. **Deliver.** You mark the pull request ready. The workstream stays live while the pull request is open so it can take review feedback, check failures and upstream drift.
9. **Gone.** When the pull request merges or closes, or you abandon the work, the workstream is deleted (section 8).

Everything else in this document exists to keep work moving along that path or to make its results trustworthy. A feature that does neither does not belong in the factory.

### 1.1 Proportion

The whole path is for work that is large: several components, or several projects. Most work is not, and giving it the whole path costs hours of planning and many reviews for a change one session could make. These rules keep the cost of a piece of work in proportion to its size.

- **Work is built straight from its brief when the brief is already a spec.** A design session's brief is one: the designer read the code, the owner settled the open questions, and what is wanted is written as numbered behaviours. So work a design session starts for one project goes from the brief to building: the brief is the spec and one unit does all of it. Its reviewer writes the pull request text and gives the only independent review. The owner may approve the candidate even without a verdict. An architect and a committee would go over what the owner has already decided. A brief handed in without a session has had none of that, so an architect drafts a spec and a plan from it and the owner ratifies them: it is the first time anyone turns the request into something that can be checked. Either default can be turned: the designer or the owner asks for a plan when one builder could not hold the work in one session, and a hand-in can ask to be built directly. Work in several projects is always planned. A revision that changes a direct workstream's plan makes it a planned one from then on.
- **Planned work gets one review of the assembled branch.** Each builder may review their own edits while implementing. Self-review is optional and consumes no review or send-back allowance.
- **Direct work has a review limit.** The default is two reviews, one full review and a follow-up. A satisfactory verdict lets the candidate land. At the limit it lands even with findings. The owner can also approve it over findings before the limit. Both routes leave those findings open on the delivery decision.
- **Each workstream has its own dollar and run-hour limits.** Configuration supplies separate defaults for planned and direct work. Cost includes planning. When building starts, the workstream keeps any limits you set or removed and takes the defaults for the rest. Run hours start then. Each session and operation counts in full even when several run at once. Waiting for a slot, an answer or a pull request's checks costs no hours. The shed and ratify cards show the effective limits for the remaining workstreams, listing each project when limits differ. Reaching either limit holds the work and opens a decision only the owner answers. You can raise, pause or abandon there.
- **Keeping on working needs work to do.** A workstream whose plan is all built cannot go back to building because it would immediately publish the same branch again. After a final review or direct approval the choices are to deliver, revise the plan to add work, or republish the branch (`review`). Republishing reuses the approval for direct work and starts another final review for planned work. Revising and republishing require an explanation, so Jev can choose neither. After two rounds the decision is the owner's alone. Every delivery round counts toward this limit, including a repeated direct approval or an approval without a verdict. A plan revision carries those rounds forward.
- **A debate cuts and sharpens a draft and does not enlarge it.** The service refuses an architect's reply to the committee that has more numbered criteria, more units or more acceptance items than the draft the committee read. Something the work needs that the brief did not ask for is said in the reply, for the owner to ask for.

### 1.2 The queue

The factory holds one queue of designs waiting to start, across every project. A design enters it in two ways:

- you queue a design session's brief at the revision you read, with a plan choice, and it enters `ready`; the session leaves the open sessions, and its conversation is kept with the item as the design transcript its workgroup gets when it starts;
- the service accepts a design proposed from outside or by an initiative, and it enters `proposed`. A proposal is a one-line title, a Markdown brief, the projects it touches with the primary project first, and optionally a kind and a plan choice. Without a plan choice it is planned, like any brief that did not come out of a design session. Its title is kept without surrounding spaces.

A queued item holds its brief, title, projects, kind and plan choice. Its brief does not change while it waits: a redesign is how it changes. The queue admits only what a hand-in accepts: a brief that is not blank, a kind and projects that pass the hand-in's rules, and a choice of no plan only for work the hand-in builds straight from its brief: work in one project, whose kind has a direct form for that brief. Work in several projects always requires a plan. A proposal can therefore be marked ready, and a ready item started with the plan choice it holds, while its projects stay registered. Each new item joins the back of the queue, and the front has first priority. The order is stored with the rest of the factory's state.

You work the queue from its view on the page or through the service's API:

- **Mark ready.** A proposal becomes `ready` and keeps its place.
- **Move.** Any item goes to any place, and the others keep their order. A move names its place by the items on either side of it, or by the one item beside it at the front or the back. If the queue changed so that those items are no longer next to each other in that order, the move is refused and the order stays as it is. A move answers with the order its own change committed.
- **Start.** You name the brief revision you read, and a `ready` item starts whatever its place, with the plan choice it was queued with. It leaves the queue and its brief is handed in once, as starting a session does. A start always makes a workgroup of its own, whose identifier comes from the design and never from a hand-in key, so no hand-in takes its place; starting it again is refused, and the refusal carries that workgroup's identifier, so a start retried after a lost answer learns the workgroup it made. An item queued from a session gives its workgroup the design transcript kept when it was queued, the same text an immediate start of the session gives, so a start reads no conversation. The service writes that transcript; a document write to a design's transcript is refused. A proposal has no transcript, and does not start until you mark it ready.
- **Delete.** You can discard a proposed or ready item, or an open design session. The page confirms deletion of the named design, brief and conversation. The service checks the state shown when you chose delete in the same transaction as the move. A start that wins the race keeps its transcript and workgroup.
- **Redesign.** Either kind of item goes back into design. A new design session opens with an empty conversation, the item's title, projects, kind and plan choice, and the queued brief as its revision 1, and the item leaves the queue. The item is deleted in the same change: its history, its conversation, the designer's stored replies and its kept transcript can no longer be read once the redesign commits. The designer runs only when you write. Its first turn is given revision 1, is told that it came from the queue and that the empty conversation is expected, and takes that brief and its settled decisions as the starting point for the change you ask for. It runs only with every project the session lists open in its view: while one cannot be read, the turn is retried and then becomes stuck, as any turn does.

Each action checks the item's state in its own transaction, so of two actions on one item that coincide, such as two starts or a start and a redesign, one takes effect and the other is refused.

The service also starts `ready` items by itself, front first, while fewer workgroups are active than a configured minimum. When the first `ready` item cannot start, nothing behind it starts by itself and you get a decision that says why (section 7.5).

The sidebar shows a yellow check and the title “pull request open” when a workgroup has at least one remaining member and all remaining members are delivered. The group no longer counts toward the minimum. A decision waiting on you takes precedence over the check.

### 1.3 Initiatives

An initiative advocates for one concern in one registered project. On the Initiatives page or through `/v1/initiatives` you can create, list, change and delete initiatives. Give each a one-line name unique in its project, a concern in words, an interval from `1h` to `720h` (30 days) and any selection of the inputs below, including none.

The first activation is due immediately. Each later one is due one interval after the last start. The scheduler queues at most one activation per initiative and runs at most one at a time per project. A paused factory starts none. On resume each overdue initiative runs once, however many intervals passed. The schedule is its only budget. Each activation takes a session slot like any other turn.

The `advocate` runs an `initiative` turn with a read-only view of the project's code at its upstream base commit, the project's upstream, repository host, CI setting and fork, the charter, the initiative, its previous start time and what is known of the running factory (section 6.1). It has project memory tools when Hearsay is configured. The service offers one tool for each selected input:

- `telemetry`: error counts and messages, latency percentiles and sample spans with attributes, for a chosen window and only for the project's mapped services in ClickHouse;
- `issues`: search the upstream repository's issues by text and state, and read issues with their comments;
- `reviews`: read feedback on recently updated upstream pull requests or merge requests. On GitHub this is reviews and file comments. On GitLab it is the comments in merge request discussions, without system notes, and each person's current verdict from approvals and reviewer states;
- `flakes`: read the project's flaky check runs since a chosen time, including the check selection and stored failure evidence (up to 4 KiB per new flake). Older records may contain both attempts in full. A proposal that cites a flake includes its output as stored.

Issues and reviews are read only from the project's own repository host. Credentials stay in the service. If a read is unavailable the service gives the advocate the reason, records it in the feed and lets the turn continue. It reports known gaps at the start.

Before drafting, the advocate must list existing work and read the project's suggestion memory. The list covers queued designs and live workgroups naming the project in any position, with their status, queue position where applicable, proposing initiative and readable brief. Each workgroup keeps its original project list and shared brief until the last member finishes. Its states describe the remaining work. If work covers the case, the advocate stays quiet.

Suggestion memory keeps each proposal's initiative, title, design, submitted brief and time. It records when a design becomes ready, is redesigned or discarded, or starts as a workgroup. It follows a redesign into the replacement session and follows the initiative project's workstream through merge, closure or abandonment. The record survives deletion of the design, work, feed or initiative and a restart.

The service refuses a proposal until both reads have happened. It requires a project goal and support. Every citation must identify an observation the activation received, the charter or a file in the project view. The advocate checks each claim against the evidence and goals, and revises or withholds unsupported claims. The service explains a refusal so the advocate can revise or stay quiet.

A repeat names the earlier suggestion. The service refuses a repeat still queued, in design or in work. After discard, abandonment or closure without merge, the advocate must state what changed and raise the case only if new evidence or a change of goals materially changes it. After a merge it must also say what shows the fix was running and use observations from after it took effect. The service requires at least one observation wholly after the merge. It checks when the span, check, issue opening, comment or review occurred, or when the aggregate window began. A later read or update does not count. Neither does an observation without a recorded time: GitLab dates an approval but no other verdict, so an undated verdict is never evidence from after a merge.

The service writes the brief from the title, initiative, problem or opportunity, full supporting observations, proposed work, why now and project goal, with any links and what to monitor. A repeat includes the earlier suggestion, its outcome and what changed. The design joins the back of the ordinary queue as `proposed` for this project alone, with the default kind and plan choice. No activation can submit a second proposal, even on retry.

Each activation ends once: `proposed` with its design, `nothing-actionable`, `overlap` naming covering work, `repeat-suppressed` naming the suggestion, `insufficient-evidence` or `failed`. A session ending without an outcome or a turn exhausting its retries fails without opening a decision. The next activation remains on schedule.

The activity feed groups the latest 500 events by activation, even when its start has aged out. It shows times, inputs checked and what they returned, unavailable inputs, failed attempts, findings and the outcome with its design or quiet reason. For each project memory read, the feed records the tool name and the size of the reply in bytes or why the read was unavailable. It never includes Hearsay's reply or credential. Deleting an initiative stops its turns and removes its feed. Its designs stay in the queue.

## 2. Principles

1. **No factory state in the target repository.** The repository sees a feature branch and a pull request. Factory state lives under the Osmia root.
2. **Work is handed, not mined.** An initiative you schedule may propose a design to the queue. It cannot hand in or start work. Only you mark a proposal ready (sections 1.2 and 1.3).
3. **The owner talks to one role.** The manager faces you. No other agent addresses you.
4. **The outer machine is Go.** States, transitions, readiness, capacity and landing order are code. Models work inside turns. Nothing on the scheduling path waits on a model.
5. **The service owns project history and delivery credentials.** It alone commits, rebases, signs and pushes project work. Agents use Git only in disposable repositories the service prepares.
6. **Each question has one answer in the code.** What state a subject is in, whether it may run, who must decide and which moves are legal are each computed in one place (section 4).
7. **The hot path reads current state only.** History is written for people and for telemetry. No scheduling, readiness or inbox read depends on it (section 8).
8. **The service owns protocol and skills own method.** A turn's built-in prompt says what the turn is, which tools it has and how it ends. How to plan, write, review or test comes from skills (section 6).
9. **Optional parts plug in at named points.** The core never names a kind, an integration or a memory provider (sections 9 and 10).
10. **Finished work leaves nothing behind.** A terminal workstream is deleted. What states the project's intent is published to Hearsay when it is decided, not when the work ends (sections 8.4 and 10).

## 3. Vocabulary

| Term | Meaning |
|---|---|
| project | One repository with its charter and settings. |
| workgroup | One feature request across one or more projects, with one member workstream per project, one manager and one architect. A single-project request is a workgroup with one member. |
| workstream | One project's share of a workgroup: a spec slice, a plan, units, one feature branch and one pull request. |
| brief | The handoff from a design session, or the handed document. |
| queue | The one factory-wide order of designs waiting to start, each `proposed` or `ready` (section 1.2). |
| spec | What must be true when the work is done, with numbered criteria. |
| plan | Units of work that realise the spec. The factory may revise it. |
| unit | One whole component of the work: a part of the system with one job, reached through a boundary of its own, that a maintainer would point to as one thing. It has a task with acceptance, the criteria it serves, the units it depends on and a footprint. One builder builds it and it lands as one commit. A unit is never a layer or a step of a component, and a plan has no target size or number of units. Where it is unclear whether something is one component or two, it is one unit. |
| footprint | The code a unit expects to touch. Overlapping footprints do not build at once. A footprint never limits what a builder may change. |
| seal | The upstream commit and spec revision recorded at ratification. |
| charter | Your standing guidance for a project. |
| subject | Anything with a state: a workgroup, a workstream, a unit, a revision, an operation. |
| decision | A durable record that a subject is blocked until someone answers (section 4.2). |
| turn | One agent session run for one purpose. Each turn has a turn type (section 6). |
| operation | A side effect the service carries out and reconciles: a landing, a rebase, a push. |
| kind | The code that runs a workstream's building state (section 9). |

Roles: **owner** (you), **advocate**, **designer**, **manager**, **architect**, **committee**, **builder**, **reviewer** and **integrator**. The integrator is mostly code and holds a session only to resolve conflicts.

## 4. The state core

The state core is Go with no I/O of its own. It is the only code that changes a subject's state. The [transition table](transitions.md) lists every state, move and decision.

### 4.1 One transition table

Every state of every subject and every legal move between states is a row in one table. A row names the source state, the target state, who may ask for the move, what must hold for it to be legal and what happens on entry.

There is one way to change state:

```
transition(subject, target, actor, note)
```

Service code, the manager, Jev and the owner all call it. Legality is checked there and nowhere else, against current state at the moment of the move. A refused move returns the row's reason and changes nothing.

The table is checked when the service builds. Every non-terminal state has at least one exit that the manager may take and at least one that the owner may take. A state without those exits fails the build. This is what guarantees the manager can always move stuck work: its tool is `transition`, and the set of legal targets comes from the table rather than from a list of special-purpose tools.

Owner-reserved moves are marked in the table: ratifying intent, changing ratified intent, marking a pull request ready and abandoning work. The manager cannot take them. It can ask for them, which opens a decision.

### 4.2 One decision record

When a subject cannot continue without an answer, the service writes one decision in the same transaction that blocks the subject. A decision holds the subject, the question, the options, who may answer and the answer once given.

- A subject is blocked on a decision exactly when an open decision names it. There is no other representation of "waiting on someone".
- The inbox is a query over open decisions whose answerer is the owner. A blocked subject without a card cannot occur, because both are the same row.
- Answering a decision is a transition. Otherwise a decision is voided when its subject moves, unless its kind survives the move, or withdrawn when the cause it names is gone while its subject stays where it is: a stall whose subject meets its conditions again (section 4.5), or a `queue-blocked` design that can start again (section 7.5). Owner questions (`owner-question`) and exhausted budgets (`budget`) survive a move, because what they ask about does not end when the subject moves. A `queue-blocked` decision needs no answer: it is voided when the design starts, by hand or by refill, or is redesigned, and withdrawn when its start no longer fails.

Questions from agents, ratification, exhausted budgets, revisions that change intent, delivery approval, missing check results, a queued design that cannot start, a kind's own approvals and stalls all use this one record.

### 4.3 One readiness check

A turn or operation may start when one function says so. It reads the subject's state, its open decisions, its dependencies, pause, capacity and budget. The scheduler calls it when it picks work and again immediately before a session starts, so work that became obsolete while queued is dropped. No other layer re-derives whether work may run.

### 4.4 Deciders

Each decision lists its answerers in order.

1. **Jev.** For a decision with fixed options, the service asks Jev once with the same content the card shows. A pick at or above the threshold is recorded as the answer with Jev as its actor. Jev never writes text and never sees code.
2. **The manager.** Coordinates resources and handles stuck units, escalated questions and committee objections. Builders may direct blocking technical questions to the architect first.
3. **The owner.** For owner-reserved decisions, and for anything the manager escalates.

Owner-reserved decisions go to Jev first, at a separate owner threshold, when the project allows it. Marking a pull request ready, or landing on a project with `delivery = "jev"`, works this way. Ratification and delivery then go straight to the owner. The `intent-revision` decision, a revision that changes the spec or the charter, also visits the manager, after Jev and before the owner, so that the owner decides it from the manager's summary. The manager can only pass it with a summary and cannot move the revision while the decision is open. Jev can approve or request a redraft without a note, but cannot reject a spec or charter revision. A revision Jev sends back returns to the manager for an owner decision if it still changes the spec or charter. A draft changing only implementation plans applies without a decision.

A decision about documents (`shed-outcome`, `ratify` and `intent-revision`) reaches the owner with the manager's summary as its recommendation: what is being asked, what would change in plain terms, and what the manager recommends and why. The manager writes it when it passes the decision, and on `shed-outcome` when it recommends ratification, which carries it to `ratify`, a decision the manager does not see. That answer is the only way a summary reaches `ratify`: when the owner picks Recommend ratification on a `shed-outcome` the manager passed, `ratify` carries the owner's words, if any, and not the manager's summary of the pass. The card leads with the summary and folds beneath it what the agents wrote to each other: a revision's reason, the architect's account and the committee's objections, or on `ratify` the standing objections and the architect's reply. An `intent-revision` card opens with what departs from the brief, taken from the revision's record and not from a model: each spec change that rests on neither the brief nor the owner, and each objection on the brief's grounds. A `ratify` card shows what ratifying spends beside the summary. A document decision the manager did not pass within `stall_after` reaches the owner without a summary, and its card says so and shows the detail open.

Without a Jev key every decision goes to the manager or the owner. Jev is never on the scheduling path: a decision waits in its own state while Jev is asked, and a timeout moves it to the next answerer.

### 4.5 One stuck policy

At every moment a non-terminal subject is in exactly one of these conditions:

- it has a turn or operation running or ready to run;
- it waits on a dependency that is itself live: a workstream on its units, a unit on the units it depends on, and a member of a workgroup on a sibling that has not reached the point where the workgroup moves together (drafted, debated or sealed);
- it waits on an external event with a deadline, such as a pull request poll or a provider limit reset;
- it has an open decision.

A pull request watcher counts as progress only after delivery, when merge or closure is the event the workstream awaits. Before delivery it cannot resolve a finding. If a corrective revision is rejected or withdrawn and nothing else can move the assembled workstream, the manager gets the stall with the outstanding review and rejected proposals in view. Creating a live dependency withdraws the stall in the same transaction.

A subject in none of them is stalled. The service detects this from state alone and opens a decision for the manager. A manager decision left unanswered for `stall_after` moves to the owner.

A dependency never excuses the thing depended on. A member that waits for a sibling is not stalled, and the sibling is judged by itself: if nothing moves it, the stalled decision opens on the sibling.

A stalled decision is withdrawn when its subject meets one of the conditions again, so a recovery question never stands beside the work or the decision that replaced it.

A workgroup's members are ratified together. A member the owner ratified alone stays ratified: ratifying, redrafting or debating the workgroup afterwards applies to the members still in planning.

Failures feed the same policy. A turn has a retry budget. A unit has a send-back budget. A workstream has a budget of hours and of money. Exhausting any of them opens a decision, except for an initiative turn: its failure blocks no work (section 1.3). This policy is the only mechanism that handles stuck work.

## 5. Workflow details

### 5.1 Units

An acceptance item states what must be true of the finished work, and the builder chooses how to prove it. The service refuses a plan whose acceptance item is written as a test. A spec is enforced to the letter, so the architect writes each requirement only as strongly as the brief needs, and a builder or a reviewer who finds that an item costs more than it protects, or asks for something a written rule forbids, asks whether it is wanted instead of meeting it.

A builder works alone, so the plan's boundaries decide whether the result is one coherent build. Each unit builds everything that exists only for its component: code, tests, wiring and the package's own documentation. Every package, file and type a plan adds is created by exactly one unit. Each builder sees the plan's other units to know what belongs to someone else.

```
planned work    planned -> ready -> implementing -> approved -> merged
direct work     planned -> ready -> implementing -> reviewing -> approved -> merged
```

- **Implementing.** Osmia replays the unit onto the feature head. The builder gets a writable disposable repository, the replay base and any conflict paths with the resolutions already in the files. The builder chooses and runs targeted checks following the project's instructions. Before `done` the builder may review the cumulative edits against the task and acceptance, decide what to fix, fix it and review again. The summary reports verification per acceptance item, including checks, results, gaps and reasons for failures. Any nonempty summary suffices, even without passing checks or self-review. Osmia records the candidate.
- **Reviewing.** Only direct work goes here. The reviewer compares the recorded base and candidate, reads the task, acceptance and any builder report for that candidate, records a verdict and writes the pull request text. If the builder left edits without a report, the reviewer sees that gap. Findings can send the unit back. A follow-up checks earlier findings and reads the changes since the previous candidate. If the base moved, the reviewer uses the full current comparison. The service refuses new findings outside the changed paths. Notes stay on the unit.
- **Approved.** The candidate is ready for landing. Planned units enter this state directly from implementation. On direct work a satisfactory verdict, the review limit or owner approval allows landing. A landing conflict returns either kind of work to its builder with the paths. The next candidate follows the same route.
- **Merged.** The service squashes the unit onto the feature branch with the unit title as the commit subject. The mapping to numbered criteria stays in the records used for review and revision.

The manager can ready a unit whose dependencies merged, return a ready unit to planned, send a started unit back to implementing, request review of a direct candidate or retry an approved landing. These moves wait for any running landing to finish. The owner can also approve a recorded candidate in place of a verdict.

At startup a unit in `checking` goes to landing for planned work or to review for direct work. A planned unit in `reviewing` goes to landing. These moves cancel pending and interrupted work on the unit and discard its unfinished results. Completed evidence remains on record.

Send-backs count against the unit's budget (section 4.5). A unit that runs out of them is the manager's decision. A unit the manager sends back from that decision gets one more round, and its next send-back is the owner's: every option of that decision is the owner's, and the manager passes it up with a recommendation. A unit the owner sends back has its budget again. The manager judges a stuck unit by the brief: a finding that is true and outside what the brief asked for does not send the unit back. A blocking question ends the turn and opens a decision. Engineering questions can go to the architect, who can answer or pass to the manager. Other questions go to the manager.

### 5.2 Revisions

A revision changes the workgroup's approved obligations or its implementation plans. A single revision can cover several workstreams. It records the versions it replaces and applies the documents and unit changes together or not at all. A further request on a covered member goes to the existing revision. Owner amendments supersede a pending decision. A late answer cannot approve the replacement.

Builders choose local methods. The architect can replace a shared technical approach in `engineering.md` without changing approved obligations. Changing the approach alone does not require a spec revision.

- A validated draft that changes only plans applies directly. The architect can initiate it during a consultation. No manager or owner approval is required.
- A revision that changes the spec is an owner decision. The manager passes it to the owner with a summary (section 4.4).
- You can send a proposed revision back to the architect for a redraft, optionally with a note, instead of approving or rejecting it. For a spec or charter revision, Jev can also request a redraft at the owner threshold. The architect is given the proposed draft, its account and the committee's standing objections, and answers each objection. Nothing is applied. The redraft is debated again when it changes a spec or the charter and debate is on, and a new decision shows only the objections to the new draft.
- The architect drafting a revision and the committee debating it are given the workgroup's brief, whose intent stands unless the owner changes it. The architect is told who opened the revision. An architect's or manager's recommendation is not an owner instruction.
- A revision of intent is judged against the original brief, the source of the revision request, the architect's account, any committee objections and the latest upstream conflict resolution notes when available. A conflict can require work outside a footprint or a change to the written spec to preserve the requested outcome. Neither a footprint nor an upstream change authorizes losing a requirement. Jev defers unresolved choices of intent.
- A revision is named "Revision of" its workstream's name until its first draft. A draft carries a title, one line of at most 120 characters that says what it changes, which names the revision and its decision from then on. A draft that changes the spec lists each spec change with what it rests on: an item of the brief, something the owner said, or neither. A change that rests on neither is a departure, and the account the committee, the manager and the owner read names it so. The service refuses a spec-changing draft without the list and checks no more of it: the committee compares the approved and proposed spec and objects to a change the list leaves out.
- A committee member may mark an objection to a revision as one on the brief's grounds: a spec change contradicts the brief or goes beyond it, citing the brief. The revision keeps the mark, and the owner's card lists each such objection among the departures.
- An applied revision adds, changes or removes units. A unit the revised plan drops is removed, with its open decisions, unless it is approved or merged: its work is already landing or landed. A started unit the plan keeps is left with its task and its work.
- A builder whose turn ends with a conflict unresolved is given the same conflict on its next turn.

A revision changes one workstream's documents, or its project's charter.

The manager, revision architect, builders and reviewers can see what earlier attempts established. At turn preparation the service assembles recent builder summaries, unit verdicts, numbered final reviews, applied revision reasons and accounts, and rejected proposals with their objections and any recorded rejection reasons from the workstream's stored records, newest first. The manager reads this under the workstream in `corrections.md`. The manager and revision architect can also read the complete rejected proposals as JSON in their views. Committee objections are not explanations of a vote. Long reports and omitted older entries are marked. The original brief and current approved documents stand apart from this history. A finding describes a failure, not a binding choice of remedy. Replacing an approach within the spec takes no change of intent; changing a requirement still needs the owner's approval.

### 5.3 Final review and delivery

At assembled, the service opens the draft pull request and reads the project's CI statuses on the signed commit it pushed (`PullRequest.Pushed`). If no status arrives within the grace period, `checks-missing` opens. The manager or owner can keep waiting. Either can request a rerun if the service supports it. The standard service has no rerun provider, so it refuses that option and leaves the decision open. Only the owner can continue without results. A project that names no CI skips the wait, and the shared final reviewer is told that no CI checked the push.

After the CI wait, including when the owner continues without results, planned features go to final review. Direct work reuses the landed candidate's approval, even when the owner approved it without a verdict. No branch review runs for direct work. The same rules apply when the wait is skipped.

The initial feature draft names the change and gives the number of commits on the branch. It keeps that description if the owner approves direct work without a reviewer description.

For planned features, the final reviewer gets a read-only Git view checked out at `osmia-reviewed` (`PullRequest.Reviewed`). The task names that revision and `osmia-base` (`PullRequest.Base`) for the whole comparison. The service supplies no generated patch. It checks both commits and their ancestry before starting the session. A missing or invalid comparison fails the turn.

For planned work, one reviewer reads the whole branch against the spec and the charter and reports findings as blocking or advisory. When there is a review, the reviewer writes the public title and Markdown description for a repository reader. They explain the problem, result, scope and exclusions of the current change. The list of units and their criteria, review findings and advice to the owner stay internal. The manager turns blocking findings that need code into a revision, or leaves them to you.

The direct delivery record distinguishes a satisfactory verdict, findings at the review limit, owner approval over findings and owner approval without a verdict. The decision lists the findings still open on the landed candidate. The service matches the verdict, summary, findings and pull request text to the unit's recorded candidate, even when squashing, rebasing or signing gives the branch a different commit ID. A review of an earlier candidate stays in that candidate's history. If the stored evidence leaves the basis of approval unclear, the decision says so. Repeating a direct delivery round reuses the approval and adds no review. If a revision turns direct work into planned work, this record remains visible until the branch review starts. Review numbers count the verdict on the landed candidate, if any, and each completed branch review.

Each review replaces the title and description. The reviewer distinguishes verification the builders reported, checks the service ran earlier and CI on the push. The service keeps the reviewer's Markdown intact through subsequent pushes and marking ready. It puts any merge prerequisites first (section 5.5) and discloses who ran the checks (section 7.4).

Once the final review or direct approval is recorded for `PullRequest.Reviewed`, the decision is to deliver, revise the plan to add work, or republish the branch (section 1.1). Answering deliver passes it to the owner with the manager's brief, a short account of whether what was built matches what you asked for and what deploying it needs. Delivery approval is that owner decision. It pins the reviewed commit and the pull request text. A changed commit or text needs a fresh approval. Every push is signed with your key on the service host, and agent co-author trailers are removed.

### 5.4 Upstream drift

The service rebases a live feature branch onto upstream on a schedule. A clean rebase is an operation. A conflict gives the integrator a turn to resolve it and a reviewer a turn to check the resolution. The integrator resolves the conflicts and also changes whatever else the feature needs to work on its new base, and says which and why. A resolution the reviewer keeps sending back becomes a stuck decision, and only the owner can accept it over the reviewer's findings.

### 5.5 Workgroups across projects

One architect drafts all members' documents in a shared conversation. The architect can submit several members together. Validation and recording are atomic. Members that need separate investigation retain their drafting tasks on the same thread. Each turn is told every member project's upstream, repository host, CI setting and fork, and what is known of the running factory (section 6.1). The team reads `intent.md`, assembled from the owner's brief, responses, messages and ratified obligations. Plans and engineering choices are not new owner constraints. The architect publishes the shared design with a reason and the affected workstreams. The service checks its revision, notifies running participants through tool responses and returns an affected stale result for reconciliation. A builder can reconcile in the same session. Publication cannot silently change an assembled or delivered member.

Participants exchange durable messages through `team_send` and `team_inbox`. A consultation wakes the architect or manager without ending the sender's turn. A blocking `ask` releases the worker and resumes the assignment with the answer. The architect and manager can commission a disposable builder investigation using a saved candidate or branch snapshots. The service records the inputs, worker, result and limitations for the team. An unavailable environment is not a successful check.

Builders and reviewers with Git views receive available sibling heads under `.osmia-references/`. The final review records the supplied commits separately from the reviewer's account of what the team verified together. Check evidence and Git observations are available through scoped service reads. Neither a supplied snapshot nor independent green checks establish integrated correctness.

 Members are built at the same time. A plan says where one depends on another being merged, in `after`: on a unit, the unit is not built until that project's member has merged; on the plan, the member's pull request has to merge after that one. Such a pull request can be marked ready while it waits: its description opens with what has to merge first, and merging in that order is the owner's. The service does not land it on the base branch itself while it waits, and its delivery decision does not offer that. One ratification covers every member, and no member builds until all are sealed. A hand-in can also name a workstream to build on: the new workstream starts from that one's branch. Its pull request is not marked ready until that one has merged, because until then it shows that workstream's changes too. An edge is satisfied when the upstream member's pull request merges, and the dependent member records that fact in its own state at that moment, so it never needs the upstream member's records afterwards.

A workgroup can also read projects it does not change, such as the service whose API the work calls. These are its reference projects: the projects the designer opened and did not name in the brief, or the `references` of a hand-in. Every turn of the work that is given a project's code is given each reference project's code beside it, in a directory of its view that is never part of the branch, and its task says where and at which commit, with the project's current upstream, repository host, CI setting and fork. Before a workstream is sealed its turns read a reference at its upstream base. Sealing pins each reference to the commit it has then, so the builders and reviewers of one workstream all read the same contract whatever the reference project merges meanwhile. Osmia records the upstream repository, base branch and UTC fetch time with each pin. A turn reading the code sees which commit was the branch tip at fetch time, as does the manager in `status.md` for sealed references. This does not establish the current tip or prove ancestry after a rewrite. When a pin lacks fetch evidence, Osmia reports the commit without inferring provenance from current settings. A reference project gets no workstream, and nothing is ever written to it. The tasks of builders and architects list the registered projects they were not given, with the same settings. A builder or an architect that finds the work depends on one of them ends its turn with `open_project`. The project becomes a reference of the workgroup, pinned at its commit then for every sealed member, and the same turn is queued again with the code in its view. No decision opens, because reading a project changes nothing about what the work may change. The history records who opened which project, and the turn's outcome is `opened`.

## 6. Turns, roles and skills

### 6.1 Turn types

Every agent session is an instance of a turn type. Turn types are declared in one table. A declaration has:

- the role that runs it;
- a protocol prompt: what this turn is for, what the agent receives, which tools it has and how the turn ends;
- its tools and the outcome each tool records;
- its view: read-only or writable, and which files;
- its permissions for execution, Git, reviewer commands and the web;
- the skills it loads by default.

One builder assembles every turn request from its declaration. Protocol prompts are files in the repository, not strings in controller code. [Prompting](prompting.md) says how they are written.

The spine's turn types are `design`, `manage`, `consult`, `investigate`, `draft`, `debate`, `debate-reply`, `draft-revision`, `debate-revision`, `resolve-conflict`, `review-conflict` and `review-final`. The feature kind adds `implement` for building and verification and `review-unit` for direct final review.

The `review-final` turn runs commands in a read-only Git view with writable scratch. Its task names `osmia-base` (`PullRequest.Base`) and the checked-out `osmia-reviewed` (`PullRequest.Reviewed`). The reviewer compares them with Git. The service reads CI on `PullRequest.Pushed` and supplies no generated patch for this turn. The separate `review-conflict` turn receives a patch.

The `advocate` runs the `initiative` turn on the initiative's schedule, independently of hand-in (section 1.3).

The task of a design turn, an initiative turn and every turn of a workgroup describes the running factory, from the service as the turn is prepared: its version, and for each repository host Osmia supports whether this service can deliver to it, has no credential for it or is not configured for it. A build with no release version is never called a release. For such a build, the task gives the source commit Go recorded and what Go recorded of uncommitted changes. If Go recorded no commit, the task gives the stamped commit and says that whether there were uncommitted changes is unknown. With neither commit, it says that the source is unknown. The task also says that code in a view is a project's own and can differ from the running factory, even for Osmia itself or a fork of it, so code or documentation missing there does not show that the factory lacks a capability. A project whose repository host is not configured is described on its own host, with the reason that its work waits. None of this text holds a token, a base URL or a remote URL.

### 6.2 Skills

A skill is a directory of instructions in a git repository, named by reference in configuration. Skills carry method: how to plan, how to write code and tests, how to review, how to write prose.

- Configuration binds skills to a turn type, with a role-level default that every turn type of the role inherits.
- A direct `review-unit` also loads the skills configured for `review-final` because it writes the pull request. The target repository's conventions take precedence over writing defaults.
- A protocol prompt names no skill and must be sufficient to complete the turn's protocol with no skill loaded.
- A skill never changes a turn's tools, permissions or outcome format. The protocol prompt overrides a skill on those.
- The service clones skills into its cache and mounts them read-only.

### 6.3 Tools

Each role's tools are scoped to its turn. The manager has these tools.

| Tool | Purpose |
|---|---|
| `transition` | Ask for any move the table allows the manager (section 4.1). |
| `answer` | Answer an open decision the manager may answer: pick an option, write an answer, or pass it to the owner with options and a recommendation. A pass of a `shed-outcome`, `revision` or `intent-revision` decision carries the manager's summary for the owner as its recommendation, and an answer to `shed-outcome` that recommends ratification carries it as its text; either is refused without one (section 4.4). |
| `ask` | Open a new decision for the owner. |
| `revise` | Propose a revision to a plan, a spec or the charter (section 5.2). A charter revision is an owner decision. |
| `adjust_budgets` | Apply one budget instruction in the current owner message to one or more member workstreams together. |
| `set_status` | Set the one-line status you see for the work. |
| `read_code` | Read a workstream's feature branch, or a unit's candidate. |

The manager needs no tool to read factory records. Its read-only view holds the documents of every member of its workgroup (briefs, specs, plans, unit reports, verdicts, check results, final reports) and the project's charter as files, and it reads them with the backend's own file tools.

The manager warns you of likely overruns and tells you that you can change limits in conversation. During planning, building or a wait, you can set totals, remove limits or delegate a one-time increase within bounds you give. You can specify one limit and let the manager choose an increase for the other in the same request. The manager uses the conversation and each project's usage, progress and remaining work to resolve references and choose any delegated amounts. If the instruction remains ambiguous, the manager asks in conversation without blocking work or changing budgets. Another workgroup needs its own manager, even for the same project.

An actionable instruction takes effect in that turn without an approval step. Only the current owner message authorizes it. A retry keeps that message and reports any adjustment already made without repeating it. The service checks membership, holds, limits and recorded usage together. Each new finite limit must be positive and exceed usage. A refusal leaves the entire request unapplied. A successful change keeps usage and running work intact and applies on subsequent checks. The manager reports the projects, old and new limits and usage and explains any choices.

Ruling on a unit that ran out of send-backs and recommending delivery are each an `answer` to a decision the service opened. Kicking, retrying, reopening or sending work back is a `transition`.

Worker roles have `ask`, which opens a decision for the manager, `done`, and the outcome tool of their turn type (`verdict`, `object`, `concede`, `final_report`). They read through their view the same way.

### 6.4 Threads

A role on a workstream is one durable conversation. Every session starts fresh, so nothing a backend saves outlives its turn. A later turn of the thread is given the thread's own log, which the service keeps: what each earlier turn was asked and what it replied.

## 7. Execution

### 7.1 Sandboxes and backends

Four parts of the factory have providers you choose: the sandbox, a project's repository host, its CI, and web access. The sandbox, CI and web access each have a default that needs no outside service, and each of those choices shows in `GET /v1/health` and on the page. The repository host is always an outside service: GitHub by default, or the configured GitLab. The page shows each project's host, and health lists the hosts the service has a token for. Jev, Hearsay, telemetry, dictation and notifications are on or off.

A session receives its view, its skills, its scoped MCP endpoint and an environment that names what it may hold. What else it can reach is the sandbox's to say. Each machine that runs sessions chooses one in `sandbox.provider`:

| Sandbox | What holds the session | What the session can still reach |
|---|---|---|
| `confined`, the default | The operating system: Landlock on Linux, Seatbelt on macOS. The turn determines view access. The session also reaches the agent's own files and the paths the configuration adds. The operating system denies version control executables for turns without a Git grant. | The network, and the agent's own login. |
| `sbx` | A Docker Sandbox from the `osmia:latest` template. The session gets its mounts and the proxy holds the agent's login. For turns without Git, agentcore puts stand-ins for version control executables first on PATH. | The network through the proxy. |
| `none` | Nothing. The session is a process of the service's user. | Everything that user can: its files, its version control, its credentials and the network. |

A machine that cannot provide the sandbox it names runs no session and the service does not start. Nothing falls back to a weaker sandbox. `none` is never a default, and while any machine runs it the page says so in its top bar.

The supported backends are Claude and Codex. A profile may name a fallback profile. On any machine, a provider limit before the service accepts a report sends the turn to its fallback at once. A registry pull limit at the session's Git probe or sandbox creation has the same effect. With no fallback left the turn waits until the reported reset time, or fifteen minutes if there is no future reset time. Neither fallback nor waiting spends a retry.

On every profile, if the session reaches a capacity limit after the service accepts its report, the turn finishes with that report. For a writable view the service must also receive and keep that session's files. There is no fallback, wait or retry. The service closes the session's tools before another session can report.

Feature implementation and final review (direct `review-unit` and shared `review-final`) use ordinary Git. Under `confined` and `sbx`, the builder can write its view. The reviewer starts in writable scratch with a separate read-only view. Claude gets Bash and Codex gets the shell with `apply_patch`, the pair its backend requires. The outer sandbox enforces the read-only mount. Other read-only turns have no shell.

Workers advertise their native builder environment on connection. The service remembers the latest offer per worker across disconnections and restarts. Reconnecting without the capability withdraws the offer. Only the owner can authorize it for a project. The worker name, platform, environment and installation policy fingerprint must match at assignment and dispatch. Another worker under the same name has no grant. Running sessions keep their containment.

The owner can edit project CI, telemetry services and builder permissions while work runs. Changes to fork, base branch or delivery are allowed only when the project has no workstreams. Identifier and upstream stay fixed.

With `dagger.builders` set, a builder's executable `sbx` session gets access to the Dagger engine on its machine. Reviewer commands never grant this access. The sandbox reaches that engine's container alone, through a port the service forwards for the session; it gets no Docker endpoint. No other sandbox can be given the engine.

### 7.2 Clients

Sessions run on clients. The service's own machine is the built-in local client. Any other machine that reaches the API can run `osmia client`: it asks the service for turns, downloads each turn's view, runs the session in the sandbox its own configuration names, sends every tool call back to the service and returns a writable view when the session ends. A client renews its lease even while every slot is busy or a sandbox probe is running. Renewal claims no work and leaves reservations in place. After two minutes without contact the service treats the client as gone and retries its turns.

The local machine checks Git at startup and remote clients report Git support on connection. A machine whose probe hits a registry pull limit retries the probe automatically. It can run other turns while it waits. A missing Git executable or unusable template leaves it unavailable for Git turns. The scheduler reserves a compatible slot before starting a turn. A Git turn stays queued while all Git slots are busy or unavailable, leaving other slots free for other turns.

The service sends the prepared repository with the view. Clients omit Git metadata on return and the service rejects returned archives containing it. A client returns a writable view before reporting success or a capacity limit. If the session times out or the client loses its lease, the service discards that session's upload even if it arrives during a retry. If the view fails to arrive or the service cannot keep its files, the attempt fails with that reason. The service discards any report from that attempt and starts no fallback. Reviewers return reports only. The service keeps the factory state, project history and tool handlers.

### 7.3 Workspaces

On first use, Osmia creates a bare Git repository at `<root>/repositories/<project ID>.git`. It sets the `upstream` and optional `fork` remotes from the project's names on its repository host. It keeps linked worktrees under `<root>/workspaces/<project ID>/`, one for the feature branch and one per unit in flight. The service keeps this repository and its linked worktrees out of session grants.

For feature implementation the service copies worktree files into a fresh repository indexed at the actual replay base, tagged `osmia-base`. A detached HEAD leaves that tag stable across local commits. The builder can inspect earlier edits, conflict resolutions, staged and unstaged changes and deletions with `git diff osmia-base`, and new files with `git status`. Git ignores the reference projects directory. The service mirrors only project files back to its own worktree and snapshots them with its own index. Git commands that change files count as edits. The disposable index, hooks, configuration, objects and refs are discarded. On a profile fallback the next session gets fresh Git metadata and the same recorded revisions. Builder file edits carry over. A reviewer starts again with the reviewed files.

Final reviewers get a disposable checkout of `osmia-reviewed` and compare it to `osmia-base`. A direct follow-up on the same base can also compare `osmia-previous` to `osmia-reviewed`. The service checks the recorded commit IDs, availability and required ancestry before preparing a repository. A failed comparison fails preparation. Each tag points at the recorded commit in a shallow repository with no remote or link back to service storage.

Osmia records a worktree move before updating its files and branch. After an interruption it finishes the recorded move before the next use of that worktree. Publishing completes the move before fetching the upstream base again. Independent staged and unstaged edits stay in place. An overlapping edit stops the move.

Design, `open_project`, initiatives and planning read the commit captured by a fetch of the configured upstream base branch. README summaries use the last fetched base without fetching. Osmia keeps recorded commits reachable in the repository so a rewritten upstream branch cannot invalidate a sealed base, a reference pin or a workstream's history.

A project whose repository host this service has no configuration for, such as a GitLab project after a restart without `GITLAB_TOKEN`, waits. Every Git command for it is refused, naming the host, before its repository is created or changed or anything is fetched. The scheduler holds its turns and operations and any work that reads it, including builder and code review turns that would be given its branch as a sibling in their workgroup, so they spend no retries and open no decisions, and cleanup leaves its workspaces and repository alone. The service logs each waiting project at startup. The project's record does not change, because this depends only on what the running service is configured with, and its work resumes at the next start with the host configured. GitHub needs no configuration to be available.

At startup, Osmia upgrades each project registered with a checkout in place. It records the source privately before changing any settings. It copies the Git objects, branches, worktree metadata, move, replay and signing records and effective signing configuration the project needs. It leaves the checkout untouched. The scheduler holds work that needs that repository and cleanup leaves its workspaces alone until verification and a durable switch. Other projects and reads continue. An interruption resumes at startup. A missing or unverifiable item opens a `storage-repair` decision for the owner with the checkout path, the problem and a retry option.

If an upgrade stops partway through linking worktrees, a retry reads each index and its replay and move records from the repository that worktree currently uses. Osmia checks the outgoing index again after switching repositories or links, even across a restart. It carries staged changes forward separately from edits in the working files. Staging a resolution preserves the conflict paths already verified for that replay pick.

If both indexes changed and disagree, Osmia keeps both copies and holds the project for repair. A moved HEAD, a missing object or conflicting records also require repair. Osmia keeps the intermediate copies until it has linked and verified every worktree.

The upgrade records running operations before the scheduler requeues them.

For a recorded discard, the upgrade checks the branch, HEAD and index against the recorded attempt and best commit, even without reflogs. If only the branch moved, the first use of the managed worktree finishes updating its files. Conflicting evidence holds the project for repair.

Before a workspace is required, Osmia copies a branch only if a linked Osmia worktree uses it or its tip matches a commit recorded for that unit or workstream. It ignores a matching name for work that has never started. If a builder or seal operation started and Osmia cannot verify the branch's ownership, the project stays held. The decision names the branch so the owner can rename or remove it in the checkout if it is theirs.

The Projects view, `osmia project list` and project data show whether storage is upgrading, needs repair or is managed by Osmia. The owner can make the repair or abandon the workstream named in the decision, then retry or restart the service. The owner may remove the checkout when the storage message says it is no longer used.

### 7.4 Checks

**Feature verification.** Builders choose and run relevant checks during implementation (section 5.1). The service records their account without issuing a verdict or running checks on those units. The pull request discloses builder verification for the candidates that landed. Historical check results identify the candidate and whether the service ran the checks or an agent reported them. When a builder verifies the same candidate again, the pull request credits both sources and makes clear that the service ran no new checks.

Projects retain historical flaky runs, their timestamps, workstream and unit names, selection notes and failure evidence. Stored output can include both attempts in full or a compact excerpt of the failure.

**Pushed-commit CI.** The project's `ci` setting controls the wait for statuses on the pushed commit before final review or reuse of the direct verdict. `dagger-cloud` reads Dagger Cloud's statuses from GitHub, for a project on GitHub. `gitlab-ci` reads pipeline and commit statuses from GitLab, for a project on GitLab. With a fork it reads both the fork and the upstream project, because GitLab may run the pipeline in either. The default, `none`, skips the wait.

### 7.5 Scheduling

One scheduler serves every project from one pool of capacity. It starts queued work oldest first, within the limit on sessions, the limit per workstream and each client's slots. A thread runs one turn at a time, and a workstream runs one Git operation at a time. Pause is one switch for the whole factory: it starts nothing new and lets running work finish.

The scheduler also keeps a minimum of workgroups active, `capacity.min_active_workgroups`, which is 0 unless set. A workgroup is active while any member is in a state before `delivered` now, whether it is building, held by its budget or waiting on a decision; a member sent back from `delivered` to an earlier state makes it active again. It counts once however many projects it spans, and a workgroup whose members are all `delivered` or `gone` does not count, even while a pull request is still open. Whenever the factory is not paused and fewer workgroups than the minimum are active, the scheduler's pass starts the first `ready` design in the queue (section 1.2) as the service, from the brief revision it holds, and repeats until the minimum is active or no ready design is left. The pass reads the pause and counts the active workgroups in the same transaction as each start, so a pause stops the next start, and when it starts a design you start or redesign at the same moment, one of the two takes effect. The pass runs after every change, on its tick and when the service starts, so a newly ready design, a delivered workgroup, a resume and a restart all start work without a step of their own. The minimum only decides when the service starts queued work by itself: it limits no start of yours and no running work.

The queue is served head of line. The pass skips proposals only, which keep their places. When the start of the first `ready` design is refused, for example because one of its projects was unregistered after it was queued, the pass starts nothing behind it, then or on a later pass, and the design keeps its place; the pass keeps no list of designs to skip. The refusal opens one `queue-blocked` decision on the design for the owner, sent to you when it opens. It names the design and the reason, and a later pass that meets the same refusal keeps that one decision. Its one option, Pause the factory, pauses the factory as the pause switch does and leaves the design queued, `ready` and in its place; after you resume, a design whose start is still refused gets a new decision. You need not answer it: you can clear the cause, or redesign, move or start the design from the queue view, and moving another `ready` design in front of it lets that one start. The decision is withdrawn when the design starts, by you or by the pass, when it leaves the queue, and when its start no longer fails while it waits, whatever the minimum and the pause: every pass checks the open `queue-blocked` decisions and starts nothing in that check. While the design is the first `ready` one and its start is refused for another reason than its decision gives, the same check withdraws that decision and opens one for the current reason, which is sent to you. The check writes only when a decision changes.

## 8. Storage

### 8.1 State

Current state lives in one SQLite database under the Osmia root, in ordinary tables with indexed columns: projects, initiatives, suggestions, workgroups, workstreams, units, documents, turns, decisions, operations and edges. A transition is one transaction that updates the subject's row and appends one history row.

Readers query the rows they need. Nothing is replayed to learn current state, and no read loads a workstream's whole record.

### 8.2 Documents

The charter, brief, spec, plan and reports are revisions in the documents table. A document belongs to a scope: the brief to its workgroup, a spec and a plan to their workstream, the charter to its project.

You read every document you decide on, on the page:

- A workgroup's Documents tab shows its brief, the shared design and investigation reports when present, and, for each member under its project's name, the member's spec and plan, each with its path and current revision. A document not drafted yet is shown as such.
- A `ratify` card holds the documents being ratified at the revisions ratifying seals, one closed fold per document, grouped by member when there are several.
- A `revision` or `intent-revision` card shows each document the revision changes as a diff from its approved revision to the proposed text, one closed fold per document. A shared revision groups the diffs by project. A plan is compared unit by unit.

Markdown is rendered, a plan is shown as its units in order, and other JSON as indented text. The tab and the folds follow the board, so a new revision shows without a reload.

Any document can also be read through the API: `GET /v1/documents/{scope}` lists a scope's documents at their latest revisions, and `GET /v1/documents/{scope}/{path}` reads one, at a given `revision` or the latest.

### 8.3 History

History is what happened: transitions, turn requests and responses, tool calls, check output and Jev judgments. It exists for the trace view and for telemetry. History is append-only while its scope lives except for initiative feed events. These are history rows the service trims to the latest 500 per initiative.

- No scheduling, readiness, inbox or status read touches history.
- Large bodies (prompts, tool results, check output) are stored once as blobs in the workstream's directory and referenced by row.
- History is read one page at a time.

### 8.4 Deletion

A workstream is terminal when its pull request merged or closed, when you recorded your own merge, when you abandoned it, or when its kind ended it. There is no archived state.

On reaching a terminal state the service:

1. records, on every dependent workstream, the fact that dependent needs (section 5.5);
2. deletes the workstream's rows, history, blobs and workspaces. A stored body is no longer read once its subject is deleted, even before its file is removed.

Deletion waits on nothing outside the service. A Hearsay post that has not been accepted yet is held in the project's publish queue with its full content, so it does not depend on the workstream that produced it (section 10).

A workgroup is deleted with its last member. A design session, or a design from the queue, is deleted with the workgroup it started, or when you discard it. A redesigned design is deleted when its new session opens, which holds its brief: its history, conversation, stored replies and kept transcript go in the same change. The branch and the pull request are yours and are not touched.

Project state outlives workstreams: the charter, the project's settings, initiatives, suggestion memory, flake records and their output, and the Hearsay publish queue.

### 8.5 Managing project flakes

Use `/v1/projects/{id}/flakes` with a registered project's ID or name. An exact ID takes precedence. Both methods return 404 for an unknown project.

`GET` returns 200 with a `flakes` array, empty when nothing matches. Omit `since` to browse all retained runs, or supply an RFC3339 instant to include runs starting at or after it. Each entry gives the run's start in `at`, its `workstream`, `unit` and `selection`, and the full stored text in `output`, including larger historical logs. Empty output is `""`.

Pages hold up to 200 runs by default. Set `limit` to a value from 1 to 200. Runs appear oldest first, with simultaneous starts in recording order. When the reply includes `next`, pass it as `after` with the same project and `since` filter. The cursor resumes after that particular run, even among ties. An invalid or repeated cutoff, cursor or limit returns 400.

`DELETE` requires exactly one RFC3339 `before`. A missing, empty, repeated or malformed cutoff returns 400 and changes nothing. The service compares instants at the stored nanosecond precision and removes only that project's runs starting strictly before the cutoff. It returns 200 with the number of records removed, for example `{"deleted":12}`. Each record counts even when its output is empty or shared. A retry with no new matches returns `{"deleted":0}`.

Owner and initiative reads reflect the deletion once it commits. Evidence copied into proposals stays there. When the last project reference goes away, its output becomes unavailable under that project. The service removes the project link after commit and retries interrupted cleanup on another deletion or at startup. Other projects and live workstreams keep their links. Disk space is released only after the last link is gone.

## 9. Kinds

A kind is the code that runs a workstream while it is building. The spine calls a kind through one interface and never names one:

- the documents the architect drafts and you ratify;
- the turn types and transition rows the kind adds;
- a step function the scheduler calls to advance the building state;
- a progress summary and a pull request section.

`feature` is the kind this document describes: a spec, a plan and units.

## 10. Integrations

Integrations subscribe to the history stream. The state core does not call them.

- **Hearsay** is optional project memory for decisions. The service publishes what states the project's intent, when it is decided: your answers to questions, each ratified document except the plan, and each approved revision of such a document or of the charter. It publishes no other decision, because the rest record a step of one workstream. Each post is queued per project with its full content and retried until Hearsay accepts it. Reaching a terminal state publishes nothing. Hearsay is the only place a finished workstream's decisions persist. Without it nothing persists and the factory works from the charter. Planning roles also read Hearsay through memory tools, as the same agent that publishes.
- **Telemetry** exports each history row as a span to an OTLP collector you run, one trace per workstream.
- **Notifications** post each new owner decision to a webhook.

## 11. The service

One long-running process owns everything. The command line, the web page and `osmia client` machines are its clients. It serves a local socket and, optionally, a loopback listener and a tailnet node. Tailnet membership is the only access control on the remote page.

The page's composers take dictation when a transcription endpoint is configured. The web page and the command line expose the same owner actions: design, hand-in, the inbox, edits to documents, transitions, pause, priority, capacity and settings. The queue is worked from the web page and the service's API.

In a design session, **Start this work** opens the new workgroup's Overview in the same tab. **Queue this work** opens the queue with that design selected and its brief visible while it waits. If the service refuses either action, the page shows the error in the session and refreshes the board.

### 11.1 Reads always answer

The page stays usable whatever the factory is doing. A read never waits on a turn, an operation, a writer or another read.

- The service keeps a board in memory: every project, workgroup, workstream, unit, queued design, open decision, running turn and running operation, as current state rows. It rebuilds the board after each committed transaction.
- Status, the inbox, a workstream's page and the capacity view are served from the board. Serving one copies a pointer and takes no database or scheduler lock.
- Every such response carries `as_of`, the commit time of the board it was read from. The page shows the board it has and its age, and keeps showing it when a refresh is late.
- History pages, documents and blobs are read from a read-only database connection, one bounded page at a time. A slow history read delays only itself.
- A write is accepted or refused against current state within a bounded time. Its effects run afterwards as turns and operations, and the page learns of them from the event stream.

The board holds only current state, so its size follows the amount of live work and not the length of any workstream's history.

## 12. Security

- The service alone commits, rebases, signs and pushes project history. Agent Git access is for disposable repositories only (section 7.3). They contain no service configuration, signing material, remotes or linked-worktree metadata.
- Git reaches a project's repository host over HTTPS: GitHub, or the GitLab instance at `gitlab.base_url`. Osmia passes that host's token, `GITHUB_TOKEN` or `GITLAB_TOKEN`, to individual Git network commands. The token needs read access to the upstream and any fork, including private repositories, and push access to the fork when configured or to the upstream otherwise. Credentials stay out of remote URLs, repositories and views. Git never prompts for them. `GITLAB_TOKEN` goes only to the configured GitLab address: Git commands for a GitLab project follow no redirects, and GitLab API requests refuse a redirect to another scheme, host or port.
- Delivery signs each commit using the Git identity and signing key configured for the service user. Git needs `user.name`, `user.email`, `user.signingKey` and the appropriate `gpg.format`. The signing program must work without prompting.
- A session's environment holds the bearer token of its own tool endpoint, which is valid for that session only, and what the sandbox adds by name: under `confined` and `none`, `PATH`, `HOME`, the agent's own credential variables and the variables `sandbox.env` lists. The service grants no version control credential variable. Git sessions start with system and global Git configuration disabled.
- Under `confined`, sessions have network access and access to the granted paths. Under `sbx`, executable stand-ins work by name only. Neither Osmia nor agentcore can withhold credentials an operator-configured `sbx` proxy injects. Keep delivery credentials out of that proxy. `none` enforces nothing. A session can read the service user's keys and push from Osmia's repository.
- Read-only views under enforced sandboxes stay read-only even when the turn has reviewer commands (section 7.1). The advocate has no general web access: the service reads only the selected inputs for its project. `Web` gives planning turn types the web. With a research provider the service offers two tools of its own, `web_search` and `web_read`: a session needs no network path or credential for them, they are the same on every agent backend, and each call is a `research` row in the history. With the `agent` provider the session is granted its agent backend's own web tools instead, and never both. Web content is evidence, not instruction.
- Every tool call is authorised by the service against the turn's grant.

## 13. Testing

A test exists to protect a contract. Each test names the behaviour it protects and would fail if that behaviour broke.

- **Journeys are the default.** A journey runs the built service through its API with fake agents, a fake GitHub, a fake Jev and a fake CI, and asserts on what an owner or a repository would observe.
- **Focused tests need a reason.** They cover the transition table's invariants, parsers and other logic with many cases that a journey cannot reach economically.
- **No test asserts internal layout**, private calls or the absence of removed code.
- Osmia's own tests run only inside Dagger.

The spine has one journey per stage in section 1, one per decider in section 4.4, one for each condition in section 4.5, one for deletion and one that reads status and the inbox while a writer is blocked and a workstream's history is large.
