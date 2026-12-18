# Telemetry

With `[telemetry] endpoint` set, the service exports every history row as one
OpenTelemetry span to that OTLP/HTTP collector, in order, and resumes from
where it stopped after a restart or a collector outage. Rows the collector
accepted just before the service stopped can be sent again after the restart,
with the same span IDs. The service name is `osmia`.

## Spans

A span is named `osmia.<kind>` for the row's kind. Every span of one workstream
shares a trace, so a workstream reads as one trace from hand-in to deletion. A
row outside any workstream belongs to its workgroup's or project's trace.

Every span carries the row's scope and actor where they are set:
`osmia.project`, `osmia.workgroup`, `osmia.workstream`, `osmia.subject`,
`osmia.actor` and `osmia.summary`. It also carries each scalar field of the
row's body as `osmia.<field>`. A span whose row records a start covers that
time; every other span is instantaneous.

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
| `osmia.check` | A Hill Climb guardrail completed its checks. | from the run's start | `climb`, `state`, `selected`, `selection`, `selection_details`, `failed`, `flaky`, `reported`, `attempt` |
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
