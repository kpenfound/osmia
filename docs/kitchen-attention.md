# Reading kitchen responses and choosing alerts

Read an order's supplied narration and observed turn ends in Conversation.
Activity retains PR, CI, review and process observations separately. Every
observed turn end has unread access, including an empty response or an error.
Quiet, disconnected and unread describe separate facts. Osmia does not parse
questions or infer that a chef is blocked or ready.

## Mark the responses displayed

`GET /v1/kitchens/orders/{id}/attention` returns response identities, timestamps,
their conversation, read flags, an unread count and the contiguous read watermark
`read_through`. Chef prose and observed turn ends are response entries. Their
identities join to the retained Conversation entries.

Send `POST /v1/kitchens/orders/{id}/read` with exactly the displayed event IDs:

```json
{"events":["observed-turn-end"]}
```

Reading a later response preserves earlier unread gaps. Duplicate acknowledgements
are harmless. Unknown identities, events from another order and non-response
events are rejected without partially acknowledging the request. Reading the
attention endpoint itself acknowledges nothing. These acknowledgements neither
deliver owner messages nor change CLI submission receipts.

## Choose kitchen subscriptions

In-app attention is on for completed turns and newly actionable operational
blocks. Explicit login/preparation failures, reported capability repairs,
uncertain delivery or execution, exhausted provider retries and cleanup requiring
owner input produce operational attention. Repeated observations of the same
current block do not repeat alerts; a repaired block can alert if it occurs again.
Repair details and original events remain available in their own histories.

Both optional subscriptions start off. Read them with
`GET /v1/kitchens/{id}/subscriptions` and replace them with
`PUT /v1/kitchens/{id}/subscriptions`:

```json
{"webhook":true,"pr_events":false}
```

The webhook subscription uses the existing `notify.webhook` configuration. It
creates no destination or delivery channel. With no configured webhook, in-app
attention remains available. Setting `pr_events` to true includes PR association
and changes in observed PR/CI/review facts in alerts. Repeated samples with only
a newer observation timestamp do not alert. Raw PR events otherwise remain Activity; a
resulting completed chef turn alerts normally.

Subscription changes consume earlier accepted observations before taking effect.
Enabling a subscription sends no historical alerts. Event identities and alert
decisions survive service restart and reconnect.

## Mute one order

Send `PUT /v1/kitchens/orders/{id}/mute` with `{"muted":true}` to suppress future
in-app and webhook alerts for that order. Muting also suppresses queued webhook
posts. Other orders keep their preferences. Conversation, unread responses,
Activity, delivery evidence and visible repair history remain available.

Send `{"muted":false}` to allow future alerts. Unmuting does not replay events
accepted while muted. Alerts already emitted remain in history.

## Inspect webhook delivery

Each attention event exposes its in-app emission decision and webhook status.
A subscribed event is pending until the notifier claims it durably, then posts
through the configured webhook. Successful posts are marked sent. Failed posts
remain failed; an interrupted attempt remains attempted with an uncertain result.
Neither is retried automatically, so reconnect cannot repeat an alert whose
delivery may already have happened. A crash after claiming but before posting
can leave the webhook undelivered; the in-app event and unread response remain.

The notifier observes kitchen state on its regular minute poll and wakes on
uploaded observations and admission changes. The attention endpoints also refresh
their durable view. Notification preferences and read state are independent of
Conversation, Activity and message delivery.

## Validation boundary

Focused Dagger scenarios use production HTTP handlers, client transport uploads,
durable service restarts and a fake webhook. Component scenarios exercise
concurrent readers, emission claims and interruption. They do not establish live
provider behavior or installed-machine credentials.
