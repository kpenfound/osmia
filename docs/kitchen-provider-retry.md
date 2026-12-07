# Resume after a provider usage limit

A provider limit rests the order in the same backend, lead identity, native
conversation and directory. Accepted replies and wakes stay queued. Resting
does not authorize replacement, a provider switch or replay of uncertain input.

Read `GET /v1/kitchens/orders/{id}/retry` for the episode identity,
`attempts`, `provider_reset`, `next_eligible_at`, `owner_hold` and
`in_flight`. The order and kitchen controls responses also include this
retry state. Times are UTC.

A valid future provider reset determines eligibility. Missing, invalid or
expired evidence uses at most six automatic retries, with waits of 5, 10, 20,
40, 60 and 60 minutes after successive limit observations. The counter counts
automatic attempts made without a known reset; blocked attempts consume none.
An admitted attempt proven not to have started returns its reservation and
counter. Unknown acceptance requires reconciliation before another attempt.

After six unsuccessful unknown-reset retries, `owner_hold` is `exhausted`
and no automatic retry is eligible. A completed turn without provider limitation
clears the episode, counter and provider retry hold. Provider-limit and turn-end
observations from the same invocation retain the episode.

## Choose when to retry

Send `POST /v1/kitchens/orders/{id}/retry` with a unique `operation` and
one `action`:

| Action | Effect |
| --- | --- |
| `wait` | Retain the schedule and counter while holding automatic attempts. |
| `cancel` | Cancel automatic attempts while retaining the order and retry evidence. |
| `retry-now` | Make one attempt eligible now, retaining any existing owner hold for subsequent attempts. |
| `restart-schedule` | Clear the provider owner hold and counter; use a still-future provider reset or begin the five-minute bounded wait. |

Retry the same request with the same operation after a lost response. Reusing an
operation with different content conflicts. Repeating a successful operation
does not issue another permit. Retry-now and restart-schedule require the
current attempt's outcome to settle first.

Every attempt still requires current capacity, preparation, authentication,
pause, daily budget, order cap, owner interruption, stop confirmation and
delivery certainty. An owner action cannot override these holds. Waiting or
cancelling changes retry eligibility; an active process requires the separate
interruption control.

## Recover a delayed retry

Schedules, counters, owner holds and pending attempts survive service restart.
Kitchen synchronization publishes one durable wake for a due schedule.
Recovery reconciles retained processes, native sessions, delivery and git/PR
side effects before delivery requests admission. Offline kitchens start no
server-dispatched work.

A delayed due time permits one attempt. The next limit observation starts the
next wait; elapsed intervals do not cause catch-up attempts. A queued owner
reply can use the eligible attempt in the same conversation. Admission discards
an obsolete timer wake after another input consumes its permit or the schedule
changes.

Focused Dagger scenarios cover timing, current holds, concurrent admission,
owner operations, wake transport, recovery and preservation with fake external
backends and local repositories. These checks do not establish installed CLI
compatibility, credential validity or live-provider success.
