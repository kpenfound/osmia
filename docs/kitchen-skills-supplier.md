# Kitchen skills supplier handoff

Kitchen preparation consumes an intended approved artifact through
`internal/kitchen/skills`. With no configured supplier or independent approval
verifier, preparation is pending and cannot start a new chef. This document is
Osmia's **requested consumer contract**, not an externally agreed protocol,
a delivered supplier implementation or approval of any source or artifact.

## Deferred delivery and ownership

The delivered scope is Osmia's consumer and controlled production-path connected
evidence. The real skills supplier and executable installer are absent; this
scope does not establish end-to-end operational readiness. Every new chef
remains visibly held for missing, incompatible, unsafe, failed, interrupted or
incomplete preparation. Admission requires validated complete installation bound
to the intended approved source/artifact, home and preparation attempt.
Fixtures, simulated approval, stale ready results and process exit alone cannot
satisfy production readiness, approve a real artifact or establish supplier
delivery.

Follow-up `w_804a530c90480c5a2c622f23b4fb0605` selects Osmia, skills and
apiary and uses this workstream, `w_cf6faa077517b6b1480592c1b2fee8a6`, as
its Osmia base. It owns:

- The real skills payload and synchronizer, including curated content, mapping,
  independent copies, managed refresh/drop, preservation and recovery.
