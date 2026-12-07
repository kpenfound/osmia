# Keeping or removing kitchen work

Every associated PR must merge or close before retention starts. Resolution
arrives as ordinary news for the continuing chef. Retention waits for accepted
news and replies to finish, then keeps the workspace for seven full days after
the final post-resolution turn. Repeated observations of the same resolved PR
do not move the deadline. Reopened PRs, new unresolved associations and uncertain
PR observations hold cleanup.

An order without PRs, including an app setup order, stays until dismissed.
Dismissal starts a seven-day interval when no later turn occurs. A wake accepted
before removal begins cancels pending cleanup and keeps the same chef, native
conversation and clones. Its final turn starts a fresh seven-day interval.
Capacity, pause, preparation, delivery and budget controls still apply.

## Inspect unpublished work

Cleanup refreshes remote Git evidence and inspects every recorded clone for
uncommitted files, ignored files and commits absent from remote branches. It
also checks files outside the clones. Failed remote access, incomplete clones,
unexpected repositories and redirected paths defer removal. Git index flags
`assume-unchanged` and `skip-worktree` also defer cleanup because they can hide
tracked edits from Git status. Cleanup leaves these flags and files unchanged.
Review the affected files locally and repair the flags before requesting another
inspection; discard permission cannot bypass unavailable inspection. Any edits
revealed by repair still require explicit owner permission before removal.

Unpublished work requires an explicit owner decision, including on dismissal.
Read the retention status, inspect the local work, and grant permission only
for the inspection you intend to discard. Permission identifies the inspected
contents. Editing files or committing different work requires another inspection
and decision.

Cleanup inspects process incarnations using boot identity and start time.
Untracked processes using the workspace or uncertain recorded ownership defer
cleanup. Verified live order processes receive a resumable interruption; removal
waits for observed cessation. Processes belonging to other orders and unrelated
apps remain running. Unsupported process inspection also defers cleanup.

Repair the named inspection or ownership problem, then request another cleanup
inspection. A repair request cannot authorize deletion of unknown or unpublished
work. Shared home content, including notes, installed skills, authentication,
caches and native session files, remains outside order cleanup. The server keeps
the request, accepted messages, uploaded conversation and observed PR facts.

## Owner API actions

Use `GET /v1/kitchens/orders/{id}/retention` to read the deadline, final-turn
identity, latest inspection, cleanup reason and remaining transcript prefix.

Use `POST /v1/kitchens/orders/{id}/retention` with a unique `operation` and one
of these `action` values:

- `dismiss` retains a no-PR order for seven days.
- `allow-unpublished` grants discard permission for the supplied `inspection`
  event identity.
- `repair` requests another inspection without clearing safety holds.

Retries with the same operation and intent retain the original decision.

After confirmed removal, use
`POST /v1/kitchens/orders/{id}/follow-up` with `operation`, `kitchen` and
`text`. It creates a new order linked to the original, with its own conversation
and the original project selection. Ordinary replies cannot resume a removed
workspace.

An unavailable local disk is shown with the server transcript cursor and PR
facts that remain. The same follow-up action creates an explicitly linked
lost-machine order on the selected kitchen. Published branches may help
reconstruct work. Unpublished changes, native sessions, unuploaded conversation
and unbacked shared notes are unavailable. Osmia cannot promise their recovery
or automatically move the chef to another machine.

## Cleanup integration

The connected client admission gateway also implements
`retention.Gateway`. Its `Cleanup` method takes the local runtime as the
`retention.Cleaner`. The runtime holds its local invocation lock while inspecting
and removing work. A full-duplex exchange at
`POST /v1/clients/{lease}/kitchen/cleanup` holds the server order acceptance lock
through removal and its acknowledgement. The connection must belong to the
order's kitchen. Removal requires reconciled local state. An unreconciled client
can report inspection failures as cleanup deferrals; that exchange cannot grant
removal, even when an earlier inspection has discard permission.

Inspection occurs before the server lock. A wake or changed PR accepted during
inspection wins the eligibility recheck. A durable removal intent precedes
destructive work; subsequent messages require cleanup repair or a linked new
order. Lost contact after authorization leaves removal uncertain. Reconnect
and inspect the local tombstone and directory before retrying. An already absent
directory is confirmed only when local bookkeeping proves removal had begun.
A missing directory without that evidence remains unavailable local state.

The exchange uses JSON write guards and `100-continue` so rejected requests
cannot stall while the server drains an unfinished request body. The cleanup
exchange has a bounded acknowledgement deadline; it does not impose a deadline
on chef turns. Client cancellation closes the streaming request pipe so a
pending cleanup exchange can release its local lock and disconnect.

## Check the connected cleanup journey

Run the connected retention scenarios through Dagger:

```sh
dagger check --progress=report --env=race --go-package=internal/kitchenjourney --go-test=TestKitchenResolutionWakeAndProtectedClientCleanup --go-test=TestKitchenNoPRDismissalAndUnavailableDiskFollowUp
```

The scenarios start the production service and foreground client, prepare an
approved controlled supplier artifact, and launch ordinary fake external CLIs
through both production backend adapters. Local repositories and processes
exercise multiple PR resolutions, final news delivery, the seven-day deadline,
a wake during Git inspection, reopened/new PRs, unpublished work, inspection
failure, uncertain process ownership and confirmed client removal. A no-PR
order stays until dismissal. Follow-ups retain the original project selection
and link to the removed or lost order. The browser checks local loss against
the server transcript boundary and retained PR facts.

When cleanup defers, read the named reason under Retention and protected
cleanup. Repair repository access or inspect the named process in the kitchen
shell. Request cleanup repair to inspect again. Discard permission applies to
the inspected contents; it cannot override an unavailable inspection or
uncertain process ownership. A queued wake keeps the same chef and directory
until its final turn establishes a new full week.

After confirmed removal, use Create linked new order for further work. For
irrecoverable local loss, review the remaining Conversation and PR facts before
creating that linked order on the selected kitchen. It has a new conversation
and cannot recover unpublished files or missing native sessions.

This automated evidence uses accelerated server time, fake GitHub observations
and controlled external CLI/supplier programs. It establishes integration
through owner routes and client cleanup, without establishing installed-machine
authentication, process-inspection permissions, CLI compatibility, native
session availability or live-provider behavior. On an intended machine, inspect
those capabilities through the preparation and repair commands in
[kitchen operations](kitchens.md) before relying on them.
