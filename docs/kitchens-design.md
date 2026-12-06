# Kitchens design dossier

This is material for owner discussion. Osmia and skills remain the selected members, in that order. The owner's implementation hold remains in force. Accepting this dossier means the investigation is available for review; it approves no recommendation and authorizes no implementation. Only the owner can release the hold. No Kitchens runtime, installer, API, storage or migration is delivered here.

The recommendation is a conversation-centered order view, rerunnable local home preparation with an optional ordinary setup order, freely editable notes with reviewed skills updates, and recovery controls that explain retained state and uncertainty. Each of these four areas remains open. The alternatives and unanswered choices below are part of the deliverable, not blockers on completing the investigation.

## How to read the authority and evidence

| Label | Meaning in this dossier |
| --- | --- |
| Agreement | Intent settled in the handed brief and preserved by the ratified spec. It does not establish that the feature exists. |
| Retained default | A default retained from that discussion, still identified as a default. |
| Recommendation or alternative | Proposed behavior requiring owner discussion before it becomes an implementation requirement. |
| Inspected | A claim about source read for this investigation, with a reference in the evidence register. It is not a claim about a running machine. |
| Unknown | A mechanism or capability not demonstrated here. The future validation section says what would settle it. |

Authority is the owner ruling reproduced in spec revision 1: "Continue design, because the brief explicitly leaves those product decisions open. Keep both Osmia and skills in scope; the implementation hold remains in place." The summary of factory record `handed/design-brief.md` revision 1, before its Transcript heading, supplies the agreements and retained defaults. Spec revision 1 and plan revision 1 authorize this design investigation only. The workgroup's supplier/consumer contracts govern the shared design boundary. [The product design](design.md) remains authoritative for existing workstreams; this document proposes separate kitchen behavior rather than silently revising it.

Inspection took place on 2026-12-06 in the assigned source view. Factory record `sealing/base-1.json` revision 1 records base `2691ff8acbb193c1940de9752e22764d27e768a4`. The spec's earlier Osmia evidence is pinned at `3f89f0ca37d415acf096bde98ec4bacfc8f1487c`; the register below identifies the files and symbols inspected in this view instead of assuming those excerpts are identical. No installed-machine or live-agent result follows from either revision.

## Agreements and retained defaults

Agreements preserve a trusted chef's freedom to choose its approach, helpers, verification and PR readiness. A chef has one continuing conversation and directory through review. Osmia supplies a persistent bare-machine kitchen, communication and external observation. Kitchens is a separate section and execution model. It has no workstream roles, plans, units, Jev routing, workgroup scheduling, charter gates, mandatory verifier, reflection gate, reporting tool or completion schema.

Each machine connects as a kitchen or a workstream worker through the existing client family, without another registration form. The kitchen has a persistent separate home for tools, caches, sessions, notes and installed skills. Each order has an immutable request snapshot, one lead chef, separate clones of selected registry projects and potentially several PRs. Runtime sessions and credentials stay local; dispatch, messages and observations belong in separate server kitchen records. Exact commands, paths, endpoints and record layouts remain proposals.

The hand-in agreements are Start workgroup, Give brief to kitchen, and Both. A kitchen receives a neutral self-contained brief and repository context, without the design conversation. The design session stays open. Both uses the same pinned brief revision and is available only for owner-owned repositories; its workgroup waits for owner review even on Jev projects. An offline or busy kitchen never prevents the workgroup attempt from starting. Answers do not automatically cross attempts. Direct plain-text orders, including issue or PR links, and multiple selected projects are supported.

Chefs use ordinary local Claude or Codex CLIs, full tools, unsandboxed execution and normal local git/GitHub credentials. They can commit, rebase, push and maintain draft or ready PRs. Only the owner merges, as a house rule rather than a credential barrier. Osmia must not inject system prompts, MCP tools, API discovery, service credentials, order IDs, reporting instructions or factory mechanics. Paths and session/branch names are neutral. Discoverable source or processes need not be concealed. Repository instructions still apply.

These retained defaults keep their status:

- One actively cooking order per kitchen, owner-adjustable. Quiet chefs use no active slot. Wakes queue when occupied. No automatic stuck verdict, replacement or migration.
- Stale-brief protection; kitchen-only new-repository creation through existing creation semantics; no Both for a new repository. A compared hill-climb reaches the chef as an ordinary goal.
- One shared curated skills set per kitchen, synchronized before each new chef. Automatic Claude memory is off and MCP servers are absent by default. Quiet chefs can encounter refreshed content on resume.
- Optional order cap is off. Kitchen spend counts toward the daily budget. Daily exhaustion and soft pause hold new work while active chefs continue. Hard pause, explicit interruption and an enabled order cap stop sessions with resumability preserved. Provider usage limits rest the order.
- Opening a PR does not retire the chef. Relevant CI, conflicts, owner messages and authorized reviews can wake it. All associated PRs must resolve before workspace retention starts; no-PR orders remain until dismissed.
- Retain the workspace for one week after the final turn following completion, then remove it while retaining conversation. Later follow-ups become linked new orders. Ask the owner before deleting uncommitted or unpushed work, including on dismissal.

Scheduled or externally mined orders, auto-merge, container or VM rooms, automatic machine migration, a standing executive chef and Hearsay integration remain excluded. None of the proposed kitchen exceptions changes the factory rules under which this dossier itself is developed.

## 1. Following a chef and answering a question

