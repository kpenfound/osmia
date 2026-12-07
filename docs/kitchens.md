# Run a kitchen

Kitchens runs trusted local Claude or Codex CLIs in a persistent designated home.
The chef chooses its tools, helpers, checks and PR readiness. It can commit,
push and maintain PRs with the machine's normal credentials; only the owner
merges. Factory agents retain their restricted tools and service-owned
publication.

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

These results establish connected consumer behavior. They do not establish
external supplier agreement or availability, approve a real artifact, or settle
the outstanding supplier handoff discovery. They do not establish installed
machine authentication or refresh, signing/publication access, actual lead or
same/cross-backend helper instruction discovery, CLI compatibility beyond the
advertised interfaces, or live model behavior.

An authorized walkthrough on the intended machine must record installed CLI
versions, effective home and supported memory/MCP controls, unavoidable
repository/ancestor/admin instruction sources, lead/helper discovery of copied
catalog/index/support resources, local login reuse or repair and refresh, and
git/GitHub/signing access without exposing secrets. Then exercise an ordinary
order, reply and PR observation under that machine's permissions. No such live
walkthrough is claimed by the automated checks.

Connected tests can reuse `internal/servicetest/kitchenfixture` to restart the
foreground client, retain its journal/runtime paths, inspect recorded evidence,
control the external supplier gate and replace external time/network/GitHub
observations. Runtime, preparation, admission and delivery remain production
code.
