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
an agent, the Hill Climb check runner, pull request CI and web search
each have a provider you choose, and each starts on one that needs no outside
service.

## Start here

```sh
osmia doctor                 # check what this machine has
osmia serve                  # run the service
# In another terminal:
osmia project add widgets acme/widgets
osmia handin widgets --brief brief.md    # or --issue <url>
osmia status
osmia inbox
osmia answer <decision> <option>
```

[Getting started](docs/getting-started.md) takes a machine from nothing to a
first pull request: what the factory needs, the credentials it uses, a
starting configuration, and the optional parts with what each one gives you.
`osmia doctor` checks what the machine needs.

Osmia keeps each project's Git repository at
`<root>/repositories/<project ID>.git`. Registration needs no checkout.
Give `GITHUB_TOKEN` read access to the upstream and fork and push access to
the fork, or to the upstream when there is no fork. Configure the service
user's Git name, email and signing key for noninteractive signing.

At startup Osmia automatically upgrades projects that used a checkout.
Follow each project in **Projects** or `osmia project list`. While it is
upgrading, leave its checkout in place. If it needs repair, open its inbox
decision. Restore the checkout and any missing workspace or Git metadata at
the listed paths. If Osmia cannot verify ownership of a branch and it is
yours, rename or remove it in the checkout. You can abandon the named
workstream if you no longer need it. Choose **Retry upgrade** or restart
the service. You can delete the old checkout once the project's storage
message says Osmia no longer uses it.

## How it works

Work you talk through in a design session is built straight from its brief:

1. The designer reads the code and writes the brief with you. A builder does
   the work in a sandbox, runs targeted checks and reports the results.
   One reviewer reads the change before it lands.
2. The service signs and pushes the branch and opens a pull request with the
   reviewer's description. You mark it ready.
3. When the pull request merges or closes, the workstream is deleted.

A brief handed in without a session, and work too large for one builder, is
planned first:

1. An architect drafts a numbered spec and a plan of units. A committee argues
   against them, and you ratify.
2. Each builder runs targeted checks and reports how they verified each
   acceptance item, including gaps. Each unit goes straight to landing as
   one commit.
3. A final review reads the whole branch before you mark the pull request
   ready.

Every workstream has a budget of hours and money and stops to ask you when it
reaches either. By default direct work gets up to two reviews and then
lands with remaining findings recorded for you.

Anything that blocks work is a decision. A decision waits on Jev, then the
manager, then you, and answering it is the only way the work resumes.

## Documentation

| Need | Read |
| --- | --- |
| Setting up a factory | [Getting started](docs/getting-started.md) |
| What the factory does and why | [Design](docs/design.md) |
| How the engineering team works in Osmia v3 | [Engineering model](docs/osmia-v3.md) |
| Every state, move and decision | [Transition table](docs/transitions.md) |
| Where the code lives | [Architecture](docs/architecture.md) |
| Settings | [Configuration](docs/configuration.md) |
| Running the checks | [Testing](docs/testing.md) |
| Spans the service exports | [Telemetry](docs/telemetry.md) |
| Writing agent prompts | [Prompting](docs/prompting.md) |
| Cutting a release | [Release](docs/release.md) |