### Recommendation

Center the order view on Conversation, with the last chef response easy to find. Keep Activity as a separate supporting view of observed process/tool activity, project changes, preview URLs and PR observations. In the kitchen overview, running, queued and quiet describe execution observations. Quiet means no observed agent turn is running; an app may still occupy a port. Disconnected means current activity is unknown, even if the last observation said running.

Keep the following statements independently visible rather than combining them into a verdict:

| Proposed owner-facing statement | What supports it | What it does not establish |
| --- | --- | --- |
| "Last heard from this kitchen at 14:07" | Client contact time | The chef is stopped or safe to replace |
| "Turn ended at 14:05; unread response" | Observed process/turn end and conversation entry | The request is finished or the response contains a question |
| "Reply queued; kitchen offline" | Durable server acceptance | The local session has received or read it |
| "Reply received locally; waiting for capacity" | Client receipt after persistence | It was submitted to the CLI |
| "Reply delivered to the conversation" | Confirmed local submission to the intended session | The model understood or acted on it |
| "Delivery uncertain after interruption" | Submission may have happened but acknowledgement is missing | It is safe to resend automatically |
| "Draft PR observed at 14:09" | Repository/head identity and GitHub observation | Work is complete or ready to merge |

These are proposed semantics, not an approved wire protocol. Internal receipts and deduplication stay outside the chef. If the CLI cannot prove submission, show uncertainty instead of claiming delivery. Messages accepted by the server must survive reconnect. A browser retry of a lost hand-in response should recover the existing order, not create another.

For example, a chef opens a draft PR, asks "Should the narrow layout use a drawer or keep filters inline?" and ends its turn. The owner receives an unread-turn notification and reads that ordinary response. Nothing parses the question into a required blocking state. The owner replies "Keep the filters inline." While another order is cooking, the reply shows received locally and waiting for capacity. It later reaches the same chef; a subsequent turn updates the draft PR. If the kitchen disconnects between submission and acknowledgement, the owner sees delivery uncertain until reconciliation. Resending as a new message remains an explicit action when uncertainty cannot be resolved.

Recommend unread completed-turn notifications as the reliable initial signal, plus actionable operational failures such as missing login. The owner may mute individual orders. A turn ending without useful prose still shows its observed end and error, if any. Narration is shown only when supplied by the CLI. No narration does not mean no work. Preview links come from actual output or an owner/chef-supplied URL; their reachability from the owner's machine is a separate unknown. Spend displays source, observation time and whether it is approximate, known or unavailable.

GitHub observation should retain project, repository, PR number, branch/head and observation time. Clone inspection and transcript URLs can suggest PRs; a miss permits manual attachment. A URL alone may refer to somebody else's PR, so uncertain associations need visible provenance and correction. Owner messages, failed CI, conflicts, and reviews from the owner or someone with write access can resume the chef. Other commenters' messages are visible for forwarding. Repeated polls must not repeatedly wake the same news. A new head requires fresh CI observations. Neither PR discovery nor review text supplies a completion verdict.

### Alternative and owner choices

Advisory question detection could highlight "Possible question" in the last response and issue filtered notifications. It reduces reading for owners with many orders, but can miss implicit questions and interrupt for rhetorical ones. It must never gate dispatch, declare readiness, replace unread access or require a structured chef response. A second materially different notification policy is owner-selected subscriptions to PR and operational events only; that is quieter but can leave ordinary questions unnoticed until the owner opens the conversation.

Open choices: include advisory detection or start with unread turns alone; which events notify by default; per-order muting and notification channels; whether the owner prefers all unread turns or explicit subscriptions. These choices remain unanswered. Existing [intake](../internal/intake/design.go) and [pull-request types](../internal/pulls/pulls.go) supply useful precedents, not a kitchen observation implementation (E1, E5).

## 2. Preparing a fresh persistent home

### Recommendation

Offer rerunnable local preparation over SSH and a shell using the same environment as chef launch. A proposed kitchen mode of the existing client registers the machine using its established connectivity. No command spelling in this document is a runnable interface. Current `osmia client` accepts workstream slots, not kitchen setup (E2).

A first-day journey would proceed as follows:

1. The owner chooses a persistent kitchen root outside the personal home and its instruction-bearing ancestors where practical. Preparation identifies the intended home and displays its resolved location. It refuses unsafe destination indirection rather than following it into another home. This is configuration separation, not filesystem isolation or another OS account.
2. Preparation inventories the installed Claude and Codex versions, git and GitHub tooling, shell, signing and SSH/keyring support, language/version managers, Docker access and relevant project tools. Preserve a usable PATH and tool environment while overriding personal configuration redirects. Do not copy the personal home wholesale. Report missing components by capability, without dumping environment values or auth files.
3. Osmia acquires an intended approved skills source revision. The supplier's proposed synchronization receives the explicit target home, installs the entire curated catalog and short ordinary user index, and reports completion or an actionable failure. No agent selects a restricted subset at hand-in. A failed sync leaves the new chef pending repair; it must not be called a successful curated installation. This preparation result is an environment diagnostic, not a certificate of chef readiness.
4. Launch configuration must make both lead and helper CLIs use that same home. Candidate destinations are Claude's `.claude/skills` and `.claude/CLAUDE.md`, and Codex's `.agents/skills` discovery tree and `.codex/AGENTS.md` user instructions. Codex version compatibility with `.codex/skills` needs supplier and installed-version confirmation; installing duplicate trees blindly could load duplicates. These are proposed mappings, not demonstrated final destinations. The supplier owns the final catalog-to-destination mapping.
5. Check inherited `HOME`, `CODEX_HOME`, `CLAUDE_CONFIG_DIR` and XDG redirects, shell startup files, parent-directory instructions, repository instructions, CLI plugins and bundled/administrator skill sources. A home variable alone does not prove separation. Disable automatic Claude memory and default MCP loading through supported version-specific controls, still unverified here. Describe unavoidable administrator or repository sources honestly. Do not promise that the curated set is every skill a CLI can load.
6. Inspect supported same-machine login reuse without reading secrets into reports. Prefer supported local auth providers or keyring access when usable under the kitchen environment. Repair a missing or expired login inside the preparation shell using the CLI's own supported flow. A separate kitchen login is the fallback when reuse is unsupported, not another OS account. Order creation may proceed while authentication is missing; execution waits with a specific repair reason. Repair preserves clones, notes, caches, sessions and the conversation.
7. Offer an optional ordinary setup order for the selected apps. The owner may skip it and submit real work. Starting it consumes ordinary capacity and budget. It does not install a hidden prep role or make real work wait for a readiness report.

