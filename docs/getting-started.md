# Getting started

This guide takes one machine from nothing to a factory that has delivered a
pull request, and then covers the parts you can add. Each optional part says
what it gives you, what you run without, and how to tell it is on.

## What the factory needs

The factory needs Git, one agent (Claude Code or Codex, with an account for
it) and a GitHub token. Nothing else has to be installed or signed up for.

Four parts have a provider you choose. The sandbox, CI and web defaults need no
outside service. The repository host is always an outside service, GitHub by
default. For setup instructions, see [Sandbox](#sandbox),
[Checks and CI](#checks-and-ci), [Web](#web) and [GitLab](#gitlab).

| Part | It starts on | You can choose instead | Chosen |
| --- | --- | --- | --- |
| Sandbox: what holds an agent session | `confined`, the operating system's own confinement | `sbx`, [Docker Sandboxes](https://docs.docker.com/ai/sandboxes/), or `none` | per machine, in `sandbox.provider` |
| Repository host: where a project's repository lives | `github` | `gitlab`, when `GITLAB_TOKEN` is set | per project, at registration |
| CI on the pushed commit | `none` | `dagger-cloud`, the statuses [Dagger Cloud](https://dagger.io/cloud) posts, or `gitlab-ci`, the pipeline statuses GitLab posts | per project |
| Web: where sessions search and read | `agent`, the agent's own web tools | `exa`, a search the service runs with an [Exa](https://exa.ai) key | in `research.provider` |

Delivery goes to the repository host each project chooses. By default a
project lives on GitHub: the service pushes a branch and opens a pull request
with your `GITHUB_TOKEN`, and signs the commits with your Git signing key. A
project may instead live on GitLab, where the service pushes and opens a merge
request with a `GITLAB_TOKEN` ([GitLab](#gitlab)). One instance serves GitHub
and GitLab projects side by side. Everything else is optional and is listed
under [Optional parts](#optional-parts).

## 1. Install what the service starts

Install these on the machine that runs the service, and make sure both are on
the `PATH` the service runs with:

- `git`
- `claude` or `codex`, logged in as the user the service runs as

The `confined` sandbox needs Linux 6.2 or later, or macOS. On any other
machine, choose another sandbox before you start
([Sandbox](#sandbox)).

## 2. Build Osmia

Osmia has no published release. Build it from source with Go 1.27 or later:

```sh
git clone https://github.com/kpenfound/osmia
cd osmia
go build -o ~/.local/bin/osmia ./cmd/osmia
osmia --version
```

## 3. Give the service its credentials

**The agents' logins.** Log each agent you use in once, as the user the
service runs as: run `claude` or `codex` and follow its login. A confined
session uses that login, and can read it. The `sbx` sandbox keeps the login
out of the session instead ([Sandbox](#sandbox)).

**A GitHub token**, in the environment the service starts in:

```sh
export GITHUB_TOKEN=...
```

Grant the token read access to each upstream and fork, including private
repositories. It needs to push branches to the fork when you use one or to
the upstream otherwise, open and update pull requests on the upstream and
read check statuses. Without a token, the service can fetch public
repositories and pushes nothing.

**A GitLab token (optional)**, for projects whose repository lives on GitLab:

```sh
export GITLAB_TOKEN=...
```

GitLab support is optional and additive: set `GITLAB_TOKEN` only if you
register GitLab projects. Create the token with GitLab's `api` scope, which
covers both the API and Git over HTTPS. The service uses it to read each
upstream and fork, push branches, open and update merge requests, and read
pipeline statuses, CI jobs, issues and the feedback on the upstream's merge
requests. It reads job logs only for the projects you allow.
The token's user needs the Developer role on the project the service pushes to
and, when you deliver through a fork, the Reporter role on a private upstream
([GitLab token access](configuration.md#gitlab-token-access)).

Without the token, no GitLab project can be registered and existing ones wait
untouched until you start the service with the token again, while GitHub
projects keep working as before. See [GitLab](#gitlab) for the base-URL
setting and how a project selects the GitLab host.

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

A confined session reaches its own files and the system's directories. When a
project's tests need a toolchain or a cache that lives somewhere else, add the
paths under `[sandbox]`, as the example file shows.

## 5. Check the machine

```sh
osmia doctor
```

`osmia doctor` reports each thing the service needs and how to fix what is
missing, and marks each optional part `ok` or `off`. It fails when this
machine cannot provide the sandbox the configuration names.

## 6. Start the service

```sh
osmia serve
```

Open `http://127.0.0.1:8080`. The Projects view ends with a panel, "This
factory", that shows what each part runs on. With this guide so far it reads
`confined` for the sandbox, `agent` for web access, `github`
for delivery, and `off` for the rest.

To run the service in the background, see
[examples/osmia.service](examples/osmia.service), a systemd user unit.

## 7. Register a project and hand in work

In the **Projects** view, fill out **Register a project**. Choose
**CI on push** before selecting **Register project**.

**Repository host** defaults to GitHub. Choose GitLab for a project that lives
there, and give the full path of the project and of any fork. The form tells
you when the service has no `GITLAB_TOKEN`. The host cannot change after
registration.

**CI on push** defaults to `none`, which skips the wait for CI. Choose
  `dagger-cloud` to wait for Dagger Cloud statuses on the pushed commit. For a
  GitLab project the form offers `gitlab-ci` instead, which waits for GitLab's
  pipeline and commit statuses.

To register from the command line, give the project a name and the
repository as `owner/repository`.

```sh
osmia project add widgets acme/widgets
```

On GitLab the repository is a `namespace/project` path, which may nest groups,
such as `group/subgroup/widgets`. The fork's path may nest groups too.
Add `--fork you/widgets` to deliver through a fork and `--base` to choose a
branch other than `main`. A project registered from the command line lives on
GitHub unless you add `--host gitlab`, which needs `GITLAB_TOKEN` set
([GitLab](#gitlab)); `--host github` or no `--host` means GitHub. Use `--ci`
to select CI at registration. Use the pencil in Projects or
`osmia project set` to change it later. See [Checks and CI](#checks-and-ci).

On first use, Osmia creates a bare Git repository at
`<root>/repositories/<project ID>.git` and configures the remotes. It keeps
worktrees under `<root>/workspaces/<project ID>/`. The default root is
`~/.local/share/osmia`.

If you already have projects that use checkouts, start the service with
those checkouts in place. Osmia upgrades each project automatically, even
with work in progress. Check the **Storage** line in **Projects** or run
`osmia project list`.

- **Upgrading** means Osmia is copying and checking the project's Git state.
  Work that needs it waits. Other projects can run.
- **Needs repair** points to a decision in **Needs you** or `osmia inbox`.
  Restore the checkout at the path shown there and any missing workspace,
  index or replay records. If tracked changes prevent a replay from
  starting, save the staged and unstaged versions separately, then restore
  the listed paths to `HEAD` in the named workspace. If Osmia cannot verify who
  owns a branch and it is yours, rename or remove it in the checkout.
  You can abandon the named workstream if you no longer need it. Choose
  **Retry upgrade**, run `osmia answer <decision> retry`, or restart the
  service. Osmia checks the remaining work and rebuilds a damaged copy
  from the checkout.
- **On Osmia's storage** means the repository is ready. When the message
  says the old checkout is no longer used, you may move or delete it. Save
  any personal work you want to keep first. Osmia leaves it in the checkout.

Write what you want in a file and hand it in, or start a design session on the
page and talk it through first:

```sh
osmia handin widgets --brief brief.md
osmia status
```

An architect drafts a spec and a plan from the file, a committee argues with
them, and you ratify them before anything is built. By default each project has
60 dollars including planning and eight run hours starting at build time.
You can [change either limit](configuration.md#what-each-budget-does) by
messaging the workgroup's manager.

A design session on the page is the shorter way. You talk the work through
with a designer that reads the code, and the brief it writes is the spec: one
builder works from it, one reviewer reads the result, and you are asked to
mark the pull request ready. A file that already says exactly what must be
true can be built the same way with `--direct`. Work for several projects is
always planned.

In the design session and in a workgroup's conversation, Enter sends your
message and Shift+Enter starts a new line. Ctrl+Enter and Cmd+Enter also send.

Every question the factory has for you is a card on the page, and `osmia
inbox` and `osmia answer` do the same from the command line.
[Design](design.md) describes every stage.

If the manager recommends an option that takes text, choosing it on the
page fills **Your words** with the recommendation. Review or edit the draft,
then choose the option again to send it. The page keeps your edits, even
if you clear the field. Choosing a different option leaves out the untouched
recommendation.

### What to expect while it builds

A builder chooses and runs targeted checks while implementing each unit.
The builder may review and fix their edits in the same session. Their summary
reports how they verified each acceptance item, including failures and gaps.
The pull request identifies this as builder-reported verification. The service
runs no checks on those units.

Planned units go from implementation to landing. Direct work goes to its
reviewer first. A landing conflict sends the unit back to its builder.
The manager can send a unit back, request review of a direct candidate or
retry a landing. You can approve a recorded candidate in place of a verdict.

At startup Osmia routes a unit in `checking` to landing for planned work or
review for direct work. A planned unit in `reviewing` goes to landing.
[Unit moves](transitions.md#unit-kind-feature) lists the available moves.

### What to expect at the end

Osmia pushes the assembled branch and opens a draft pull request. If you
configured CI, Osmia waits for results on the pushed commit before taking
the next step.

- For planned work, the shared final reviewer gets the CI
  results and reviews the assembled branch.
- Direct work goes to review before the push. After the CI wait, Osmia
  reuses the reviewer's verdict or your approval and shows the CI results
  with the delivery decision.

You decide whether to mark the pull request ready.

### Sandbox

| Provider | Use it when | Set it up |
| --- | --- | --- |
| `confined` | You want a boundary with nothing to install. A session reads and writes only its view, the agent's own files and the paths you add, and can use Git in disposable repositories for feature implementation and final review. It does reach the network, and it can read the agent's login. | Nothing. Add toolchain and cache paths under `[sandbox]`. |
| `sbx` | Each session runs in a Docker Sandbox. Neither Osmia nor agentcore can withhold credentials an operator configures its proxy to inject. | Install `sbx` and run `sbx login`. Store a login for each agent with `sbx secret set anthropic` or `sbx secret set openai`. Set `sandbox.provider = "sbx"` and install the released Dagger v1.0.0 CLI. [Build and verify the sbx template](configuration.md#build-and-verify-the-sbx-template). |
| `none` | You trust agents with the entire machine. This provider enforces nothing. A session can read every file the service's user can, use its Git credentials and push. | Set `sandbox.provider = "none"`. |

The service does not start on a machine that cannot provide the sandbox its
configuration names, and nothing falls back to a weaker one.
[Sandbox](configuration.md#sandbox) lists every setting and what a confined
session can reach, and [Security](design.md#12-security) says what each
sandbox does and does not enforce. **On:** `sandbox`
in "This factory" names the provider. While any machine runs `none`, the top
bar of the page shows "No sandbox".

### Checks and CI

Builders choose and run targeted checks. Set `--ci` to wait for CI on pushed commits.

```sh
osmia project set widgets --ci dagger-cloud
```

| Setting | Provider | What it means for you |
| --- | --- | --- |
| `--ci` | `none` | Osmia skips the wait for CI. |
| | `dagger-cloud` | Osmia reads the statuses Dagger Cloud posts on the pushed commit. [What to expect at the end](#what-to-expect-at-the-end) explains how each kind of work uses the results. If no status arrives within `poll.checks_grace`, a card asks whether to keep waiting or continue without results. |
| | `gitlab-ci` | For a GitLab project, Osmia reads the pipeline and commit statuses GitLab posts on the pushed commit, the same way `dagger-cloud` reads GitHub statuses. `dagger-cloud` reads only from GitHub, so a GitLab project uses `gitlab-ci` or `none`. |

[Projects](configuration.md#projects) covers the settings and the API, and
[Checks](design.md#74-checks) distinguishes builder reports from push CI.

### Web

With `research.provider = "exa"` and `EXA_API_KEY` set, planning roles get
`web_search` and `web_read` from the service: the same tools on every agent,
with each call in the history, and no network path needed in the session. The
service does not start when the key is missing.
[Configuration](configuration.md) lists the `[research]` settings. **On:**
`web` reads `exa`.

### GitLab

GitLab support is optional and sits beside GitHub: one running instance serves
GitHub and GitLab projects at the same time, and each project chooses its host.
Turn it on by setting `GITLAB_TOKEN` in the service's environment before you
start it (step 3). With the token unset, GitLab projects cannot be registered
and GitHub projects are unaffected. If you restart the service without the
token, existing GitLab projects wait untouched: their repositories stay as they
are and their work resumes when the service starts with the token set again.

The GitLab base URL is an instance-wide setting, `gitlab.base_url`, that
defaults to `https://gitlab.com`. Point it at a self-managed GitLab instance to
use that instead. Because one `GITLAB_TOKEN` serves every GitLab project, a
single Osmia instance talks to one GitLab deployment.
[Configuration](configuration.md#gitlab) lists the setting and the credential.

Register a GitLab project in the **Projects** view by choosing GitLab as the
**Repository host**, or from the command line with `--host gitlab`:

```sh
osmia project add widgets group/subgroup/widgets --host gitlab
```

Give the full path of the project, and of its fork, with every nested group.
For CI on push, choose `gitlab-ci` or `none`.

A GitLab project gets what a GitHub project gets, through GitLab instead:

- the service pushes the feature branch, and opens and manages a merge request;
- `handin --issue` reads a GitLab issue;
- the advocate of an [initiative](design.md#13-initiatives) searches and reads
  the upstream's issues;
- the advocate reads feedback on the upstream's 10 most recently updated merge
  requests, including closed and merged ones;
- `gitlab-ci` reads pipeline and commit statuses;
- the team lists the CI jobs of a pushed commit and, for a project you add to
  `gitlab.log_reads`, reads the log of a failed one.

Job logs differ from Dagger Cloud's test logs. GitLab keeps one log for a job, so
the team gets the end of the whole job's log and not one test's output. Reading
logs is off until you list the project's upstream and restart the service:

```toml
[gitlab]
log_reads = ["group/subgroup/widgets"]
```

[Reading verification evidence](configuration.md#reading-verification-evidence)
says what is returned and which role the token's user needs.

Merge request feedback differs from GitHub's because GitLab records it
differently:

- **Comments** come from the merge request's discussions. They include replies
  and comments on the merge request as a whole, not only those on a file.
  GitLab's automatic system notes are left out.
- **Verdicts** come from approvals and reviewer states, such as
  `requested_changes`. Each is one person's current verdict and carries no
  text. A GitHub review is one submission, with its own text.
- **Times:** GitHub dates every submitted review. GitLab records a time for an
  approval but not for any other verdict. When an initiative repeats a merged
  suggestion, it needs evidence from after the merge, and a verdict without a
  time cannot be that evidence. A comment or a dated approval can.

A project registered without choosing a host lives on GitHub. **On:** `delivery` in "This factory" lists each host
a token credentials, `github`, `gitlab`, or both.

## Optional parts

Each part is off until you configure it. `GET /v1/health` lists them under
`components`, and "This factory" on the page shows the same.

| Part | What it gives you | Without it | Turn it on |
| --- | --- | --- | --- |
| Jev | Answers decisions that have set options | The manager or you answer every decision | `[jev]` and its API key |
| Memory | Planning roles read your earlier decisions; your answers and approved documents are kept | No memory between pieces of work beyond each project's charter | `[hearsay]`, a running [Hearsay](https://github.com/kpenfound/hearsay) |
| Telemetry | The history as OpenTelemetry spans: turns, checks, decisions, cost | No export. The page and the API still show everything | `telemetry.endpoint`, any OTLP/HTTP collector |
| Dictation | Speak a message on the page | Type it | `[transcribe]`, an OpenAI-compatible transcription service |
| Notifications | A webhook call when a decision waits on you | Watch the page | `notify.webhook` |
| The page on other devices | The page and API on your tailnet, over HTTPS | The page on this machine only | `listen.tailnet` |
| More machines | Sessions run on other machines too | Sessions run on the service's machine | `osmia client` on each |
| Dagger for builders | A builder in an `sbx` sandbox runs the project's Dagger checks while it works | Osmia does not forward a Dagger engine to the sandbox | `dagger.builders = true`, with `sandbox.provider = "sbx"` |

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
`osmia client --server <url> --slots <n>`. It needs the same Osmia build, the
agents with their logins, and whatever its sandbox needs. It reads its own
configuration, its sandbox included, for which [client.toml](client.toml) is
a template.
[Clients](configuration.md#clients) has the details. **On:** the sessions
strip in the page's top bar lists the machine, its slots and its sandbox.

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
