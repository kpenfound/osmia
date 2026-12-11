# Osmia

Osmia is a personal software factory for feature work on repositories you
contribute to. You give it a feature description and make the decisions that
need your judgement. It plans, builds and reviews the work, then delivers an
approved feature branch and pull request in your repository or from your fork.

One service manages workstreams and agent capacity. It keeps its configuration
and state in `~/.local/share/osmia` by default, outside the repositories it
works on. Agents receive scoped files and tools; the service owns version
control and delivery credentials.

It needs Git, Claude Code or Codex, and a GitHub token. The sandbox that holds
an agent, what checks a unit, the CI a pull request waits for and web search
each have a provider you choose, and each starts on one that needs no outside
service.

## Start here

```sh
osmia doctor                 # check what this machine has
osmia serve                  # run the service
# In another terminal:
osmia project add widgets acme/widgets ~/src/widgets
osmia handin widgets --brief brief.md    # or --issue <url>
osmia status
osmia inbox
osmia answer <decision> <option>
```

[Getting started](docs/getting-started.md) takes a machine from nothing to a
first pull request: what the factory needs, the credentials it uses, a
starting configuration, and the optional parts with what each one gives you.
`osmia doctor` checks what the machine needs.

## How it works

1. Hand in a brief. An architect drafts a numbered spec and a plan of units;
   a committee argues against them and the manager recommends what to do.
2. You ratify. The service records the seal and creates the feature branch.
3. A builder builds each unit in a sandbox. The project's checks run on the
   exact candidate, a reviewer reads it, and the service lands it as one
   commit.
4. The service rebases, signs and pushes the branch and opens a draft pull
   request. A final review reads the whole branch, and you mark the pull
   request ready.
5. When the pull request merges or closes, the workstream is deleted.

Anything that blocks work is a decision. A decision waits on Jev, then the
manager, then you, and answering it is the only way the work resumes.

## Documentation

| Need | Read |
| --- | --- |
| Setting up a factory | [Getting started](docs/getting-started.md) |
| What the factory does and why | [Design](docs/design.md) |
| Every state, move and decision | [Transition table](docs/transitions.md) |
| Where the code lives | [Architecture](docs/architecture.md) |
| Settings | [Configuration](docs/configuration.md) |
| Running the checks | [Testing](docs/testing.md) |
| Spans the service exports | [Telemetry](docs/telemetry.md) |
| Writing agent prompts | [Prompting](docs/prompting.md) |
| Cutting a release | [Release](docs/release.md) |
