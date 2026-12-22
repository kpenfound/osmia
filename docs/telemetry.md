# Telemetry

With `[telemetry] endpoint` set, the service exports surviving history rows as
OpenTelemetry spans to that OTLP/HTTP collector, in order, and resumes from
where it stopped after a restart or a collector outage. Rows the collector
accepted just before the service stopped can be sent again after the restart,
with the same trace and span IDs. A committed direct landing has a separate
best-effort send because its history is deleted at commit. The service name
is `osmia`.

## Spans

A span is named `osmia.<kind>` for the row's kind. Every span of one workstream
shares a trace, so a workstream reads as one trace from hand-in to deletion. A
row outside any workstream belongs to its workgroup's or project's trace.

History spans carry `osmia.project`, `osmia.workgroup`, `osmia.workstream`
and `osmia.subject` where set. General history spans also carry
`osmia.actor`, `osmia.summary` and scalar body fields as `osmia.<field>`.
They use the row's recorded start when present and the row's timestamp as
their end. Without a start they are instantaneous. Timing records and
direct-landing notifications carry only their structured fields.

| Span | When | Duration | Attributes beyond the common ones |
| --- | --- | --- | --- |
| `osmia.transition` | A subject changed state. | none | `subject_kind`, `name`, `from`, `to`, `note` |
| `osmia.initiative` | An initiative recorded an activity event. | the whole activation for `ended`, otherwise none | `initiative`, `activation`, `event`, and where applicable `input`, `outcome`, `design`, `work`, `suggestion` |
| `osmia.turn` | A session ended and its turn is done. | the attempt | `turn`, `type`, `role`, `attempt`, `outcome`, `profile`, `model`, `agent`, `client`, `cost_usd`, `cost_known`, `wait_ms`, `tokens_total`, `tokens_input`, `tokens_cache_read`, `tokens_cache_write`, `tokens_output`, `tokens_sessions`, `tokens_unreported`, `tokens_known`, `turn_tokens_total`, `turn_tokens_unreported`, `turn_tokens_known` |
| `osmia.turn-retry` | A session failed and the turn is queued again. | none | as `osmia.turn`, without `wait_ms` and the `turn_tokens_*` attributes |
| `osmia.turn-failed` | A turn spent its retry budget. | the attempt | as `osmia.turn` |
| `osmia.turn-limited` | A turn waits because its provider has no capacity. | none | as `osmia.turn`, without `wait_ms` and the `turn_tokens_*` attributes |
| `osmia.turn-fallback` | A session's provider had no capacity and the turn starts again on the fallback profile, within the same attempt. Written when the fallback starts, it covers the limited session. | none | `turn`, `type`, `role`, `attempt`, and the limited session's `profile`, `model`, `agent`, `client`, and its `tokens_total`, `tokens_input`, `tokens_cache_read`, `tokens_cache_write`, `tokens_output`, `tokens_sessions`, `tokens_unreported`, `tokens_known`; no `cost_usd`, `cost_known`, `outcome` or `wait_ms` |
| `osmia.reference-opened` | A builder or an architect ended its turn with `open_project`, and the project became one the work reads. | none | `reference`, `reference_project`, `commit`, `turn`, `type`, `role` |
| `osmia.operation` | An operation succeeded. | from its start | `operation`, `action`, `attempt`, `outcome` |
| `osmia.operation-retry`, `osmia.operation-failed` | An attempt failed, or the retry budget is spent. | from its start | as `osmia.operation` |
| `osmia.decision-open` | A decision opened. | none | `decision`, `decision_kind`, `answerer` |
| `osmia.decision-passed` | A decision moved to its next answerer. | the time the answerer held it | `decision`, `decision_kind`, `by`, `answerer`, `why` |
| `osmia.jev` | Jev looked at one decision. | the call to Jev, when one was made | `decision`, `decision_kind`, `outcome`, `pick`, `confidence`, `threshold`, `offered` |
| `osmia.decision-answered` | A decision was answered. | since it opened | `decision`, `decision_kind`, `option`, `label`, `by`, `confidence`, `recommended`, `recommended_by`, `question`, `text` |
| `osmia.research` | A session searched the web or read a page. | none | `turn`, `tool`, `about`, `found`, `ok`, `error` |
| `osmia.decision-void` | A decision was voided by a move of its subject. | none | `decision`, `decision_kind`, `answerer` |

Feature verification belongs to the builder's `implement` report. Historical
`osmia.check` spans with `unit` identify separate runs. On those spans,
`reported` distinguishes an agent report from a service result.

On `osmia.check`, only a subset of checks sets `selected` to true.
`selection` names the links reached on either attempt and separately lists
any selected links that never ran. `selection_details` explains fallbacks and
context dropped to fit. The event retains the full text. The span omits empty
strings and strings longer than 512 bytes.

Group `osmia.initiative` spans by `osmia.project`, `osmia.initiative` and
`osmia.activation`. The initiative is the subject and the activation is its
turn ID. `osmia.event` is `started`, `input`, `unavailable`, `finding`,
`attempt-failed` or `ended`. Count `ended` spans by `osmia.outcome`:
`proposed` (with `osmia.design`), `nothing-actionable`, `overlap` (with
`osmia.work`), `repeat-suppressed` (with `osmia.suggestion`),
`insufficient-evidence` or `failed`. An ending span runs from the first
attempt's start to the activation's end. The feed keeps 500 history rows per
initiative. A row trimmed before the exporter reads it is not sent.

