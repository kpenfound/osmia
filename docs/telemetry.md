# Telemetry

With `[telemetry] endpoint` set, the service exports every history row as one
OpenTelemetry span to that OTLP/HTTP collector, in order, and resumes from
where it stopped after a restart or a collector outage. The service name is
`osmia`.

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
| `osmia.turn` | A session ended and its turn is done. | the session | `turn`, `type`, `role`, `attempt`, `outcome`, `profile`, `model`, `agent`, `client`, `cost_usd`, `cost_known`, `wait_ms` |
| `osmia.turn-retry` | A session failed and the turn is queued again. | the session | as `osmia.turn` |
| `osmia.turn-failed` | A turn spent its retry budget. | the session | as `osmia.turn` |
| `osmia.turn-limited` | A turn waits because its provider has no capacity. | the session | as `osmia.turn` |
| `osmia.operation` | An operation succeeded. | from its start | `operation`, `action`, `attempt`, `outcome` |
| `osmia.operation-retry`, `osmia.operation-failed` | An attempt failed, or the retry budget is spent. | from its start | as `osmia.operation` |
| `osmia.check` | A unit's check run completed. | from the run's start | `unit`, `state`, `selected`, `selection`, `failed`, `flaky`, `attempt` |
| `osmia.decision-open` | A decision opened. | none | `decision`, `decision_kind`, `answerer` |
| `osmia.decision-passed` | A decision moved to its next answerer. | the time the answerer held it | `decision`, `decision_kind`, `by`, `answerer`, `why` |
| `osmia.decision-answered` | A decision was answered. | since it opened | `decision`, `decision_kind`, `option`, `by`, `confidence` |
| `osmia.decision-void` | A decision was voided by a move of its subject. | none | `decision`, `decision_kind`, `answerer` |

`wait_ms` is how long the turn was queued before its session started.
`cost_known` is false when the backend reported no cost. `outcome` on a turn
is the outcome its tool recorded, such as `done`, `verdict` or `asked`, and
the turn's state when it recorded none. Attribute values are strings.

Deleting a workstream does not remove its spans from the collector. The
collector is where a finished workstream's timeline stays readable.
