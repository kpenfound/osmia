# Contributing to Osmia

Read [the design](docs/design.md) before proposing or changing behavior. It is
the source of truth for product scope and feature dependencies. Keep changes focused,
and keep target-project factory state outside the repository Osmia works on.

## Check a change

Use the released Dagger v1.0.0 CLI and engine from the repository root. Run
focused checks for what you changed. The check service runs the full suite on
every change. You can run the full gate or select Go tests by name and package.

```sh
dagger check --progress=report
dagger check --progress=report --go-package=internal/sessions
dagger check --progress=report --go-package=internal/sessions --go-test=TestABuilderIsGivenTheServicesEngineAndAViewDaggerCanUse
```

The Go check's container provides Go, Git and an in-memory `/tmp`. Add
`--env=race` to run the selected tests with the race detector or
`--env=flake` to run them five times. The testing guide covers version
verification, focused reruns, lint, generators and the real CLI contract.
[Testing guide](docs/testing.md#run-the-checks)

Validate only through Dagger, from the view root or the repository root. Do not
use Docker, Compose, a copy of the tree or a toolchain installed in a sandbox for
validation.

Never run `go test` on the host, including for a single test or a flaky test.
Tests can leave processes behind on the machine that runs them. `gofmt`,
`go build` and `go vet ./...` are safe on the host.

Use fake agents, GitHub clients, providers and container engines in tests. Use
temporary directories and local repositories for filesystem and VCS cases.
Tests must not launch live model sessions or perform remote pushes or delivery.

## Review the change

- Format Go with `gofmt` and document user-visible behavior or configuration.
- After changing an API route or its request or response types, update the
  route's contract in `server.Routes`.
- Check the diff for local state, secrets, generated files and unrelated edits.
- Report each check actually run and its result. If a check cannot run, give the
  exact blocker.

The [testing guide](docs/testing.md) maps the checks to the behaviors they cover.
