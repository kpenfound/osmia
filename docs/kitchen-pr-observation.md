# Following kitchen pull requests

Each order retains PR facts independently of its chef's execution state. Read
`GET /v1/kitchens/orders/{id}/pulls` for repository, project, PR number,
branch, head, observation time, association provenance and available CI,
review, diff and resolution evidence. Reading this endpoint performs no
GitHub requests. Missing evidence stays unavailable.

The service polls connected kitchen registrations once a minute, including
registrations whose last contact is stale. Remote reads share each project's
git/network capacity with factory operations. The service uses its existing
GitHub client; an injected client without the observation capability leaves
a visible repair reason. `POST /v1/kitchens/orders/{id}/pulls/poll` requests
a refresh through the same capacity checks.

Chef output URLs and uploaded clone observations produce suggestions for
selected repositories. A suggestion has unverified ownership and cannot
automatically wake the chef. Clone discovery can use
`github.Observer.CloneSuggestions` with the inspected branch, head and head
repository; its returned facts travel through the existing execution
observation upload. The recorded clone head can differ from the remote head.

Confirm a suggestion or attach a missed PR with
`POST /v1/kitchens/orders/{id}/pulls`. Its body contains an operation key,
a `pull` identity (`project`, `repository`, `number`) and a reason.
The repository must belong to the order's pinned project selection.
Use `replaces` with the mistaken identity to correct an association, or
`detach: true` to remove it from associated work. The history retains
superseded observations. Retrying the same operation recovers its result;
changing its input requires a different key.

Failed statuses and check runs apply only to their observed commit. A head
change requires fresh CI evidence. Failed or incomplete reads expose uncertainty;
they do not turn missing CI into success. An unavailable permission lookup leaves
the review visible with unknown authority.

The GitHub credential's user supplies the owner identity. Current repository
write, maintain or admin permission authorizes another user's reviews and inline
review comments. Other comments stay visible for owner forwarding; a writer's
ordinary issue comment does not itself authorize an automatic wake. Reviews of
an older head remain visible without waking the current chef.

Confirmed associations can enqueue failed CI, conflicts, authorized reviews,
owner comments and PR resolution as ordinary news. Durable identities include
repository, PR, relevant head and provider event identity. Repeated polls and
reconnects recover the same accepted wake. Delivery and current admission holds
remain with the ordinary kitchen message/control path. The observer never
starts another lead itself.

Forward a visible news entry with
`POST /v1/kitchens/orders/{id}/pulls/forward`, supplying `operation` and
`news` (the entry's event identity). Retrying that operation does not send it
twice. The delivery view reports acceptance, local receipt, submission or
uncertainty separately.

PR opening, readiness and review prose do not finish an order. Only the owner
merges or resolves attempts. Comparison and retention consumers receive
individual resolution facts, unresolved counts, uncertainty and detached
associations; retention must consider every associated PR and unavailable
evidence. One PR's resolution leaves other work active.

Automated checks use fake GitHub responses through the production observer,
owner HTTP routes and durable transport, including restart and permission
failures. They do not establish live GitHub credentials, installed CLI
compatibility or a complete connected kitchen journey.