Helper behavior needs an explicit check for Claude leading Codex, Codex leading Claude, and same-backend helpers where used. A child process can inherit environment while a login shell or CLI setting redirects it elsewhere. Test the instructions actually discovered by each helper and the tool and auth paths it uses. The same tests must distinguish an inherited kitchen index from repository or administrator guidance. No Osmia helper tool or reporting endpoint is supplied.

Login mechanisms remain unknowns. A local Codex auth-file link, Claude refresh behavior that may replace symlinks, setup tokens, simultaneous refresh and keyring access were hypotheses in the handed brief. None is an approved dependency. Do not make shared concurrent refresh a prerequisite, link auth material without evidence of supported behavior, distribute credentials from the server or blindly copy refreshable sessions between machines. GitHub access, git signing, SSH agents, Docker configuration and version managers may depend on the real home or interactive session. Diagnostics should state "login repair needed" or "signing unavailable", never print tokens or private configuration. A login that works in the owner's shell is not proof it works in either chef CLI or helper.

Proposed optional order wording, editable by the owner:

> Explore the selected applications, get them running where practical, and record useful startup, dependency, check and preview instructions in the shared project notes. Explain anything you could not exercise. Choose your own approach and helpers. If a repository improvement is useful, create and maintain a PR through CI and review; leave merging to me.

The wording authorizes ordinary PR work without requiring one. A no-PR setup order remains available until dismissed. Preview access needs an owner choice such as an existing tailnet route or SSH forwarding. No automatic port publication or reachable app is promised.

### Alternative and owner choices

Leave project preparation to the first real order. This saves a separate interaction and prepares only what the request needs, but the first result may arrive later and environment work shares its cost. Optional setup is useful when several future orders will use the same projects; it can also become stale or start services that later chefs must coordinate.

Open choices: offer the optional first order and with what initial text; how previews should be reached; what diagnostics the owner wants during preparation. Supported credential reuse and instruction discovery require machine evidence, not a product vote that declares them working. The source supports a host execution candidate but not this environment contract (E3, E4).

## 3. Turning review into learning

### Recommendation and concrete example

Keep notes as ordinary editable files shared by kitchen chefs. Recommend one short kitchen index linking project-named notes and a small general-notes file. Neutral task context can point to those ordinary notes without exposing orchestration identities. Notes are fallible local knowledge: chefs can correct, reorganize or delete them directly, with no service approval queue. Avoid copying the curated skills routing index into the notes index or treating notes as higher authority than repository instructions.

Suppose an owner reviews a change spanning a dashboard repository and its API repository. The chef's screenshot looked correct, but the dashboard had silently connected to an old API process on a shared port. A clean start also needs a generated fixture that the repository does not document.

| Lesson from that review | Proposed destination and action | What the next chef receives |
| --- | --- | --- |
| This machine's API occupies a particular port, and this project's fixture command is needed before previewing | Freely editable project note with the observed command, process context and limits of the observation | Shared notes when relevant; a later chef checks whether the advice still holds |
| Every contributor needs the fixture step or a startup script that rejects the wrong API | PR in the affected target repository, adding instructions or fixing its startup behavior | Normal repository files after the owner merges and the later clone includes them |
| Across projects, evidence should identify the build and data source actually exercised | A skills PR proposing chef-compatible verification wording and an example with its support resources | Approved copied guidance after owner merge and the next pre-new-chef synchronization |

The repeated cross-project problem justifies discussing reusable guidance; one review comment alone does not become a universal rule. An example skills PR body could say: "A preview can connect to an older local service and appear to validate this branch. Ask the author to identify the build and service exercised and disclose untested paths, with examples for local previews." It must leave verification approach and readiness to the chef. It must not require a separate verifier, service-recorded evidence, factory `done` calls or a completion schema. The service-oriented verification skill in the pinned evidence is not suitable unchanged (S3).

Skills and its curated list and user index change through an ordinary PR on a separate order clone/branch. The owner alone merges. Installed copies must not write through into the shared skills source checkout. An unmerged skill experiment can inform discussion but is not an approved catalog update. Osmia would acquire the owner-merged source revision and invoke the supplier sync before the next new chef; that chef sees the approved copied update and recorded source provenance. A quiet older chef may encounter the refreshed shared content on resume. Neither side promises a per-order frozen catalog. If the improvement is outside the supplier's curated catalog, a skill merge alone does not add it to the kitchen; the catalog proposal needs owner review too.

