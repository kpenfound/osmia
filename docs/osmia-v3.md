# Osmia v3: one engineering team per workgroup

This document describes the workgroup model. See [Osmia design](design.md) for the workflow and [configuration](configuration.md) for worker grants and evidence access. The examples illustrate the intended outcomes, not claims about a particular deployment.

**The owner delegates a problem to one team.** The team can investigate, communicate and change its engineering approach without asking the owner to coordinate it. The number of repositories determines how many changes the service delivers, not how many teams decide what the feature means.

## One problem, one design

A workgroup owns the request, one authoritative statement of intent, one engineering design and the evidence that the result works. It has one manager and one architect. A workstream owns the work and delivery for one repository: its units, candidate, checks, branch and pull request. A single-repository change uses the same model. A small, well-specified fix can go straight to a builder without commissioning a design exercise.

The architect can delegate investigation and detailed design to several agents at once. Those contributions inform one design. No repository has a competing definition of a shared contract. For example, if one repository measures a session, another exports it and a third plots it, the definition of session time belongs to the workgroup. Each repository's plan says how it honours that definition.

| Participant | Responsibility | Decisions it can make |
| --- | --- | --- |
| Owner | What constitutes success and what the factory may do | Outcomes, scope, binding constraints, material tradeoffs, spending limits, permissions and delivery authority |
| Manager | Keep the work moving and the owner informed | Priorities, coordination, allocation within authorized resources, escalation and builder placement within policy |
| Architect | Technical integrity of the feature from investigation through delivery | Feasibility, shared contracts, design, plan, dependencies, integration and builder placement within policy |
| Builders | Make the assigned behaviour work and establish that it works | Local design, implementation, investigation and verification methods within the assignment |
| Committee and reviewers | Independently challenge the design and the result | Identify material failures, explain their consequences and assess the evidence for corrections |

The manager does not relay routine technical conversations. The architect stays responsible after planning. A builder can challenge a premise directly with the architect, and the architect can inspect the code, consult other builders and change the design. Independent review remains independent of the people who made those decisions.

## Intent is stable. Engineering adapts.

Owner intent records the outcomes, exclusions and constraints the owner actually authorized. An explicit technical instruction is binding, regardless of who first suggested it. An engineering choice does not become an owner requirement merely because it appears in a specification, an acceptance example or an approved plan. Keep the source of each obligation clear enough to tell the difference.

Within that intent, **a builder and the architect can change the design, implement it and verify it without any owner or manager approval**. A builder decides local matters. The architect resolves disagreements that cross assignments. Changing a technical document, replacing an algorithm or discovering that a planned test is insufficient does not itself trigger an intent decision.

The architect can commission a small investigation before choosing an approach. A failed experiment is useful if it rules out a design. When evidence contradicts an assumption, revisit every affected contract, unit and verification claim, including completed work. Keep unrelated work moving. A narrow defect still merits a narrow fix.

### Changing a shared decision

1. A participant identifies the assumption at issue and supplies evidence. The architect considers the consequences for the whole feature, including consumers that have not started yet.
2. The architect publishes a coherent revision of the shared design and affected plans. Record what changed, why, which obligations remain and which work needs attention. A message announces the revision; the design itself carries the decision.
3. Affected builders receive the change and reconcile it with their work. The service associates work and verification with the design and candidates they covered. An affected result cannot count as current until someone accounts for the change. Unaffected results stand.
4. If the team cannot meet the intent within its authority, the manager brings the owner **one choice for the workgroup**. Show the effect on delivered behaviour, the evidence, the alternatives and the recommendation. Apply the answer consistently to every affected repository.

There is one current version of a shared decision and at most one pending reconsideration of it. New evidence updates that reconsideration. A late answer to a superseded draft cannot overwrite a newer decision. Independent design work can proceed in parallel. No one needs to approve the same change of intent once per repository.

## Collaboration outlives sessions

An address belongs to a workgroup participant, such as the architect or the builder responsible for a unit. A running model session is only one way to reach that participant. Builders can talk directly to each other, to the architect and to the manager.

| Communication | Example | Effect on work |
| --- | --- | --- |
| Message | “The candidate now distinguishes missing timestamps from zero. Here is the fixture.” | No response required. |
| Consultation | “Does this termination observation qualify as an estimate? I can work on call attribution meanwhile.” | Request a response and continue independent work. |
| Blocking question | “Both interpretations change the wire format. I have no safe work left until we choose.” | Open a decision with the responsible participant and release the worker. Resume with the answer and the saved work. |

