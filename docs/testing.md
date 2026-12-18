# Testing

Tests run only inside Dagger, because they start processes that would
otherwise leak onto the machine. `gofmt`, `go build` and `go vet` are fine on
the host.

## Run the checks

```sh
dagger check --progress=report                                  # everything
dagger check --progress=report --go-package=internal/journey    # one package
dagger check --progress=report --go-package=internal/journey --go-test=TestAFeatureGoesFromHandInToAMergedPullRequestAndLeavesNothingBehind
dagger check --progress=report 'dag+check://?check=lint&staticcheck-project=.'
```

`dag+check://web-lint` checks the web page's files against the design rules in
`internal/web/lint`, and `dag+check://dagger-cli-contract` runs the check
runner against the real Dagger CLI.

`--go-test` matches exact test names. `--env=race` runs the selection with the
race detector and `--env=flake` runs each selected test five times. A run that
finishes in a second or two replayed a cached result.

## Journeys

[internal/journey](../internal/journey) holds the journeys. A journey starts
the service on a fresh root, talks to it over its HTTP API and asserts on what
an owner or a repository would observe: cards in the inbox, commits on the
pushed branch, the pull request, and what is left after deletion. The Git
repository is real. Agents are scripts that call their turn's tools the way a
model would, and the repository host, the check runner, the CI and Jev are
in-memory stand-ins. The harness registers its check runner and its CI under
the name `scripted` and its project chooses both, so a journey about `agent`
checks or no CI changes the project's settings first. Most journeys pass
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
| A Hill Climb evaluator's command | [internal/kinds/hillclimb](../internal/kinds/hillclimb) | A shell script in a temporary directory |
| The Dagger CLI | `TestRealDaggerCLI` in [internal/checks](../internal/checks), built with the `daggercli` tag and run by the `dagger-cli-contract` check | The real CLI and engine, on a small workspace |
| Hearsay | The journeys post to and read from `hearsaytest`, the stand-in Hearsay publishes | Hearsay's own rules for accepting a record, which Hearsay's journeys hold the stand-in to |

`dagger-cli-contract` is the one test that uses a real outside component. It
needs no credential and publishes nothing. The check installs the CLI for
the running engine's release. To verify compatibility with both Dagger
v1.0.0-beta.32 and v1.0.0-beta.33, run the check on each engine. The contract
checks the top-level links in each release's format and the complete paths
and collection keys used to run selected checks. On beta.32 the engine needs
`dimensionKeys(all: true)` to include keys shared by every item in a listing.
On beta.33 `dimensionKeys` returns all collection keys and takes no argument.

## Fakes

Fakes live only in test files. No test launches a real model session, pushes
to a real remote or opens a real pull request.
