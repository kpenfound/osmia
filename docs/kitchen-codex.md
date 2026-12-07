# Codex kitchen conversations

The [Codex backend](../internal/kitchen/backend/codex) implements the shared
kitchen runtime's start, resume and stop contract. Production assembly selects
this backend with a durable output directory outside the chef directory and
shared home. Preparation, approved skills synchronization, admission and
recovery remain prerequisites supplied by their respective components.

## Supported CLI execution

The adapter accepts Codex CLI 0.120.0 and 0.174.0 and checks the installed
execution help for JSONL output, unrestricted execution, configuration overrides
and execution outside a Git repository. Other releases are held before process
creation until their native UUID and shell environment behavior is established.
The release boundary applies to both new conversations and continuation.

Launch uses ordinary `codex exec --json
--dangerously-bypass-approvals-and-sandbox --skip-git-repo-check -`, with the
request on stdin. New conversations also receive ordinary repository directory
locations and the local notes index. Continuation sends only the new input.
The adapter supplies no system prompt, service tools, output schema, provider
switch or orchestration identity. It uses the prepared home, ordinary local
login and persistent native sessions. It does not set a model or API credential.

The prepared environment checks local authentication and effective empty MCP
configuration in the launch directory. A fixed Codex shell environment policy
inherits the already filtered kitchen environment, clears custom filtering,
sets the prepared home/tool/configuration paths explicitly and clears startup
redirect variables. These protected values override retained configuration-table
entries without putting credentials in command arguments. The shared launch
path applies the policy to Codex leads and helpers. This preserves the PATH wrappers,
home/configuration locations and local tool/auth access for ordinary
shell-launched `codex` and `claude` helpers. The wrappers recheck each helper's
local login and configuration controls, including Claude memory and empty MCP
defaults. Absolute executable paths, explicit environment changes, login-shell
startup scripts and administrator configuration can bypass these supported
paths; home diagnostics disclose those limits. Native collaboration is observed
only to the extent supplied by the lead's JSONL stream.

## Conversation and execution evidence

A `thread.started` event records the native UUID. Submission is acknowledged
only after `turn.started` for that thread has been persisted through the runtime
observer. Completed agent-message items enter Conversation once per item.
Partial items, reasoning, tools and other supplied events remain Activity.
`turn.completed` and `turn.failed` provide turn ends, including empty/error
turns. Process exit alone never supplies a turn end. JSONL has no event
timestamps, so observations record the local observation time.

Output and stderr remain in private local files writable independently of the
client. Event identities use their invocation and JSONL line, and native/process
references stay local. Invalid/truncated events, a mismatched thread or failed
observation persistence leave execution uncertain with raw output retained.
Recovery must reconcile that output, existing processes, native sessions,
message delivery and side effects before another invocation.

Recognized usage/rate-limit error wording emits one provider-limit observation
per invocation. The original error remains visible. These CLI events expose no
structured reset time; reset remains unknown rather than being guessed from
prose. Provider-rest scheduling belongs to the provider-rest controller.
Unrecognized failures remain ordinary errors or uncertain execution.

Token usage is not converted into dollars. Cost is unavailable with source and
observation time, and helper coverage is explicitly unavailable. A native helper
event or successful shell command does not establish complete helper cost,
process ownership or cessation. No total, model identity or helper completion is
invented from missing evidence.

## Continuation and interruption

Continuation uses `codex exec resume` with the exact retained UUID and the same
runtime directory. Names, `--last`, fork and transcript replay are excluded.
For the inspected releases a UUID resolves directly to native resume; an
unresolved name or last-session lookup can instead start a new thread.

Missing/non-UUID identity, an unsupported installed release, or a successfully
inspected interface lacking required continuation controls returns proven
not-started with native resume unavailable. Authentication, capability-inspection
or OS-exec failures before launch are proven not-started without claiming native
state is unavailable. Any failure after possible execution stays uncertain until
external evidence settles it. A CLI exit error never launches a second chef or
authorizes transcript replay.

The caller's context can interrupt waiting for an acknowledgement, leaving an
uncertain result. It does not cancel a process already launched. Explicit stop
uses the runtime's incarnation-verified SIGINT operation for retained leads and
helpers, preserves workspace/native state and returns requested until cessation
is observed. Unverified ownership returns uncertain. Already absent identified
processes can be confirmed absent; that evidence excludes untracked/detached
helpers and apps. A stop without identified processes cannot be confirmed.
Recovery owns confirmation and any explicitly labelled transcript replacement
offer after proven native unavailability.

## Operator capability walkthrough

Use the kitchen repair shell to inspect the intended installation and log in
through the CLI's supported local flow:

```sh
osmia client kitchen shell --home /srv/kitchen-home -- codex --version
osmia client kitchen shell --home /srv/kitchen-home -- codex exec --help
osmia client kitchen shell --home /srv/kitchen-home -- codex exec resume --help
osmia client kitchen shell --home /srv/kitchen-home -- codex login status
osmia client kitchen shell --home /srv/kitchen-home -- codex login
```

A missing login holds execution while preserving accepted orders. No personal
auth file is copied or linked. Supplier readiness remains independently required.

On an owner-authorized machine, exercise a normal order through the client and
runtime. Record the release, approved supplier provenance and actual starting
commits. Confirm the observed UUID, supplied response and turn end, then reply
and confirm the same native thread/directory. Interrupt a running turn, inspect
native/local output and side effects, and resume only after reconciliation.
Request same-backend and cross-backend helpers through ordinary shell tools and
inspect their actual copied index/catalog discovery, home/tool paths and local
login without reporting secrets. Check repository, ancestor, administrator and
bundled instruction sources separately. Exercise a limit and confirm the
unknown reset and unavailable dollar/helper coverage remain visible.

These installed-machine exercises have not been run by the automated checks.
The focused fake-CLI scenarios traverse the production backend, process
substrate, prepared environment and built client PATH wrappers. They cover both
inspected release interfaces, neutral input, exact-thread continuation,
narration/end events, provider limits, preflight refusals, interruption,
acknowledgement cancellation, observation failure and both helper types.
Representative copied files are controlled test data, not an approved supplier
artifact or evidence that a live model loaded them.

## Interface evidence

Inspection of the locally installed CLI reported `codex-cli 0.174.0` and its
ordinary execution/resume help. No live model session was launched. The following
release sources establish the inspected protocol and UUID selection behavior;
they are references, not vendored dependency internals:

- [0.120.0 execution and resume](https://github.com/openai/codex/blob/rust-v0.120.0/codex-rs/exec/src/lib.rs)
- [0.174.0 execution and resume](https://github.com/openai/codex/blob/rust-v0.174.0/codex-rs/exec/src/lib.rs)
- [0.174.0 JSONL event schema](https://github.com/openai/codex/blob/rust-v0.174.0/codex-rs/exec/src/exec_events.rs)
- [0.174.0 JSONL event production](https://github.com/openai/codex/blob/rust-v0.174.0/codex-rs/exec/src/event_processor_with_jsonl_output.rs)
- [0.120.0 shell environment policy](https://github.com/openai/codex/blob/rust-v0.120.0/codex-rs/core/src/exec_env.rs)
- [0.174.0 shell environment policy](https://github.com/openai/codex/blob/rust-v0.174.0/codex-rs/protocol/src/shell_environment.rs)

The factory adapter's resume refusal does not determine this ordinary CLI
contract. The pinned agentcore dependency is unchanged.
