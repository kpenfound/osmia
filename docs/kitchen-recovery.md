# Recover a kitchen conversation

Keep the client bookkeeping directory, shared kitchen home and order directories
when repairing a kitchen. Accepted owner messages live on the server. Native
sessions, unpublished work and transcript that has not uploaded live on the
kitchen machine. A disconnected machine may still be working.

## Read delivery evidence

Read `GET /v1/kitchens/orders/{id}/delivery` alongside the order's Conversation
and Activity. Each message or wake has its original server acceptance time.
Local receipt, CLI submission and uncertainty have separate producer timestamps.
`conversation` retains the accepted destination. `destination_conversation`
identifies the conversation observed in the latest submission evidence, including
an owner-chosen replacement.

| Stage | Meaning |
| --- | --- |
| accepted | The server retained the input. The kitchen may be offline or busy. |
| received-locally | The client persisted the envelope. The CLI has not necessarily received it. |
| submitted | Local evidence proves submission to the intended conversation or its owner-chosen replacement. It does not prove understanding or completion. |
| submission-uncertain | Submission may have happened. Automatic resubmission is held. |
| proven-not-submitted | This invocation accepted no work. A later attempt still needs current admission. |
| resend-authorized | The owner explicitly requested a separate delivery. The original uncertainty remains in history. |

Submit ordinary input to `POST /v1/kitchens/orders/{id}/messages` with
`operation`, `conversation`, `kind` (`message` or `wake`) and `text`.
Retain the operation value across a lost response. Identical retries return the
original entry and acceptance time; conflicting reuse is refused. Input for a
retired conversation is refused. A queued wake does not launch another lead
during an active turn. A wake referencing an owner message follows that message's
submission evidence without sending the text twice.

## Choose whether to resend

Inspect the current conversation, work and operational holds first. Send
`POST /v1/kitchens/orders/{id}/recovery` with a stable `operation`,
`action: "resend"` and the uncertain event's ID as `target`.

The server retains the original input and creates a separate accepted delivery.
The client must reconcile the native session, process state and git/PR side
effects. An explicit resend can continue the same native conversation after
quiescence is proven even when original submission remains unknown. It preserves
that unknown attempt and the owner's choice. A resend cannot bypass active or
uninspectable processes, a pending stop, preparation, authentication, capacity,
pause, budget or provider holds.

## Choose a replacement conversation

Native continuation uses the retained directory and exact native conversation.
A proven no-start result that specifically establishes unavailable native
continuation can produce a replacement offer. An arbitrary process failure,
missing acknowledgement, silence or lost server contact cannot produce one.

Choose an offer with the recovery endpoint using `action: "replace"` and the
offer event's ID as `target`. The replacement is labelled as an owner choice.
It retains the same directory, original native identity and prior locally
observed transcript provenance. Transcript context does not restore hidden native
state. The original server conversation remains available. Preparing the
replacement does not execute work; a new chef must pass skills preparation and
current admission before starting.

The reply that established unavailable native continuation becomes labelled
pending owner input in the replacement's first task. Its delivery follows the
replacement launch evidence, including uncertainty if acknowledgement is lost.
Other accepted queued messages or wakes remain pending for subsequent native
delivery under current admission. Their accepted entries still belong to the
original conversation; delivery evidence identifies the replacement destination.
Submitted inputs remain transcript context. Uncertain inputs stay held until
reconciliation resolves them or the owner separately authorizes a resend.

If a retained directory is unavailable, recovery reports local state as
unavailable and holds execution. Confirm irrecoverable loss before choosing an
explicit linked new order. After removal, follow-up also uses a linked new order.
Server conversation and observed PR facts can describe published work; they
cannot recover unpushed changes, native session files or unuploaded transcript.

## Reconnect without repeating work

Active chefs continue during a server outage. Runtime observations persist
locally and uploads retain their identities until the server acknowledges them.
A requested hard pause or interrupt stays pending until delivery and cessation
are separately observed. Reconnect exchanges inventory, drains buffered evidence
and reconciles existing work before admitting another invocation. A local admission
intent distinguishes a crash before the backend boundary from an unknown CLI
launch, including the first turn of an order. Stop and owner
recovery commands can arrive during this hold.

Local recovery inspects every clone's current head, branch, edits and remote
branch, and requires successful external PR inspection. Unknown remote outcomes
hold execution. It does not reset clones, repeat a push or open a PR. CLI output
recovery uses the same acknowledgement and turn parsers as live observation.
An active output watcher owns its stream; recovery does not compete with it.
Complete retained frames can restore missing ordinary observations. Partial,
malformed or unattributable output retains uncertainty.

## Connect the local controllers

The client family exposes `KitchenReconcile`, `KitchenReceived` and
`KitchenConnected`. The execution assembly supplies the prepared runtime and
selected backend. `recovery.Local.Deliver` consumes journal envelopes through
current admission; `ApplyChoice` consumes received owner decisions.
`Local.Reconcile` must finish for retained orders before readiness is reported.
`Inspection` requires the kitchen environment and an external PR reader.
Connect its `Session` callback with `Local.SessionInspector` and the selected
backend's `Recover` method. Native input/output and process handles remain local.
Use the current gateway's `Reconcile` method for `ReconcileAdmission`.

The transport-only client holds dispatch when these controllers are absent.
Tests exercise stores, journals, admission, runtime, service routes, local
repositories and fake external CLI/PR boundaries through Dagger. They do not
establish installed-machine login, live provider behavior or credential refresh.

Provider usage limits retain this recovery path. See
[provider retry controls](kitchen-provider-retry.md) for the durable reset and
bounded schedule, owner wait/cancel actions and one-attempt retry.