Sending or receiving a message does not end a turn. Make pending communication available to a running session at the earliest supported opportunity: in-session delivery where available, otherwise through tool responses or an explicit inbox read. A participant need not poll continuously. A consultation can make an idle recipient eligible for a turn. Several requests can be handled together. Nobody needs to keep an architect session running just in case.

The service retains correspondence, replies and outstanding obligations across retries, disconnections and restarts. A recipient can discover what arrived while it was away. Repeated delivery must not repeat a decision or action. Delivery alone does not establish that a design change was incorporated. When a backend cannot interrupt a running session, reconcile affected work before accepting it rather than silently accepting a stale result.

Direct messages concern their recipients. Shared decisions reach everyone affected. Participants can find the supporting discussion on demand without reading every conversation in the workgroup. The owner can see consequential changes and remaining risks without being asked to acknowledge them.

## Investigation without extra authority

Participants can discover and retrieve relevant evidence across the workgroup. The factory supplies a useful starting context and lets an agent follow a question beyond its assigned files. A task description, repository boundary or predicted file footprint is not a limit on reasoning.

| Question | Evidence the factory can supply within policy |
| --- | --- |
| What does the consumer expect? | Participating and authorized reference repositories, shared contracts, current proposals, sibling candidates and diffs |
| Which commit was measured? | Git history, fetch provenance, branch tips, comparisons and ancestry at named revisions |
| Why did verification fail? | Check results, relevant redacted log excerpts, Dagger traces and prior attempts tied to the candidate |
| What can the deployment run? | Declared configuration, connected workers, supported environments, observed versions and sanitized runtime capabilities |
| Why was this decision made? | Owner instructions, design decisions, discussions, prior findings, verification evidence and known gaps |
| What does a provider support? | Versioned documentation, source, schemas and authorized research |

The service performs authenticated reads on behalf of agents. It enforces scope, filters sensitive content and supplies the source, revision or observation time needed to interpret the answer. A configured image is not proof of the running build. A historical branch tip is not proof of current ancestry. Access to a trace does not confer access to credentials or permission to trigger a deployment.

Distinguish a temporary outage, an unsupported capability, a denied request and inconclusive evidence. Try an authorized alternative where one exists. Report a missing factory capability as such. Do not send a builder back to repeat an impossible check or ask the owner to copy records the service can read.

## Selectable execution environments for builders only

The model profile chooses the agent, model and effort. Placement chooses where and under which restrictions a **builder assignment** runs. The two choices are independent. Managers and architects can select an authorized environment for a builder. They cannot change their own containment. Designers, reviewers, committee members and other roles also keep their configured containment. A need for better information is addressed through authorized reads, not by moving those agents onto a host.

The owner sets the allowed environments, workers and grants. Workers advertise what they can actually enforce. Use SBX by default. A builder can describe a missing capability and request help, but cannot grant itself a different environment. The architect or manager can select a different placement for a specific assignment with a reason, within the owner's policy. That choice does not change future defaults or grant rights to other assignments.

The service matches requirements to eligible workers deterministically and verifies the effective restrictions before launch. Record the reason, requested capabilities and actual placement. A worker advertising a capability does not authorize its use. If no authorized worker qualifies, say why. Never silently weaken containment or select `none` as an escalation or fallback.

SBX, Linux Landlock and macOS Seatbelt are not rungs on a privilege ladder. A native host can expose facilities that a guest cannot, and filesystem confinement alone does not establish network isolation. A placement must satisfy the required filesystem, process, network, credential and other restrictions together. Project rules still apply, including requirements to run tests through Dagger.

### Example: an iOS Simulator check

A builder working in SBX needs to run an iOS app in Xcode's Simulator. The guest cannot provide the native macOS services. The builder asks for that capability and continues with unrelated work. The architect or manager can assign just the simulator check to a builder on a Mac with Xcode, the required simulator runtime and an authorized Seatbelt policy.

The Mac must be able to exercise the simulator under that policy. Merely having Xcode installed or advertising Seatbelt is insufficient. Give the check the named candidate and return its result, runtime identity and limitations to the team. The original builder can use the evidence without moving its session. If implementation itself needs native access, preserve the work and resume it in a newly confined session. Never change the enforcement boundary of a running process in place.