Recommend an optional ordinary closing invitation such as "Any useful startup or review lesson belongs in the notes; propose reusable guidance through a PR if warranted." It is guidance, not a required turn, reflection report, extra paid role or cleanup gate. The chef can already record a lesson during work, without waiting for closing time.

### Alternative and owner choices

Make reflection entirely owner-prompted. This avoids routine closing cost and speculative rules but makes useful learning depend on the owner noticing it. For organization, a single chronological notebook is a different viable alternative to project notes: easier to append to, harder for the next chef to find current advice and easier to confuse across projects. An optional private notes remote aids recovery but adds sync conflicts and an owner decision about what may leave the machine. No notes remote means fewer chores and possible loss on machine failure.

Open choices: include the closing invitation; project notes versus a chronological notebook; whether to use a notes remote and its scope. None limits free editing or turns an unmerged skills proposal into approved content.

## 4. Interruption, reconnect and protected cleanup

### Recommendation

Show the known reason work cannot run and the retained state, with explicit actions to repair login, wait, retry, interrupt, dismiss or start fresh as appropriate. A process ending leaves the chef's directory and conversation available. Native resume is preferred; if unavailable before any new work starts, offer a clearly identified replacement conversation using the same directory and prior transcript. Do not present replay as native continuity or assume a transcript restores hidden model state. Preserve the original conversation alongside the replacement's provenance.

Separate durable server state from recoverable local state:

| Proposed retained state | Location and recovery limit |
| --- | --- |
| Pinned request/projects, owner messages, accepted wakes, conversation received so far, PR associations and timestamped observations | Server kitchen records; must survive service restart and design-session deletion |
| Native session IDs/files, transcripts not yet uploaded, order clones, uncommitted/unpushed changes, process records and buffered receipts | Kitchen machine; must survive process restart/reboot if its disk survives |
| Shared notes, copied skills/index, caches, auth and tool setup | Persistent kitchen home; retained across orders; not part of order cleanup |
| Pushed branches, PR reviews, CI and remote resolution | GitHub; aid reconstruction but do not include unpublished changes or unuploaded conversation |

A disconnected server view may have only a transcript prefix. Reconnect must reconcile local running sessions and pending receipts before dispatching another chef. Proposed durable event identities, client-side journals and delivery receipts are outside the chef, with exact schemas still open. They must distinguish message acceptance, local receipt, submission and observation. When a wake arrives during a running turn, retain it; resume or present it through the supported CLI path without launching a concurrent duplicate lead. Do not assume either CLI supports live message injection.

Consider a crash after the chef pushed a branch and before a PR URL was uploaded. Replaying the whole request could create another branch or PR. Reconciliation should inspect the existing clone/session and observed GitHub identity before a new turn. CLI launch acceptance can also be uncertain after a lost acknowledgement. Do not start a second process merely because the server has no running record. Replayed CI polls, repeated authorized reviews and reconnect resends need deduplication; exactly-once network delivery is not a credible promise. If no evidence settles whether a message was submitted, expose that uncertainty and give the owner a resend choice. A rejected native resume is a safe fallback only if it proves that no work began; an arbitrary runtime failure is not such proof (E3).

The kitchen must not inherit the current workstream client's lease-loss cancellation or an arbitrary 45-minute deadline. Current cancellation after the grace window is inspected behavior (E2), not a kitchen policy. No automatic stuck verdict follows from silence or cost. The owner can interrupt, dismiss or start a new linked order.

### Capacity, limits and pause

| Retained default | Proposed explanation and repair in the order view |
| --- | --- |
| One active order, owner-adjustable | "Waiting for capacity" with active orders shown. Quiet conversations use no active slot. Lowering capacity should hold new starts rather than evict active chefs; this adjustment detail is a recommendation. |
| Provider usage limit rests the order | Show provider/reset evidence if available and the next possible retry or "reset unknown". Preserve queued replies, clone and conversation. Do not silently switch provider or chef. |
| Daily budget exhaustion and soft pause | Hold new starts and wakes; active work continues. Include kitchen costs in the shared daily view, with unknown/approximate portions visible. Existing daily pause uses a local-day boundary (E6); disclose that boundary if reused. |
| Hard pause or explicit interrupt | Request an external resumable stop. Show requested versus confirmed stopped. An offline machine may not receive it immediately. Preserve state, and make later resume subject to current pause, budget and capacity. |
| Optional order cap, off | Enabled cap requests a stop while retaining resumability. Approximate or delayed cost cannot support a promise of an exact dollar ceiling. Show enforcement limits, including helper spend that cannot yet be attributed. |

No new work starts until relevant holds clear. An active chef can finish after daily exhaustion, so displayed daily totals may exceed the limit. Provider reset, owner resume and a message arrival are distinct events. Retried work still goes through current holds. Apps left by quiet chefs may keep running and using ports; chefs coordinate these shared services. Active-slot accounting is not process cleanup.

### Outage, retry and retention alternatives

Recommend letting an already active chef continue during a server outage, recording observations locally and admitting no new server-dispatched work. It protects useful progress and matches a persistent local workspace. The cost is delayed owner instructions, hard pause and budget knowledge. A local enabled cap can be honored only with supported local accounting and stop capability. The page must say "pause pending; kitchen offline" rather than claim a stop. This recommendation remains an owner choice.