- The real supplier's `consumer-v1` adapter and any necessary Osmia integration.
- Apiary distribution and configuration.
- Genuine handoff evidence and connected end-to-end validation, including the
  deferred [intended-machine capability walkthrough](kitchens.md#connected-evidence-and-machine-capabilities).

The reusable skills design/content is at
[44abbfa03ff76a7b027bef8bedf68f3910918ade](https://github.com/kpenfound/skills/tree/44abbfa03ff76a7b027bef8bedf68f3910918ade),
[skills PR #10](https://github.com/kpenfound/skills/pull/10). These are catalog
and drafts, not an executable installer, delivered payload/synchronizer or real
adapter. The supplier README and historical symlink installer do not establish
the synchronization capability requested here.

Under the ratified deferral and recorded scope transfer, real supplier delivery
and live installed-machine proof are not prerequisites for this workstream's
assembly, final review or owner-approved delivery of its implemented consumer
scope. This workstream's selected projects remain unchanged. Service-owned
checks, independent reviews, final review and separate owner delivery approval
remain required. The manager/service owns those gates and actual delivery/PR
text; [reusable disclosure text](kitchens.md#reusable-delivery-and-pr-summary)
is supplied for that handoff.

## Supply the configuration evidence

The following evidence is required before configuring a real supplier. No row
in this table is satisfied by the controlled fixtures.

| Required delivery | Status and evidence |
| --- | --- |
| Identified repository, immutable approved source revision, artifact locator, SHA-256 and integrity linkage from that revision to the whole catalog, content and indices | Missing. No real artifact or owner approval observation is configured. |
| Independently established owner approval or owner merge, its scope and durable evidence reference, bound to that exact source and artifact identity | Missing. A supplier response, branch name, proposal or test flag cannot establish this. |
| Delivered entry point, exact structured arguments, acquisition access, runtime dependencies, effective environment and supported Claude/Codex versions | Missing. Historical `setup-global.sh` is not a compatible entry point. |
| Actual whole curated catalog, every file's digest, catalog-to-destination mapping, support resources, licences/attribution, both short user indices and managed ownership metadata | Missing. Fixture destinations do not choose production destinations. |
| Documented success, failure, partial completion, interruption inspection, process quiescence, recovery and safe retry semantics, including across revisions | Missing. No real supplier recovery protocol is delivered. |
| Inspectable evidence for explicit-home behavior, neutral content, independent copies, refresh/drop, redirect/collision refusal and preservation | Missing. Consumer fixture conformance establishes only the modeled boundary. |
| Supplier agreement to a protocol, or an adapter translating a documented delivered protocol into the consumer boundary | Missing. `consumer-v1` is an Osmia engineering interface. |

The manager recorded
`discovery-ec8dbb4ca4e4f1112cc58539391dabf816559702a7bd9d8c86907db701805fe5`
as declined from this workstream's necessary scope under owner ruling 25 and
ratified amendment 2, explicitly deferred/transferred to
`w_804a530c90480c5a2c622f23b4fb0605`. It is neither fulfilled nor optional.
This recorded disposition removes the supplier dependency from assembly;
supplier delivery remains required for operational readiness in the follow-up.
It supersedes inherited discovery-open-until-delivery language in
kitchen-skills-notes, kitchen-connected-journey and kitchen-connected-skills-refresh.
Their merged assignments and historical reports remain evidence of consumer
work, not genuine supplier delivery.

Keep source inspection, supplier agreement/delivery, controlled consumer
conformance and installed lead/helper discovery as separate evidence categories.
Configuration alone does not establish any installed walkthrough. Record
received, missing or incompatible evidence with inspectable references when
evaluating an eventual handoff. A conflict with sealed behavior needs a precise
owner decision; do not relax the behavior to make a supplier appear compatible.

## Acquire the approved identity

`Identity` binds an HTTPS repository identity without credentials, query or
fragment; a full 40- or 64-hex immutable source revision; lowercase SHA-256;
opaque artifact and approval references; scope `catalog-index-content`; and
protocol `consumer-v1`. The reference fields are bounded non-secret identifiers,
not URLs or free-form supplier output. `Intent.Locator` can carry private
acquisition details in memory and is never persisted in preparation records.

The independently configured `ApprovalVerifier` must observe an owner merge or
owner approval for this entire identity and supply its evidence reference.
It is a trusted integration boundary; production wiring must verify an actual
owner decision independently of the supplier. Never implement it by accepting
the supplier's claim of approval. An unmerged experiment is unapproved, including
a content merge that does not approve its catalog/index scope.

`Adapter.Acquire` returns an absolute local artifact file and resolved source.
Osmia reads and hashes the actual file, checks the expected source and digest,
strictly decodes its declaration and retains the verified identity. The
integrity-bound `Artifact` declares protocol, source, full catalog, documented
inspection/retry references and ordered file entries. Every entry identifies its
relative destination, SHA-256, catalog owner, kind and agent. Entry kinds are
`skill`, `resource`, `attribution` and `index`; agents are `claude`, `codex`
and `shared`. Every catalog item needs skill coverage for both agents and
shared resource/attribution coverage. Both agents need an ordinary user index.
Index entries have no catalog owner. Support and attribution may be adapted
into this declaration from a supplier's own package format. Files cannot
overlap, escape the home, occupy preserved configuration/state paths or depend
on source links. Hidden destinations are limited to skill files under the
Claude/Codex/agents skill namespaces and the two ordinary user index locations.
This is a consumer safety envelope, not a supplied catalog mapping. Other hidden
configuration and agent session/cache/auth namespaces are reserved. The supplier
must still deliver its actual installed-version-compatible mapping.

This artifact is a declaration and integrity contract. Osmia does not curate,
transform, copy or remove supplier content. An adapter can translate an eventual
documented supplier package into this interface; it cannot invent approval or
silently omit catalog entries.

## Check compatibility and invoke with the explicit home

`Adapter.Check` receives the verified artifact/identity and installed agent
versions supplied by kitchen-home. Required capability names are
`whole-catalog`, `support-and-attribution`, `both-user-indices`, `explicit-home`,
`independent-copies`, `managed-refresh-drop`, `neutral-content`,
`refuse-collisions-redirects`, `preserve-unmanaged-state` and
`inspect-recover-retry`. Its runtime must match the local OS/architecture and
protocol, both agent targets must be supported, its identity and target versions must match the checked request, and the inspection/retry
references must match the approved artifact. Version compatibility and the
capability claims need the inspectable supplier evidence requested above.

Supplier content must omit factory roles/tools/reporting, evaluation mechanics
and spoken-reply rules. Verification guidance leaves method and readiness to
the chef. PR guidance permits ordinary authorized PR work with owner-only
merge. Indices remain short ordinary user instructions, without preparation,
attempt or order identities. Source checkout availability cannot be required
after installation.

`Adapter.Sync` receives an `Invocation` containing:

- A fresh attempt identity, verified source/artifact identity and the full
  artifact declaration. There is no per-order subset.
- The resolved explicit home from kitchen-home and its effective environment
  from `Environment.Environ()`. HOME, CODEX_HOME, CLAUDE_CONFIG_DIR and the XDG
  home directories must agree with the designated home.
- Previous installation ownership, unresolved interrupted work and any
  supplier-inspected recovered ownership.

These are consumer protocol inputs, never chef-visible instructions or
installed index text. Invocation must pass paths as structured values, without
shell interpolation or reliance on the personal HOME/current directory.

`ProcessAdapter` is an optional bridge to a separately configured trusted
adapter executable. It uses an absolute executable plus an argument array,
one strict JSON `WireRequest{Protocol, Operation, Input}` on stdin and exactly
one JSON result on stdout, bounded to 4 MiB. Operations are `acquire`, `check`,
`sync` and `reconcile`, with the corresponding typed inputs/results.
Acquisition/check use only the explicitly configured adapter environment and
`/` as directory; synchronization/reconciliation use the effective kitchen
environment and explicit home. This bridge is **not** a claim that any external
supplier accepts these operations, JSON or flags. A delivered supplier protocol
can instead be adapted by implementing the typed interface.

Supplier stdout/stderr and environment values never become diagnostics. The
bridge discards stderr; failures produce fixed stage/reason text, and only
validated, normalized fields are persisted. Do not use credential values,
authenticated URLs or raw supplier output as evidence references.

## Completion, interruption and repair

Use one authoritative consumer state directory outside the kitchen home for
that client. `Consumer.WithPrepared` performs preparation before each new
chef and retains the per-home process lock through its launch callback.
The callback returns after launch acceptance; it must not wait for the chef's
lifetime. Runtime and controls still own dispatch, authentication, capacity,
pause, budget and other admission holds. A caller must not replace this with a
cached ready flag. `Prepare` supports the preparation entry and `Status`
supplies diagnostics, not an independent launch authorization.

Before external work, Osmia atomically writes and fsyncs the intended safe
provenance and fresh in-progress attempt. It records verified acquisition and
compatibility before synchronization, and persists the unresolved writer before
invoking it. Records and history live outside chef-visible content. Per-home
file locking prevents another consumer using that state root from synchronizing
or admitting a new chef concurrently.

Only `SyncResult.Status == "complete"` with installation evidence matching
the current attempt, home, identity and entire ordered entry declaration can
become ready. Osmia verifies every installed file's digest, rejects symlink
destinations/ancestors and multiply linked files, and checks that previously
managed dropped files are absent. Existing unmanaged destinations or changed
managed content hold preparation before synchronization. The consumer does not
repair collisions, delete a home or implement the supplier's file algorithms.

| Preparation state | Meaning and next step |
| --- | --- |
| unavailable | Missing approval, supplier or acquisition access. Obtain the missing handoff/approval and verify artifact access. |
| incompatible | Protocol, installed target, runtime, capability or recovery evidence does not match. Obtain a compatible delivered adapter/artifact. |
| failed | Integrity, destinations or complete installation evidence failed. Inspect the stated stage; preserve the home and resolve collisions or invalid files. |
| interrupted | Completion is unknown, including persisted in-progress work after restart. Inspect and reconcile through the documented supplier protocol. |
| ready | This attempt completed with matching installation evidence. New-chef launch still passes current runtime/control holds. |

Exit zero alone, a missing/partial/malformed receipt, a stale attempt, an old
ready revision or a vanished process cannot clear a hold. An attempted refresh
invalidates prior readiness even if acquisition fails. `Status` rechecks ready
installation evidence and reports persisted in-progress work as interrupted.

Retry requires an approved verified artifact, compatible supported protocol,
safe destinations, resolved collisions and exclusive synchronization ownership.
If work was incomplete, `Adapter.Reconcile` must establish the old attempt's
home/identity, process quiescence and safe retry through the matching documented
inspection/retry references. Any recovered ownership must be a duplicate-free
subset of the interrupted artifact's entries and match actual independent
files. Osmia passes that ownership into the next full synchronization and
validates its complete result before admission. A supplier that cannot reconcile
the interrupted revision with the selected artifact remains pending.
There is no promise of transactional rollback or safety from rerunning an
arbitrary installer.

The supplier must preserve unmanaged content, notes, auth/signing material,
caches, native sessions, other homes and the source checkout during repeat,
refresh, drop and repair. Report known partial state and prerequisites without
private contents. Never clear a hold by discarding orders, notes or shared state.

## Controlled conformance and connected reuse

`testdata/kitchen-skills/main.go` is a bounded external test executable. Its
only declared catalogs are fixture one (`preview`, `startup`: ten files) and
fixture two (`preview`: six files). Each includes both agents' skill documents,
a supporting example, attribution and both ordinary indices. Its destinations,
content, pseudo source identities and fake approval observations are controlled
evidence only. They are never operator defaults or an available supplier fallback.

Tests build the executable inside Dagger with VCS stamping disabled and request
`artifact-one` or `artifact-two` to obtain the immutable fixture declaration.
They hash the resulting file and explicitly model an independent external
owner-merge observation. Connected tests may reuse the same executable/data,
`ProcessAdapter`, `Intent`, real kitchen-home environment and
`Consumer.WithPrepared`. Fake only external approval and supplier effects;
continue through actual preparation, runtime and controls. The executable rejects
other catalogs/revisions and does not implement a production selection/mapping
or general synchronizer.

The modes `complete`, `acquire-fail`, `wrong-source`, `incompatible`,
`zero-empty`, `malformed`, `partial`, `interrupt`, `stale`, `wrong-home`,
`wrong-revision`, `missing-entry`, `no-drop`, `recover-busy`,
`recover-stale`, `hardlink`, `wait` and `leaky-extra-capability` exercise
the requested boundary. `wait` takes a marker path to coordinate a killed
consumer/supplier process group; `hardlink` takes the controlled original file
path. All arguments are structured process arguments, including homes with
spaces and shell metacharacters.

Run the focused boundary evidence with:

```sh
dagger check --progress=report --go-package=internal/kitchen/skills --go-package=internal/kitchen/notes
dagger check --progress=report --env=race --go-package=internal/kitchen/skills --go-test=TestCrashAndConcurrentWriterCannotClearPreparationHold --go-test=TestInterruptedPreparationRequiresCompatibleRepair
```

These checks establish the modeled consumer seam, entire declared fixture
catalog, source-independent copies, repeat/refresh/drop, failure holds,
preservation and interruption/repair. They do not establish supplier agreement,
real artifact approval/delivery, installed CLI discovery, machine credentials,
live model behavior or the assembled owner journey. The connected journey and
refresh checks own their additional integration evidence.

The connected learning and repair scenarios and operator recovery steps are in
[Run a kitchen](kitchens.md#keep-lessons-and-acquire-approved-updates).
They reuse this executable with `connected <gate> [mode]`: the fixed advertised
CLI versions match the controlled CLI, while the optional mode selects the same
bounded adverse responses. Two immutable fixture artifacts and independently
simulated merge observations traverse the built client, real consumer and
current admission. The controlled CLI's explicit file reads demonstrate copy
usability, not automatic discovery by an installed lead or helper. These checks
satisfy no row of the real supplier configuration checklist above.