`outcome` on `osmia.jev` says what became of Jev's look at the decision:
`decided` when its pick was the answer, `recommended` when the pick fell below
`threshold` and went on as a recommendation, `deferred` when Jev left it to
the next answerer, `refused` when the service refused the pick, `unoffered`
when Jev named an option the decision does not have, `unavailable` when Jev
could not be asked, and `not-asked` when the decision offered Jev nothing to
pick from. `pick` and `confidence` are present when Jev picked an option the
decision offers, and `offered` is how many options it was shown.
`recommended` on `osmia.decision-answered` is the option the decision carried
as a recommendation when it was answered, and `recommended_by` the answerer
who passed it on with that option, so an answer can be compared with what Jev
or the manager recommended.

`wait_ms` is how long the turn was queued before its session started.
`outcome` on a turn is the outcome its tool recorded, such as `done`, `verdict`, `asked` or `opened`, and
the turn's state when it recorded none. Attribute values are strings.

`cost_usd` is the turn's cumulative cost through that attempt, including
earlier attempts and sessions that led to a fallback. Do not sum these values
across spans of one turn. `osmia.turn-fallback` carries tokens but no cost
fields. `cost_known` is true when the turn's accumulated cost is positive,
not a guarantee that every session had a price. Claude reports its cost;
[Codex costs are estimates](configuration.md#what-each-budget-does).

`attempt` is the turn's running attempt number on `osmia.turn`,
`osmia.turn-retry`, `osmia.turn-failed` and `osmia.turn-fallback`. On
`osmia.turn-limited` it is that number less one. Waiting for capacity
spends no retry, so the next run uses the same number. An attempt
numbered 3 that falls back and then waits for capacity exports an
`osmia.turn-fallback` span with `attempt` 3 and an `osmia.turn-limited`
span with `attempt` 2. The rows of its next run carry 3. Read each span's
figures from the span itself and never group on `attempt`.

### Tokens

A turn attempt may run several agent sessions: a session rerun without web
tools when the backend refuses them, and one session on each fallback
profile. Every turn span covers a set of those sessions and carries their
token usage, and each session is covered by exactly one turn span. An
`osmia.turn-fallback` span covers the session whose profile had no capacity.
The attempt's `osmia.turn`, `osmia.turn-retry`, `osmia.turn-failed` or
`osmia.turn-limited` span covers the sessions after the last fallback. When
the `osmia.turn-fallback` row cannot be recorded as the fallback starts, the
fallback still runs, and the row is recorded just before the attempt's final
row, still naming the limited session's profile, model, agent and client. A
turn queued again starts its next attempt with no usage carried over.

Before an accepted report, a capacity limit produces `osmia.turn-fallback`
when another profile starts or `osmia.turn-limited` when the turn waits.
After an accepted report, the same limit finishes the turn. Its
`osmia.turn` span counts that session once, with its profile, client and
tokens and the turn's accumulated cost. There is no fallback or wait
span for that session. If a writable view fails to return or the service
cannot keep it, the session counts on `osmia.turn-retry` or
`osmia.turn-failed` even if it reported before the failure.

| Attribute | Meaning |
| --- | --- |
| `tokens_total` | The sum of agentcore's `TokenUsage.Total()` over the span's sessions that reported usage: the sum of the four counts below. |
| `tokens_input` | Uncached input tokens: input neither read from nor written to the prompt cache. |
| `tokens_cache_read` | Input tokens read from the prompt cache. |
| `tokens_cache_write` | Input tokens written to the prompt cache. |
| `tokens_output` | Output tokens, reasoning and thinking included. |
| `tokens_sessions` | How many sessions the span covers. |
| `tokens_unreported` | How many of those sessions reported no usage. |
| `tokens_known` | `true` when the span covers at least one session and every one reported usage. |

A session reports no usage when agentcore returned a result without usage,
or returned no result at all, as for a session stopped at its timeout. The
service stops waiting for a remote session when its client stops answering
or when the turn's context ends. Either way, the session counts as one
unreported session if a client had claimed its offer, and the span's
`client` names that client; it adds no session if none had. A result the
client sends afterwards is refused and adds nothing, even when the same turn
has been placed on the same client again.
An outcome from a client that does not say how many sessions it ran also
counts as one unreported session. A request agentcore refused before running the model and a
failure before agentcore was asked to run, such as preparing the view or
downloading it to a client, are not sessions. Usage a session reported is
kept however its attempt ends: in error, at a provider limit, without an
outcome, or with a view that failed to come back.
A turn cancelled while it runs, because its subject was moved, writes no
turn row, so the usage of its running attempt is not exported, as its cost
is not. Rows already written for that attempt, such as `osmia.turn-fallback`,
stay.

The five counts are present only when at least one of the span's sessions
reported usage. An absent count means unknown, never zero; that includes
older spans, which carry none of these attributes. A reported zero is
exported as `0`. `tokens_known` describes the whole span, not the counts: a
span whose sessions all reported zero carries `tokens_total` `0` with
`tokens_known` `true`, and a span where some sessions reported zero and
others reported nothing carries `tokens_total` `0` with `tokens_known`
`false`. No count is estimated or derived from cost.

The span that ends a turn, `osmia.turn` or `osmia.turn-failed`, also carries
the turn totals over every turn span of the turn, across its attempts and
fallbacks. No other span carries them. A turn some of whose earlier spans are
older spans without token attributes has totals over the spans that carry
them, and `turn_tokens_known` `false`.

| Attribute | Meaning |
| --- | --- |
| `turn_tokens_total` | The sum of `tokens_total` over the turn's spans. Present only when at least one session of the turn reported usage. |
| `turn_tokens_unreported` | The sum of `tokens_unreported` over the turn's spans. |
| `turn_tokens_known` | `true` when the turn ran at least one session, none was unreported, and every earlier span of the turn carries token attributes. |

For per-attempt, per-profile, per-model or per-role figures, sum
`tokens_total` over all turn spans, `osmia.turn-fallback` included. For
per-turn figures, sum `turn_tokens_total` over the spans that end a turn.
The two overlap by design: never add them together. Count each span ID once,
since a span sent again after a restart would otherwise be counted twice.

Deleting a workstream does not remove its spans from the collector. The
collector is where a finished workstream's timeline stays readable.

## Timing evidence

Apiary uses OTLP traces for merged-unit session time and delivered-workstream
elapsed time. Dashboards publish aggregates and coverage counts. All attribute
keys in this contract have the `osmia.` prefix and all attribute values are
strings. Counts are decimal integers and an observed zero is the string
`0`. An omitted count is unknown. OTLP start and end fields are Unix
nanoseconds. Duration calculations can use nanoseconds and convert to seconds
for display. All intervals are half-open, including the dashboard range
`[from, to)`.

Decision, check and scheduler timing carry `timing_version=1`. Session and
call timing carry `timing_version=2` and `timing_schema=1`. The version is
saved with the observation. An unrecognized version supplies unknown coverage.
Earlier session rows require documented direct boundary evidence before they
can supply duration. Transition and operation evidence uses the history span
contract.

| `timing_bounds` | Meaning |
| --- | --- |
| `interval` | The OTLP start and end are qualified boundaries on a common clock. Equal endpoints represent a proven direct zero. |
| `event` | Both OTLP timestamps equal the observed instant. |
| `unknown` | Both OTLP timestamps equal the recording time. Any individual observed boundary appears as `observed_start_unix_nano` or `observed_end_unix_nano`. The recording time supplies no duration. |

`coverage` describes the evidence the producer expected to observe.
`complete` means that evidence is available, `partial` means some of it is
available, `unknown` indicates missing or unverified evidence, and `not-run`
records an observed absence of execution. Coverage and bounds are independent.
A bounded interval can carry partial call coverage. Missing reports supply
unknown coverage. Timing attributes contain scope, identifiers, outcomes,
coverage, counts and timestamps. Provider payloads and free-form content stay
out of timing records. Use only the documented structured fields when reading
milestones or role attempts from general history spans.

| Timing span | Correlation |
| --- | --- |
| `osmia.session-timing` | The service turn and placement identify the dispatch context. `invocation` identifies a distinct execution. A placement can carry missing coverage without a known invocation. |
| `osmia.session-call` | `invocation` joins the call to its agent session. `call`, `call_kind` and any `parent_call` relate call observations within that invocation. |
| `osmia.decision-timing` | A decision or gate ID identifies the hold or gate. The member scope and recorded applicability identify which timeline can use it. |
| `osmia.final-checks` | Workstream, commit and round identify a check wait. A commit can have several separate rounds. |
| `osmia.scheduler-wait` | The service turn, type, role and scope identify the queued work. Each bounded observation has its own span identity. |

Deduplicate by the pair of OTLP trace ID and span ID before joins, clipping
or counting. A history row keeps its trace, span ID and original times
through collector delay and cursor replay. Distinct observations have
different span IDs even when they share an event timestamp, service turn or
provider session. Use the producer's domain IDs to correlate related
observations. A trace follows the narrowest available scope, so joins from
a workgroup observation to a member use the documented scope and member
applicability.

### Lifecycle milestones

| Milestone | Span and fields | Event time |
| --- | --- | --- |
| Hand-in | `osmia.transition` with `subject_kind=workstream`, `subject=workstream ID`, and absent or empty `from`. `project`, `workgroup`, and `workstream` identify the member. `to` is its initial state, including `ratified` for a direct start. | Transition timestamp. |
| First implementation | The first `osmia.transition` with `subject_kind=unit` and `to=implementing` for a workstream and unit `subject`. | Transition timestamp. |
| Unit merge | `osmia.transition` with `subject_kind=unit` and `to=merged`, joined by `workstream` and unit `subject`. `to=removed` records removal. Select only observed merges. | Transition timestamp. |
| PR handoff | `osmia.operation` with `action=mark-ready` and `outcome=succeeded`, scoped to the workstream. `operation` identifies the operation. | Span end, when the service records the completed handoff. |
| Direct landing | `osmia.operation` with `action=land-delivery` and `outcome=succeeded`, scoped to the workstream. `operation` identifies the operation. | Span end, when the service records the successful direct landing. |

The delivery endpoint comes from a committed successful operation. Draft
publication, entry into `delivered`, a failed operation, abandonment, PR
merge or closure, and other transitions to `gone` supply no delivery
endpoint. For direct landing, the transaction deletes the operation and
history it just wrote. The exporter attempts one asynchronous OTLP send
after commit using the operation row's original trace ID, span ID and
timestamps. The service holds no durable pending copy and deletion proceeds
independently of the collector. A shutdown or collector failure can lose that
endpoint. Deletion can also remove other unexported history before the cursor
reaches it. Rows still held by the service continue through cursor replay.

### Session and call spans

The service records `turn`, `type`, `role` and scope from the dispatched
turn when the telemetry endpoint is configured. `placement` identifies a
local dispatch or an accepted fleet offer.
`client` and `sandbox` identify the assigned execution environment. A
worker supplies timing through its accepted offer and cannot set the scope.
Reuse of a client, turn, attempt or provider session ID does not reuse the
opaque `invocation` ID. The `review-final` type identifies final review.
Direct delivery can reuse the unit verdict, which creates no final review
invocation. Workgroup-scoped activity applies only to eligible member
timelines under the rules below and supplies no unit session.

Each `osmia.session-timing` dispatch summary has no `invocation`. Count
`reported_invocations` once per placement after replay deduplication and
reconcile it with distinct invocation rows. `missing_invocations` counts
known missing reports. `not_run_invocations` counts confirmed prelaunch
omissions. Summary `coverage_reason` includes `not_launched`, `missing_report`,
`lost_report`, `unsupported_worker`, `invalid_report` and
`result_size_limit`. A claimed offer lost before the service accepts a
result has unknown coverage and an unknown invocation count. Accepted
reports survive turn errors, timeout, cancellation, profile fallback and
failed view return or capture. Abrupt service shutdown can leave a coverage
gap before evidence is committed.

| Attribute | Meaning |
| --- | --- |
| `backend`, `cli_version`, `outcome` | Backend, observed CLI build when available and observed execution outcome. |
| `quality`, `clock`, `resolution_ms` or `resolution_ns` | Boundary qualification, clock basis and clock resolution. Qualified session clocks use `execution_utc`. |
| `start_source`, `end_source`, `start_provenance`, `end_provenance` | Direct edges use `exec_event`, `process_exit_event` and `observed`. Bracketed edges use `spawn_bracket` or `child_exit_bracket` and `estimated`. An estimate can have one direct edge. |
| `max_early_ms`, `max_late_ms`, `max_duration_inflation_ms`, `max_duration_omission_ms` | Possible excess per edge and total duration error. A qualifying enclosure has zero omission. |
| `observed_start_unix_nano`, `observed_end_unix_nano`, `launch_latest_unix_nano`, `exit_earliest_unix_nano` | Available unqualified readings. The last two fields retain the inner edges of rejected session brackets. |
| `session_coverage`, `model_coverage`, `tool_coverage` | Independent coverage levels. Each can carry a comma-separated `*_coverage_reasons` list, including `missing_boundary`, `source_unavailable`, `clock_unverified`, `uncertainty_exceeded`, `unsupported_version`, `unknown_version`, `coverage_unproven`, `no_evidence`, `incomplete_source`, `cleanup_failed`, `call_outside_session` and `invalid_report`. |
| `reported_model_calls`, `reported_tool_calls`, `bounded_model_calls`, `bounded_tool_calls`, `model_losses`, `tool_losses` | Per-invocation counts. Compare against distinct call IDs received. Bounded counts include independently usable calls of an unusable session. Known losses add to the report count for coverage. Omitted counts leave the quantity unknown. |
| `call`, `call_kind`, `call_source` | Opaque call ID, `model_request`, `native_tool` or `mcp_tool`, and source. `rollout_inference` identifies provider attempts. `rollout_runtime` identifies execution evidence. `app_server_duration` and `rollout_bridge` indicate partial evidence. |
| `reported_duration_ms`, `handler_duration_ms` | Duration supplied by the provider or measured in an Osmia handler. A duration alone supplies no position on the execution clock. |

The Codex observer in sbx uses private guest storage for rollout data. A
matched managed MCP observation can carry the time spent executing the
handler. With fleet forwarding, the service measures the actual handler
body using an opaque call token bound to the offer. Cross-clock alignment
is unverified, so guest and remote managed handler measurements supply
duration only. An anchored provider call retains its original interval.
`managed_mcp_unmatched` observations supply unpositioned duration, which can
survive without an invocation when its report was lost. Host and
confined-host launches can supply partial call evidence. New Claude
collection is deferred.

A direct session uses verified launch and exit. A Codex `bounded_estimate`
uses the enclosing interval `[s0,e1)` for launch bracket `[s0,s1]`
and exit bracket `[e0,e1]`. The shared agentcore validator requires verified
clock and source evidence, outward-rounded millisecond bounds and
`s0 <= s1 < e0 <= e1`. It accepts the enclosure when
`U = (s1 - s0) + (e1 - e0)` is at most 100 ms and `100 * U <= e0 - s1`.
Established rollout edges outside the enclosure invalidate it. Qualifying
estimates carry partial session coverage. Ordered timestamps alone supply
unknown bounds. Independent calls survive rejection and supply no unit
slice without a qualified session.

### Merged-unit session time

Select units by their observed merge timestamp in `[from, to)`. Join evidence
through the merge by workstream and unit subject. Use earlier history even when
implementation started before `from` or the implementing transition is
missing. Workstream delivery is independent of unit selection. An active unit
or a unit removed without a merge supplies no sample. Include observed
invocations through merge even when they failed, retried, fell back or came
from a worker. Queue time, view preparation and capture, dispatch time, and
gaps between invocations supply no session time.

For each selected unit, take the union of bounded agent invocation intervals
through merge. Repeat independently for each unit and role. Clip a call to
its own bounded invocation and to the merge. Take the union of observed model
request intervals first, then the union of observed native and MCP tool
execution outside model time. Prefer separately timed request tries where
they provide measurements for the enclosing retry-inclusive request. Use an
enclosing retry-inclusive interval only when it is the sole request timing
evidence. Unobserved tries remain a coverage gap. Permission waits and
refusals without execution supply no tool time. Concurrent or nested calls
can contribute to call counts while their elapsed time is allocated once.

Assign residual time to other in-session activity only in proven interior
segments where every active invocation has complete model and tool
coverage. For an estimate, the proven interior is `[s1,e0)`. Assign
uncertain residual time to unknown. Keep usable boundaries and calls from partially observed
units. Report unbounded invocations, unpaired calls, missing reports and
unsupported or unverified capabilities separately. They supply no invented
durations. A known refusal before agent launch is a no-run observation. Use
the qualified execution clock boundaries for session duration.

For each breakdown, count a unit with any bounded session once in the common
sample for every slice, including when its measured union is zero. Sum the
unit allocations for each slice across that breakdown. Divide each slice
total by the unit sample count for the arithmetic mean. Divide each slice
total by the summed union time for its share. Report selected units, bounded
measurement samples, partially observed samples and units lacking bounded
measurements. A bounded sample with a missing invocation boundary or
incomplete call coverage is partial even if known calls fill its measured
time. Publish distinct invocation and observed call counts alongside their
bounded and missing counts, after deduplication. An empty sample has no
duration mean.
A nonempty sample whose union totals zero has zero means and undefined
shares. A role with no observed run or coverage for a selected unit supplies
no sample for that role, and no inference about whether the role ran.

#### Unit example

For `[12:00, 13:00)`, unit A merges at 12:00, B and C merge later in
the hour, and a unit merging at 13:00 is outside the cohort. A began
implementation before 12:00. Its builder has a partial ten-second session.
Its model call covers seconds `[0,4)` and its tool covers `[2,6)`.
The builder gets four model seconds, two tool seconds and four unknown
seconds. Its reviewer has a complete session over `[5,9)`, with a model
call over `[6,8)` and a tool over `[5,7)`. The reviewer alone
contributes two model, one tool and one other second. In the overall
breakdown A has ten seconds of union time. Six go to model requests, two
to tools and two to unknown. The reviewer's other time overlaps the
partially observed builder session, so it remains unknown overall.

B has a complete four-second builder session with one model, one tool
and two other seconds. Its reviewer has a bounded zero. C has an unbounded
builder invocation and no observed reviewer timing. A repeated export of
A's tool span counts once. The cohort has five invocation reports, four
bounded sessions and one unbounded session. Six calls have bounded intervals.
The overall sample contains A and B, including one partially observed unit.
C is the one selected unit missing bounded measurements.

| Breakdown | Measured units | Model | Tool | Other | Unknown | Union |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Overall totals in seconds | 2 | 7 | 3 | 2 | 2 | 14 |
| Overall means in seconds | 2 | 3.5 | 1.5 | 1 | 1 | 7 |
| Overall shares | 2 | 50% | 21.4% | 14.3% | 14.3% | 100% |
| Builder totals in seconds | 2 | 5 | 3 | 2 | 4 | 14 |
| Builder means in seconds | 2 | 2.5 | 1.5 | 1 | 2 | 7 |
| Builder shares | 2 | 35.7% | 21.4% | 14.3% | 28.6% | 100% |
| Reviewer totals in seconds | 2 | 2 | 1 | 1 | 0 | 4 |
| Reviewer means in seconds | 2 | 1 | 0.5 | 0.5 | 0 | 2 |
| Reviewer shares | 2 | 50% | 25% | 25% | 0% | 100% |

The builder sample has one partial unit and one selected unit with missing
boundaries. The reviewer sample has two complete units, one of them measured
zero, and one selected unit without reviewer evidence.

#### Estimated and incomplete samples

A 12,000 ms enclosure with launch excess at most 12 ms and exit excess at
most 16 ms qualifies. A model attempt over `[1000,2500)` contributes
1,500 ms. A 25 ms unanchored MCP duration supplies coverage only. That unit
contributes 12.5% model and 87.5% unknown. A failed sibling invocation with
an unverified session clock supplies coverage without a denominator. A
prelaunch refusal before a web-tool rerun adds a non-run observation.
A profile fallback receives a new placement and invocation identity.
Failed and cancelled runs with qualified boundaries count in the same way
as successful runs.

An estimate with launch and exit limits of 4 and 6 ms qualifies at 1,010 ms
and fails at 1,009 ms. At 10,000 ms it qualifies, and a merge at 9,000 ms clips
1,000 ms of the session. Model `[1000,4000)` and native tool
`[3000,9500)` contribute 3,000 ms model and 5,000 ms tool after clipping
and overlap allocation. The remaining 1,000 ms is unknown with partial
call coverage. Report 500 ms of observed tool clipping separately from
unknown collection losses.

Estimates can increase the denominator and mean duration and lower the
share of fixed observed calls. Each enclosure includes at most 1% of the
minimum lifetime and 100 ms of excess, with zero omission. An isolated,
unclipped estimate reduces a fixed call share by less than one percentage
point. That percentage bound need not hold after union or merge clipping.
Sum contributing excess limits and cap the result at the counted union
for a conservative ceiling. Use the measured union for shares and means.
Show contributing estimates by quality and source, affected units, and
rejected and missing samples. Check the frequency of estimates and short-run
rejections in the actual deployment. Older workers and unsupported paths
supply coverage gaps without synthetic zeroes or other activity.

In the shared dashboard fixture, the first merged unit has two synthetic,
fully covered direct sessions in one role, `[0,8)` and `[6,10)` seconds.
A model attempt over `[1,5)` and a tool over `[3,7)` give four model, two
tool and four other seconds. The second unit in that role has a six-second
cancelled estimate with 10 ms of excess allowed at each edge, two model
seconds and four unknown seconds. The third has only an unbounded report.
There are two measured units and three contributing invocations across
16 seconds. Model, tool, other and unknown means are 3, 1, 2 and 2 seconds.
Their shares are 37.5%, 12.5%, 25% and 25%.

### Delivered-workstream elapsed time

Find each member's first observed successful delivery across available history.
When the hand-in is observed, consider successes at or after that hand-in.
Then filter on the success timestamp in `[from, to)`.
A later success cannot reselect a member first delivered before `from`.
A complete timeline requires an observed hand-in and successful delivery.
Report selected successes, complete timelines and successes missing hand-in.
Hand-ins with no observed successful delivery have no eligible elapsed
duration. Use the complete interval from hand-in to success, even when
hand-in precedes `from`. Pre-hand-in design, post-handoff PR wait and
terminal observation after delivery are outside this interval.

Clip applicable evidence to each delivered member's interval. Include
pre-build role activity and workgroup evidence explicitly applicable to that
member at the time. Shared ratification can apply to multiple members.
Intersect a shared hold with each member's applicability and timeline.
A private decision applies only to its own scope.

Use claim-to-end attempts from `osmia.turn` and `osmia.turn-failed`,
including view preparation and result capture, using `turn`, `type` and
`role` for attribution. Exclude queue time and gaps between attempts.
Missing attempt boundaries leave the attempt duration unknown. Keep
independently bounded activity for that turn, such as a measured invocation.
Instantaneous retry, capacity-limit and fallback events supply no attempt
duration. Attempt numbers can repeat and do not bridge missing boundaries.
Keep `type=review-final` separate from other reviewer activity. A unit
verdict reused for delivery contributes no final-review turn.

Slice the timeline at activity boundaries. Union concurrent attempts within
each role category. Split elapsed time in each slice equally among distinct
active role categories. Of the remaining elapsed time, allocate observed
final checks first, then owner wait, then scheduler wait. Unsupported gaps
remain unclassified. Within a wait category count overlapping evidence once.

- Final checks use bounded `osmia.final-checks` rounds. Decision time
  between rounds and final review fall outside the check wait.
- Owner wait covers observed periods when the pending decision's holder is
  the owner, or a defined gate records the owner as the blocker. Bound a hold
  by opening with or transfer to the owner, and by transfer away, answer,
  withdrawal, void or end of applicability. An owner override or an option
  reserved for the owner supplies no evidence of a prior wait.
- Scheduler wait requires an observed eligible queued role waiting for
  capacity or a compatible slot. Use the bounded portions of
  `osmia.scheduler-wait`, including intervals with partial coverage.

Sum elapsed allocations across eligible complete member timelines. Divide
each category by the combined elapsed time for its share. Members can overlap
in wall-clock time, and each member's elapsed time belongs in the denominator.
Keep incomplete attempt coverage visible in the counts even when the member's
overall elapsed time is known.

#### Decision holds and owner gates

`osmia.decision-timing` carries `subject_kind`, `decision`, `decision_kind`,
`event` and `holder` with the applicable `project`, `workgroup`, `workstream`
and `subject` scope. Holder and answerer codes are `jev`, `manager` and
`owner`. The legacy `osmia.decision-answered` span still measures from
opening to answer, across all holders.

| `event` | Time and attribution |
| --- | --- |
| `opened` | An event at opening. `holder` is who first received it. |
| `transferred` | The interval from when `previous_holder` received it until transfer. `holder` receives it at the end of the span. |
| `answered` | The interval from when the final `holder` received it until answer. `answered_by` identifies who answered, including an owner override. |
| `withdrawn`, `voided` | The final `holder` interval, ending when the cause is withdrawn or the subject moves and voids the decision. |
| `gate-start`, `gate-end` | Events at the onset or end of owner blocking. `holder=owner` describes the block. `gate` equals the source decision ID. `gate_kind` identifies the gate. |
| `gate-applies` | An event when the workgroup starts referencing the project in `project`. It establishes the scope of that project's `storage-repair` gate, with no decision or holder of its own. |

Use bounded holder intervals and attribute a transfer interval to
`previous_holder`. Use `holder` on the three closing events. An open
decision or an unpaired gate boundary supplies an observation, with no
bounded duration. A close or transfer can use the persisted holder start
even when its opening span is unavailable. Missing or reversed bounds
have partial coverage. Timing rows carry only scope, codes, IDs and
times. Decision text, answers, recommendations and reasons stay with the
existing decision records and spans.

Deduplicate observations by trace and span ID. Pair gate starts and ends
in timestamp order within each `gate` and scope. A
`ratification` gate supplies one stream of boundaries per governed
workstream. When the owner holds a group's `shed-outcome` or `ratify`
decision, the gate applies to members in `sketched` or `in-shed`. The
member can enter or leave those states independently while the shared
decision remains open. A member ratified separately leaves the gate at
its own move. Attribute elapsed time to the members with gate evidence
and use the group decision span for holder changes and closure. A private
decision on a member or one of its subjects applies only to that member.

Project gate boundaries use `subject_kind=project`, with `gate_kind` set
to the blocking decision kind, such as `storage-repair` or a project-wide
`budget`. Join through the member's own project and intersect with its
observed timeline. Storage repair also holds work that needs the project
as a reference. Apply a referenced project's repair gate to the members of
the workgroup from its observed `gate-applies` timestamp, which comes from
hand-in or a turn opening the reference. Intersect this applicability with
the bounded repair gate and the member's timeline. The owner wait ends
with retry or withdrawal. Time spent upgrading storage and dependency gaps
without applicable gate evidence remain unclassified unless other evidence
covers them.

Older histories can lack gate starts or reference applicability. A member's
deletion can also remove gate events before the exporter reads them.
Unpaired or missing gate evidence supplies no elapsed duration.

For example, Jev receives a decision at 12:00, passes it to the manager
at 12:01, and the manager passes it to the owner at 12:03. The owner
answers at 12:05. The owner interval is two minutes. If the owner instead
answers at 12:03 while the manager still holds it, all three minutes belong
to Jev and the manager and there is no owner interval. A decision opened
directly with the owner starts the owner interval at opening.

If the owner holds ratification from 12:00 to 12:05 and one of two
members ratifies separately at 12:02, their gate intervals give two and
five minutes respectively. A private owner decision on the first member
from 12:01 to 12:04 brings that member's owner-wait union to four minutes
before role and check precedence. The second member still contributes five
minutes. A workgroup hold is never added again to its member gate intervals.

#### Final check rounds

`osmia.final-checks` carries `project`, `workgroup`, `workstream` and
`subject` for the workstream. `operation` and `round` both identify the
`watch-checks` operation. `commit` is the signed `PullRequest.Pushed` SHA.
Final review uses `PullRequest.Reviewed`, which can be a different commit.

For a bounded round, the start is when the current watch was queued after
publication, renewed waiting, a successful rerun request or a manual retry.
It includes gaps between pending polls, status grace, and automatic poll
retries. A restart preserves an active watch and its original queue time.
The interval ends when the service commits the watch's terminal state.
A manual retry of a failed operation has a new operation ID and queue time.
The timing start comes from that queue time even when the copied input
carries an earlier timestamp for CI grace.

The `outcome` codes are `passed` or `failed` for resolved CI, `missing` for an
enabled wait that reached the missing-status decision, `poll-failed` for a
watch that exhausted its retries, and `superseded` for a watch stopped by a
state move, including republication. `disabled` means the project names no
CI at resolution. With `coverage=not-run`, disabled CI is an event with no
elapsed wait. `unavailable` records a configured CI whose status reader was
unavailable at resolution. `unknown` indicates a missing outcome.

Use only `timing_bounds=interval` for elapsed check time. `coverage=complete`
describes observed wait boundaries even when results were missing.
Partial or unknown coverage can occur when the watch predates timing
collection, CI availability differs at the boundaries, or the applicable
push could not be confirmed. Any observed boundary on such a span appears
in `observed_start_unix_nano` or `observed_end_unix_nano`. Unbounded and absent
round evidence leaves duration unknown. A missing timing span supplies
no evidence that CI was disabled.

For example, a watch queued at 12:00 reaches `missing` at 12:02 after
polling for statuses. At 12:05 the owner requests a rerun. The rerun request
completes at 12:06 and a new watch of the same commit runs until `passed`
at 12:10. The two round IDs contribute six minutes of check wait before
the workstream overlap rule. The four minutes between rounds belong
elsewhere in the timeline. Final review can start after 12:10. A direct
workstream reuses its unit approval and contributes no final-review turn.

#### Scheduler capacity waits

`osmia.scheduler-wait` carries `turn`, `type`, `role`, and the turn's
project, workgroup, workstream and subject when present. The scheduler uses
the same readiness and placement pass that orders and dispatches turns.
Each pass also observes eligible turns later in the queue after it reaches
the global limit.

| `cause` | What the scheduler observed |
| --- | --- |
| `global-capacity` | The factory's turn limit was reached. The limit is capped by the slots supplied by the fleet. |
| `workstream-capacity` | The eligible turn was subject to its workstream limit and that limit was reached. |
| `compatible-slot` | The fleet could reserve no compatible slot, including when all usable Git slots were busy or unavailable. For a native assignment the requested environment was present but busy. |

The interval starts at the first observation of the capacity constraint.
Repeated passes extend the observation while the same cause applies.
Readiness and capacity changes that occur entirely between passes may be
unobserved.
`outcome=dispatched` has complete bounds and ends at the committed turn's
claim time. For `cause-changed`, `ineligible`, `cancelled`, `paused`,
`observation-ended` or `shutdown`, the interval
ends at the last supporting pass and carries partial coverage. This can
produce a bounded zero if there was only one supporting observation.
A new cause starts a new observation.

Pause, a busy lane, a blocking decision or dependency, a storage hold,
an unavailable native assignment and a future `NotBefore` supply no capacity
evidence. A newly eligible turn starts a fresh observation. Running time,
retry or provider delay, queue
time before the first observation, and gaps without evidence go elsewhere
in the workstream allocation. Graceful shutdown closes waits at their last
observed boundary. If the process stops abruptly, unfinished observations
may be lost. Recovery only uses fresh observations and cannot extend an
interval over the outage. A missing span, including for historical data,
does not establish zero scheduler time.

For example, a builder is queued at 12:00:00. The scheduler first observes
it ready and at its workstream limit at 12:00:02, then claims it at
12:00:10. The observed wait is eight seconds. If the attempt's provider
holds the turn until 12:02:00 and the next eligible pass finds all compatible
slots busy at 12:02:02, the next wait starts at 12:02:02. If the factory
pauses before the following pass, this second observation has a bounded zero.
Any otherwise unsupported part of the gap remains unclassified.

#### Workstream example

For `[12:00, 13:00)`, one member is handed in at 11:59:50 and handed off
at 12:00:10. A second member lands directly at 12:00 after ten seconds.
A third observed success at 12:30 lacks hand-in evidence. There are three
selected successes and two complete timelines. A member first delivered
before noon stays outside the range even if a later success falls inside it.
A success at 13:00 is outside the range. A hand-in whose direct-landing
notification was lost supplies no complete timeline. Replays of the first
member's handoff count once.

The first member's review-final attempt covers seconds `[0,10)` of
its timeline, with two seconds of preparation, six of execution and two
of capture. Alone the attempt counts as ten seconds of final review.
If two builders overlap it over `[2,8)`, the shared period gives three
seconds to builder and three to final review. Final review receives seven
seconds including the periods it occupies alone. Checks over `[8,14)`
receive four seconds, owner wait over `[12,16)` receives two, and scheduler
wait over `[15,18)` receives two. The remaining two seconds are unclassified.
A turn with a missing claim and no bounded invocation adds no duration to
those seconds. The second member spends five seconds with its architect
and five with an applicable owner-held gate.

| Category | First member (s) | Second member (s) | Combined share |
| --- | ---: | ---: | ---: |
| Final review | 7 | 0 | 23.3% |
| Builder | 3 | 0 | 10% |
| Architect | 0 | 5 | 16.7% |
| Final checks | 4 | 0 | 13.3% |
| Owner wait | 2 | 5 | 23.3% |
| Scheduler wait | 2 | 0 | 6.7% |
| Unclassified | 2 | 0 | 6.7% |
| Elapsed total | 20 | 10 | 100% |

### Rollout and coverage

Deploy the Osmia service with the timing-capable agentcore dependency before
upgrading fleet clients. Existing clients can still execute work with unknown
timing coverage. Upgrade the clients and inspect `cli_version` and
`session_coverage`, `model_coverage` and `tool_coverage` on
`osmia.session-timing`, grouped by `backend`, `client` and `sandbox`.
Verify Ilus local and Mac.belt sbx separately and include any other active
placements. For a real merged Codex unit, record sanitized evidence of the
guest image, observed CLI build, timing capability, qualified clock, session
excess limit, model attempts, native and MCP calls and partial or missing
coverage. Compare callback evidence, the accepted fleet result where
applicable, OTLP, ClickHouse and both rendered v2 unit views for the same
merge range. Reconcile counts, means, shares and known clipping. Check
interrupted and short invocations, privacy, cleanup and sandbox grants.
Resolve discrepancies and repeat the comparison before claiming rollout
coverage. Template minima establish installation requirements. Token
reporting has its own coverage contract.

In Apiary, confirm the consumer recognizes the timing contract version and
observes unit merges, hand-ins and successful delivery endpoints. Compare
reported, bounded and missing invocation and call counts before interpreting
shares. Check delayed spans by their event times and trace and span IDs.
Dashboard cohorts can gain earlier observations from late exports. Retention,
deletion and collection failures limit available history. A dashboard range
that includes historical data or older workers can include selected units
without bounded sessions and observed successes without complete timelines.
