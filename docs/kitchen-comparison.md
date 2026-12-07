# Compare a workgroup with a kitchen

Open a design session, review its brief revision and ordered registry projects,
and choose Start workgroup, Give brief to kitchen or Both. The design
conversation stays open. Each hand-in uses the displayed revision; a changed
brief requires another preview. Keep retrying an unconfirmed submission with
the same action. The browser preserves its retry identity across reloads.

Both requires existing repositories in the authenticated owner's namespace,
with the upstream itself as the push target. Contributor and fork targets and
new-repository creation are refused before either attempt starts. Repository
ownership must be verifiable at hand-in. Ordinary single-action hand-ins retain
their own eligibility.

Both pins the text, revision, ordered repository selections and workgroup input
before either attempt starts. Kitchen context contains the self-contained brief
without the design transcript. The workgroup starts independently of kitchen
contact, preparation and capacity. The kitchen order can wait offline or busy.
The comparison retains both attempt addresses even if one start is interrupted.
Use Retry pending starts to recover them from the same pin, including after
editing or deleting the design session.

Open Comparisons from the sidebar to find retained attempts, including a
submission interrupted before either start returned. This list survives
design-session deletion and works from another browser.

Every compared workgroup member requires explicit owner review before landing,
including on projects with Jev delivery. Jev cannot choose its delivery route or
execute a queued landing on its behalf. Use the member's normal owner delivery
presentation and approval controls. Ordinary workgroups retain their landing
policy.

## Read the evidence

The comparison page shows each attempt's recorded evidence and source, with
observation timestamps where supplied. It shows kitchen cost coverage and helper
limits as reported; factory cost entries cover the recorded turns. Amounts,
queue time, owner waiting, model, skills provenance, diff size, checks and
starting commits remain unavailable when the corresponding records do not
establish them. Missing cost is never zero cost.

PR timestamps come from external observations when available. Workgroup PR
timing identifies the first recorded publication, which can differ from the
remote creation time. Factory checks are labelled separately from GitHub CI.
Review records describe observed findings and comments, not an inferred count
of changes caused by review. A workgroup base is pinned at ratification;
a kitchen's clone start records its actual commit. Equal bases are not promised.

Published attempts can see each other. The page shows recorded cross-reference
observations and literal references to the other attempt's observed PR URLs in
supplied conversation. Missing references do not establish isolation.

## Record your decision

Workgroup and kitchen answers appear separately. Reply through the intended
attempt's conversation. No answer, design edit or recorded preference is
automatically forwarded to the other attempt.

Record a preference and reason, or record synthesis instructions and their
intended target. Saving records owner intent. Use Send recorded synthesis
request to accept exactly those instructions in the chosen conversation, once
across retries. No answer from the other attempt is included. These records
survive restart, check the revision you read and recover a repeated save.
Metrics never choose a winner, merge work or close another attempt's PRs.
Resolve each PR explicitly using your ordinary review tools.

## Check the connected journey

Run the bounded Both scenarios through Dagger:

```sh
dagger check --progress=report --env=race --go-package=internal/kitchenjourney --go-test=TestBothOwnerEntryRecoversIndependentQueuedAttempts --go-test=TestBothProductionEntryRefusesUnsupportedSelections
```

The connected journey submits Both from the production design page, discards a
completed HTTP response and reloads the page to recover the same submission.
It follows the linked kitchen order through the built foreground client,
approved acquisition with simulated approval, controlled supplier synchronization,
admission and the selected backend. An offline Claude kitchen and an occupied
Codex kitchen leave both workgroup members started while the order waits.
Restart and design edit/deletion preserve the common brief and attempt links.
The journey checks the resulting member landing holds, selected conversations,
observed PR association and explicit preference and synthesis delivery.

The supplier and CLI programs, approval evidence and GitHub responses are
controlled test boundaries. Local repositories supply the clone commits.
These checks establish integration through production preparation and execution;
they do not establish external supplier availability, installed credentials,
CLI compatibility, live model behavior or equal execution environments.
See [machine capabilities](kitchens.md#connected-evidence-and-machine-capabilities)
for the intended-machine walkthrough.

On an authorized intended-machine walkthrough, submit Both while the selected
kitchen is disconnected or occupied, then reconnect or release capacity.
Check the retained comparison before retrying an unconfirmed response. Confirm
the same order starts with the pinned projects and brief, read each attempt's
response and reply in that attempt. Review the workgroup through its normal
owner delivery controls even when the project uses Jev. Record a preference
and reason or explicitly send synthesis instructions to one attempt, then
merge or close each PR with the ordinary review tools. A preference does not
release the workgroup's owner review hold or resolve either attempt's PRs.

Read missing evidence literally. An adapter that supplies no model identity
leaves Model unavailable; token usage alone does not establish a dollar cost.
A PR identity without creation or CI timestamps leaves those timings
unavailable. Diff size requires both supplied counts; absent statistics remain
unavailable, while explicitly observed zero counts appear as +0 / -0. Quiet and
disconnected observations do not prove completion.
Comparison metrics are observations with differing coverage and observation
times, and do not establish a controlled experiment.