The materially different alternative is resumable interruption after a bounded outage grace period chosen by the owner. It reduces unattended work and makes loss of server control less prolonged. It can interrupt useful work during a network fault, and interruption may leave subprocesses or side effects unresolved. It cannot promise a clean stop merely because a connection vanished. Neither policy deletes a directory, starts a replacement or migrates machines.

Recommend retrying provider-rested orders at a provider-reported reset, subject to current controls, with a visible cancel/wait/retry action. Where no reset is known, recommend bounded backoff with the next attempt shown and an owner hold option. An alternative is owner-only retry after every usage limit: predictable expenditure and attention, but unattended work stays idle. Timing, retry bounds and override behavior remain open product choices rather than inherited workstream role fallback rules.

The one-week retention interval itself is retained. Recommend that a wake before cleanup cancels pending removal, continues the same chef and starts a new week after its final post-resolution turn. The alternative is to accept late work into a new linked order and retain the original until its existing expiry. That keeps the cleanup date predictable but loses native conversational continuity sooner. After workspace removal, follow-ups are linked new orders under either policy. Multi-PR work has no final expiry while associated work remains unresolved; no-PR work requires dismissal. Merge or closure is an ordinary fact for final notes or remaining work, not a machine-interpreted final report.

Before removal, inspect all order clones for uncommitted and unpushed work and identify the order's remaining processes. Ask before deleting unpublished work. If local state cannot be inspected safely, recommend deferring deletion and showing the reason. An alternative is explicit owner-authorized discard of potentially unpublished work after a warning about the unknowns; it risks irrecoverable loss. Do not interpret offline status or retention expiry as that permission. Process cleanup needs verifiable order ownership; do not kill processes by shared port, executable name or an unverified reused PID. Stop only identified order processes, leaving unrelated machine processes, other orders and the shared home intact. If ownership is unclear, leave the process and request inspection. Retain conversation after successful workspace removal.

Lost local disk is different from an offline kitchen. Show which transcript prefix and PR facts remain on the server and which local state is unavailable. Remote branches and an optional notes remote may reconstruct published work; they cannot recover unpushed changes, missing sessions or unbacked notes. A new linked order on a replacement machine is an explicit owner action, not automatic migration.

Open choices: continuation versus interruption during outage and the grace period; local cap/pause limitations; provider retry policy; retention-week wakes; cleanup when inspection or process ownership is uncertain. No capability trial for interruption, process ownership or native resume ran here.

## Proposed supplier and consumer seam

Osmia owns home selection/preparation, acquiring the intended approved source revision, invoking synchronization before a new chef, launch/resume/helper environments and the owner-facing journey. Skills owns the curated catalog, copy-based synchronization design, user index, chef verification and PR guidance. Neither member implements the other's work in this investigation.

Available supplier evidence is the four pinned source records S1-S4 and the shared ratified design contracts. The accessible factory record inventory contains no completed supplier dossier or installer draft. The table therefore records consumer expectations and unresolved assumptions, not an assertion that a supplier package was delivered or executed. Its eventual handoff should provide a stable artifact revision, inspected source revision and provenance for its drafts. Both members can complete design with that absence explicit; no peer implementation is a dependency.

| Interface topic | Skills supplier responsibility | Osmia consumer responsibility and open assumption |
| --- | --- | --- |
| Inputs and provenance | Specify explicit target-home input, catalog/source assumptions and a catalog-to-destination mapping | Prepare the designated home, acquire an approved source revision, retain its provenance; exact command and acquisition/update policy remain proposals |
| Fresh installation | Complete independent copies of the full curated content, local supporting resources, licences/attribution and short indices for both agents | Invoke before a new chef; validate effective discovery by lead and helper CLIs. Candidate locations above await supplier/version confirmation |
| Neutral content | Exclude factory, hill-climb evaluation and spoken-reply guidance; adapt verification; make PR work ordinary authorized work with owner-only merge | Supply neutral brief and repository context, without design transcript or service mechanics; retain repository instruction authority |
| Managed ownership | Identify installed resources and distinguish them from unmanaged content | Reserve supplier-managed destinations without treating the entire home as disposable; ownership-record format remains open |
| Repeat/refresh/drop | Repetition converges; refresh managed copies and remove dropped managed skills; install has no runtime dependency on the source checkout | Synchronize before each new chef, including an approved learning update. Shared-home refresh can affect quiet chefs on resume |
| Preservation | Preserve notes, credentials, caches, sessions, unrelated configuration, unmanaged content and other homes | Prevent inherited redirects or parent discovery from defeating separation; describe bundled, administrator and repository sources honestly |
| Unsafe destination | Actionable failure for paths redirected outside the designated home and unmanaged collisions, without destructive replacement or successful-partial claims | Show what needs repair and retain pending orders; do not run a new chef as if synchronization succeeded |
| Interruption | State what may be partially installed, how to inspect/rerun safely and caller-visible success/failure behavior; do not assume transactionality | Keep a failed or interrupted preparation pending, preserve other home content, retry only with the documented recovery path |

No installer implementation, manifest schema, migration, endpoint or exact invocation is fixed here. S1's symlink installer, skips for absent directories and existing entries cannot satisfy fresh independent copies, refresh and managed removal. S2 supplies inventory evidence, not the final curated selection. S3 requires service evidence and reporting, so the chef adaptation remains supplier content work. S4 permits only requested publication actions, so the ordinary order wording must authorize PR creation and maintenance. A merged skill update reaches new chefs through approved acquisition and copy synchronization, never by editing installed links into shared source.

