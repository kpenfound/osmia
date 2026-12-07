# Claude kitchen backend

The adapter implements the shared kitchen runtime backend. The caller supplies
a prepared home, the retained working directory, ordinary user text, selected
repository directories and a direct absolute bookkeeping directory outside the
clones. Shared runtime admission and recovery decide when an invocation is
allowed. The adapter makes no retry, replay or replacement decisions.

## Command and version contract

A new conversation runs the installed local `claude` with:

```text
--print --verbose --input-format stream-json --output-format stream-json
--replay-user-messages --dangerously-skip-permissions --session-id <random-uuid>
```

Selected repository directories use ordinary `--add-dir` arguments. An owner
reply uses `--resume <exact-native-uuid>` in the retained directory. Each
invocation sends one normal user message on stdin, with a random UUID for
matching the CLI acknowledgement, then closes stdin. There is no live injection
into a running turn. The runtime queues additional messages.

The shared home layer checks local login, major version 2 at or above 2.1.63,
and supported memory/MCP controls in the actual working directory. The adapter
also checks advertised streaming, acknowledgement, permission, session and
directory flags before creating a task process. Missing interfaces produce a
repair reason before submission. Version and help inspection here found Claude
Code 2.1.337 advertising these interfaces. That inspection started no model,
authenticated request or helper session.

The invocation retains Claude's ordinary system prompt, tools, repository
instructions, credentials and native session persistence. No factory prompt,
tool server, schema, task identifier, reporting format, turn count, deadline,
provider fallback or helper implementation is supplied. Permission bypass
expresses the trusted chef's local tool access. A CLI or administrator policy
that refuses it remains a launch/runtime error.

The public contracts used are the [CLI reference](https://code.claude.com/docs/en/cli-reference)
and the [stream message reference](https://code.claude.com/docs/en/agent-sdk/typescript).
The adapter executes the CLI directly; it imports no agent SDK or agentcore
execution wrapper.

## Submission and observations

OS process creation and a session-init frame do not establish message delivery.
Accepted submission requires either an exact replay acknowledgement matching
the user UUID, native session, role and text, or a result explicitly naming the
submitted user UUID and native session. Supplied text-only content blocks and
string content are supported in acknowledgements. Helper messages and tool
results cannot acknowledge an owner message.

A missing advertised native-resume flag proves this installed interface cannot
resume before work begins. Missing session identity requires reconciliation;
it does not establish that the conversation is lost. Any process failure,
missing-conversation text on stderr, unexpected session, malformed output,
observation persistence error or cancellation while waiting leaves submission
uncertain unless the exact acknowledgement was already observed. None launches
a second conversation.

Conversation contains supplied lead assistant text, with the result text as a
fallback when no assistant prose was supplied. Helper prose, thinking and tool
results remain outside lead narration. Activity receives session/model,
tool-name, provider-rejection, estimated-spend, supplied turn-end and OS-exit
observations. A bare OS exit never manufactures a completed turn. Supplied empty
and error results retain their turn end and error. Event IDs identify frame
positions within an invocation; timestamps record local observation time.

Only structured rejected rate-limit events, assistant `rate_limit` errors or
result HTTP 429 evidence report a provider limit. Warnings and ordinary failures
do not. Structured `resetsAt` epoch seconds produce a reset only when valid and
future at observation time. No reset is inferred from prose, and the adapter
does not schedule a retry.

## Accounting and interruption

Claude's `total_cost_usd` is a cumulative client estimate that can include
restored session totals. A durable per-session ledger provides the baseline
for reporting successive deltas, including after a backend instance restarts.
These amounts are approximate, cover only the CLI query pipeline, and exclude
separate CLI helpers and auxiliary calls. They are not billed amounts.

The baseline is invalidated before task process creation. Interrupted work,
missing totals, a cumulative reset or a startup failure cannot produce a
complete new-cost claim. A result without a usable prior baseline reports
unavailable cost and establishes a baseline for later accounting where possible.
Raw output remains available for recovery/accounting inspection. No result
means cost is unavailable, never zero. A failed baseline write prevents a
successful accounting observation. Historical attribution across a lost
baseline remains unavailable.

Task processes use the shared detached process launcher and private durable
stdout/stderr files. Local records associate the exact input, directory, session
and process with those output paths. Active processes survive caller-context
cancellation; cancelling the wait may return uncertainty while work continues.
SIGINT targets only verified lead/helper process incarnations. The adapter
does not signal apps, sweep process groups, delete sessions or claim that signal
delivery proves cessation. Untracked helpers and their spend/stop status remain
unknown. Cross-restart reconciliation of processes, session state, buffered
observations and side effects belongs to the recovery controller.

## Home, helper and validation limits

Lead launch uses `Environment.BackendCommand`; ordinary `claude` and `codex`
helpers reached through the inherited PATH use the existing client tool
wrappers. Both receive the designated HOME, CLI config roots, useful PATH,
local agent access and supplier-installed instruction/content locations.
Claude memory is disabled with the supported setting and environment control;
strict empty MCP configuration and disabled claude.ai MCP loading apply on the
actual launch path. Configuration overrides and minimal modes that would
invalidate these controls or instruction discovery are refused with repair
instructions. Arguments after `--` remain ordinary prompt text.

The home inventory distinguishes designated-home, repository/ancestor and
administrator instruction sources. Repository, administrator, plugin and
bundled sources may remain discoverable. Absolute executable paths, explicit
environment changes and login shells can bypass ordinary helper wrappers;
this is configuration separation with trusted local tools.

Focused tests run the production adapter, process launcher, home preparation
and built client/PATH wrappers with fake external CLI executables. They exercise
both helper backends, copied index/content paths and local agent inheritance.
These tests do not demonstrate live CLI instruction discovery, installed
credential reuse/refresh, model access, native session recovery by a real CLI
or real helper compatibility. No production supplier availability follows from
the small test content.

For an installed-machine capability walkthrough, prepare the intended home
through the ordinary client and repair shell, synchronize an approved supplier
artifact, and inspect versions, login and instruction sources. In an authorized
local order, observe both helper combinations reading the intended index and
support content, distinguish repository/admin sources, interrupt a turn and
resume its exact native session and directory. Record redacted outcomes and
helper/accounting gaps. This walkthrough has not been run here.
