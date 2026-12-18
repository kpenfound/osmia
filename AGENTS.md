# Working on Osmia

This file holds the rules for changing this repository that the code cannot tell you. Each rule says why it exists, so you can tell where it stops applying.

## Design

[docs/design.md](docs/design.md) is the source of truth. Issues describe outcomes and never override the design, because product scope is decided in one place. When a change conflicts with the design, raise the conflict instead of silently changing product scope.

## Architecture guardrails

- One table decides which state changes are legal, and one entry point makes them. Add a state or a move as a row, never as a branch elsewhere, because a second path brings back states that nothing can move.
- One store holds the factory's state. Anything the service needs after a restart is written there, and a copy kept elsewhere for speed is rebuilt from it and is never the truth. Two places that hold the same fact disagree after a crash.
- Every workstream follows the one spine in the design, from hand-in to pull request. Work that builds differently is a kind, which plugs in at the building stage, and the spine never names a kind. A stage added for one kind of work, or a branch on a kind in the spine, makes every other workstream carry it.
- Anything that blocks work opens a decision. Do not add another way to wait on a person, because the inbox shows open decisions and nothing else.
- One readiness check decides whether work may run now. Do not re-derive it elsewhere, because two answers to that question disagree.
- Scheduling, readiness, inbox and status reads use current state only and never read history, so the service's speed does not depend on a workstream's age.
- Models run inside turns and never on the scheduling path, so the factory behaves the same whatever a model says.
- The service alone commits, rebases, signs and pushes project history. Runtime agents use Git only in disposable repositories the service prepares for feature implementation and final review. Keep the service repository, linked worktrees and delivery credentials out of session grants. Take only project files back from a builder and only a report from a reviewer. Neither Osmia nor agentcore can withhold credentials an operator-configured `sbx` proxy injects. The explicitly selected `none` sandbox enforces nothing. This rule concerns runtime agents and leaves the branch and pull-request workflow for developing Osmia unchanged.
- The factory never writes into the project it works on.
- Before you add a state, a decision kind or a periodic sweep, find the existing one closest to it and say in the pull request why it cannot carry the new case. This covers those three things only, and a stated reason is enough. Each of them is cheap to add alone, and several of them for one problem is how the factory becomes impossible to reason about.
- When a change fixes work that got stuck or a question the owner never saw, make the fix in the mechanism that should have handled it: the transition table, the stuck policy or the readiness check. If the fix has to go somewhere else, say why in the pull request. A guard added beside those mechanisms hides the gap in them, and the next incident adds another.
- An operation may run more than once. It finds what an earlier attempt already did before it acts, so a retry does not repeat a push or a landing.
- A turn's built-in prompt carries protocol only. Method belongs in skills, so it can change without a release. [docs/prompting.md](docs/prompting.md) covers the text Osmia gives its agents.
- A part with a provider is chosen in one place and reached through one interface: the sandbox in `sessions`, a project's Hill Climb check runner and CI through `flow.Factory`, web access in `research`. The spine and the kinds never name a vendor's provider: feature builders select checks during implementation independently of the project's Hill Climb runner. Add a provider in that one place, and keep for each part a choice that needs no outside service, so the factory runs without any one vendor.
- Osmia does not modify or copy agentcore. When a feature needs something agentcore lacks, say so in your report and add it to the agentcore gaps in [docs/architecture.md](docs/architecture.md), because that list is how agentcore's owners learn what to add.

## Web page design

Before you change or review the web page, read the design skills under [.agents/skills](.agents/skills), so the page stays one design and every review reads the same.

Look at a change to the page before you report it: the `page-preview` skill there renders the page in a headless browser and saves a screenshot. Layout cannot be judged from the source, so a change nobody looked at is reported as unseen.

## Checks

- Never run `go test` on the host, in any role and for any purpose. Tests start processes that leak onto the machine they run on, so they run only inside Dagger. `gofmt`, `go build` and `go vet` are fine on the host because they start no tests. [docs/testing.md](docs/testing.md) covers how to select and run checks.
- Run focused checks for what you changed. The check service runs the full suite, so you need not get the whole suite passing before you finish.
- Test a behaviour through the built service, as a journey. Add a focused test only for logic with many cases that a journey cannot reach economically, because a journey keeps passing when the code behind the API is rewritten.
- Tests never launch real model sessions, the live factory, remote pushes or pull requests, because a test must not spend money or publish anything. Fakes live only in tests.
- Report the checks you ran and their results. If validation is blocked, state the exact blocker, so a reader knows what was and was not verified.

## Comments and documentation

- Write no comments in code, except accurate doc comments on exported identifiers and packages. Code states what it does, and a comment that restates it drifts away from it.
- Describe current behaviour in doc comments, documentation and tests. Leave out change-history wording and development-phase labels, because a reader needs what is true now, and history belongs to version control.
- Keep the documents under `docs/` true when you change what they describe, because nothing checks them against the code.
