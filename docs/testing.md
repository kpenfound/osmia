# Testing

Tests run only inside Dagger, because they start processes that would
otherwise leak onto the machine. `gofmt`, `go build` and `go vet` are fine on
the host.

## Run the checks

Use the released Dagger v1.0.0 CLI and engine from the repository root.
`dagger version` reports the CLI version. `dagger -m core api call version` reports
the engine version, including its build suffix.

```sh
dagger check --progress=report
dagger check --progress=report --go-package=internal/journey
dagger check --progress=report --go-package=internal/journey --go-test=TestAFeatureGoesFromHandInToAMergedPullRequestAndLeavesNothingBehind
dagger check --progress=report --module staticcheck
dagger check --progress=report web-lint
dagger check --progress=report dagger-cli-contract
```

`--go-test` matches exact test names. `--env=race` runs the selection with the
race detector and `--env=flake` runs each selected test five times.

```sh
dagger check --progress=report --env=race --go-package=internal/sessions --go-test=TestABuilderIsGivenTheServicesEngineAndAViewDaggerCanUse
dagger check --progress=report --env=flake --go-package=internal/sessions --go-test=TestABuilderIsGivenTheServicesEngineAndAViewDaggerCanUse
```

`dagger check -l` lists check matrices. Run `dagger check -la --format=link`
to list individual items. To rerun one item, pass its full link as a single
quoted argument to `dagger check`.

The gate includes generated-file checks. Run `dagger generate --no-apply`
to preview changes. The web lint check applies the rules in
`internal/web/lint`. The release checks and local archive export are
documented in [the release guide](release.md).

## Journeys

[internal/journey](../internal/journey) holds the journeys. A journey starts
the service on a fresh root, talks to it over its HTTP API and asserts on what
an owner or a repository would observe: cards in the inbox, commits on the
pushed branch, the pull request, and what is left after deletion. The Git
repository is real. Agents are scripts that call their turn's tools the way a
model would, and the repository host, the CI and Jev are
in-memory stand-ins. The harness registers CI as `scripted`. Most journeys pass
commits through unsigned. The private repository journey uses a local Git
HTTP server and verifies each pushed commit with a temporary SSH signing key.

A journey protects one contract and is named for it. Add one when a behaviour
of the spine changes; add a focused test only for logic with many cases that
a journey cannot reach economically, such as the table's invariants in
[internal/machine](../internal/machine).

## Contracts with outside components

A journey replaces everything outside the service with a stand-in, so it
cannot tell whether the service and a real component still agree. Each
boundary where they could disagree has one test of what Osmia asks for and
how it reads the answer. None of them tests the component itself.

| Boundary | Test | What it runs against |
| --- | --- | --- |
| agentcore and each sandbox | [internal/sessions](../internal/sessions) | agentcore's own stand-ins for `sbx`, `claude` and `codex`. A confined session runs under a confiner that records what it was held to and starts the agent unconfined, so no test shows that Landlock or Seatbelt holds a real agent. |
| The Dagger CLI | `TestRealDaggerCLI` in [internal/checks](../internal/checks), built with the `daggercli` tag and run by the `dagger-cli-contract` check | The real CLI and engine, under Dagger |
| Hearsay | The journeys post to and read from `hearsaytest`, the stand-in Hearsay publishes | Hearsay's own rules for accepting a record, which Hearsay's journeys hold the stand-in to |

`dagger-cli-contract` installs the released v1.0.0 CLI and runs it in
isolated sessions on the v1.0.0 engine. In a temporary Git workspace, it
lists matrix summaries and individual items, filters by both collection
keys, and reruns links containing escaped coordinates. Each run must report
only the selected item. The failing item deliberately exits with an error
and appears as a failed check inside the passing contract. The contract also
checks both versions and the address and release returned by Osmia's builder
engine lookup. It needs no credential and publishes nothing.

## Fakes

Fakes live only in test files. No test launches a real model session, pushes
to a real remote or opens a real pull request.
