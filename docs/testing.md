# Testing

Tests run only inside Dagger, because they start processes that would
otherwise leak onto the machine. `gofmt`, `go build` and `go vet` are fine on
the host.

## Run the checks

```sh
dagger check --progress=report                                  # everything
dagger check --progress=report --go-package=internal/journey    # one package
dagger check --progress=report --go-package=internal/journey --go-test=TestAQuestionBlocksItsUnitUntilTheOwnerAnswersIt
dagger check --progress=report 'dag+check://?check=lint&staticcheck-project=.'
```

`--go-test` matches exact test names. `--env=race` runs the selection with the
race detector and `--env=flake` runs each selected test five times. A run that
finishes in a second or two replayed a cached result.

## Journeys

[internal/journey](../internal/journey) holds the journeys. A journey starts
the service on a fresh root, talks to it over its HTTP API and asserts on what
an owner or a repository would observe: cards in the inbox, commits on the
pushed branch, the pull request, and what is left after deletion. The Git
repository is real. Agents are scripts that call their turn's tools the way a
model would, and the repository host, the check engine and Jev are in-memory
stand-ins. Signing is passed through, so a journey does not verify the
signature of a pushed commit.

A journey protects one contract and is named for it. Add one when a behaviour
of the spine changes; add a focused test only for logic with many cases that
a journey cannot reach economically, such as the table's invariants in
[internal/machine](../internal/machine).

## Fakes

Fakes live only in test files. No test launches a real model session, pushes
to a real remote or opens a real pull request.
