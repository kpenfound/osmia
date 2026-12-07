# Kitchen capacity and controls

A kitchen admits one actively cooking order by default. The owner can change
its capacity through `PUT /v1/kitchens/{id}/controls` with an operation identity
and `active_slots`. The initial client capacity is retained until the owner
changes it; reconnect cannot reset it. Quiet conversations use no active slot.
Lowering capacity holds new starts and wakes while existing active orders
continue. A wake during a turn stays queued for the continuing chef.

The same endpoint accepts `pause` as `soft`, `hard` or `none`. A soft pause
holds new work. A hard pause requests an external resumable stop for each
admitted invocation. The shared factory owner pause also applies to kitchens.
Project and factory-role controls retain their workstream scope.

Read `GET /v1/kitchens/{id}/controls` for capacity, active reservations and order
controls. Read `GET /v1/kitchens/orders/{id}/controls` for interruption, retry
eligibility, cost provenance and stop stages. A reservation with uncertain
acceptance occupies capacity until recovery establishes what happened.

## Interrupting and resuming

Send `POST /v1/kitchens/orders/{id}/controls` with an operation identity and
`action: "interrupt"` to request a stop and hold further work. This preserves
the workspace, native session and conversation. `action: "resume"` clears that
owner interruption hold. It does not start a turn or clear another hold.

Stops distinguish requested, received locally, delivered, uncertain and
confirmed. Delivered means the runtime attempted the resumable signal.
Confirmation requires external evidence about the identified processes.
A confirmed stop still requires process, session, receipt and side-effect
reconciliation before further work. Old stop evidence cannot settle a newer
invocation. Offline controls remain pending; losing contact never confirms
cessation or cancels an already active chef.

Owner mutations carry a caller-owned `operation` string. Retrying the same
operation and payload retains the decision and pending command identities.
Reusing it for different content returns a conflict.

## Spend and optional caps

Kitchen spend contributes once to the shared daily budget regardless of how
many projects an order selected. `GET /v1/kitchens/budget` returns the current
local-day start, end and timezone, the shared total, and each kitchen cost's
order, source time, measured/approximate/unavailable coverage and helper
coverage. Observation identities deduplicate reconnect uploads. Attribution
uses the cost source's observation time, including buffered earlier-day costs.

Daily exhaustion holds new starts and wakes. Active chefs continue, so the
daily total can exceed the configured limit. The shared daily status includes
the kitchen portion and flags unavailable ledger reads. Token counts do not
become invented dollar charges. Unavailable costs and helpers are not zero-cost
claims.

Order caps are off by default. Set one with an order control containing
`action: "cap"` and a positive `cap_usd`; omit `cap_usd` to disable it.
Reaching the cap with observed measured or approximate dollars requests a
resumable stop and holds later admission. Increasing or disabling the cap
does not confirm a pending stop.

Accounting and control delivery can be delayed. Helpers and auxiliary calls
may have partial or unavailable accounting or process ownership evidence.
A cap cannot promise an exact dollar ceiling, including during disconnection.

## Controller integration

The client connection supplies a current authenticated `control.Gateway`
through `fleet/client.Options.KitchenConnected`. Local execution uses
`control.Dispatcher` with that gateway, the prepared runtime, the selected
Claude or Codex backend, and a fresh local readiness check. Starts synchronize
approved skills before requesting admission; starts and resumes recheck local
authentication through the runtime's actual backend command path.

The gateway calls the kitchen-only authenticated
`POST /v1/clients/{lease}/kitchen/admit` endpoint immediately before backend
invocation. Admission reserves the invocation durably and checks current
capacity, local and shared pauses, daily spend, cap, interruption, provider or
owner retry eligibility, local preparation/authentication, connection recovery
and delivery uncertainty. Reusing an invocation never authorizes a replay.
Unidentified active inventory holds dispatch until recovery associates it with
an admitted invocation. These endpoints are unavailable on the owner listener.

The dispatcher sends submission certainty through
`POST /v1/clients/{lease}/kitchen/outcome`. A lost grant or outcome leaves a
reservation for reconciliation. Only a proven no-start releases it directly;
method errors and missing records do not prove no start. Runtime observations
carry invocation identities so old turn ends cannot release newer slots.
Active backends retain their existing detached process behavior during outages.

Connection synchronization publishes authorized stop envelopes. The local
consumer passes the accepted command to `control.DeliverStop`, retains its
runtime result in the upload journal and marks the envelope handled only after
durable processing. Recovery establishes current execution with
`Controller.Reconcile`, including submission and side-effect certainty.
A stop confirmation alone cannot resolve an uncertain submission.

The provider-rest controller supplies its durable eligibility with
`SetRetryEligibility`. A due retry uses the same dispatcher and admission
checks; blocked attempts consume no retry here. Provider reset evidence,
backoff counters, owner retry actions and delivery recovery belong to their
respective controllers. These interfaces grant no permission to bypass them.

## Validation limits

Focused Dagger scenarios use the production control store, service handlers,
client gateway, skills consumer and runtime interfaces with fake external
accounting, supplier and backend boundaries. They exercise capacity races,
current holds after preparation, interruption and continuation, source-time
daily spend and pending offline controls. They do not establish installed CLI
compatibility, local credentials, live helper accounting or successful live
model interruption. Full owner-to-client assembly and recovery require separate connected
journey evidence.
