# Hearsay integration

Osmia supports the complete local workflow without Hearsay. With Hearsay, it
does two independent things:

- **It pushes decisions.** Hearsay becomes the record of how decisions are made
  about each project Osmia runs: changes to a project's shape, feature
  decisions, the charter and the manager's judgment calls. The service
  posts them to Hearsay's `work` push source. Factory internals stay in Osmia.
- **It reads.** Role turns and the manager's watch read Hearsay's decision log,
  spec documents and the rest of its context through the read API.

No project design, merge dependency, amend or cancel depends on Hearsay being
configured or available. Workgroup conversations, workgroup specs, questions and
owner decisions remain authoritative in Osmia's local trace, and Osmia has no
build dependency on a Hearsay checkout. Hearsay's own documents define the
request shapes and configuration this page relies on:
[the connector contract](https://github.com/kpenfound/hearsay/blob/main/docs/connector-contract.md)
and [configuration](https://github.com/kpenfound/hearsay/blob/main/docs/config.md).

## Push, and who decided

Only deterministic service code writes: lifecycle steps, entity map
re-seeds and the owner's own gates. No model turn writes to Hearsay,
and Osmia adds no agent tool for writing. Agents keep `assert` as it is.

Publishing is off unless `[hearsay.publish]` is configured
([configuration](configuration.md#publishing-hearsaypublish)). It names two
Hearsay `work` sources and the publisher agent that posts to them:

| Source | Holds | Authority |
|---|---|---|
| **work source** | `project`, `workstream` and `update` records, plus what the manager, a committee or Jev decided | Documents and decisions are **inferred** |
| **owner source** | `document` and `decision` records the owner stands behind, for the projects and workstreams the work source holds | Documents and decisions are **ratified** |

**Authority comes from the source, never from the author.** Everything the owner
decides goes to the owner source, with the owner named as `author` through the
publisher agent, which Hearsay lists as an `attributor`. Everything the manager,
or a committee decides goes to the work source and stays
inferred, even when it names the owner or says `decider: owner`. A decision Jev
made is never the owner's: it goes to the work source with no author. A manager's
relay of a ruling is never posted as a ruling: the ruling is posted once, from
the gate that decided it, to the owner source when the owner decided and to the
work source when Jev did. Hearsay never reads the author, the
attributing poster or the decider to decide a tier.

## What is posted

**Shape of the project**

| Record | Kind | Source |
|---|---|---|
| A registered project, with the owner as `author`; its removal, as a repost of the project ([how a removal appears](#project-removal)) | `project` | work |
| A workgroup's project spec (its cross-repo contract), on each member project | `document` | owner |
| A project amendment to it, with the owner's ruling; posted once on each member project | `decision` | owner |
| A subsystem added, removed, renamed or moved under a different `part_of` parent in `kb/entities.json`, naming the re-seed and its commit | `update` | work |

Nothing else from the entity map is posted: no entity owners and no entity as a
live Hearsay code entity.

**Charter**

| Record | Kind | Source |
|---|---|---|
| Every charter revision, as a revision of one project document | `document` | owner |
| A charter proposal: the rule the manager drew from a ruling, and whether the owner ratified or declined it, with the owner's note | `decision` | owner |

**Feature decisions, per workstream**

| Record | Kind | Source |
|---|---|---|
| The workstream: what the owner asked for, its core state (`proposed`, `started`, `blocked`, `completed` or `abandoned`), Osmia's own state as `status`, the pull request URL and whether it merged, and the reason for a cancellation or abandonment. A workgroup member's description names the workgroup and the other members. The pull request body is not sent | `workstream` | work |
| Each spec sealed by the owner's ratification or by an amendment the owner or the manager decided, as one revision of the workstream's spec document (`<workstream id>-spec`). An amendment produces a new seal and so a new revision | `document` | owner |
| Each spec sealed by Jev's ratification or by an amendment Jev decided, as one revision of the workstream's Jev spec document (`<workstream id>-jev-spec`), with no author ([Jev's decisions](#jevs-decisions)) | `document` | work |
| An owner ruling on an escalated question, with the question and its escalation: the passage in tension, the conflict and the options | `decision` | owner |
| An amendment the owner decided, with the change, the reason and who decided | `decision` | owner |
| A final-review finding the owner accepted at delivery instead of having it fixed | `decision` | owner |
| A plan-only amendment, decided by the manager | `decision` | work |
| A ruling, an answer, an amendment decision or a discovery disposition that Jev decided ([Jev's decisions](#jevs-decisions)) | `decision` | work |

The workstream description uses recorded terminal evidence for the current
publication to say whether it merged or closed without merging. A merged pull
request can leave newer work unresolved. Successful merge resolution and archive
still require evidence covering the current work. Publishing reads these records
without looking up the pull request on GitHub.

**manager decisions** (all `decision`, work source, inferred)

- Logged assumptions: the judgment calls the manager made without asking.
- The manager's answers to agents' questions about intent or scope. An answer that
  cites code counts as engineering and is not sent.
- Scope calls: a discovery declined or deferred, and a final-review follow-up
  pushed to later, each with its reason.

Every `decision` carries its context, outcome, rationale, rejected options,
decider (`owner`, `chief_of_staff`, which is the manager's stored name, or
`committee`), links where they exist (the spec document, the pull request URL,
the question id), and the project or workstream it belongs to. When it revisits an earlier posted decision, such as a
later ruling on the same question or a new amendment decision on the same
subject, it names that decision in `supersedes`, and the earlier one is posted
first.

**How each decision is derived.** A decision is built from the committed trace
only, by service code, and is posted under an id derived from the Osmia ids it is
about (`<workstream id>-ruling-<question>`, `<workstream id>-answer-<question>`,
`<workstream id>-amendment-<amendment>`, `<workstream id>-charter-<question>`,
`<workstream id>-discovery-<discovery hash>-<revision>`,
`<workstream id>-accepted-<review>-<finding hash>`,
`<workstream id>-followup-<unit>`, `assumption-<hash>` and
`<workgroup id>-change-<change>`). A decision Jev made carries `jev` after the
workstream id ([Jev's decisions](#jevs-decisions)). An id that would not fit Hearsay's grammar is
replaced by a hash of the same inputs.

- **Owner rulings.** Only the owner's own ruling, the first revision of the
  question's ruling, is posted, on the owner source. A ruling Jev made is posted
  on the work source instead ([Jev's decisions](#jevs-decisions)). The question is the manager's
  rephrasing the owner read, and the context carries the passage in
  tension, the conflict, what was blocked and the options put to the owner. The
  manager's relay of the ruling to the askers is a later revision and is
  never posted, as a ruling or in any other form.
- **Jev decisions.** [See below](#jevs-decisions).
- **Manager answers.** An answer the manager gave from the record is posted
  on the work source with its citations. An answer that cites a recorded code
  inspection (`inspection#…`) came from reading code and is not posted.
- **Amendments.** Only a final decision on an amendment is posted: approved
  (also when the owner overruled objections) or rejected. A request that is not
  decided yet, a debate round and a service retirement are not. The owner's
  decisions, including the manager relaying one, go to the owner source;
  a plan-only revision the manager decided, and any amendment Jev
  decided, goes to the work source. A
  later approved amendment citing the same criteria revisits the earlier one and
  names it in `supersedes`.
- **Project amendments.** The owner's ruling on an amendment to a workgroup's
  project spec is posted on the owner source, at the project, once on each member
  project under the same id.
- **Charter proposals.** Once the owner ratifies or declines a proposal, it is
  posted on the owner source at the project, with the rule the manager drew, the
  owner's ruling it came from and the owner's note. Recording the ratified rule
  in the charter posts nothing more.
- **Scope calls.** A discovery the manager declined, or kept as an
  optional suggestion, is posted with its reason, one decision per revision. A
  discovery the manager later assigns or reopens revisits the earlier call
  and names it in `supersedes`. A gap a final review found after the units
  serving the criterion had merged, repaired by a follow-up unit instead of by
  reopening them, is posted as the manager's call. Follow-ups that an
  amendment or a dependency update caused are not.
- **Accepted findings.** Each blocking finding the owner accepted by approving
  delivery is posted on the owner source, with the final review it came from.
- **Logged assumptions.** Each is posted on the work source. One that affects
  several members of a workgroup is about the project and is posted once on each
  member project; one for a single workstream is about that workstream.

A decision about a workstream links the workstream's spec document and its pull
request URL when they exist. A decision is posted after the decision it
supersedes, and not while that one was refused.

### Jev's decisions

Jev decides the owner's gates when it is confident and some of the manager's
own decisions ([how Jev decides](design.md)). A record Jev wrote carries
`jev` as its decider and the judgment record it comes from, and the trace
guarantees that only Jev's own actor writes such a record. The publisher reads
that, so a decision Jev made is never posted as the owner's, whatever kind of
decision it is. These are the kinds the publisher posts for Jev:

| Jev decided | Posted as | Record id |
|---|---|---|
| A ruling on an escalated question | `decision`, with the question, the passage in tension, the conflict and the options | `<workstream id>-jev-ruling-<question>` |
| An answer the manager gave from the record, bound by Jev's pick | `decision` | `<workstream id>-jev-answer-<question>` |
| An amendment, approved or declined | `decision` | `<workstream id>-jev-amendment-<amendment>` |
| A discovery disposition that is a scope call (declined or kept as a suggestion), or that revisits one | `decision`, one per revision | `<workstream id>-jev-discovery-<discovery hash>-<revision>` |
| A departure from the state machine's default: a transition Jev entered instead of the default | `decision`, one per departure | `<workstream id>-jev-route-<transition id>` |
| A dependency dropped: a waiver in the dependent's own trace | `decision`, one per waiver | `<workstream id>-jev-waiver-<upstream id>-<type>` |
| A ratification, or an amendment, that sealed a spec | `document`, one revision per seal | `<workstream id>-jev-spec` |

Every one of them:

- **Goes to the work source and names no `author`.** The owner source holds
  only what the owner decided, so nothing Jev decided reaches it and nothing
  names the owner as its author. Hearsay takes authority from the source, so
  these stay inferred.
- **Carries `decider: chief_of_staff`.** Hearsay accepts only `owner`,
  `chief_of_staff` and `committee`, and answers 400 to anything else, so `jev`
  is not a decider it takes. `chief_of_staff` is the manager's stored name, so the
  manager's decisions keep it here. Jev is named in the text instead: the rationale of
  a decision begins "Decided by Jev, the decision maker for the owner, with
  judgment `<judgment id>`; the owner did not decide it", and the document of a
  Jev-sealed spec is named "Spec ratified by Jev".
- **Has its own id.** The `jev` in each id keeps it apart from the owner's
  record of the same subject: Hearsay refuses an id that another source holds
  with a 409, and an owner ruling is `<workstream id>-ruling-<question>` on the
  owner source. A Jev-sealed spec is a revision of `<workstream id>-jev-spec`
  on the work source, never of `<workstream id>-spec`.
- **Is posted once.** The manager's relay of a Jev ruling to the askers
  is a later revision of the ruling and is never posted, as it is not for an
  owner ruling.

Only a departure is a decision. A default the router followed, one it committed because Jev could not answer, a move
an owner or one of Jev's gate decisions pinned, and an exit it held are not posted. A departure's text names the state
the subject left, the state it entered and the default it departed from.

A dropped dependency is posted from the waiver it recorded, not as a departure,
so it is one decision. It says the dependent goes on without the dependency, that
the shared project spec is unchanged and that the upstream is not recorded as
merged. A waiver the owner decided is the owner's decision on the owner source
(`<workstream id>-waiver-<upstream id>-<type>`), with the owner as author, not
Jev's.

A seal belongs to whoever decided what produced it. A seal an amendment
produced belongs to whoever decided that amendment; a plan-only amendment the
manager decided leaves the spec with whoever ratified the seal before
it; any other seal belongs to whoever ratified its round. Seals the owner
ratified, or that an amendment the owner decided produced, stay on the owner
source with the owner as author.

A final-review follow-up unit records no decider, so none is Jev's and they are
posted as the manager's. Contest resolutions, objection
decisions, ratification decisions and final-review triage are not posted for
anyone, Jev included; only the spec a ratification sealed is.

**Subsystem map.** The service compares each committed revision of
`kb/entities.json` with the one before it and posts one `update` on the project,
on the work source and without an author, for every subsystem added, removed,
renamed or moved under a different `part_of` parent. A subsystem is renamed when
its name changed, or when its id is gone and its primary path now belongs to a
new id. The update is dated with the revision, and names the re-seed and the commit it
seeded from. Edits to aliases, paths or
owners change nothing posted, and a re-seed that records no revision posts nothing.

### Never sent

- Turn requests and responses, tool calls and conversations.
- Costs, check and test output, and images.
- Spec drafts, committee debate rounds and amendment requests before a decision.
- Plans and footprints, unit landings, mason reports and per-unit review
  findings.
- Engineering answers that came from reading code.
- The manager's fixes to a stuck workstream (`move_workstream` and similar).
- Private role notes (`notes/`), CODEOWNERS handles, entity owners, runtime
  settings and cursors, including the publisher's digests. The records kept
  across cleanup and removal hold only what the passes post.
- Anything that came out of a Hearsay bundle. Nothing flows from Hearsay back
  into what Osmia posts, and Hearsay posts nothing to Osmia.

Exploratory sessions produce no posts.

## Delivery

**Reconcile from the trace.** There is no event queue. Each pass reads the
committed trace, computes every record, compares it with the digest of what was
last posted successfully and posts only what changed to
`<hooks url>/hooks/<source id>`, as the publisher agent. An unchanged artifact
sends nothing; a changed one is posted once. A parent (project, then workstream)
is posted before its children, and the owner source only accepts records for
parents the work source already holds, so a refused owner-source post is retried
on a later pass.

**Backfill.** The first pass after `[hearsay.publish]` is configured posts every
eligible artifact already in the committed trace. The backfill covers what the
trace holds at that moment. **The backfill boundary:** a workstream archived and
cleaned before publishing was configured is not reconstructed. Its trace is
gone, nothing was kept for it, and so its seals and decisions are not posted and
the pass reports no error for it. Archive cleanup and project removal write
nothing for Hearsay while publishing is off.

**Outages.** When Hearsay is unreachable or refuses a post, the digest stays
unrecorded, local work carries on unaffected and a later pass retries.
Hearsay's refusal of a duplicated id (a 409 that says where the id is held) is
treated the same way: nothing is marked posted. A Hearsay outage never stops,
delays or changes local work, including archive cleanup and project removal.

### Pending publication survives cleanup and removal

Archive cleanup and project removal delete the traces the records are computed
from. Publishing keeps what is still to be sent in the project's own trace,
which outlives both. Neither step contacts Hearsay, so neither waits for it,
fails because of it or changes in timing or outcome when it is down. Without
`[hearsay.publish]` neither writes anything of the kind.

**Archive cleanup.** Just before archive cleanup moves a workstream's trace
aside (after a merge auto-archive, an owner archive, or the cancellation or
abandonment of a workstream, workgroup members included), the service computes
the workstream's records the way a pass does and keeps those that are not yet
posted at their current content, as `hearsay-kept-*` documents under `hearsay/`
in the project's trace:

- its sealed spec revisions (only the revisions after the last one posted),
- its decisions, and the workgroup's project spec and amendment rulings that
  the member's trace carried, and
- its final workstream state: merged with the pull request URL, or abandoned
  with the reason.

A kept record is the record exactly as it would be posted, with the same id,
source and parents, so it holds only the content the passes post and nothing on
the never-sent list. A record already posted at its current content is not
kept. If the workstream's trace cannot be read, the cleanup waits for a later
pass, as it does for any other local read; Hearsay is never the reason.

**Reconciling kept records.** Every pass adds the kept records that no live
trace supplies to the records it computes. They are posted under the usual
digest rules, parents first, retried after an outage and after a service
restart, and their digests are recorded in the trace as for any record. Once a
kept record's current content is posted, its entry is released, so what the
trace keeps is only what is still to be sent, and later passes send nothing more
for the workstream.

**Project removal.** `osmia project remove` and a configuration reload that
drops a project both stop its runtime and close its trace. Before the trace
closes, the service commits the removal and every record of the project still to
be sent as kept records in that trace, which stays on disk. A single
service-level loop, not the project's runtime, reconciles removed projects every
15 seconds from startup: it finds the projects under the Osmia root that are no
longer active, opens the trace of each with a removal still to send, and posts
it, with the project's other pending records, under the same rules. It runs
while the project is no longer active and after a restart, and it stops
considering the project once everything is posted.

#### Project removal

A removed project is **reposted, not deleted.** It keeps its project id, name and
owner `author`, and carries the terminal core state `abandoned` and the `status`
`removed`, dated with the removal. The project is not deleted because Hearsay's
deletion of a project retracts it but leaves the records under it behind, and
those records copy the project's access: a deleted project would leave its
decision log orphaned and unreadable. As a repost, the log stays readable under
the project that produced it, and `status` tells a reader why the project's work
stopped. `abandoned` is the closest of Hearsay's core states, which have no
removal of their own; nothing about the project's own workstreams, documents or
decisions changes. A project removed before its first post is posted once, as
removed. Its repository declaration follows the project's opt-in.
Adding the project again registers a new project under a new id, which Hearsay
holds as a new project.

**Stable record ids.** Each record's id is derived from Osmia ids (project,
workstream, seal, question, amendment, discovery, follow-up and the like). The
same artifact has the same id after a service restart and on a repost, and a
reposted identical record has no effect in Hearsay. The ids are a contract:
Hearsay keeps a changed repost as a new revision of the same record, so a
document's revisions and a decision's supersession depend on them not changing.
The project and each workstream use their own Osmia ids. The charter is the
document `charter`, a workstream's sealed spec is `<workstream id>-spec` (one
revision per seal), and a workgroup's project spec is
`<workgroup id>-project-spec`, posted on each member project. A record's
`created_at` is when its artifact first existed in the trace and its
`updated_at` when it last changed there, always later than the previous post of
the same record, so a newer revision is not mistaken for a stale one.

**Cadence.** Each project runs a reconcile pass every 15 seconds. After a pass
that could not reach Hearsay or was refused, the next waits a minute. The
digests are kept in the project's trace beside the watch cursor and are never
posted. The loop for removed projects keeps the same cadence. A pass posts the project, then its workstreams, then documents, and does
not attempt a record whose parent was refused.

**Eligible workstreams** are the project's feature workstreams. Exploratory
sessions and design sessions post nothing.

**Core states.** A workstream's `status` is Osmia's own state; its `state` is
one of Hearsay's core states:

| Osmia state | Core state |
|---|---|
| no state yet (posted as `new`), `handed`, `sketched`, `in-shed` | `proposed` |
| `ratified`, `building`, `assembled` | `started` |
| any state other than `delivered` and `abandoned` while the workstream has an open owner gate | `blocked` |
| `delivered` | `completed` |
| `abandoned` | `abandoned` |

The project is posted with the owner principal (`hearsay.principal`) as
`author`; workstreams carry no `author`. Charter revisions, sealed specs and the
workgroup project spec are posted to the owner source with the owner as
`author`.

## Privacy and read access

A project is posted to Hearsay **without `repos`**, with the owner named as the
project's author. Hearsay serves such a project's records only to the poster and
the named author, so they are readable by the owner and nobody else. Naming the
owner as `author` grants access only; it ratifies nothing, because authority
follows the source. Documents and decisions on both sources follow their
project's current access.

A project can opt in to declaring its GitHub repo on its Hearsay project
(`hearsay_declare_repo` in its settings, off by default). With the project's
`upstream` set, its Hearsay project then declares
`{"source": "github", "project": "<upstream>"}` in `repos`. Its records then
become visible to everyone who can read that repository in Hearsay, which for a
public repository is everyone Hearsay knows. The opt-in is never needed to read
a private project, and Osmia does not use it, or the publisher's token, to work
around access.

Roles read through their own class credentials. Each of the worker,
orchestrator and observer class agents acts for the owner principal, sending the
owner's token with its own agent id and token, so its reach is the intersection
of the agent's grants and the owner's. The publisher agent is a dedicated
principal that only posts, and its token is never used for a read.

## Reading

A project with a configured work source reads `work:<work source>:<project-id>`
with no further setting, and a turn tied to a workstream also reads
`work:<work source>:<project-id>#<workstream-id>`. Owner-source records are served
on the work source's entity, so one read serves both sources and no
owner-source entity is read. `hearsay_scope` and `hearsay_entities` hold entity
ids; an old scope name fails at load
([configuration](configuration.md#entity-ids)). Without a work source and
without an override, Hearsay reads stay off.

On these entities `get_bundle` and `traverse` serve documents as `spec`
sections at their latest revision and the entity's decision log with each
decision's outcome and decider. A decision is served ratified when it arrived on
the owner source and inferred when it arrived on the work source. One that a
later decision names in `supersedes` is marked superseded by its successor. A
workstream's read also serves its project's decisions; a project's read does not
serve its workstreams'. A reader without access gets the answer an unknown scope
gets.

Roles receive the read tools `get_bundle`, `search`, `traverse`, `resolve`,
`stance_history`, `get_l1` and `get_l0`. `traverse` follows Hearsay's typed
graph from an entity, so a role can reach the decision log and spec documents
around a project or workstream. Exploratory sessions receive the read tools at
the observer class and no write tool.
External context is labelled separately from the local context, which
every turn still receives word for word.

The manager's watch reads the project's default entity with the
orchestrator identity. Each watch commits its cursor together with deduplicated
event handles and manager notices. A watch cannot change feature state or restart
delivered work. An outage retains the cursor and uses local context, and a
changed endpoint, principal, agent configuration or entity starts a separate
cursor.

## Prepare Hearsay's configuration

`osmia project memory <project-id>` prints reviewable Hearsay configuration for
the project as JSON. It is read-only: it uses the local trace and the Osmia
configuration, makes no Hearsay requests and changes no configuration. Its
fields are:

| Field | Meaning |
|---|---|
| `files` | Four fragments, `sources/osmia.yaml`, `principals/osmia.yaml`, `scopes/osmia.yaml` and `authority/osmia.yaml`. Their JSON is valid YAML |
| `work_source`, `owner_source` | The paired `work` sources. They are the `[hearsay.publish]` values when set, and otherwise `osmia-work` and `osmia-work-owner` |
| `publisher` | The agent that posts to both sources. It is `hearsay.publish.agent` when set, and otherwise `osmia-publisher` |
| `principal` | The owner principal the publisher names as `author`: `hearsay.principal` |
| `hearsay_scope` | The entity id the project reads: its `hearsay_scope` override, or `work:<work source>:<project-id>` |

The fragments define:

- **Sources.** The work source and the owner source, both of type `work`, with
  `containers: ["*"]`. The owner source's `owner_of` setting names the work
  source, which pairs them. On both, `posters` and `attributors` list only the
  publisher agent. Hearsay's default would let every agent with a token post, so
  the class agents are excluded explicitly.
- **Principals.** The owner as a `human` with the token variable of
  `hearsay.token_env`; the publisher as an `observer` agent with its
  `hearsay.publish.token_env`; and the `worker`, `orchestrator` and `observer`
  class agents with their configured ids and token variables. Each is granted
  the project's `work:` entity, and the class agents are readers only. The work
  source supplies every principal's identity by its id, so no identities are
  listed.
- **Scope.** One scope covering both sources, which is the scope Hearsay places
  the pair's documents and decisions under.
- **Authority.** One policy on that scope: `ratified_by.artifacts` is `spec` and
  `decision`, restricted by `ratified_by.sources` to the owner source, and hand
  ratification stays with the owner. Nothing on the work source ratifies.

Review the fragments and merge them into a Hearsay configuration directory. The
sources, scope and authority are the same for every project that posts through
the same pair: keep one copy. The principals are shared too: when combining
projects, keep one entry per principal and add each project's entity to its
`scopes`. Then validate and start Hearsay:

```sh
hearsay config validate <directory>
```

Set the environment variables the principals name (the owner's, the publisher's
and each class agent's token), and run the connectors listener with both
sources in one process: Hearsay's id checks across the pair rely on a lock
shared in that process. Point `[hearsay]` at the API and `[hearsay.publish]` at
the connectors listener in Osmia, and reload. See
[configuration](configuration.md#optional-hearsay-context).

## Checking the whole path

`scripts/hearsay-compose-smoke.sh` runs Hearsay under Compose with the
configuration `osmia project memory` generates, lets the publisher post a
sealed spec, an owner ruling and a manager logged assumption for a project
without the repo opt-in, and reads them back as each class agent acting for the
owner and as an outsider. See [the Compose smoke run](hearsay-compose-smoke.md).