The pinned agentcore dependency and current adapter expose possible reuse seams (E3, E4). This investigation demonstrates no new upstream capability gap. Bare execution, both native resumes, external transcript observation and helpers remain unvalidated against that pin and installed CLIs. A later demonstrated dependency gap must be recorded in [the architecture gap list](architecture.md#agentcore-gaps) for owner consideration. No pin change, internal copy or agentcore assignment is proposed.

## One connected order journey

The following is a proposed walkthrough, not a run result. The example owner selects a dashboard and API from the registry. The brief asks for inline filters and an endpoint that persists them. These example projects illustrate multi-project work; they do not change this design workgroup's selected members, Osmia and skills.

| Step | Owner, chef and observed result in the proposed journey | Branch and consequence |
| --- | --- | --- |
| 1. Prepare | Owner connects a dedicated machine in kitchen mode. Local preparation creates a fresh persistent home, obtains approved skills content and attempts supported login reuse for both CLIs and helpers. Optional app preparation records startup notes. | Missing login leaves a visible repair reason; the owner can still create the real order. Repair in the kitchen shell preserves its state. Skipping the optional order puts preparation in the real task. |
| 2. Pin and hand in | In the design page the owner selects both projects and Give brief to kitchen. The preview identifies the brief revision and selected projects. A retry or stale preview must not silently hand in a newer brief or duplicate the order. | Direct hand-in accepts plain text and issue/PR links with registry selection and the same immutable-request boundary. Later design edits are explicit messages or a new order, not automatic updates. Deleting the design session preserves the snapshot. |
| 3. Compare if selected | Both creates references to that common brief and the workgroup and kitchen attempts. Kitchen context contains only the neutral brief and repository context. Workgroup handoff can retain its ordinary transcript. | Both is only for owner-owned repositories, never new repositories. On a Jev project the compared workgroup still waits for the owner before landing. Kitchen queuing does not block workgroup start; neither answer is copied to the other attempt. |
| 4. Queue | The chosen kitchen is offline or already cooking another order. The order shows accepted and queued with the reason. When contact, authentication, capacity and controls permit, the same order begins with separate project clones and actual starting commits recorded. | A server-unreachable browser must show hand-in unconfirmed rather than accepted. Retrying an uncertain response should recover the prior request. A busy machine may report local receipt without starting a chef. |
| 5. Work | The chef chooses Claude or Codex under the selected profile, uses helpers as it sees fit, starts the apps and opens a dashboard draft PR. Conversation shows available narration; Activity shows timestamped observations and a real preview URL if discovered. | Quiet chef and running app are compatible. Offline observations become stale; no automatic stuck or done verdict appears. The native/helper environment and loaded content still require future validation. |
| 6. Question and reply | The chef asks drawer versus inline and ends a turn. Unread response draws the owner's attention. The owner replies inline. The reply can be server-queued, locally waiting for capacity, submitted, or uncertain. | No question parser is required. Delivery waits through offline/busy periods without losing the reply. Reconnect reconciles submission before resending; a later turn updates the dashboard PR. |
| 7. Multiple PRs and review | External observation finds the dashboard PR from its clone. The API PR is missed, so the owner attaches it manually. Each association shows repository/head provenance. Failed CI on the API and a write-authorized review wake the same chef. | A reader-only comment is available for forwarding. PR opening does not retire the chef. Repeated observations do not duplicate turns. One PR resolving leaves the other and its conversation available. |
| 8. Interrupt and reconnect | Owner interrupts during a fix, or a reboot/provider limit ends the process. Clones and conversation persist. On return the client reconciles running work, buffered messages and remote side effects, then tries supported native resume. | If resume is unavailable before work starts, label a replacement conversation using the same directory and prior transcript. If launch or push outcome is unknown, reconcile or expose uncertainty before retrying. Provider rest, daily budget, pause and capacity remain separate holds. |
| 9. Learn from review | The old API process explains misleading preview evidence. The chef records the local port/fixture discovery, proposes target-repository startup improvements if needed, and may propose reusable verification guidance in a skills PR. | Notes are editable immediately. Only owner-merged repository/skills changes become shared reviewed instructions. The next new chef receives an approved skills revision through copy synchronization, without rewriting shared source. Reflection is optional. |
| 10. Choose and resolve | The owner reviews PRs, chooses an attempt or requests synthesis, and merges or closes as appropriate. Resolution arrives as ordinary news; the chef has an opportunity for final notes or remaining work. | Both can leave two sets of PRs. Closing/abandoning the losing attempt requires owner action. No automatic winner, merge or losing-PR closure follows from metrics. All associated work must resolve before final retention. |
| 11. Retain and clean up | One week follows the final turn after completion. Inspection checks every clone and order process before removing workspace; conversation remains. A later request becomes a linked new order. | A no-PR order, including app preparation, stays until dismissed. Ask before discarding unpublished work. If offline or ownership is unclear, recommend deferring cleanup. A wake during the week follows the still-open retention choice. |
| 12. Lost machine | Server messages, received transcript and observed PR facts remain available; local disk content may be gone. Owner may start a linked order on a prepared replacement using published branches. | No promise of recovering unpushed work, native sessions or local-only notes. No automatic migration or duplicate chef. |

For comparison, show queue time and owner waiting separately from time to first PR and merge. Include approximate cost with coverage, owner interactions, first CI result, review changes, diff size, model, available skills/source provenance and actual starting commits. The existing workgroup may pin its base later at ratification, so equal commits are not promised. Published attempts can see one another; flag observed cross-reference evidence instead of pretending isolation or calculating a rigorous winner score. The owner records the preferred result and reason.

Kitchen-only new-repository creation follows existing creation semantics, with a neutral task to establish runnable code and checks. It does not copy the workgroup's fixed first-unit wording to a chef. The current design-start code explicitly adds such a line for workgroups (E1). This is a separate branch from Both, which remains unavailable for new repositories.

## Future validation through the actual product path

No machine preparation, authentication/refresh, installed instruction discovery, model/helper session, signing, live order, push, PR, interruption or reconnect was exercised in this investigation. The following are future observations to collect only after owner authorization. They are not successful tests, implementation assignments or a dormant build graph.

A later authorized implementation needs a unit responsible for connecting the actual product path, not just independently testing its parts. Begin at the owner's real design/direct hand-in entries and preparation/client entry on a dedicated intended machine. Follow the same request through the supplied installer design, installed home, native lead/helper sessions, conversation and actual GitHub observations. Record CLI versions, approved skills artifact/source revision, redacted environment provenance and actual repository commits. Keep credentials and private session material out of reports.

| Connected exercise after authorization | Observable evidence needed |
| --- | --- |
| Empty home, repeat sync, refresh and dropped skill | Supplier walkthrough maps actual curated content and support resources into both agents' intended trees and indices. Confirm independent copies work after source checkout becomes unavailable, repetitions converge and dropped managed content disappears. Preserve notes, sessions, auth, unmanaged entries and personal home. Unsafe redirects/collisions fail actionably; interrupted sync does not falsely claim completion. |
| Installed lead and helper environment | Claude and Codex, including cross-backend helpers, discover the supplied index and curated content through their real launch path. Inspect parent/repository/admin/bundled sources and redirects. Confirm effective Claude memory and MCP defaults. An independent fixture that bypasses chef launch does not establish this. |
| Same-machine login reuse and repair | Validate supported reuse, subsequent refresh and missing/expired repair for installed versions, including helper invocation and git/GitHub/signing. Unsupported sharing falls back without deleting state. Record outcomes without secrets; another machine's copied login is not a substitute. |
| Pinned multi-project hand-in and Both | Submit at actual owner entries, retry a lost response, edit/delete the design session, and verify the stable snapshot and selected projects reach the client. Confirm the kitchen lacks transcript/factory context. Queue it offline/busy while the workgroup starts; a compared Jev project cannot land before owner review. Direct and new-repository branches retain their restrictions. |
| Ordinary question through PR update | Observe the actual CLI's turn and question without a reporting tool, owner unread notice, accepted reply, client receipt/submission and later update of an associated PR. Disconnect around delivery and show uncertainty accurately. Discover one PR and manually attach another; deliver failed CI/authorized review once per relevant event while keeping other comments for forwarding. |
| Stop, outage and provider rest | Interrupt around session start and around a push/PR side effect, reboot and reconnect. Demonstrate no concurrent duplicate lead and reconciliation before retry. Distinguish proven native resume from labelled transcript fallback. Exercise the chosen outage policy, provider rest, adjustable capacity, daily exhaustion, soft/hard pause and enabled approximate caps with helpers. |
| Learning through the next chef | Follow a real review lesson into local notes or a reviewed target change and an owner-merged skills PR. Acquire its approved revision, synchronize and start a subsequent chef through the actual client. Show copied approved content, unchanged source checkout and no installation of an unmerged proposal. |
| Final resolution and cleanup | Resolve multiple PRs individually, deliver final news and retain final-turn access; dismiss a no-PR order. Use an accelerated retention clock without changing its semantics. Test the chosen retention-wake policy, dirty/unpushed clones, unavailable inspection and unrelated processes. Preserve conversation and shared home. Document irrecoverable local loss rather than declaring reconstruction a resume. |

Development checks continue to follow [Validate as a mason](testing.md#validate-as-a-mason) and charter rule 1. The service owns required check selection and the full check gate. A passing source check would not validate these machine capabilities. Repository tests use fake providers/agents/GitHub and must not launch live orders or publish; any later live capability exercise needs its own authorization and intended environment.

## Evidence register

These references support current-behavior claims and explain the proposed seams. Reading source is inspection, not proof of operational capability.

| Reference | Inspected source or durable evidence | Finding and consequence |
| --- | --- | --- |
| E1 | [design_start.go](../internal/intake/design_start.go), `DesignStartIntent`, `PreparePinnedDesignStart`, `HandoffTitleBody`, `MemberHanded`; [design.go](../internal/intake/design.go), `StartDesignWorkgroup`, `DesignTranscriptHeading` | Workgroup start pins a brief revision and project intent, checks a changed revision and builds handed input including transcript. A new-project workgroup gets fixed first-unit wording. Kitchen snapshot/neutral context needs a separate path; workgroups retain their behavior. |
| E2 | [client.go](../internal/cli/client.go), `clientUsage`, `parseClient`; [registry.go](../internal/fleet/registry.go), defaults, `Hooks`, `Connect`; [client connection handling](../internal/fleet/client/client.go), `watchGrace` | CLI is foreground workstream slots with clone/session/unsent-file storage. Fleet uses heartbeats, a two-minute default grace and reattachment hooks; a live node cannot take a second independent connection. Client cancels running turns after contact exceeds grace, keeping files. Reuse connectivity selectively; these are not kitchen recovery guarantees. |
| E3 | [execution.go](../internal/coreadapter/execution.go), `ExecutionSettings`, `translateTurn`; [continuation.go](../internal/coreadapter/continuation.go), `CheckResume`, `ErrNotStarted`, `ErrResumeUnavailable` | Existing execution sends factory role/system prompt, allowed outcomes, MCP/tool grants and `VCSAccess: false`. It explicitly refuses Codex native resume and can select history replay when resume is unavailable. This wrapper is not the trusted-chef launch contract; unknown acceptance of work cannot justify blind fallback. |
| E4 | [go.mod](../go.mod); [boundary.go](../internal/coreadapter/boundary.go), `CoreEngine`, `NewEnforcer`; [architecture gaps](architecture.md#agentcore-gaps) | Pin is `github.com/kpenfound/agentcore v1.2.5-0.20261205180507-e59432c90041`. CoreEngine wraps its runner and supports a host-none enforcer. Existing documented remote-session limits do not prove new kitchen capabilities or an upstream blocker. No dependency change or new gap is demonstrated here. |
| E5 | [pulls.go](../internal/pulls/pulls.go), `PullRequest`; [landing.go](../internal/delivery/landing.go), `LandDecider`, `LandWorkstream`; [land_approval.go](../internal/delivery/land_approval.go), `ApproveAndLand` | GitHub types carry repository/head/commit and merge/closure facts. Workstream landing has owner and Jev decision paths. Kitchen PR observation and the Both owner-wait exception must be designed explicitly rather than inheriting a Jev landing decision. |
| E6 | [daily_budget.go](../internal/service/daily_budget.go), `enforce`, `localDay`; [budget.go](../internal/service/budget.go), `sumCosts`; [pause.go](../internal/service/pause.go), `setPause`, `stoppable`, `continueStopped` | Existing daily accounting distinguishes known and unknown costs, sets a soft pause and clears it at the next local day. Existing pause tracks and stops factory turns and queues continuation. These are reuse candidates; kitchen attribution, scope and local enforcement still need design/validation. |
| S1 | [Global installer at c2139f4](https://github.com/kpenfound/skills/blob/c2139f49d0858b5aa281d7acd4195ebe9718aeab/setup-global.sh); factory source `source-54e0ef8c1c2af93b1a0b621c847555f8fb0e414d2125a91b4a33d76a11512d44` revision 1 | Links a small list into existing target trees and skips absent directories/existing entries. It does not demonstrate the proposed copy synchronization contract. |
| S2 | [Inventory and conventions at c2139f4](https://github.com/kpenfound/skills/blob/c2139f49d0858b5aa281d7acd4195ebe9718aeab/README.md); factory source `source-1d7f616bfefad8fd886f92183f44978414c69e997c4284a2d10440c47009e933` revision 1 | Catalog and attribution/support-resource conventions are available evidence. The final chef inventory and supplier artifact revision are unconfirmed; historical counts do not decide selection. |
| S3 | [Verification at c2139f4](https://github.com/kpenfound/skills/blob/c2139f49d0858b5aa281d7acd4195ebe9718aeab/verification/SKILL.md); factory source `source-fdd2606cb08da52340d5a03d871b1d1d39bc27631b01d5cd0345423c75ea1baf` revision 1 | Guidance requires service-recorded runs and factory reporting. The supplier's chef-compatible form must preserve real-product evidence and honest limits without those dependencies. |
| S4 | [PR writing at c2139f4](https://github.com/kpenfound/skills/blob/c2139f49d0858b5aa281d7acd4195ebe9718aeab/pr-writing/SKILL.md); factory source `source-65b65ff33ac90f7ee3f04ba74f9ed3f670d28518682d98f50880a02a29b2d627` revision 1 | Publication actions are request-scoped. Neutral ordinary job wording should explicitly include creating and maintaining PRs through CI/review, with merge reserved to the owner. |

The accessible record listing contained the spec, plan, handed brief, seal/base and source evidence, with no prior unit reports or check results. External memory was degraded. No unavailable supplier result or machine capability is inferred to have succeeded.

## Discussion remains open

| Topic | Recommendation to discuss | Material alternative | Decision still with the owner |
| --- | --- | --- | --- |
| Watching work | Conversation and unread-turn attention, separate timestamped Activity | Advisory question highlighting, or subscriptions with no general unread notification | Detection, event selection, muting and notification channels |
| First day | Rerunnable preparation plus optional ordinary app order | Preparation entirely within the first real order | Offer/text of setup order and preview access |
| Learning | Editable project notes and optional closing invitation; owner-merged skills PRs | Owner-prompted reflection and one chronological notebook | Invitation, organization and optional notes remote |
| Recovery | Continue active work offline, reconcile explicitly, visible scheduled retry, cancel removal on retention-week wake, defer unsafe cleanup | Resumable outage stop, owner-only retries, linked late orders, explicit informed discard | Outage grace and control limits, retry policy, retention wakes and uninspectable cleanup |

Costly published APIs, record formats and migrations also require owner consideration before implementation. This investigation leaves those choices unanswered and the implementation hold intact.
