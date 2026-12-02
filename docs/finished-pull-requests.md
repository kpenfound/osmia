# Finished pull requests

Osmia observes the current delivery pull request for assembled and delivered
workstreams, including workstreams without a workgroup or incoming dependencies.
A draft can become ready and merge between observations. When its merged head
covers the current pushed work, the service records the outcome and merge commit,
completes delivery through the router and uses the normal merge resolution and
automatic archive flow. The owner does not need to approve readiness for a pull
request that has already merged.

Observation follows the configured `pull_request_poll` cadence and shares the
factory's bounded host capacity. Failed or missing observations remain
retryable. Ordinary status, delivery, inbox and conversation requests read
recorded evidence without contacting the host.

## Terminal facts and outstanding work

A terminal outcome belongs to an exact repository, fork, branch and pull request
number. An older pull request cannot finish the current delivery. A current
merged pull request with a different head, or work added after its publication,
does not prove that work was delivered. Osmia preserves the terminal evidence,
merge commit and unpublished work, suppresses mutations of that pull request and
records a discrepancy for the manager. Such evidence cannot resolve or archive
the outstanding work.

A pull request closed without merging also stops mutation, but supplies no
successful merge resolution or merge-based archive eligibility. Missing pull
requests and host errors supply no terminal facts.

Delivery owns this interpretation. Its recorded evidence distinguishes terminal
suppression, classification that stops redundant observation, and coverage of
current work. Covered evidence can finish an interrupted delivery locally.
Incomplete evidence remains eligible for scheduled repair. A later work revision
cannot inherit earlier merge coverage.

## Dependency maintenance and approval

An upstream merge can require dependency reference updates in an open dependent.
The factory records the follow-up, runs its checks and review, and requests a
maintenance final review. Publication requires that dependent workstream's own
fresh delivery approval, pinned to its current review, commit and description.
Workgroup ratification and a sibling's approval cannot authorize the update.

If the dependent's own pull request finishes first, recorded evidence prevents
new maintenance. If an incoming merge queues maintenance first, the operation
boundary reconciles the dependent's own pull request before applying it. Queued
follow-ups, final reviews and publication settle or remain held with their
work preserved. A finished member has no Update pull request approval card.

The host can merge a pull request between a read and a write. Terminal write
responses, recoverable errors and subsequent observations feed the same
reconciliation policy. A lost response leaves the result unknown until evidence
settles it. Persisted operations resume after restart, retain available merge
evidence and avoid repeating obsolete writes or announcing another readiness
attempt. Archive holds and cleanup requirements still apply.

Recovery starts with the saved classification. If a merge covers the current
work and recording delivery was interrupted, the service completes delivery and
settles the pending publication using that evidence, even during a host outage.
If delivery committed before the interruption, replay retains that transition
and its manager notice. Neither case needs another owner approval. This does
not authorize publication of additional work on an open dependent.

## Reading an Update pull request action

The action comes from the delivery presentation's `maintenance` field.
That field describes pending integration on a delivered workstream whose own
pull request has no recorded terminal outcome. The label alone does not prove
that a follow-up ran or that a host write was attempted.

The card can reflect an incoming merge before the service observes the member's
own merge. At the maintenance boundary, the service reconciles the own pull
request and suppresses the update if it is finished. If dependency work already
landed locally, its branch and review remain recorded; the terminal pull request
does not prove that additional work was delivered. The manager receives the
discrepancy while the Update pull request approval card stays closed.

Trace the records in this order:

1. Inspect the current publication and own pull request outcome, including their
   identity and current-work coverage. Workflow state alone is insufficient.
2. Inspect dependency edge observations and `final/followups.json`. A
   `dependency-update-…` unit records required work; its unit transitions and
   turns show whether that work started, passed checks, was reviewed and landed.
3. Match the presented final report's operation to the `delivery-review`
   operation. Its maintenance and edge pins identify the integration it reviewed.
4. Match publication to the `publish-upstream` operation and its approval pins.
   A queued operation records intent. Its inspection, retry, result and
   acknowledgment records describe recovery. A remote error can leave the effect
   unknown; the label and intent alone cannot establish whether the host changed.

The deterministic journeys use a fake host with separate lookup and write
counters. They distinguish displayed maintenance, recorded follow-up work,
review and publication intents, and actual host write attempts. No affected
production pull request or incident trace was supplied for this investigation,
so attribution of a particular production incident remains a hypothesis.