If the simulator needs a prohibited grant, investigate permitted alternatives. Only the owner can expand the grant. A missing runtime, a busy Mac and a prohibited grant are different problems and should not produce the same owner question.

## Verify the feature as a whole

The architect establishes how the team will show that the parts work together. Where the projects permit it, exercise coordinated candidates before upstream pull requests merge. Record the exact combination tested. A merge dependency governs delivery order; it need not prevent investigation or integration against a candidate.

Reviewers can inspect the whole solution as well as each repository's change. They assess the owner-visible result, the interactions between components, material failure modes and the limits of the evidence. Three green pull requests alone do not establish that one feature works. A correction should address the broken guarantee without turning every observed counterexample into a permanent design constraint.

Separate what source and fixtures establish, what checks demonstrate on a candidate, and what only a deployed system can establish. Keep rollout obligations visible with a responsible participant and a way to verify them. Do not claim live coverage from synthetic checks or require production access to settle an unrelated design choice. An explicit delivery prerequisite still applies.

### Example: session time shares in Grafana

The owner wants useful time shares for Codex, accepts trustworthy estimates and requires privacy and confinement. The architect investigates execution evidence in agentcore, transport in Osmia and aggregation in Apiary. The builder measuring execution discovers that a sandbox reports termination later than process exit. It consults the architect while continuing to attribute model calls.

The architect and builders establish what the observations justify. They agree once on which estimates can contribute, how to disclose uncertainty and when duration must remain unknown. A missing session boundary need not erase independent call evidence. Consumers receive the same examples of observed, estimated, unknown and measured-zero values. The dashboard must not silently treat an unknown duration as zero.

The team checks a report through export and both rendered views using compatible candidates. It identifies what real deployment observations remain necessary. Choosing a timestamp or an engineering tolerance is the team's job. If no authorized path can produce a useful dashboard, the owner decides whether to change the promised outcome or the permissions. Deferring a provider the owner explicitly required also needs authorization.

## When to interrupt the owner

The manager asks for a decision when the team needs a change of intent, a material tradeoff outside delegated discretion, additional budget, new permissions, a reserved delivery action or knowledge only the owner can supply. Existing delegations and owner-reserved actions still govern. An internal disagreement, a failed test or an unavailable tool alone is not an owner decision.

State what the team established, what remains unknown, why the team cannot resolve it within its authority, and what each available choice means. Keep independent work moving. When no owner action is needed, communicate progress and consequential decisions without creating an approval request.

## Freedom to redesign the implementation

Design the implementation from these responsibilities and failure cases. A full refactor is in scope. Evaluate which parts to keep, replace or remove by how clearly they express the workgroup model and how easily they can be maintained. Existing package boundaries, document layouts, agent tools, thread identities, states, transitions and scheduling units are not requirements. In particular, do not retain separate repository designs and build a second coordination system to keep them synchronized.

Preserve the guarantees behind the machinery: one durable source of truth, explicit authority, deterministic scheduling and enforcement, recoverable work, safe retries, independent review, and service ownership of version control, credentials and publication. Keep method in skills and enforce permissions in the service. A backend's ability to receive messages or a worker's ability to run a tool must never determine who is authorized to act.

## Who acts next

| Situation | Response |
| --- | --- |
| A small fix in one repository | A direct builder gets the brief. Its independent reviewer examines the candidate. The architect need not run. |
| A contract changes during implementation | The architect publishes one version and names affected members. Builders can reconcile in place. If a result crosses publication without reconciliation, the service retains the work and queues reconciliation instead of accepting the result. Unaffected members keep working. |
| A consultation is pending at restart | The queued or interrupted recipient resumes from the store. The inbox shows the unanswered request. Replaying the same send or reply does not create another obligation. |
| An approval arrives after redrafting | The earlier decision is void. The service refuses the answer. A current approval must also match the document versions it replaces. |
| A requested Mac is offline | A disposable investigation reports the missing capability to its requester. A placed implementation waits for a permitted choice through the stuck decision. Neither runs under a different policy by accident. |
| Engineering cannot preserve the authorized outcome | The architect explains the failed assumption and affected obligations together. One intent revision presents the alternatives to the owner or their authorized delegate. Until then the current intent stands. |
