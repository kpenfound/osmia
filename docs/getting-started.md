# Getting started

This guide takes you from nothing to a pull request in your repository or from your fork that you
approved. Follow the steps in order.

## Supported features

- One-repo projects with their own charter and clone,
  settings and entity map.
- Feature workgroups with one shared manager, optional project design
  chat, cross-repo contracts and merge dependencies.
- Git worktrees, or Jujutsu workspaces on your clone's Git store: the service
  builds each workstream's feature branch in them and pushes it to your repository or fork
  itself.
- File-based context: the charter, the entity map and your rulings reach
  agents as files.
- The web page on your tailnet, beside the command line on the local socket.

This walkthrough uses one project and file-based context. Optional
[Hearsay memory](hearsay.md) can be configured separately.

You need `git`, a clone of the project you contribute to whose remotes include
the upstream repository and, optionally, a fork you can push to. Without a
fork, you need permission to push feature branches to upstream. You also need the agent CLI
your profile names (`claude`, `codex` or `opencode`), signed in. For the
phone page you also need a [Tailscale](https://tailscale.com) tailnet.

Installing `jj` 0.45.0 or later is optional. With it on the service's `PATH`,
new workstreams work in Jujutsu workspaces; without it, in Git worktrees.
Your repository, feature branch and pull request are plain Git either way (see
[`workspaces`](configuration.md#top-level-configtoml)).

## 1. Install a release

Download the archive for your platform and `checksums.txt` from the
[release](release.md), then verify and install:

```sh
version=v0.1.0
name=osmia_${version}_darwin_arm64   # or linux_amd64, linux_arm64, darwin_amd64
grep " $name.tar.gz\$" checksums.txt | shasum -a 256 -c   # sha256sum -c on linux
tar -xzf "$name.tar.gz"
sudo install -m 0755 "$name/osmia" /usr/local/bin/osmia
osmia --version
```

`osmia --version` prints the version and commit, for example
`osmia v0.1.0 (5e8a15b3915095d9e00bbc3ab3e5cc97970f2be1)`. On macOS, clear the
quarantine attribute of a browser download first; see
[installing from an archive](release.md#installing-from-an-archive).

## 2. Write `~/.config/osmia/config.toml`

The top-level configuration lives at `~/.config/osmia/config.toml`, and
everything else Osmia keeps lives under one root, `~/.local/share/osmia`; both
honor `XDG_CONFIG_HOME` and `XDG_DATA_HOME`. Every command accepts
`--root PATH` for a self-contained root that holds its own `config.toml`.
Create the top-level file:

```toml
version = 1

[profiles.default]
agent = "claude"
model = "your-model-name"

[listen]
tailnet = "osmia"

[notify]
webhook = "https://ntfy.sh/your-private-topic"
```

- **No project list.** The file names no project. You register projects in step
  4, and Osmia keeps them, with their settings, in its own store under the root;
  it never writes this file. `osmia config validate` checks the file without
  starting a service (see [validating a configuration
  offline](configuration.md#validating-a-configuration-offline)).
- **Profiles and roles.** A profile names an `agent` (`claude`, `codex` or
  `opencode`) and a `model`, and optionally `effort`, `fallback`, `timeout` and
  `max_turns`. Every role (`architect`, `committee`, `manager`,
  `foreman`, `mason`, `reviewer`) uses the profile named `default`
  unless you bind it in a `[roles.<role>]` table with `profile = "<name>"`,
  and, if you want confinement, `sandbox`. Keys and defaults are in the
  [configuration reference](configuration.md#top-level-configtoml).
- **`listen.tailnet`** makes the service join your tailnet under that hostname
  so a phone signed in to the same tailnet can open `http://osmia/`. On first
  run the node must log in: start the service with `TS_AUTHKEY` set to a
  Tailscale auth key, or without one and open the login URL from its
  [structured log](running.md#service-log) (`osmia status` also shows it on
  its `Tailnet:` line). The node's state
  is kept in `<root>/tailnet`, so later starts need neither. There is no login
  of Osmia's own: your tailnet's access rules decide who can reach the page and
  make decisions. Leave `tailnet` out to use the command line alone.
  See [reach Osmia from your phone](running.md#reach-osmia-from-your-phone).
- **`notify.webhook`** is optional. With it set, every decision that opens in
  your inbox, and the daily budget pause, is posted once as plain text to that
  `http` or `https` URL, such as an [ntfy](https://ntfy.sh) topic, with the
  tailnet address to open. The URL is shown in `/v1/config`, so avoid one that
  embeds a secret you do not want there. See
  [notifications](running.md#notifications).

## 3. Run the service

```sh
osmia doctor
osmia serve
```

`osmia doctor` checks the root, the configuration, the tools Osmia runs and
each project's clone, remotes and GitHub access, and prints how to fix what it
finds; see [`doctor`](cli.md#doctor). Run it whenever `osmia serve` fails.

Roles that set `sandbox = "sbx"` use the `osmia:latest` template. Build it with
`osmia sandbox build` before you start the service, and ask whether the saved
template can run Fable 5.2 with `osmia sandbox check`; neither needs the service
([the Osmia template](configuration.md#docker-sandboxes-sbx)).

The service runs in the foreground; leave it running. In another terminal:

```sh
osmia status
curl --unix-socket ~/.local/share/osmia/osmia.sock http://localhost/v1/health
```

`osmia status` reports the service healthy, `Project: none configured` and,
with `listen.tailnet` set, a `Tailnet:` line that reads `up` once the node has
logged in. `/v1/health` returns the service name, API version and
`build.version` and `build.commit`, the ones `osmia --version` printed. A
restart-required or reload-required setting appears among the diagnostics; after
editing the file, `osmia reload` applies what it can
([reload](running.md#reload)).

### Run it as a service

Osmia ships no systemd unit. The lab deploys Osmia from the Apiary repository.
To keep the service running under a supervisor such as systemd instead of
`osmia serve` in a terminal, write a unit of your own. See
[running under a supervisor](running.md#running-under-a-supervisor) for what the
service needs. Skip this section to run the service in a terminal.

## 4. Add a project and, optionally, write its charter

```sh
osmia project add myproject --upstream owner/repo --fork you/repo --clone ~/src/repo
```

For a repository you can push to directly, omit `--fork`:

```sh
osmia project add myproject --upstream you/repo --clone ~/src/repo
```

An `origin` remote pointing to `you/repo` is sufficient. Delivery pushes an
Osmia feature branch and opens a pull request against the configured base
branch; it does not push to that base branch or merge the request.

The command prints the project ID (`p_…`). The service stores the project's
settings and lists it in the project registry, both in Osmia's own store at
`<root>/project-store/`, so neither your top-level file nor any project file
changes. It creates the project's
trace, `<root>/projects/<project-id>/trace.db`, outside your clone, seeds
an entity map of the repository's directories and CODEOWNERS as its first
revision, and starts no agent turn. The service re-seeds that map by itself when
a draft starts and before a plan is sealed. Registration never writes to your clone; see
[project registration](configuration.md#project-registration).

The project can take work right away. Its charter is optional: guidance for
every agent working on the project, written like an AGENTS.md, in addition to
the repository's own contributor documents. To write one, open it in your
editor (`$VISUAL`, or else `$EDITOR`):

```sh
osmia edit charter p_…
```

and write Markdown. A numbered item is a rule reviewers can cite as
`charter#<n>`:

```markdown
## Testing

Prefer table-driven tests.

1. Every bug fix comes with a test that fails without it.
2. Run the full suite before opening a pull request.
```

Save and quit. The command records your edit as the next charter revision and
prints its number; there is nothing further to ratify, and `osmia status` then
shows `Charter: 2 rules, revision 2`. To write the charter from a file
instead, use `osmia edit charter p_… --from charter.md`; **Project management** on a project card or in the Settings view
opens the same revision-pinned charter editor and shows its rule count. Rules later proposed by the manager
are decided with `osmia charter`. See [charter](charter.md) for the
format.

Register another repo as its own project:

```sh
osmia project add other --upstream owner/other --clone ~/src/other
```

Give that project its own charter if it needs one. Projects have independent configuration and entity maps.

## 5. Start a workgroup and decide

Write the feature down in a Markdown file, or point at a GitHub issue URL, and
hand it in with the project ID:

```sh
osmia handin p_… design.md
```

The command creates a one-member workgroup with the document as its brief and prints its workstream ID (`w_…`). Add `--with <other-project-id>` for each additional project. The positional project is home for the shared manager and conversation. Paused projects are allowed. Go allocates one member per project without an architect selection turn. Several projects share one workgroup spec, graph and ratification. The web hand-in form offers the same selection through a multi-select of active projects.

The project set stays fixed until ratification; changing it requires abandoning and handing in again. Add `--skip-debate` for small work: the committee does not debate it and the draft waits for your ratification. Follow progress with `osmia status <workstream-id>`, or on the page.

If you want to discuss the design first, open a project design session:

```sh
osmia design open p_…
osmia design send w_… "Design resumable uploads across both repos."
osmia design read w_…
osmia design start w_…
```

The design agent can read any active project's committed source, with exactly `file_read`, `read_repo`, `draft_brief` and `set_title`, and no write, VCS or credential access. Once it understands what the session is about it titles the session with `set_title`, and it retitles it when the subject changes; the title starts no work and leaves the brief and its revision alone. When you start work from the design, the manager gets one turn that titles the started work from the handed brief through its status goal. It arrives on a new manager thread that opens from the handed brief and the design transcript: the session's own project's manager thread when it is the only one selected, and the workgroup's shared manager thread otherwise. The design conversation's own thread is not continued. Ask it to add or remove projects from the brief. An inferred change needs your agreement first. It asks material readiness questions with recommendations and records other assumptions for you to override.

`design read` prints the session's title when one is set, then the latest brief revision and project list. `design start` reads them, prints the list it is starting with and sends that revision. On the web, the read-only Brief panel above Start shows project names with home marked and collapsed brief text, updating live. Start sends its displayed revision; a stale brief returns a conflict and starts nothing. The brief, revision and list stay bound through recovery. The conversation stays at the session's project even if the brief excludes it; the shared manager then opens a new thread from the brief and the design transcript. See [design sessions](cli.md#design-sessions).

The architect drafts a spec and a plan of units, the committee debates them in
the shed, and the manager presents them to you. From then on Osmia stops
at every decision that is yours and waits. Each is an **inbox entry**, and you
can answer it from either place:

- **The phone page.** Open `http://osmia/` (or the node's MagicDNS name). The
  inbox lists every open decision with its question, the options, the
  recommendation and what waits on it, and each card carries its own controls.
  The page follows the service as it works, so a new decision appears without a
  reload. See the [web page](running.md#web-page).
- **The command line.** `osmia inbox` lists the same entries, each with the
  command that answers it.

Every card puts its question first. On ratification, contested-unit, amendment
and parked-base cards, click the button for your decision below the note field,
where one is offered; the option the recommendation names is the primary
button and the others are secondary. **Ratify** approves the displayed
revisions; **Ask for a redraft** needs a note saying what should change.
Contested rulings also need a note. A closed footnote on each card holds its
revisions and commit, and what each role asked in its own words.

The decisions, in the order a workstream meets them:

| Decision | Page | Command |
| --- | --- | --- |
| Ratify the spec and plan (or rule on an objection, or ask for a redraft) | ratification card | `osmia ratify <workstream-id>`, `osmia shed …` |
| A question a worker escalated | escalation card: answer, accept the recommendation or use an option | `osmia answer <number> "ruling"` or `--accept` |
| An amendment to the sealed spec or plan | amendment card | `osmia amendment <workstream-id> <n> approve\|reject\|round\|overrule [note]` |
| A contested unit the manager raised to you | contested card, with its findings | `osmia contested <workstream-id> <unit> review\|revise "note"` |
| Mark the pull request ready for review | delivery card | `osmia delivery <workstream-id>`, then `osmia approve <workstream-id>` |
| Whether to wait for missing Cloud check results | checks card | `osmia checks <workstream-id> keep-waiting\|continue` |

Publishing needs `GITHUB_TOKEN` in the environment of `osmia serve`, set to a
token that can open pull requests on the upstream and read its commit statuses.
Without it the service pushes nothing, opens no pull request and reads no
statuses; marking a pull request ready that way waits in the inbox until you
restart it with the token. A marking ready that keeps failing, such as when
GitHub refuses the token, also shows in the inbox with its last failure. It
takes no answer: fix the cause and the next attempt succeeds. Attempts wait
longer after each failure, up to five minutes apart.

Ratifying seals the spec and plan: the service fetches upstream, creates the
feature branch in a worktree or Jujutsu workspace of your clone, and masons
build the units, each reviewed and landed in order. You can talk to the workgroup's shared manager
meanwhile with `osmia send <workstream-id> "…"` or on the page, and hold work
with `osmia pause`. The conversation also shows what the manager did on
your behalf, such as resolving a contested unit or moving a stuck one. You can
move a stuck unit yourself with
`osmia move <workstream-id> <unit> <state> "note"`.

When every unit has landed and the final review is done, the manager
writes a short **delivery brief** for that review, and the workstream's
delivery entry opens once it is recorded. The brief answers one question:
does what was built match what you asked for? It says how the approved intent
shows up in the product, at most one line on how it was built and anything
that departs from or only partly covers the intent, with up to three
screenshots of the reviewed commit when the change is visible. It never lists
tests, files or commits. When the change needs something done to deploy it
(a new secret or setting, a migration, a manual step, a breaking change for
callers), the brief also carries a separate **Before you ship** list, and
those items go into the pull request description too. The delivery entry waits
for the brief only while the manager's turn for the review is still
running; if that turn ends without one, the entry opens anyway and says "No
brief was recorded for this review", and the manager can still record
the brief until you approve. Reply in the workstream's conversation to push
back: the manager sends the work back to building, and after the new
final review it writes a new brief.

When every unit has landed the service does not wait for you: it rebases the
branch onto upstream, signs it as you, pushes it to your repository or fork and
opens the pull request against the upstream as a **draft**, with the drafted
description. No agent pushes, and nothing in this needs your approval. Dagger
Cloud then runs the project's checks on the pull request. The service waits 2
minutes after the push and reads the pushed commit's commit statuses (`load`,
then **Run Dagger Checks**); a failed check is rerun once, and only a result
posted after the rerun counts. The final review reads the branch against that
result. Blocking findings the manager triages as needing code become one
plan revision, and its commit is pushed to the same pull request and checked
again. If Dagger Cloud posts no `load` status, the manager investigates
and may ask you whether to keep waiting or to continue without check results
for that push (`osmia checks`). See
[the running guide](running.md#draft-pull-request-and-cloud-checks).

Read the brief, the final report's findings, the check result and the drafted
pull request description under **What will be published**, which is read only.
Approving a report with blocking findings accepts them as they are (the button
then starts with **Accept findings and**); otherwise the manager plans
the work that resolves them and a new final review follows. **Mark ready for
review** with one click on the page, or with
`osmia approve <workstream-id> [description-file]`, which can still supply an
edited description. The service then adds the brief's **Before you ship** items
to the draft's description and marks the pull request ready for review; it
opens nothing and pushes nothing. `osmia delivery <workstream-id>` shows the
pull request it was delivered as, and the workstream records workflow state
`delivered`. You can also mark the draft ready on GitHub yourself, and the
service records the workstream delivered by you. The project pane shows
**PR open** until a detected or owner-recorded merge, then
**delivered (merged)**. The owner merges the PR; Osmia never merges or pushes a
base branch.

Each workstream's pull request is signed as the owner and needs that
workstream's own approval to be marked ready; there is no workgroup-wide
approval. A merge-order dependent publishes a draft linking the upstream PR,
then updates to the merged upstream commit, repairs within its slice, re-runs
final review and asks for fresh approval before becoming ready. Merge is the
only release signal. Expected waits appear in status without an inbox entry or
notification.

Resolution retires each member's own documents and workspaces from active
context. The shared workgroup spec stays active for the manager and unresolved
members until all members resolve (merged or cancelled). Trace history at both
levels is retained until archive. The same lifetime applies to one-member
workgroups. A ready or closed-without-merge PR remains unresolved; archive and
cleanup supply no merge evidence. You can request amend or cancel in the
shared chat; approve one impact summary, and at cancellation choose whether
open PRs are closed or left as drafts. Merged work is never reverted.

## Where to go next

- [Command line](cli.md) for every command and flag.
- [Configuration](configuration.md) for profiles, sandboxes, capacity and budgets.
- [Running the service](running.md) for the web page, phone access, reload and notifications.
- [Charter](charter.md) for writing a project's guidance and rules.
- [Hearsay](hearsay.md) for optional memory.

## Prepare a trusted kitchen machine

Kitchens delivers the Osmia consumer and controlled connected evidence. The
real skills supplier and executable installer are absent, so Kitchens is not
yet end-to-end operationally ready. Every new chef remains held until compatible
approved supplier preparation completes and is validated. Real supplier delivery
and live installed-machine proof belong to the
[deferred follow-up](kitchen-skills-supplier.md#deferred-delivery-and-ownership).
The commands below prepare the home; they do not supply the missing installer.

Kitchen chefs use ordinary local tools and credentials, with merging left to the
owner. Choose a persistent separate home and run local preparation:

```sh
osmia client kitchen prepare --home /srv/kitchen-home
osmia client kitchen shell --home /srv/kitchen-home
```

Create `/srv/kitchen-home` with permissions for your local account, or choose
another writable direct absolute path. Preparation shows the chosen home,
preserves existing state and reports missing tool controls or login without
printing secrets. In the repair shell, use `claude auth login` and `codex login`
as needed, then rerun preparation. You can also open the shell through existing
SSH access. Order hand-in does not require a working login; execution waits for
repair. This separates configuration, not filesystem access.

Read [kitchen preparation and repair](cli.md#prepare-and-repair-a-kitchen-home)
for effective PATH/home settings, project instruction checks, MCP and memory
controls, safe reruns and the installed-machine capability walkthrough. Approved
skills synchronization and execution admission are separate requirements.
Optional app setup uses an ordinary editable order and can be skipped; it is
not a home-readiness test. Preview URLs must come from actual app output or an
owner/chef supplied URL. Use existing connectivity or SSH forwarding as needed;
Osmia does not publish ports automatically or promise owner-side reachability.

## Give work to a kitchen

Open **Kitchens** in the sidebar. Registered machines show contact time
separately from observed running, queued and quiet orders. A disconnected
kitchen may still be working. Missing login, preparation, reconciliation,
capacity and control holds explain why new work waits.

Expand **Connect, prepare or repair a kitchen**, set the designated home and the
server address reachable from that machine, and run the displayed client
commands on it. The shell command uses the same designated environment for
the client. Keep the client directory across reconnects. No additional
registration form is needed; worker slots remain separate.

Select a kitchen and one or more registry projects, then write a request.
Issue and PR links can be part of the text. **Use app setup request** fills an
editable ordinary request; **Skip setup** restores your work request. Setup
uses an active slot and the shared daily budget like any other order. It
never gates a real order. You can also select **Create a new repository for
this order**, give its name and charter, and choose private or public.
Repository creation uses your configured GitHub account and defaults to private.

While sending, acceptance is unconfirmed. After a lost response or reload,
**Recover this submission** retries the saved request and recovers the same
order. Keep browser storage enabled and retain it until acceptance is
confirmed. Once accepted, **Write another order** starts a separate request.
Do not reenter an unconfirmed request in another browser.

Supplied links and previews show their source and timestamp. Localhost belongs
to the kitchen machine; a displayed URL does not establish access from your
browser. Arrange access through your existing network or SSH forwarding.
Osmia never publishes preview ports automatically.
