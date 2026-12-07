# Run a kitchen

Kitchens runs trusted local Claude or Codex CLIs in a persistent designated home.
The chef chooses its tools, helpers, checks and PR readiness. It can commit,
push and maintain PRs with the machine's normal credentials; only the owner
merges. Factory agents retain their restricted tools and service-owned
publication.

## Delivered scope and readiness

Osmia's Kitchens consumer and controlled connected journeys are implemented.
The real skills supplier and executable installer are absent. Kitchens is not
yet end-to-end operationally ready. Every new chef remains visibly held until
compatible approved supplier preparation completes and Osmia validates the full
installation for the intended source/artifact, home and preparation attempt.

Missing, incompatible, unsafe, failed, interrupted or incomplete preparation
holds every new chef, including when an older revision was ready. No fixture,
simulated approval, stale ready result or process exit alone supplies production
readiness, approves a real artifact or establishes real supplier delivery.
There is no fixture fallback in ordinary operation.

Real supplier delivery and live installed-machine proof are deferred to
`w_804a530c90480c5a2c622f23b4fb0605` (Osmia, skills, apiary), using this
workstream, `w_cf6faa077517b6b1480592c1b2fee8a6`, as its Osmia base.
See [the deferred supplier handoff](kitchen-skills-supplier.md#deferred-delivery-and-ownership)
for responsibilities, missing evidence and the completion boundary.

## Start the service and client

Configure the service's existing web and tailnet listeners as described in
[configuration](configuration.md), then start it:

```sh
osmia serve --root /srv/osmia
```

Open the service's web page and choose **Kitchens**. On the intended kitchen
machine, choose a persistent home and a separate client directory:

```sh
osmia client kitchen prepare --home /srv/kitchen-home --json
osmia client kitchen shell --home /srv/kitchen-home
osmia client --server https://osmia.example.ts.net --mode kitchen \
  --home /srv/kitchen-home --backend claude --capacity 1 \
  --dir /srv/kitchen-client --skills-config /srv/kitchen-supplier.json
```

The client command's `--skills-config` path requires a genuine supplier handoff;
no working supplier configuration is supplied here. Omit that flag to connect
with preparation pending. The configuration example below describes the contract
for a future handoff.

Use `--backend codex` for new Codex chefs. Keep the foreground client running
with the machine's normal process manager. Stop it with Ctrl+C to disconnect;
already launched chefs retain their processes, native sessions and local files.
Use the order's interrupt control to request a resumable stop.

The home preparation command inventories tools, authentication and instruction
sources. The repair shell uses the same home and environment as chef/helper
launch. Run the CLI's ordinary login there when needed: `claude auth login`,
`codex login`, or `gh auth login`. Do not copy a personal home or authentication
files. Preparation is configuration separation, not filesystem isolation.
Rerunning it preserves shared notes, sessions, caches and orders.

## Configure an approved skills supplier

There is no default supplier. Omitting `--skills-config` still connects the
machine and accepts orders. Kitchens shows skills preparation pending, and the
client retains the orders without launching a chef. An unavailable, incompatible
or incompletely synchronized supplier also holds new chefs. Check the visible
repair reason and local client log, repair the cause, and restart the same client
command with its existing home and directory.

A real supplier needs the delivery and compatibility evidence listed in
[the consumer contract and supplier handoff request](kitchen-skills-supplier.md):
an immutable approved source revision, the full artifact digest, the catalog,
support resources, attribution and both neutral user indices, documented
destination ownership, copy/refresh/drop semantics, preservation and interrupted
synchronization recovery, and an executable adapter for `consumer-v1`.
Supplier agreement and production availability require genuine external
handoff evidence.

The local configuration selects that artifact and a separately maintained owner
decision. It does not authorize the supplier to approve itself. For example,
`/srv/kitchen-supplier.json` has this structure; replace every placeholder with
the independently inspected and approved handoff:

```json
{
  "Intent": {
    "Identity": {
      "Source": {"Repository": "SUPPLIER_SOURCE", "Revision": "IMMUTABLE_REVISION"},
      "Digest": "SHA256_OF_ARTIFACT_BYTES",
      "ArtifactRef": "INSPECTED_ARTIFACT_REFERENCE",
      "ApprovalRef": "OWNER_DECISION_REFERENCE",
      "Scope": "catalog-index-content",
      "Protocol": "consumer-v1"
    },
    "Locator": "SUPPLIER_ARTIFACT_LOCATOR"
  },
  "Executable": "/absolute/path/to/trusted-consumer-adapter",
  "Arguments": [],
  "ApprovalFile": "/srv/kitchen-owner-approval.json"
}
```

The owner explicitly approves the exact source, artifact and full catalog scope
in the separate approval file. Its `Identity` must equal the configuration's
identity, `Kind` is `owner-approval` or an independently established
`owner-merge`, and `EvidenceRef` identifies that decision. This trusted local
record is an owner authorization input; it is not a GitHub merge detector.
Keep it outside supplier-managed content. Never label an unmerged proposal as an
owner merge. Acquisition and compatibility run without the personal environment;
synchronization receives the explicit home and effective kitchen environment.

The client reads supplier configuration at startup and checks the independent
approval file before each new chef. Restart the same client after changing
artifact or adapter configuration. Before every new chef, the production
consumer acquires, hashes, checks compatibility, synchronizes and verifies the
complete installation. Admission follows that validation while synchronization
ownership remains held. A successful executable exit alone cannot admit a chef.

## Give work and continue the conversation

1. Select multiple registry projects and enter plain text or issue/PR links in
   Kitchens, or review a design brief and choose **Give brief to kitchen**.
   Design also offers **Start workgroup** and **Both**. Both's comparison and
   owner-review rules are described in [comparison](kitchen-comparison.md).
2. The accepted order pins the brief revision, text and ordered projects.
   Retrying the same submission recovers it; later edits and design deletion do
   not rewrite it. Contact, preparation, authentication, capacity and current
   controls determine when it starts.
3. Open the order's **Conversation**. Supplied chef prose and observed turn ends
   create unread attention without question detection. **Activity** separately
   shows process observations, starting commits, skills provenance and PR facts.
   A stale contact means activity is unknown. Reading acknowledges only the
   displayed responses.
4. Reply in that conversation. Server acceptance, durable local receipt and
   submission to the native CLI remain distinct stages. Quiet chefs use no
   active slot; an accepted reply waits for current admission and continues the
   same chef and directory. See [delivery and recovery](kitchen-recovery.md)
   when submission is uncertain.
5. Confirm or attach PRs using their selected project and repository identity.
   A pasted URL is a suggestion, not ownership proof. The service observes
   current heads, CI and authorized review news through its GitHub reader;
   local reconciliation also inspects the existing branches and PR side
   effects. PR opening leaves the conversation available. Only the owner merges.
   See [PR observations](kitchen-pr-observation.md) for association and forwarding.

The client clones registry `owner/repo` selections from GitHub using local git
authentication, retaining independent clones and their actual starting commits.
Local repositories in automated evidence use an explicit git transport mapping.
The chef receives the pinned neutral request and repository paths, with the
design transcript and service orchestration context excluded.

Previews use actual chef/owner URLs and the existing network. Osmia does not
publish ports or establish reachability from the owner's machine.

## Keep lessons and acquire approved updates

Edit the shared home's `notes/index.md`, general notes and project notes
directly. Chefs may rename or delete them; preparation preserves those edits.
Notes have no automatic remote. The optional closing invitation adds no
required turn, report or cleanup gate.

Propose reusable skills, catalog and index changes through an ordinary PR.
An unmerged proposal cannot authorize an update. After the owner merges,
independently record the merge and bind its exact source revision, artifact
digest and whole catalog scope in the approval file. Use the supplier handoff
checklist to verify the artifact and adapter. Stop the foreground client,
update its skills configuration and restart the same command with the same
home and client directory. Existing sessions and queued orders remain.
Before a new chef starts, the client acquires that intended revision,
checks compatibility and validates the whole independent installation.
An older ready revision cannot clear a failed refresh.

For interrupted synchronization:

1. Retain the shared home, order clones and client journal. The current hold,
   source/artifact provenance and unresolved synchronization attempt remain
   outside chef-visible content under the client's per-server skills state.
2. Inspect Kitchens' preparation repair reason and the local client log.
   Stop the client before changing configuration or destinations. Use the
   kitchen repair shell for ordinary local inspection.
3. Follow the delivered supplier's documented inspection and recovery procedure.
   Establish process quiescence and safe managed ownership before retrying.
   Move unmanaged collisions aside only after inspecting and preserving them;
   remove unsafe redirects without deleting their targets. Do not delete
   preparation records or mark an attempt ready by hand.
4. Restore approved artifact access and a compatible adapter, then restart the
   same client. Its consumer invokes reconciliation for incomplete work.
   Busy, stale or incompatible recovery evidence retains the hold. Only a
   matching full completion receipt, verified files and removal of dropped
   managed entries permit current launch admission.

Repair preserves notes, credentials, caches, native sessions and unmanaged
content. Documented supplier recovery is required for real supplier configuration
and operational readiness; an arbitrary installer
rerun is not a supported recovery procedure. See the
[supplier handoff request](kitchen-skills-supplier.md) for the exact missing
real configuration evidence.

## Connected evidence and machine capabilities

Run the bounded connected scenarios through Dagger:

```sh
dagger check --progress=report --go-package=internal/kitchenjourney
```

The journey uses production service startup, web entry availability, owner
hand-in/reply/attention/PR APIs and the built foreground client command. Both
backend adapters receive controlled external CLI streams; repositories and
commits are local. The shared bounded supplier fixture at
`testdata/kitchen-skills` supplies its declared revision-one artifact through
real acquisition, compatibility, explicit-home synchronization, file validation
and launch admission. The test records source/revision, artifact reference and
digest, and labels its separate approval as simulated. A partial synchronization
gate proves no chef launches before validated completion. No configured supplier
in ordinary operation ever falls back to this fixture.

The learning scenario `TestKitchenApprovedLearningRefreshAndRepairStartsNextChef`
runs both backends. It edits local notes after a first chef, holds an unmerged
revision-two proposal, observes a simulated independent owner merge, interrupts
refresh, restarts through refused reconciliation, rejects undeleted managed
entries and admits a separate next chef after validated repair. Fixture one
contains two skills and ten files; fixture two updates preview guidance and
drops startup guidance, leaving six files including support, attribution and
both indices. The controlled CLI reads those six installed files on start and
again on an owner reply with both artifact source files absent. Preservation
assertions cover notes/deletions, credentials, caches, native sessions,
unmanaged skills and source artifact bytes. No closing turn is required.

`TestKitchenSupplierFailuresHoldProductionAdmission` holds one accepted order
through unavailable artifact, approval/source/digest mismatches, incompatible
capabilities, redirected or occupied destinations and empty, partial or
mismatched completion receipts. Owner connection capabilities expose repair
reasons; runtime records and admission show no chef launch or reservation.
A complete reconciled retry starts that same accepted order.

Run these connected checks alone with:

```sh
dagger check --progress=report --env=race --go-package=internal/kitchenjourney --go-test=TestKitchenApprovedLearningRefreshAndRepairStartsNextChef --go-test=TestKitchenSupplierFailuresHoldProductionAdmission
```

These results establish connected consumer behavior. They do not establish
external supplier agreement or delivery, production availability or approval of
a real artifact. The supplier scope transfer is an owner decision, separate
from this evidence. They do not establish installed-machine authentication or refresh, signing/publication access, actual lead or
same/cross-backend helper instruction discovery, CLI compatibility beyond the
advertised interfaces, or live model behavior.

The intended-machine capability walkthrough is deferred to the follow-up and
has not been performed here. An authorized walkthrough must record installed CLI
versions, effective home and supported memory/MCP controls, unavoidable
repository/ancestor/admin instruction sources, lead/helper discovery of copied
catalog/index/support resources, local login reuse or repair and refresh, and
git/GitHub/signing access without exposing secrets. Then exercise an ordinary
order, reply and PR observation under that machine's permissions. Neither the
live walkthrough nor the genuine handoff checklist is satisfied by the automated
checks.

Connected tests can reuse `internal/servicetest/kitchenfixture` to restart the
foreground client, retain its journal/runtime paths, inspect recorded evidence,
control the external supplier gate and replace external time/network/GitHub
observations. Runtime, preparation, admission and delivery remain production
code.

Connected evidence also covers [uncertain submission, outage and native resume](kitchen-recovery.md),
[provider retry holds](kitchen-provider-retry.md),
[final resolution and protected cleanup](kitchen-retention.md) and
[independent Both attempts](kitchen-comparison.md). These journeys use the
production service/client path with controlled external boundaries; their
results carry the same supplier and installed-machine limits.

## Reusable delivery and PR summary

The manager/service carries this disclosure into actual delivery and PR text
through the normal owner delivery gate:

> Delivers Osmia's Kitchens consumer and controlled connected evidence for
> preparation, pinned multi-project work, question/reply, PR review, recovery,
> learning and protected cleanup. The real skills supplier/executable installer
> and live installed-machine proof remain deferred to
> w_804a530c90480c5a2c622f23b4fb0605 (Osmia, skills, apiary), using
> w_cf6faa077517b6b1480592c1b2fee8a6 as its Osmia base. That follow-up owns the
> real payload/synchronizer, consumer-v1 adapter, necessary Osmia integration,
> apiary distribution/configuration and connected end-to-end validation.
> Kitchens is not yet end-to-end operationally ready. Every new chef remains
> held until compatible approved supplier preparation completes and is
> validated. Missing, incompatible, unsafe, failed, interrupted or incomplete
> preparation cannot reuse stale readiness. Fixtures, simulated approval and
> process exit alone do not approve real artifacts, satisfy production readiness
> or establish supplier delivery. Completion of this implemented consumer scope
> does not require real supplier delivery or live installed-machine proof.
> Service-owned checks, independent reviews, final review and separate owner
> delivery approval remain required.
