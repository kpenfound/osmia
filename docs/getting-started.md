# Getting started

This guide takes one machine from nothing to a factory that has delivered a
pull request, and then covers the parts you can add. Each optional part says
what it gives you, what you run without, and how to tell it is on.

## What the factory needs

Three parts are required. The factory does not run without them, and each has
one supported provider.

| Part | Provider | What it means for you |
| --- | --- | --- |
| Sandbox | [Docker Sandboxes](https://docs.docker.com/ai/sandboxes/), the `sbx` command | Every agent session runs in a sandbox `sbx` creates. You need a Docker account to sign `sbx` in. |
| Checks | [Dagger](https://dagger.io) | Each project you register must have a Dagger module whose `dagger check` passes at the root of the repository. The service runs it on every unit. |
| Delivery | GitHub | The service pushes a branch and opens a pull request with a token of yours, and signs the commits with your Git signing key. |

Everything else is optional and is listed under [Optional parts](#optional-parts).

You also need an agent: Claude Code or Codex, with an account for it.

## 1. Install what the service starts

Install these on the machine that runs the service, and make sure all of them
are on the `PATH` the service runs with:

- `git`
- `sbx`, signed in with `sbx login`
- `dagger`, and a Docker endpoint it can start its engine on
- `docker`, when builders are given the Dagger engine (`dagger.builders`)

## 2. Build Osmia

Osmia has no published release. Build it from source with Go 1.27 or later:

```sh
git clone https://github.com/kpenfound/osmia
cd osmia
go build -o ~/.local/bin/osmia ./cmd/osmia
osmia --version
```

## 3. Give the service its credentials

**The agents' logins.** A session never sees a credential. The sandbox's
proxy adds it to the agent's requests, from the secrets `sbx` holds on the
host. Store one for each agent you use and list them to check:

```sh
sbx secret set anthropic     # for Claude
sbx secret set openai        # for Codex
sbx secret ls
```

**A GitHub token**, in the environment the service starts in:

```sh
export GITHUB_TOKEN=...
```

It needs to push branches and open pull requests on the repositories you
register, or on your forks of them. Without it the service runs and builds,
and pushes nothing.

**A Git identity that signs.** Delivery signs every commit as you, and refuses
to run without all three of these in the Git configuration of the user the
service runs as:

```sh
git config --global user.name  "Your Name"
git config --global user.email you@example.com
git config --global user.signingkey <key>
```

The service signs with no terminal attached, so the key must be usable without
a prompt.

## 4. Write a configuration

Copy [examples/config.toml](examples/config.toml) to
`~/.config/osmia/config.toml`. It serves the page on `127.0.0.1:8080` and runs
every role on Claude. [Configuration](configuration.md) lists every setting.

```sh
mkdir -p ~/.config/osmia
cp docs/examples/config.toml ~/.config/osmia/config.toml
osmia config validate
```

## 5. Build the sandbox and check the machine

```sh
osmia sandbox build     # builds the osmia:latest template; a few minutes, once
osmia doctor
```

`osmia doctor` reports each thing the service needs and how to fix what is
missing. Build the template again after you upgrade the Dagger CLI or an
agent, because the template holds its own copy of each.

## 6. Start the service

```sh
osmia serve
```

Open `http://127.0.0.1:8080`. The Projects view ends with a panel, "This
factory", that shows what each part runs on. With this guide so far it reads
`sbx`, `dagger` and `github` for the required parts, `agent` for web access,
and `off` for the rest.

To run the service in the background, see
[examples/osmia.service](examples/osmia.service), a systemd user unit.

## 7. Register a project and hand in work

```sh
osmia project add widgets acme/widgets ~/src/widgets
```

The three arguments are a name, the GitHub repository, and a clone of it on
this machine. Add `--fork you/widgets` to deliver through a fork. The factory
uses the clone's Git repository for its branches and works in worktrees of its
own under its root, `~/.local/share/osmia`, so your working tree is left alone.

Write what you want in a file and hand it in, or start a design session on the
page and talk it through first:

```sh
osmia handin widgets --brief brief.md
osmia status
```

From here the factory asks you for decisions. Each one is a card on the page,
and `osmia inbox` and `osmia answer` do the same from the command line. You
will be asked to ratify the plan, and to mark the pull request ready.
[Design](design.md) describes every stage.

### What to expect at the end

When the units have landed, the service pushes the branch and opens a draft
pull request. It then waits for check statuses on the pushed commit, and reads
the ones [Dagger Cloud](https://dagger.io/cloud) posts. A repository with no
Dagger Cloud checks posts none, and after `poll.checks_grace` you get a card
that asks whether to keep waiting or continue without check results.

## Optional parts

Each part is off until you configure it. `GET /v1/health` lists them under
`components`, and "This factory" on the page shows the same.

| Part | What it gives you | Without it | Turn it on |
| --- | --- | --- | --- |
| Web search by the service | `web_search` and `web_read` for planning roles, the same on every agent, with each call in the history | Sessions use their agent's own web tools | Set `EXA_API_KEY`, an [Exa](https://exa.ai) key |
| Jev | Answers decisions that have set options, and selects the checks a small change needs | The manager or you answer every decision, and every unit runs every check | `[jev]` and its API key |
| Memory | Planning roles read your earlier decisions; your answers and approved documents are kept | No memory between pieces of work beyond each project's charter | `[hearsay]`, a running [Hearsay](https://github.com/kpenfound/hearsay) |
| Telemetry | The history as OpenTelemetry spans: turns, checks, decisions, cost | No export. The page and the API still show everything | `telemetry.endpoint`, any OTLP/HTTP collector |
| Dictation | Speak a message on the page | Type it | `[transcribe]`, an OpenAI-compatible transcription service |
| Notifications | A webhook call when a decision waits on you | Watch the page | `notify.webhook` |
| The page on other devices | The page and API on your tailnet, over HTTPS | The page on this machine only | `listen.tailnet` |
| More machines | Sessions run on other machines too | Sessions run on the service's machine | `osmia client` on each |
| Dagger for builders | A builder runs the project's checks while it works | A builder cannot run `dagger check`; only the service's run after it finishes counts | `dagger.builders = true` |

### Jev

Jev is a model that picks among the options of a decision. It needs an API
key, and `[jev]` says where it is served. Through OpenRouter:

```toml
[jev]
url = "https://openrouter.ai/api"
model = "~typesafe/jev-latest"
api_key_env = "OPENROUTER_API_KEY"
```

With `[jev]` left empty the service reads `TYPESAFE_API_KEY` and calls
TypeSafe's own API. **On:** `jev` reads `on` in "This factory", and a decision
in a workstream's Activity opens for Jev before the manager.

### The page on other devices

Set `listen.tailnet` to a host name. The service joins your
[Tailscale](https://tailscale.com) network under that name and serves the page
on ports 80 and 443. The first start prints a login link in the service's log;
set `TS_AUTHKEY` to join without one. **Being on your tailnet is the only
access control**, so share the node with nobody you would not let answer a
decision.

### More machines

Another machine runs sessions for the service with
`osmia client --server <url> --slots <n>`. It needs the same Osmia build,
`sbx` with the agents' secrets, and the sandbox template. It reads its own
configuration, for which [client.toml](client.toml) is a template.
[Clients](configuration.md#clients) has the details. **On:** the sessions
strip in the page's top bar lists the machine and its slots.

### Telemetry

The service posts spans to `telemetry.endpoint` over OTLP/HTTP.
[Telemetry](telemetry.md) lists every span and its attributes. Osmia ships no
collector, store or dashboards: point it at the stack you already use.

## When something is off

- `osmia doctor` checks the machine.
- "This factory" on the page, or `GET /v1/health`, says what the running
  service has on.
- A workstream's Activity tab shows every turn, check and decision. A stuck
  piece of work always has a decision card that says why.
