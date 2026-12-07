# Running the service

`osmia serve` runs one service that serves its API and web page on a Unix
socket, and optionally on a loopback address and your tailnet. The
[command line](cli.md) talks to it over the socket; the page and your phone
use the other listeners. [Configuration](configuration.md) describes the
settings named here, and the [API reference](#api-reference) describes every
endpoint.

## Web listener

When `listen.web` is set, the service also binds that loopback TCP address and
serves the same API and page on it. A browser on the same machine opens the
page at `http://<listen.web>/`. A bind failure, such as an address in use, is a
startup error that names `listen.web`.

The loopback interface is the boundary: there is no authentication, and any
local user or process that can connect may use the API. Two checks keep a
browser from reaching it on another site's behalf. The `Host` header must name
`localhost` or a loopback address, which refuses DNS rebinding, and requests
other than `GET` and `HEAD` must send `Content-Type: application/json`, which a
cross-site form cannot send. A refused request gets `forbidden`. The socket
applies neither check.

## Tailnet listener

When `listen.tailnet` is set, the service joins your tailnet through embedded
Tailscale under that hostname and serves the same API and page on the node's
port 80, so a phone or laptop on the tailnet reaches it at `http://<hostname>/`.
HTTPS also serves on port 443 by default, using a Tailscale-issued certificate
for the full MagicDNS name: `https://<host>.<tailnet>.ts.net/`. The certificate
covers that full name, so use it instead of the short hostname. The socket and
any web listener keep serving beside it. HTTP on port 80 remains available
and does not redirect.

Enable **HTTPS certificates** in the tailnet admin console. Issuing a
certificate puts the node's `*.ts.net` name in public Certificate Transparency
logs: the name becomes public, but access does not. To opt out, set
`listen.tailnet_https = false` under `[listen]`. It defaults to `true`, and
changing it requires restarting the service, just like `listen.tailnet`.

The first certificate can take a few minutes to issue; until then HTTPS is
reported as unavailable while the certificate is requested. If certificates
are disabled or issuance fails, the service requests the certificate again 30
seconds later, doubling the wait after each further failure up to 15 minutes,
so enabling certificates in the admin console takes effect without a restart.
Embedded Tailscale's certificate messages appear in the
[service log](#service-log). If the HTTPS listener stops, the service stays up
and HTTP keeps serving. HTTPS is reported as unavailable with a reason. HTTPS
belongs to its node: replacing the node or shutting down closes that node's
TLS listener.

The node's state, including its identity and keys, lives in `<root>/tailnet`,
mode 0700, outside every target repository. On first run the node needs to log
in. With `TS_AUTHKEY` set in the service's environment it uses that auth key;
without one it logs a message every few seconds, in the [service's structured
log](#service-log), with the login URL as its `login_url` field, until someone
opens it and approves the node. Later starts reuse the stored node state and
need no key. The auth key is read only from the environment, never written to
configuration or runtime state, and agent sessions never inherit the
service's environment. Tailscale may rename the node, for example to
`osmia-1` when the hostname is already taken on the tailnet.

Tailnet membership is the boundary: there is no in-app authentication, and any
device the tailnet's access rules let reach the node may use the API. The same
browser checks as on the web listener apply; the `Host` header must be an IP
address, the configured hostname, or a name the node holds on the tailnet,
such as its MagicDNS name.

Two routes on the tailnet listener, and only there, carry a body that is not
JSON, and each is accepted only with its own content type: the git fetch
request `POST /v1/git/<project>/git-upload-pack` with
`application/x-git-upload-pack-request`, and the upload of a finished view
`PUT /v1/turns/<turn>/view` with `application/x-osmia-view`. Every other
request other than `GET` and `HEAD` still needs `Content-Type:
application/json`, the `Host` check applies to these two routes too, and the
service grants no cross-site preflight for them.

The git route, `/v1/git/<project>/`, is read-only. A git client fetches and
clones a registered project's clone through it, including a commit that no
branch points at, and the service refuses `git push` without changing any ref.
It serves nothing but registered projects' clones. The view routes,
`/v1/turns/<turn>/view`, download a view built from trace documents and take a
finished view as an archive of its files, modes, empty directories and
symlinks. The turn's bearer token, the one its tool endpoint requires, must
accompany them. The service unpacks an upload into a staging directory under
`<root>/transfers` and refuses an archive with an entry that escapes the view
root, through an absolute path, a `..` segment or a symlink pointing outside
it.

A turn that runs on a client has its tool calls relayed at
`/v1/turns/<turn>/mcp`: the service forwards each call, as it arrives, to the
turn's own MCP endpoint, which handles and audits it as for a turn run on the
service's own machine. Only a request that carries the turn's bearer token is
relayed, and the relay ends with the turn. The same token authorises the
turn's view routes. A turn's session files, its view and its result come back
to the service only for the client the turn was offered to.

The tailnet never takes the service down. A node that cannot join at startup,
whether for a missing auth key, a pending login, an unreachable control server
or an unusable state directory, leaves `osmia serve` running, and the service
tries to join again every few seconds. A tailnet that drops while the service
runs is joined again the same way. The local command line keeps working over
the socket throughout.

### Tailnet state

`osmia status` prints the node's state as a `Tailnet:` line when
`listen.tailnet` is set:

| State | Meaning |
|---|---|
| `up` | The node is on the tailnet and the listener serves. |
| `connecting` | The node is starting or reaching the control server. |
| `needs_login` | The node must be approved. The login URL is shown when Tailscale gives one; otherwise the reason says the node awaits approval by a tailnet admin. |
| `down` | There is no working node. The reason says why, such as the error from the last join. |

`osmia status` also prints a `Tailnet HTTPS:` line, and the API's tailnet
status includes `https_state`, `https_reason` and `https_address`. HTTPS is
`up` with the full HTTPS address, `off` with the configuration reason, or
`unavailable` with the failure reason. The address is present only when up.

### Reach Osmia from your phone

[Getting started](getting-started.md#2-write-configosmiaconfigtoml) puts this setup in
the order of a first run.

1. Set the hostname the node takes on your tailnet in the top-level
   configuration file, and restart `osmia serve` (a reload keeps the node
   already joined and reports `listen.tailnet` as requiring a restart):

   ```toml
   [listen]
   tailnet = "osmia"
   ```

2. Log the node in. Start the service with `TS_AUTHKEY` set to a Tailscale
   auth key, or start it without one and open the login URL from its
   [structured log](#service-log) or from `osmia status`'s `Tailnet:` line.
   The node's state is kept in `<root>/tailnet`, so later starts need neither.
3. On a phone or laptop signed in to the same tailnet, open
   `http://osmia/` (or the node's MagicDNS name).

Any device your tailnet's access rules let reach the node can read everything
and make owner decisions, with no login of Osmia's own. Restrict who reaches
the node with tailnet access rules. Use the full HTTPS address from
`osmia status` when available. Plain HTTP on port 80 also remains served
inside the tailnet's encrypted transport.

## Client machines

The client command selects `--mode worker` (the default) or `--mode kitchen`
through the same tailnet connection and machine identity. Kitchen transport uses
`--capacity` instead of worker `--slots`:

```sh
osmia client --server https://osmia-1.example.ts.net --mode kitchen --capacity 1 --dir /srv/osmia-client
```

Kitchen contact, capabilities, capacity and durable receipts are available at
`GET /v1/kitchens/connections`. Stale contact means current activity is unknown;
it never confirms a stop. Kitchen interruptions stop connectivity and preserve
local records. They do not cancel chefs. Keep the client directory outside the
kitchen home and order clones; it contains private transport bookkeeping.

The transport holds new dispatch until a local execution recovery controller is
attached. It enumerates retained executions and receipts before accepting further
envelopes. Server acceptance, local receipt and proven CLI submission remain
separate. A missing acknowledgement leaves the command pending. Buffered
observations survive service/client restart when their respective disks survive.
An altered or lost local journal identity requires recovery; reconnect does not
silently replace it. The connection command alone does not prepare a home or
launch a chef.

The following setup and drain instructions describe worker mode. The service's
own machine is the built-in *local client*. Any other machine on
your tailnet can run model sessions for the service too, by running
`osmia client`. The service stays the control plane: it keeps the trace,
scheduling, every git write, capture, delivery, its own Dagger check runs and all
telemetry, and a client only runs sessions. With no client connected and
[`capacity.local_slots`](configuration.md#top-level-configtoml) unset, nothing differs from a
service that has none.

### Set up a client machine

A client runs on Linux or macOS. Do these once per machine; none of it touches
the server's configuration.

1. **Join the tailnet.** The machine must be signed in to the same tailnet as
   the server, and the server must listen on it (`listen.tailnet`, see
   [Reach Osmia from your phone](#reach-osmia-from-your-phone)). Tailnet
   membership is the only trust: there is no tag, no enrollment and no approval
   step, and the server never refuses a client for who it is. Any machine your
   tailnet's access rules let reach the server can connect, and then receives the
   source of the projects it runs turns for, so restrict who reaches the server
   with those rules. One client runs per node; a second connection from a node is
   refused while the first holds a lease.
2. **Install the same Osmia release** as the server. The protocol is versioned,
   and a server refuses a client of another protocol version, saying which
   versions differ. The machine also needs `git`.
3. **Install what the profiles need.** The server hands the client its profiles
   when it connects: for each, the backend program (`claude`, `codex`,
   `opencode`), `sbx` or the container engine for the role's sandbox, `dagger`
   for a mason in an sbx sandbox, and the skills the role names. The client runs
   the checks [`osmia doctor`](cli.md#doctor) runs and logs which profiles it can
   and cannot run, each with its fix. `osmia status` on the server shows the same
   per client. A client that can run nothing stays connected and takes no
   turns, so install what is missing and the client picks it up when it next
   checks, which it does on every reload of the server's configuration.
4. **Log in to the model provider on this machine.** The server never sends a
   provider key, the Dagger Cloud token or any other secret to a client. Each
   machine uses its own login, set the way the server's is
   ([Docker Sandboxes](configuration.md#docker-sandboxes-sbx)):

   ```sh
   sbx login
   sbx secret set anthropic      # use the provider your profiles need
   ```

   A login cannot be checked in advance. A missing one shows up as a failed turn,
   which `osmia status` lists under the client it ran on.
5. **Say where Dagger runs on this machine**, for masons that run Dagger. The
   server's own engine setting is never sent. With a Dagger Cloud compute token in
   `DAGGER_CLOUD_TOKEN`, the machine's masons run on Dagger Cloud. Otherwise point
   the Dagger CLI at an engine with `_EXPERIMENTAL_DAGGER_RUNNER_HOST`, such as
   `docker-container://dagger-engine-v0.20.5` for an engine on this machine. With
   neither, a turn that needs Dagger fails with a message saying so.
6. **Start the client**, giving the server's tailnet API and how many turns the
   machine runs at once, whatever the role:

   ```sh
   osmia client --server https://osmia-1.example.ts.net --slots 8
   ```

   `--server` is the address `osmia status` prints for the tailnet listener, or
   `http://osmia` where the node answers on port 80. `--dir` moves the directory
   where the client keeps its cached clones, its session directories and any view
   or result the server has not yet answered for. It takes no config file and has
   no profile settings of its own, so it cannot drift from the server.

### Keep a client running

`osmia client` runs in the foreground only. There is no `--detach` and asking for
a background mode is an error, and Osmia ships no systemd unit, launchd plist or
other service file for it. Keep it running with the machine's own tools: a
systemd user unit that runs it in the foreground, a launchd agent, or `tmux`.
It logs its own operation to stderr only, as text, for whatever supervises it,
and it writes no trace and exports no telemetry. Give a supervisor the same
environment the login and Dagger steps above need: the `PATH` that finds
`osmia`, `git`, `sbx` or the container engine, the backend programs and
`dagger`, and the Dagger variables.

### Placement

New turns go round robin over the local client and every connected client that is
not draining, has a free slot and can run the turn's main profile. Each client
has one place in the rotation however many slots it has, so a larger client
fills up later and is not picked more often. A turn that resumes a thread's
saved session, whether a follow-up, a bounce-back or any other resume, goes back
to the client that holds the session and waits for a slot there, without holding
a role slot; the next free slot on that client goes to such a turn before any new
one. If that client's lease has ended, it is draining or it is the local client
set to `capacity.local_slots = 0`, the turn is placed round robin and the thread
replays its own log. The global `capacity.*` limits stay ceilings across every
client, and each client's `--slots` is a second bound. On a client that cannot
run one of a role's fallback profiles, the fallback is skipped and status says so.
`capacity.local_slots = 0` makes the server a pure control plane: it runs checks,
captures and deliveries, and every session runs on a client.

### Stop a client

The first Ctrl+C, or SIGTERM, drains the client. It takes no new turns, keeps
its connection and heartbeats, lists the turns still running and exits once their
results and views are sent. The server marks it draining at once and uses none
of its free slots, and a turn that resumes a session on it is placed elsewhere
instead of waiting for the drain. A second Ctrl+C cancels the running sessions
and still sends each mason's files, so the service's recovery of interrupted
turns picks the work up; a third stops waiting for the server.

### When the connection drops or the server restarts

A client keeps its sessions running for the lease's grace window of about two
minutes and reattaches each by turn ID when the server is back; each turn then
finishes and is recorded once. After the window the client cancels its sessions,
keeps each mason's view and any result it has not delivered in its directory, and
sends them again until the server answers that it accepted them, already had
them or no longer wants them. The server waits a bounded time after a lease ends
for the returned view, then recovers the interrupted turn through the existing
path from those files, or without them when none arrive. A view or result that
arrives after recovery began is not captured and does not overwrite later work;
the server answers it superseded and records that it arrived. Losing a client
adds no owner gate.

## Web page

The service serves one page at `/` on every listener. It uses the same API as
the command line, so an action on the page is validated, recorded and
announced as the matching command's is. It fits phone and laptop widths and
updates live from the service's event stream. The browser tab shows the bee
emoji (🐝) as the page's favicon.

Action outcomes and busy controls belong to the design session, exploratory
session or workstream where the action was taken. Switching away and back
shows that instance's latest outcome, including a response received while
another instance was open. Create forms start with an empty outcome when
opened or switched to another project.

When the service accepts one of your commands on a workstream or workgroup, the
page adds its outcome to that Conversation as an entry marked "Your command", with the
time it was accepted: a ratification, a shed or contested-unit ruling, an
amendment decision, an answer, a delivery approval, a base continuation, a
project selection, a charter rule decision, a drift rebase or a recorded merge.
The entry goes in after what the feed showed then, so later events follow it
rather than leaving it pinned below the decisions. It stays in that feed only,
even if you opened another workstream before the service answered, for as long
as the page stays open; the service records nothing extra and the entry never
marks the workstream unread. While a command is sending, the line below the
decisions shows "Sending…"; a refused command shows its reason there next to
the restored card and adds no entry. Archiving a workstream keeps its
acknowledgement in that line and adds no feed entry.

The project pane is the main entry point. It leads with **Needs you**, a list of every open inbox entry and charter rule across the workstreams, each linking to the workstream or workgroup that answers it. Below it, each one-repo project shows its workgroups and member workstreams with named waits. **Create project** registers a repo with its own charter. **Hand in a feature** selects active projects through a multi-select; the first is home for the shared manager and conversation. **Open a design session** opens a read-only chat whose brief starts with that project. Ask the agent to change the project list; inferred changes need your agreement. Choose **New project** in the design form to design a project that does not exist yet: the session lives in the project whose card you opened the form from, or in the first active project, and the form refuses when no project is active. The agent drafts the project's name, repo name, visibility, description and first charter with the brief, and the design page shows them, including the visibility, before you press Start. The visibility is private unless you confirm public in the session. The repo is created with only a README, so the new project's first unit sets up `dagger check`. Once the agent has titled a design session, its title replaces the workstream ID in the sidebar row, the project pane's design-session list and the design page's heading, and follows a later title without a reload; an untitled session keeps its ID. After you press Start, the manager titles the started work from the handed brief, and the page shows that title as the work's goal.

Above **Start workgroup from brief**, the read-only **Brief** panel shows the latest revision, project names with home marked and text collapsed by default. It updates live and Start sends the displayed revision. A stale brief shows a conflict and refreshes the panel without allocating work. One member per selected project is created without an architect selection turn. The list stays fixed until ratification; changing it requires abandoning and handing in again. One ratification covers the workgroup spec, graph and slices; the original conversation continues as the shared manager, at the session's project even when it is not a member.

Starting a **New project** design needs `[projects]` in `config.toml` (see [configuration](configuration.md#project-creation)) and `GITHUB_TOKEN` in the service's environment. Start checks four things before it records anything: creation is configured, the token's account is `repo_owner`, the repo name is free under `repo_owner`, and `clone_dir/<repo>` does not exist. A refused Start names the failing check and creates nothing on GitHub. Otherwise Start creates the GitHub repository for `repo_owner` with only a README, **private unless the brief says public** (the agent sets public only after you confirm it in the session), clones it into `clone_dir/<repo>` with your git and SSH configuration, makes `main` the default branch, registers the project with the drafted charter and then allocates it as a workgroup member beside any existing projects the brief names. The new project's handed input says the repository is new and that its first unit must set up `dagger check`; Osmia picks no toolchain for it. The creation survives a restart: it finishes the same repository and the same workgroup once.

A creation that cannot finish, whether Start, `osmia project create` or the API began it, waits in the inbox as **Project creation stuck**, on the project pane and in `osmia inbox`. A clone failure names the host git credential as the likely cause; fix the SSH key, agent or credential helper for the service's user. When the entry says the repo's ownership could not be established, a repository of that name exists that this creation cannot show it made; rename or remove it on GitHub. Osmia never adopts or deletes a repository. Choose **Retry** on the entry, or run `osmia project create --id PROJECT-ID`, once the cause is fixed: the retry reuses only the repository this creation made and completes registration and, for a Start, allocation.

Member labels are planning, ready, building, paused, blocked (naming the edge
or merge), PR open, delivered (merged) and cancelled. Expected merge waits
create no inbox entry or notification. The workstream graph appears only for
several members or recorded edges. Exploratory sessions appear under their
project outside workgroups and retain their direct writable-worktree chat.
The **Osmia** heading returns to the project pane. **Create project**, **Hand in a feature**, **Open a design session** and **Open an exploratory session** use shared forms. The header's **New** menu offers all four, and it is the only place that offers **Create project**; the sidebar has no create buttons. Project cards also offer the three feature actions. Card actions preselect that project; global actions ask for it. A cross-project workgroup appears under each member's project card and sidebar group row. Member labels are project names only.

The cog opens the **Settings** view, which has five sections: Projects, Priority, Profiles and usage, Configuration, and Dagger engine (restart and prune). The cog closes it again. The header shows the connection as a dot and spells it out only once it is lost. Capacity, pauses and activity are three pills of one shape. A sidebar row shows a state glyph (live, waiting, done, failed, idle or archived), the title and a count of what waits on you.

**Project management**, from the Settings view's Projects section or a project card, shows the chosen
project's own charter and how many citable rules it has. **Read charter**
loads the current revision; **Save charter** saves against that revision. An
untouched editor follows another client's save live. Unsaved edits keep their
text and revision, with a notice that the charter changed elsewhere; a stale
save is refused and keeps the draft and error until **Read charter** explicitly
loads the latest text.

Project management shows the project's settings and the actions that affect that project. **Rebase workstreams** and removal affect that project. Removing it is refused while any member in any workgroup is unresolved. Project changes, charter saves and configuration saves arrive live, including API changes. Pause, capacity caps and `git_operations` affect only that project's member, subject to graph edges.

**Project settings** shows every setting of the project's [stored settings](configuration.md#the-project-registry-and-settings-store), headed by the project and the stored revision it read: `name`, `upstream`, `fork`, `clone`, `base_branch`, `landing`, `delivery`, `upstream_rebase`, `pull_request_poll`, `checks_timeout`, `capacity.per_workstream`, `capacity.git_operations`, `hearsay_scope`, `hearsay_declare_repo` (a `false`/`true` choice) and the `hearsay_entities` mapping (one `entity = Hearsay entity id` line each). The fields hold the stored values. A setting the stored settings leave out shows the value it would take and is marked **Default**; `capacity.per_workstream` shows the inherited top-level value. **Save settings** records only the fields you changed as a new revision, keeping the rest of the stored text, and the service then uses the saved values without **Reload**; the Configuration view is unaffected, because it compares only the top-level file. Clearing a field and saving removes its setting, so the default applies again; `upstream` and `clone` are required and cannot be cleared.

A setting whose stored value differs from the value in effect shows the stored value marked **Not yet applied** beside the value in effect. That happens after a save that was stored but not applied (below). Saving that project again keeps the stored value and puts every stored value into effect; a restart does too. **Reload** does not: it re-reads only the top-level file. If the stored settings do not load, for example because the project's `clone` is now a regular file, the view shows the loader's error, names the offline repair command for the setting at fault (`osmia project settings <project-id> set <setting>=VALUE`, which needs the service stopped), shows the values in effect read-only and offers no save; the loaded values stay in effect.

A refused save, such as an invalid value or a failure preparing the service, keeps your draft and shows the field error or the reason; nothing is written. If the stored settings changed elsewhere since the form read them, the save is refused as stale, writes nothing and keeps the draft with a notice that the settings changed elsewhere. **Read settings** then loads the latest stored values on purpose. An untouched form follows other clients' saves live; a form with a draft keeps its draft and version and shows the notice. A save that was recorded but could not be applied is reported as saved, not as a refusal: the saved values show as **Not yet applied** at the new revision, and the project's next save from the form, or a restart, applies them.

Ask the manager in the workstream conversation to capture built work; previews need no project setup.

**Delivered (merged)** requires an owner merge record or a recorded merged
outcome matching the current publication's PR, live or archived. An open,
unmerged PR shows **PR open**; ready, draft and closed-without-merge PRs remain
unresolved. An archived member without pinned merge or cancel evidence shows
**blocked**, with a wait explaining that the workgroup remains unresolved.
The workgroup spec stays active until every member is merged or cancelled,
including in one-member workgroups. Trace history remains until archive.

Selecting a member opens its existing view, with a direct workstream link
that survives reload; an original design link follows the adopted conversation
after start. Shared questions appear once in the project overview and can be
answered from either member, preserving the original entry and project pin.
Archive and eligible cleanup of a terminal member do not remove
the survivor's shared conversation or active workgroup spec. Unexplained missing
live history yields a truthful diagnostic. Archive does not count as merge.

The member view is laid out like a chat client:

- The header shows whether the page is live, the slots in use per role, the
  number of pauses in force, a button for a new workstream and a settings
  menu. The slots open to each role's use and the work waiting for a slot and
  why. Check slots appear alongside mason, reviewer and committee slots: the
  factory shares `capacity.checks` (default 2) across every project's unit and
  session checks; a final review runs no check and takes no check slot.
  Waiting entries name the workstream and unit, or session. The architect pool has no
  factory-wide limit: it shows as unbounded (`<n> active (unbounded; 1 per
  workstream)`) with a note that no configuration setting controls them, never
  as zero slots, and the header's slot total (`used/limit`) counts only the
  pools with a numeric limit while its tooltip still counts the architect
  sessions in use. Counts and waits update as runs start and
  finish. Check slots are separate from agent and per-workstream limits;
  waiting does not consume the check timeout. Reload applies a changed limit to
  new admissions while checks already running finish. The pauses open to every
  pause with who set it (you, the daily budget, a provider usage limit or
  Docker Hub's pull rate limit on sbx sandboxes), why
  and when, where you resume one or pause the
  factory, a project or a workstream, softly or hard. A backend activity
  button sits beside them, marked whenever an operation is in flight and
  distinctly when one is blocked or has failed; opening it lists every entry
  the backend activity record holds, including an entry that is blocked or
  failed, with its kind, the workstream or project it concerns, its phase and
  progress, and any failure.
- The list on the left holds every workstream, ordered by last activity,
  newest first: a state transition, a trace entry, a thread message, a
  question, an answer, an owner decision or a delivery outcome. Opening,
  selecting or refreshing a workstream never moves it; only new activity
  does, the next time the list loads. Each row shows its goal, project and
  state, how many inbox entries wait on it, a dot when it changed since you
  last looked at it, whether it is working and whether it is paused. Archived
  workstreams are kept in a collapsed Archived group at the bottom. At phone
  widths the list is behind the button at the top left and covers the page
  until you pick a workstream or close it.
- A `hill-climb` workstream's row also shows its climb summary, such as
  `14 attempts · attempt 15 measuring · best −18.4%`, with a small sparkline of
  its best score so far in which a rising line is always an improvement.
- The main area shows the selected workstream: its goal, state, project and
  units counted by state, and two tabs for what happened. A `hill-climb`
  workstream has no units, so its header shows the same climb summary and the
  top of the conversation shows the climb panel. The panel holds the goal and
  metric, the baseline and the best so far in absolute terms and as a percentage,
  the target and the noise band calibration measured; four budget meters
  (attempts, cost, time and attempts since the last improvement); the attempt in
  flight with its hypothesis, its phase (mason working, guardrails, measuring
  *i*/*k* or reviewing) and how long it has run; a score chart; and a table of
  every attempt. The chart is drawn in the page with no script or chart library
  behind it. It colours each attempt by how it ended (kept, measured and
  discarded, or no score), draws the best so far as a step line, marks the
  baseline, the target and the noise band, and always puts better at the top,
  whether the metric improves by rising or by falling. A toggle switches the
  x axis between the attempt number and wall-clock time, and selecting an
  attempt's dot opens it in the table. Each row of the table links to the
  attempt's diff, its branch and its measurement output. The panel redraws as
  the climb's events arrive, with no reload.
  **Conversation** is the default. It lists, in the order they happened, your
  messages and the manager's answers and actions, images, delivery
  briefs, the outcomes of your commands, and only the latest status the manager
  wrote, with its attention note highlighted. Machine events appear
  only as one quiet line each: the workstream becoming ratified, building,
  assembled or delivered, and the result of each final review. Selecting a
  line opens Activity at that entry. Sessions, unit changes and check runs,
  failed ones included, never appear in Conversation. **Activity** lists every
  event, in the order it happened: each agent session with its role, profile
  and outcome (a finished session opens to its report or failure), each change
  of the workstream's or a unit's state with its reason, each check run, each
  final review and every status the manager wrote. The latest status is
  marked current and older ones recede. Consecutive runs of routine events fold
  into one "N events" line that opens in place. A unit filter limits Activity
  to one unit's events; there are no event-type filters. The tab, the unit
  filter and the entries you opened are kept in the page address
  (`#workstream=<id>&tab=activity&unit=<unit>&open=<entries>`), so loading the
  address shows the same view and Back and Forward step through it. The dot on
  a sidebar row follows Conversation, the status and what waits on you; events
  only Activity shows never mark a workstream. Its inbox entries sit below
  Conversation's entries, above the message field: what each asks, what waits on it, its options and the manager's
  recommendation. A ratification also shows the objections the
  manager escalated and your own, with the ones it dismissed and why
  folded below them; a
  delivery shows the manager's delivery brief first (its text,
  screenshot thumbnails that open the full image, and, when the change needs
  something done to deploy it, a separate **Before you ship** list that is
  always visible), then the final report's findings and the units serving each
  criterion. Without a brief it says "No brief was recorded for this review".
  The delivery entry waits for the brief while the manager's turn for
  that final review runs and appears when the brief is recorded or that turn
  ends without one. The brief is also its own entry in Conversation, so you can
  reply to the manager right under it; a workgroup's conversation
  shows each member's brief labelled with the member.
  Jev, the factory's decision maker, decides some of these entries before
  they reach you: when its confidence on a ratification, an amendment that
  changes the approved intent, an escalated question, an escalated contested
  unit or an escalated objection reaches `jev.decision_threshold` (0.9 by
  default), its pick is recorded as your decision, the flow continues as if you
  had chosen it, and the entry never appears. The trace labels such a decision
  "decided by Jev"; Activity labels a state change that way only when Jev
  departed from the default next state. Otherwise the entry reaches you with Jev's
  pick and confidence as its recommendation. Your own decisions (delivery
  approval, charter proposals and conflicts between charters, "no change
  needed" escalations, cancellation and your own objections) are decided the
  same way at `jev.owner_threshold` (0.9 by default). On a project that opted in
  to landing (`delivery = "jev"`), Jev instead picks how a clean delivery goes
  out, by landing it or by marking its draft pull request ready, when its
  confidence reaches `jev.decision_threshold`. Jev never writes text, so
  an option that needs words is offered only when the manager already
  wrote them. Without Jev's API key the service
  still runs and every entry reaches you; `osmia doctor` fails its Jev check.
  The Documents tab reads and edits the draft spec and plan before
  ratification, each save a new revision as with `osmia edit`, the dependency,
  and the debate actions; the Trace tab walks the workstream's record. The
  `…` menu pauses the workstream or jumps to its dependency, debate actions
  or abandonment. It also archives a delivered or abandoned workstream,
  abandons and archives one in progress. Archive keeps the title and a few
  other facts in the archived list, then permanently deletes the workstream's
  own trace, including full check output. It cannot be undone; see
  [the command line](cli.md). You do not have to archive a delivered
  workstream whose pull request has merged: the manager archives it
  when the merge is recorded, and the archived list shows “Archived by the
  manager”. The manager's conversation says so with the pull request
  link, and your own archive stays available for every other terminal
  workstream.
  A workgroup whose members are all archived stays in the Archived group while
  its shared conversation survives. Opening it shows that conversation,
  including those archive entries, read only: it has no message field, and the
  view says “This workgroup is unavailable.” only when the group or its shared
  conversation is gone.
- The settings menu opens new projects, projects with their charters and stored
  settings, the priority order, each role's profile with its provider's usage
  today, and the loaded configuration with any [disk drift](#disk-drift) of the
  top-level file and settings that need a restart. The settings button is
  marked while a reload has something to apply.

Images appear as inline thumbnails in workstream, shared workgroup and
exploratory session feeds. Select a thumbnail to open the full-size image in a
new tab, served by `GET /v1/images/{workstream}/{image}`. Workgroup images are
attributed to the member's repository. After that member is archived, its
shared image entry shows “image removed when <member> was archived” without
requesting the deleted image. New images appear over the event stream without
a reload. Opening a feed or receiving a new entry snaps to its end; refreshing
an existing entry keeps the scroll position.

Ask a project's manager to show a built page. The manager uses `inspect_code` on
the member's committed Dagger configuration and module source to choose a
Service call and HTTP port for each request.
The manager's `preview` tool asks the service to capture the feature-branch head,
or a named unit's recorded candidate, at one URL path. It supports `desktop`
and `phone` viewports and full-page captures. The service runs both the chosen
Dagger Service and pinned Chromium through Dagger, without a browser on the host
or a published host port. Previews share the check-slot pool; a waiting run is
labelled `preview` in the capacity view, and its timeout starts after admission.
An unavailable or failed preview gives the manager a limitation to explain.

Exploratory session agents can attach a PNG or JPEG from their current worktree
with `show_image(path)`, including a screenshot just written in the same turn.
Images must match their declared type and be at most 5 MiB. They are stored in
the shown workstream's or session's trace; shared conversations keep references.
Archiving a member deletes its images with its trace, and destroying a session
deletes its images. Pinned archives retain no image bytes. Images are never sent
to Hearsay or notification webhooks.

Which workstream is selected and what you have seen are kept in the browser,
so another browser has its own. The list's order comes from the service and
is the same in every browser.

From the page you can:

- Answer an escalation, accept its quick reply, or pick one of its options.
- Ratify a plan, sustain or overrule an objection, or ask for a redraft.
- Decide a contested unit, an amendment or a charter proposal.
- Accept the final review and mark each workstream's pull request ready for
  review with one click. The delivery card shows the final report's findings,
  the recorded check result, the manager's brief and the PR title, and a
  collapsed **What will be published** section with the description (the
  brief's **Before you ship** items included) and each commit message as plain,
  read-only text. Its one button says what approving does: **Mark ready for
  review**, or **Update pull request** when a delivered workstream is refreshed
  after its dependencies merged. When the final review has blocking findings
  the label starts with **Accept findings and**, because approving accepts them
  as they are. The pull request is already open as a draft; approving puts the
  description on it, marks it ready for review and delivers the workstream. It
  opens no pull request and pushes nothing. Jev decides the card first at
  `jev.owner_threshold`: a confident approval is recorded as Jev's, pins the
  same review and publishes the same text, and otherwise the card reaches you
  with Jev's pick as its recommendation. On a project that lands,
  **Approve and land** sits beside it (described below). While a
  merge-order dependency has not merged, approving is recorded and the pull
  request stays a draft until it has (see
  [Draft pull request and Cloud checks](#draft-pull-request-and-cloud-checks)).
  The page offers no editor. To change what is published, edit the pull
  request afterwards. The API and CLI still accept an edited description; the
  commit messages were fixed when the commits were pushed. A decision offered
  again after a refused marking previews, and publishes when you approve it
  again, the text of its earlier approval, including any text edited that way.
  Each member workstream needs its own approval; there is no group-wide one.
- Answer a **Checks missing** entry: keep waiting, or continue the final review
  without check results (see the section below).
- Opening a workgroup, workstream, design or exploratory conversation shows
  its newest entry, including direct links and returning to Conversation. New entries
  scroll the shown conversation to its end even while reading older history.
  Refreshes without new entries keep your scroll position; your composer draft
  and keyboard focus stay in place.
- Send a message in a workstream's conversation. Enter sends where there is a
  keyboard; Shift+Enter starts a new line.
- Pause or resume the factory, a project or a workstream, softly or hard.
- Set or clear a project's priority order and each role's profile.
- Register one repo per project, read and edit its charter (each save a
  new revision, as with `osmia edit charter`), remove eligible projects
  from active work and select projects when handing in new work.
- Open a project design chat, review readiness questions and collapsed
  assumptions, then start a workgroup from its brief.
- Request amend or cancel in the shared conversation and approve its single
  impact summary, choosing whether cancellation closes open PRs or leaves drafts.
- Abandon a workstream or permanently archive a finished one.
- Reload the configuration.

Ratification, contested-unit, amendment and parked-base cards offer a button
for each available decision below the note field, where the card takes a note.
The recommended option is the primary button and the others are secondary.
Click **Ratify** to approve the displayed revisions, or **Ask for a redraft**
with a note saying what should change. Each standing objection has its own
**Sustain** and **Overrule** buttons, which send the note with that objection.
While a decision is sending, the card blocks further decisions. Revisions,
commit and what each role asked sit in closed footnotes on the card. A delivery
card reads as a release note: the brief, the findings, the criteria and the
preview of what will be published, then the button that publishes it.

Submitting a feed action, such as a ruling on a contested unit or ratifying a
proposal, removes its card from the feed right away, before the service has
answered. The card stays off the feed through any refresh that still lists the
action, since the service may not have gotten to it yet, and comes back on
its own, actionable again, if the service is still listing it two minutes
after acknowledging the submission, so it can never disappear for good.
Submitting one card never hides or changes any other. If a submission fails,
the card comes back at once with the error shown and what you typed still in
it. A submission the backend cannot admit right now, because an operation it
needs is still in flight, shows distinctly from one the service rejects
outright: the former names the blocking operation and is
worth retrying as is, the latter needs the input or the decision changed.
Every form that submits an action, including new project, archive and the
feed's own action forms, clears back to its defaults once it succeeds; a
failed submission leaves it exactly as you left it, with the error shown.

An answer applies to the entry as the page showed it. If the packet, report or
entry changed since, the answer is refused rather than applied to something
you did not read, and the page shows the current version. The reload control
is lit while a reload has something to apply.

When the connection drops, the page shows that it is reconnecting and retries
with a growing delay up to 10 seconds, immediately when the browser comes back
online or the page becomes visible again.

### Draft pull request and Cloud checks

When every unit of a workstream has merged, the service rebases the feature
branch onto upstream one last time, signs the commits with your Git identity,
pushes the branch to your repository or fork and opens the pull request against
the upstream base as a **draft**. You approve nothing for this, and the
workstream stays `assembled`. The draft carries the drafted title and
description without the brief's **Before you ship** items, which do not exist
yet. `GITHUB_TOKEN` must be set in the service's environment: it opens the pull
request and reads the commit statuses below. Without it the final review waits at publication: nothing is pushed or opened, the workstream stays `assembled`, no final read starts, and the status wait and a manager notice name the missing `GITHUB_TOKEN`. Restart `osmia serve` with the token and the review pushes, opens the draft and watches the checks as usual.

Every later commit of the workstream goes to the same pull request, draft or
ready, with no approval: the commit of a revision for blocking findings or
failed checks, and the commit of a drift rebase. Each push starts a new check
cycle. Nothing is pushed to a merged or closed pull request; the final review
fails with that reason and the manager is told.

The service runs no final check of its own. Dagger Cloud runs the project's
checks on the pull request, and the service watches the combined commit
statuses of the pushed head commit in the upstream repository:

- After each push it reads nothing for 2 minutes. It then reads the statuses at
  the `pull_request_poll` interval (default 10 minutes).
- `load` is a status of its own, and a failed `load` is a failed result. The
  result comes from the commit statuses alone; a status's link is a Cloud page
  link that the service never fetches. The **Run Dagger Checks** status is the
  run: absent or pending means pending, and `success`, `failure` or `error`
  means complete. The per-check statuses are every other context but `load`;
  they give the counts of total, passed (`success`) and failed (`failure` or
  `error`) checks, and a check in any other state has no result. On a failure
  the failed checks' names and their `dagger trace` ids come from the failing
  per-check statuses of the same read.
- A completed run fails when the run or any check failed. It passes only when
  `load` and the run succeeded and every check, of at least one, succeeded. A
  run that reports no checks, or whose checks have no result, is
  never a pass: it counts as an incomplete run, as does a run still pending
  `checks_timeout` after the push. The final review then waits with a doubling
  delay, up to an hour, and after three incomplete runs in a row it shows in
  your inbox with the last failure. It takes no answer and closes once a run
  completes.
- On a failure the service asks Dagger Cloud once to rerun the failed checks:
  `dagger cloud checks rerun --failed --pr <N>`, run from the workstream's
  checkout with the API token the `[dagger] cloud_api_token_env` setting names.
  For a project without a fork, `--org` names the `[dagger] organization`
  setting, which an organization token needs; a project with a fork reruns
  without it, so an organization token can rerun only the checks of projects
  without one. The `dagger` CLI must be on the service's search path and the
  variable must be set in its environment; without them the rerun cannot be
  made and the final review keeps waiting and says so. When Dagger Cloud
  refuses the request, for example because the token is a compute token rather
  than an API token, the run is recorded as incomplete with the refusal, and
  the request is made again after the run's wait. The rerun runs on the same commit, so the
  original failure keeps showing; it is never taken as the rerun's result. Only
  a **Run Dagger Checks** status posted after the request settles it, and when
  none completes within `checks_timeout` of the request the run is incomplete. A
  check that failed and then passed on the rerun is recorded as flaky and
  counts as a pass; one that fails again stays failed. At most one rerun is made
  for a push that Dagger Cloud accepted.
- The manager and the final reader can read why a check failed with the
  `read_cloud_trace` action, which no other role holds. It takes the trace ID a
  failed check's `dagger trace <id>` command names and, optionally, that check's
  name, and returns the output `dagger trace <id>` shows: for the whole trace, or
  for the one check when `check` is given. The service runs the `dagger` CLI
  itself, with the Dagger Cloud API token `cloud_api_token_env` names, which only the
  command's environment holds, never a role. The trace ID must start with a
  letter or digit and hold only letters, digits, `_` and `-`, up to 64
  characters, and a check name is up to 256 bytes without control characters;
  anything else is refused before a command runs, and neither value can become a
  flag or an extra argument. The output is scrubbed of the service's secrets and
  of secret-shaped values, and kept to its last 64 KiB: the result then says
  `truncated` and the full `size`. Each fetch is recorded as the workstream
  document `traces/<trace ID>-all.json` (the whole trace) or
  `traces/<trace ID>-check-<digest>.json` (one check), which every role reads
  with `factory_context`; it names the trace ID, the check or that the whole
  trace is covered, the fetch time, the truncation and the output, and the
  result carries its path and a `trace#<record>` citation. A request for the
  same trace ID and the same check, or the same whole trace, returns that
  record without fetching again, also after a restart; a record for one check
  never answers a request for another check or for the whole trace. A fetch
  that fails still returns a result, with `fetched` false and a `reason`:
  `no_token`, `token_rejected`, `unknown_trace` (also a trace the token's
  organization cannot see), `timeout`, `cli_unavailable` or `failed` (a cause
  the CLI's exit status and output do not tell, with a bounded, scrubbed
  excerpt). The turn continues, and the action records nothing for a failure.
- When the service records a failed result (a failed run or a failed `load`), it
  fetches the trace output itself, so no role has to ask for it. For each failed
  check whose status names a trace ID it runs the same fetch narrowed to that
  check and records the output as the same `traces/<trace ID>-check-<digest>.json`
  document the action writes. Failed checks that share a trace ID each get their
  own record, with their own output; a failed check that names no trace ID has
  none, and a passed or incomplete result fetches nothing. A fetch that fails
  or runs past its two-minute timeout is recorded with its reason as
  `traces/<trace ID>-check-<digest>-failed.json` (the reasons are the action's)
  and goes no further: it never fails or holds the review beyond that timeout,
  and the recorded result, its outcome and the one rerun stay as they were. Each
  trace ID and check is fetched at most once, whether it left an output or a
  failure record, across retries and restarts of the review's operation. If the
  service stopped after recording the result and before some or all of its
  traces, the next attempt fetches only the pairs that have neither record,
  before the final reader's view is built. An action call for a trace ID and
  check that has an output record returns it without fetching, and a call for
  the whole trace fetches and records it as a separate document. The final
  reader's view holds each record, or its failure, beside the result as
  `final/checks-<k>-traces/<record>.json`, and the manager reads them as
  workstream documents with `factory_context`.
- Everything is recorded, so a restart resumes where the watch was: the wait is
  measured from the recorded push, and no push, rerun or notice is repeated.

The committee's final read starts only on a completed result for the exact
commit that was pushed, and its prompt carries the outcome, the counts, the
failed checks with their trace ids and the flaky checks. The manager
triages blocking findings: the ones that need code go into one plan
revision, whose commit is pushed to the open pull request and starts a new
cycle, and it records the delivery brief for the review.

**Load never ran.** When the first read after the 2 minutes finds no `load`
status, the manager gets one notice for that push, and the watch goes on.
The manager can poll the statuses at once or ask Dagger Cloud to rerun every check
of the pull request (`dagger cloud checks rerun --all --pr <N>`, with the same
`--org` rule), and it can
bring you a **Checks missing** entry with two answers: keep waiting, or continue
the final review without check results. This is also the way for a project that
has no Cloud Checks. Only your answer continues without results, and it applies
to that push alone: the final read of that commit is told that no check results
exist and that you chose to continue. A later push closes the entry, an answer
to it is refused as stale, and the later push waits for its own results. Answer
with `osmia checks <workstream-id> keep-waiting|continue`, through the API or on
the page.

**Mark ready for review.** The delivery card appears once the manager
has recorded the brief for the final review, or its turn ended without one. It
is pinned to that review, its commit and its description, so an approval made
before a later push replaced the commit is refused as stale. Approving adds the
brief's **Before you ship** items to the draft's description, marks the pull
request ready for review and moves the workstream to `delivered`. If you mark
the draft ready on GitHub yourself, the next `pull_request_poll` notices it and
records the workstream delivered by you. If a merge-order dependency has not
merged, the approval is recorded and the pull request stays a draft until it
has; you approve again once the dependency update has been reviewed.

**Approve and land.** On a project whose
[`delivery`](configuration.md#project-settings) is `jev`, the delivery card also
offers **Approve and land** beside **Mark ready for review** (**Accept findings
and land** when the final review has blocking findings). It is pinned to the
same review, commit and description, and works whether or not Jev is configured.
Instead of marking the pull request ready, the service fast-forwards the base
branch to the signed commit of the current push, once checks passed on that
commit. The feature branch stays, no merge commit is made and no pull request is
merged. It is refused for the same reasons as **Mark ready for review**,
including a hard-block or merge-order dependency that has not merged, and when
checks did not pass on the pushed commit; nothing is pushed then. After you
approve, the card does not come back for what happens next: the landing waits
while the router holds it, a push the upstream refuses (branch protection, for
example) marks the draft ready for review instead and delivers the workstream
with a notice saying why it did not land, and a push whose outcome is unknown is
settled against the fetched base branch. If the base branch moved, the
workstream is rebased and checked again, and its card comes back for the new
commit. A project that delivers by pull request has no such button. When Jev
recommends a route, the card shows it and makes that button the primary one.

Osmia has not verified that Cloud Checks run on draft pull requests, or that
statuses land on the upstream head commit of a pull request opened from a
fork. When they do not, the project has no statuses to read, and it takes the
load-never-ran path above.

## Dictation

Each conversation composer (workstream, workgroup, exploratory session and
design session) offers a microphone immediately before Send when
[`[transcribe]`](configuration.md#optional-whisper-transcription) names a
Whisper server and the browser can record audio, which browsers allow only on
an HTTPS or localhost page. Otherwise the microphone is hidden. On a plain HTTP
tailnet page, the composer offers a link to HTTPS when it is available, keeping
the selected conversation. The Settings menu shows the tailnet HTTPS address or
the reason it is unavailable.

Tap the microphone and allow microphone access to start recording; the button
shows it is recording. Tap it again to stop. The composer shows that
transcription is in progress until the Osmia service answers, and then the
transcribed text goes into the message box. An empty box receives the text as
is. A box that already holds text, typed or from an earlier recording, keeps all
of it and gets the transcription added at its end after a space, wherever the
cursor or selection is. Edit the text, then press Send or Enter. Recording and
transcription never send a message on their own.

A refused microphone, an empty recording, transcription not being configured
and a failed transcription each show a message beside the composer, leave the
draft as it was and put the microphone back to idle. A recording belongs to the
composer and conversation where it started: switching conversation or sending
stops it, and a transcription that finishes afterwards is discarded.

Audio goes from the browser to the Osmia service and on to the configured
Whisper server, and nowhere else. The service does not store it and does not
write it, or the transcribed text, to the trace, the log or an event.

## Sessions

A session is a lighter-weight workstream for exploratory work: a direct chat
with one agent on its own copy of a registered project's code, without the
rest of the factory around it. There is no shed, no spec, no plan, no units,
no reviewer and no committee, and no manager speaks for it; opening,
listing and reading a session appear alongside your other workstreams, but a
session is never scheduled for the shed, a mason, a reviewer, a check run
before review, a dependency refresh or delivery.

You open a session in a registered project with `osmia session open
<project> --profile <name> [--title ...]` or the matching API call; see the
[command line](cli.md) for the exact form. The profile is one the service
already runs mason turns on for that project, and an unknown project or an
unknown or missing profile is refused. The session starts a worktree of its
own at the project's default branch head, on a branch and profile that stay
fixed for its whole life: nothing changes a session's profile once it is
open, and working on another one means opening another session.

The agent's own chat happens only through the web page or the API, never the
command line. Its context carries over between messages the way a direct
Claude or Codex session's does: the first message starts the agent's own
model session, and every later one resumes it rather than replaying
everything said before, so the service only has to add what changed since
the agent's last turn, such as a commit you made or a check you ran. If
the runtime ever reports that model session unresumable, the next message
starts a fresh one seeded with the conversation's recent history instead,
and the chat says plainly that its context was rebuilt. Only one of the
agent's turns runs at a time; a message sent while one is already running
is refused as busy, and you can stop a running turn, which keeps whatever
changes it already made and lets the next message pick up from there.

Because the agent itself cannot touch version control or hold delivery
credentials, review your session's work and move it along yourself:

- **Changes** shows the worktree's uncommitted edits against the session's
  head, and the commits already made against its starting commit.
- **Commit** `osmia session commit <session> "message"` stages every
  current change onto the session's branch under your message. It is
  refused while the agent is mid-turn, on an empty message, when there is
  nothing to commit, or once you have ended the session.
- **Check** `osmia session check <session>` checks the session's latest
  commit. It runs the same smart selection of checks a unit's own check run
  uses for the files that changed since the session's starting commit; when
  Jev's API key is not set or Jev does not select, it runs the full
  `dagger check` the service runs before each unit's review. Either way it tells you whether the
  run was smart or full, its status and exit code, and keeps its output.
  Only one check runs at a time.
- **Push** `osmia session push <session>` sends the session's branch to the
  project's remote under its own branch name, never the default branch,
  never forced and never opening a pull request on its own. A push is
  refused if the remote branch has moved on somewhere the session's own
  history does not reach.
- **End** `osmia session end <session>` is refused while the agent is
  mid-turn. Once ended, the session refuses further messages, commits,
  checks and pushes; its worktree and the agent's stored context are
  released, while its branch, its commits, its chat and its trace all stay
  readable, and it is listed as ended.

### Destroying sessions

`osmia session destroy <session-id> [--json]` permanently removes an exploratory
session, whether open or ended; you do not need to end it first.
`osmia design destroy <design-id> [--json]` removes a design session whose
marker is still `open`, before you start a workgroup from its brief.

Destroy removes the session's dedicated trace, including its conversation,
thread, documents and check records, any worktree, and stored model-session
and turn state under the Osmia root. For an exploratory session it also deletes
the local `osmia/session/<id>` branch, including unpushed commits. For a design
session it also removes its one-workstream workgroup from the project's
`workgroups.json`. The session disappears from lists, status and the sidebar;
reading it by ID reports not found.

This cannot be undone. Destroy keeps no archive record, retained title or
tombstone. Pushed branches stay on the remote: destroy never pushes, deletes
remote branches or changes pull requests or issues. If interrupted, removal
finishes automatically after the service restarts; the session stays hidden
while removal is pending.

Destroy is refused without changing anything while a turn is running or being
started, while a session commit, check, push or end is still in progress
(including the external check and push), or while a design's workgroup start
is in progress. A design that has already started a workgroup cannot be
destroyed. Ordinary workstreams and workgroups are
also refused; their existing abandon/archive controls still apply. Wait for
busy work to finish before retrying. An unknown or already destroyed ID reports
not found. The CLI prints the service's refusal message and exits non-zero.

## Sandbox memory

Every turn of a role with `sandbox = "sbx"` runs in its own Docker Sandbox
virtual machine, and the mason, reviewer and committee pools can hold several at
once. Before `osmia serve`, `osmia doctor` estimates the memory they could hold
at once, from each pool's capacity and each role's `memory` (or `sbx`'s default,
half the host's memory between 512 MiB and 32 GiB, when it is unset), with the
architect counted once. It warns, without failing, when the
estimate exceeds the host's memory. Set `cpus` and `memory` in
`[roles.<role>]` to bring it down; the keys, a starting point for a 16 GB host
and what to do when a mason runs out of memory are in
[Sandbox size](configuration.md#sandbox-size). Osmia sets no `cpus` or `memory`
of its own.

## The sbx template

Roles with `sandbox = "sbx"` run from the `osmia:latest` template, which
`osmia sandbox build` builds and saves and `scripts/build-sandbox.sh` builds the
same way by hand. Both run offline, as the user that runs Osmia, and neither
disturbs sandboxes already running from an earlier template: a build creates,
stops and removes only its own temporary sandbox. A deployment can run
`osmia sandbox build` on each deploy and use `osmia sandbox check` as the health
check: it exits zero only while the saved template's Claude Code is 2.1.321 or
later, the first release that runs Fable 5.2, and judges the template saved at
that moment, so a rebuild that failed and left a healthy template in place does
not fail it. See [the template](configuration.md#docker-sandboxes-sbx) and
[the commands](cli.md#commands-and-flags).

## Projects and their settings

The active projects, in order, and every active project's settings live in
Osmia's own store under the root, in `<root>/project-store/`, not in a file you
edit. [The store](configuration.md#the-project-registry-and-settings-store)
changes through the web page's project controls, `osmia project add`, `create`
and `remove`, the Settings API and the offline `osmia project settings` repair.
**The service never writes the top-level `config.toml`**: it reads that file
only, so the file can be read-only, owned by a deployment tool or kept in a
dotfiles repository, and it stays byte for byte as you left it through startup,
doctor, registration, removal, settings saves and reload.

### When a project's stored settings do not load

If the environment changes so that a project's stored settings no longer load,
for example its `clone` becomes a regular file, `osmia serve` refuses to start
and `osmia doctor` fails. The error names the project, the setting and the
reason, and ends with how to correct it:

```text
project p_0123456789abcdef0123456789abcdef settings: clone: must be a directory; correct it with osmia project settings p_0123456789abcdef0123456789abcdef set clone=VALUE while the service is stopped
```

With the service stopped, run `osmia project settings <project-id> show` to read
the stored settings, then `osmia project settings <project-id> set
clone=~/src/widgets`. The command applies a settings save's validation and
records the result as a new revision; it changes neither the registry nor the
top-level file. While a service runs, the command
refuses and writes nothing: use the Settings page or `PUT
/v1/projects/config/<project-id>`. See [the command](cli.md#command-line).

## Reload

`osmia reload` (or the page's reload control) reads the top-level
`config.toml` and validates it. If it fails, nothing changes: the loaded
configuration stays in force and the error names the file, the field and why.
`osmia config` shows that failure until a reload succeeds.

When the file passes, the new configuration replaces the loaded one in one
step. Profiles, role bindings and sandboxes, capacity, budgets, shed and mason
limits and the webhook apply to what the service decides next, together with
each active project's effective settings: those the project already runs with,
plus the top-level settings it inherits, such as `capacity.per_workstream` when a
project leaves it out. A turn already running finishes on the configuration it
started with, so a changed `cpus` or `memory` of an `sbx` role applies to
sandboxes created afterwards.

A reload never adds or removes a project and never adopts a stored revision of a
project's settings. A save that returned `saved_not_applied` therefore stays
pending across a reload: the project keeps running on its previous settings and
the saved revision is still shown as **Not yet applied**. The project's next
successful save, which builds on the pending revision because its pin names it,
or a restart, puts it into effect. Project settings change only through the
Settings page, the API, the offline repair command and the load of the stored
revisions at startup.

The root, `listen.socket`, `listen.web`, `listen.tailnet`,
`listen.tailnet_https` and the `[telemetry]` table keep their loaded values until the service restarts; the reload lists the ones the file changes
as requiring a restart.

Pauses, priorities and profile overrides are runtime state, not
configuration, and a reload leaves them as they were. An override naming a
profile the new configuration lacks stops applying, with a diagnostic, and
applies again once a reload brings the profile back.

### Disk drift

`osmia config` and the page compare the top-level configuration file on disk
with the loaded configuration, so you can see whether a reload has something to
apply without applying it. The file is `unchanged`, `changed` when a setting it
holds differs from the loaded one, or `invalid` when it cannot be read or does
not validate, with the reason. A comment or formatting change leaves it
`unchanged`. Drift covers the top-level file only: a stored revision that is
pending is never drift.

## Notifications

With `notify.webhook` set, the service posts every new inbox entry to the
webhook once, as plain text you can act on without the page open:

```text
Osmia needs your decision.
Project: <project-id>
Workstream: <workstream-id>
Kind: <escalation, ratification, contested, amendment, delivery or publication>
Question: <the entry's question on one line>
Recommendation: <the entry's recommendation on one line, when it has one>
Open: http://<tailnet-name>/
```

A failing publication opens with `Osmia cannot publish a pull request.`
instead, since it takes no decision.

The webhook also receives one post when the daily budget pauses dispatch:

```text
Osmia paused dispatch: the daily budget is reached.
Project: <project-id>
Spend: USD <known spend>[ or more]
Limit: USD <budget.per_day>
Clears: <next local midnight, RFC 3339>
Open: http://<tailnet-name>/
```

The webhook also receives one post when the service lands a workstream on the
base branch of a project whose `delivery` is `jev`:

```text
Osmia landed a workstream on its base branch.
Project: <project-id>
Workstream: <workstream-id>
Landed commit: <the signed commit now on the base branch>
Base branch: <branch> of <upstream repository>
Decided by: <owner or jev>
Open: http://<tailnet-name>/
```

A landing is posted once, including across restarts and when a restart
completed the landing. It is not an inbox entry, so it asks for no decision.

The `Open` line appears only with `listen.tailnet` set. When tailnet HTTPS is
up it uses the full `https://<host>.<tailnet>.ts.net/` address; otherwise it uses
the HTTP address shown above. Any `2xx` response
counts as delivered. `or more` follows the spend while some attempts have
unknown cost. A per-unit budget crossing files an amendment request, which is
an inbox entry and is posted as one. A provider usage-limit pause is not
posted.

Each entry or pause is posted once, including across restarts. A new revision
of a packet or final report, or a unit contested again, counts as a new entry.
Entries already open when notifications are turned on are not posted, and an
entry decided before its post is sent is dropped. A failed post is retried
with a growing delay and given up after 5 attempts. A reload applies a set,
changed or removed webhook.

While a notification problem stands, `osmia status` and `osmia config` show a
`notify` diagnostic describing it. They never show the webhook's URL.

## Error reporter

With `[error_reports]` enabled ([configuration](configuration.md#error-reporter)),
the service files a GitHub issue when it hits an error that points to a bug or
a broken integration in Osmia itself. The reporter only files issues. It starts
no workstream, hands nothing in and triggers no other factory work; you decide
which issues to [hand in](#handing-a-filed-issue-in). It is off by default.

### What is filed

Each error source can be switched off with `sources`:

- `api`: the service's own HTTP API answering a 5xx status. The report names
  the endpoint's route template, never the concrete path.
- `operation`: an `operation failed` record of the [factory action
  log](#factory-action-log), such as a failed draft, sealing, check run,
  landing or publication.
- `github`: a failed GitHub REST request, meaning a [GitHub activity
  record](#github-activity-log) at `ERROR` that carries an HTTP method and path
  (an error status, an unexpected status or no response).

These are never filed:

- Git remote operations (resolving a remote, fetching, looking up a remote
  branch, pushing). They carry no method and path, so they are not REST
  requests; they are still recorded in the GitHub activity log as usual.
- Model-provider errors during agent turns, such as overload, 5xx, timeouts and
  rate limits, and failures reaching Jev.
- Failures of the reporter's own GitHub calls. Its records carry
  `"error_reporter":true`, so a failing reporter never reports itself.
- Errors from before the reporter was enabled or while it was disabled.
  Turning it off drops whatever it had queued.

The reporter reads the same error records as the [service log](#service-log),
whether that goes to the journal or to a file. Capturing a record never blocks
or slows the request or operation that produced it: records wait in a bounded
queue, and when it is full the oldest is dropped and counted. The count appears
in the next issue or comment filed.

### What a report holds

The repository an issue is filed in may be public, and an issue is published at
once. A report is built only from these fields:

- the source, the action or endpoint template, the HTTP status and the error
  code;
- the scrubbed error message;
- the Osmia version and commit;
- the first and last time seen, the occurrence count and the counts of events
  skipped by a cap or lost from the queue;
- the fingerprint;
- the project, workstream and unit, as Osmia IDs only;
- for a new issue that replaces a closed one, a link to the closed issue in the
  same repository.

It never holds prompts, transcripts, issue or pull request titles or bodies,
check output, diffs, configuration values or the free-form attributes of the
log record.

The message, and any other free text, is scrubbed before it leaves the process:

| Removed | Replaced by |
| --- | --- |
| Known secrets, GitHub tokens (`ghp_`, `gho_`, `github_pat_`), `sk-` API keys, bearer and authorization header values | `[redacted]` |
| An `owner/name` repository other than the target | `<repo>` |
| A GitHub REST path | its route template, such as `/repos/{owner}/{repo}/pulls/{n}` |
| An absolute filesystem path, including the root, home, views and threads directories | `<path>` |
| A branch name or git ref | `<ref>` |
| A commit SHA, except the Osmia build commit | `<sha>` |
| A host, IP address, tailnet name or hostname; a URL keeps its scheme and host only for `github.com` and `api.github.com` | `<host>` |
| An email address | `<email>` |

Scrubbing fails closed. If scrubbing or rendering fails or panics, if a field
is not an opaque Osmia ID or an HTTP status, or if the scrubbed text still looks
like a credential, nothing is filed for that error and a
[diagnostic](#reporter-diagnostics) shows the reason.

### Grouping, comments and caps

Errors with the same fingerprint share one issue. The fingerprint is built from
the source, the action or endpoint template, the status or error code and the
scrubbed message, with IDs, hashes, numbers and timestamps normalised, so
occurrences that differ only in those are one error.

Grouping is per target repository: a saved issue is identified by its
repository and number together. A repeat opens no new issue while the saved one
is open. It updates the saved count and last-seen time, and adds at most one
`Still occurring` comment per issue per UTC day, carrying the count and the
last-seen time.

Every recurrence checks whether the saved issue is still open, whether or not a
comment is due that day. When it was closed, a new issue is opened that links
the closed one, even when its daily comment was already posted or the comment
cap is spent. The closed issue is never reopened. The service spaces out its
reads of an issue's state; a recurrence that could not be checked yet is kept
and checked as soon as a read is allowed, so the new issue does not wait for
another occurrence.

The caps are `max_issues_per_hour` and `max_issues_per_day` for new issues,
counted over rolling windows, and `max_comments_per_day` for comments, counted
per UTC day. An event over a cap is counted, not filed, and the count appears in
the next issue or comment that is filed. A new issue replacing a closed one
counts against the issue caps only.

### Uncertain writes

A write to GitHub can succeed without the service learning it did: the response
can be lost, or the service can stop after GitHub accepted the write but before
the result was saved. Before every issue creation or comment the reporter saves
its intent in `<root>/error-reports.json`, written atomically, and clears it
once the result is saved.

An intent still unresolved, because the outcome was uncertain (no response, a
timeout, a 5xx) or because the service stopped, is reconciled before any
retry: the reporter looks in the intent's repository for the issue or comment
carrying its marker, a line holding the fingerprint (and, for a comment, its
day), and adopts it when found. It writes again only when none exists. The
lookup does not depend on labels: it can try the labels saved with the intent
first, but it concludes that no issue exists only after listing every issue in
the repository updated since the intent was recorded, with no label filter. A
change of `labels` by reload, or labels removed from the issue on GitHub, cannot
cause a duplicate. Comments are found through the issue's own comments.

A failed filing, a reconciliation read included, is retried with a growing
delay and given up after 5 attempts.

### Changing the repository

`repository` can change on reload. Saved issues and unresolved intents stay
tied to the repository they were made in:

- New reports, and events that were queued but not yet decided, go to the new
  repository.
- The service never reads, comments on or links an issue in one repository
  using a number saved for another. A fingerprint with an issue in the old
  repository is a new error in the new one.
- An unresolved intent for the old repository makes no further write while it
  is not the target. If you switch back, it is reconciled first, and the
  fingerprint groups again with its original issue, so switching back opens no
  duplicate.

### The token the reporter needs

The reporter uses the `GITHUB_TOKEN` in the service's environment. For the
target repository the token must be able to create issues and comments and to
read issues and comments (they are read to check an issue's state and to
reconcile). A fine-grained token needs **Issues: Read and write** on the
repository; a classic token needs `public_repo` for a public repository, or
`repo` for a private one. Without `GITHUB_TOKEN`, or when the token lacks the
permission, nothing is filed and a [diagnostic](#reporter-diagnostics) says so.

### Reporter diagnostics

While filing is failing, `osmia status` and `osmia config` show a diagnostic
for the error reporter, for example a missing or under-permissioned token, a
repository that cannot be reached, a scrub or render failure, or a filing the
reporter gave up on. It is cleared after a later successful filing. It never
shows the token or the text of a report.

Every GitHub call the reporter makes appears in the [GitHub activity
log](#github-activity-log): creating an issue is `issues.create` and
commenting is `issues.comment`, both with `write` access, and the reads it makes
are logged with `read` access. Each record carries `"error_reporter":true`.

### Handing a filed issue in

A filed issue is an ordinary GitHub issue. To have it fixed, hand its URL in
with the existing issue hand-in:

```sh
osmia handin <project-id> https://github.com/OWNER/REPO/issues/NUMBER
```

The service fetches the issue with `GITHUB_TOKEN` and the rest is an ordinary
[hand-in](cli.md#commands-and-flags) that you ratify. The reporter itself never does
this.

## Service log

While `osmia serve` runs, foreground, detached or under a supervisor, everything it writes to its
standard output and standard error is a structured log record: one JSON
object per line, with a `time`, a `level` and a `msg`, and the record's
details as named fields rather than only in the message text. In detached
mode that output goes to `<root>/service.log`, so that file is JSON lines
too. This covers the service's own messages, embedded Tailscale's (including
the tailnet login URL, as the `login_url` field of a record whose `msg` is
`tailnet message`, and its progress issuing the HTTPS certificate) and any
subprocess output that reaches the service's own output.

A failure of the service process, at startup or after it started, is one
`"level":"ERROR"` record on that same stream, with the same credential
redaction and guidance `osmia doctor` points to, and the same exit
code. The `osmia serve --detach` launcher is not the service process: its own
"ready" line and, when the detached service does not become ready, its own
failure message stay human-readable text on the terminal that started it,
never log records.

Filter the stream with any JSON-lines tool, for example `jq`:

```sh
osmia serve 2>&1 | jq -c 'select(.level == "ERROR")'
```

### Running under a supervisor

Osmia ships no systemd unit. The lab deploys Osmia from the Apiary repository.
A supervisor such as systemd that you configure yourself needs to provide:

- The service runs as the login user, in the foreground. Do not use
  `osmia serve --detach` under a supervisor; the log goes to the supervisor's
  journal and `<root>/service.log` is not written.
- The user has the agent CLI logins and the project clones, and Docker access
  for the managed Dagger engine. The default root is under
  `~/.local/share/osmia`; add `--root PATH` for a self-contained root.
- Its `PATH` finds the agent CLI (`claude`, `codex` or `opencode`), `dagger`,
  `jj` and `docker`. Supervisors often start services with a minimal `PATH`.
- Secrets such as `GITHUB_TOKEN`, `TS_AUTHKEY` for the first tailnet login and
  the Dagger Cloud token variables that
  [`dagger.cloud_compute_token_env` and `dagger.cloud_api_token_env`](configuration.md#dagger-engine)
  name come from its environment, never a committed file.
- On SIGTERM the service drains and exits, so allow the supervisor's stop
  timeout about 90 seconds before it kills what remains. The managed Dagger
  engine is a Docker container outside the service, so it keeps running.

`osmia reload` applies configuration changes without a restart
([reload](#reload)). Under systemd, read the JSON-lines records with
`journalctl -o cat`, which prints them as written.

### GitHub activity log

Every GitHub touch point the service makes produces one record once it
completes, whether it succeeds or fails: a GitHub REST API request (finding,
opening or updating a pull request; fetching a handed-in issue; the commit
and content requests of the `read_remote_file` tool) or a git remote
operation against a project's upstream or fork (resolving the remote,
fetching, looking up a remote branch, pushing). Every such record carries
`"activity":"github"`, the one field value that marks it as GitHub activity;
no other kind of record carries it. Filter on it to see every GitHub touch
point and nothing else:

```sh
osmia serve 2>&1 | jq -c 'select(.activity == "github")'
```

Each GitHub activity record also carries:

- `action`: what was done, such as `pulls.find`, `issues.fetch`,
  `issues.create`, `issues.comment` or `workspace.push`. The last two are the
  [error reporter](#error-reporter)'s writes, and its records also carry
  `"error_reporter":true`.
- `access`: `read` or `write`.
- `repository`, for a REST request, or `remote` and `branch`, for a git
  remote operation.
- `method` and `path`, for a REST request.
- `status`, the REST response status, or `no_response` when none arrived.
- `commits`, for a git remote operation that involved any, such as the pushed
  commit and the expected remote commit.
- `outcome` and `duration`.
- `error`, when the touch point failed; redacted of credentials, never the
  text of an issue, pull request, remote file or commit message.
- `project`, and `workstream` and `unit` when there are any, naming what the
  request was made for, when the service knows them.

A failed request, including an unexpected status, a transport failure or a
rejected push, logs at `ERROR`; a successful one logs at `INFO`.

### Factory action log

Beside the GitHub activity log, the service logs its own internal actions,
each carrying `project`, and `workstream` and `unit` when there are any:

- `service started` (`version`, `commit`, `root`, `listeners`) and
  `service stopped` (`reason`).
- `project started`, `project draining` and `project stopped` (`reason`).
- `reload succeeded` (`digest`, `restart_required`) and
  `reload failed` (`error`).
- `api request handled` (`listener`, `method`, `path`, `status`,
  `duration`), with no request or response body.
- `operation started`, then `operation finished` (`outcome`, `duration`) or
  `operation failed` (`error`, `duration`): the start and outcome of an
  operation the service runs, such as a draft, a debate round, sealing,
  building, checks, landing, rebasing, publication or cleanup, named by its
  `action` and `boundary`.
- `agent turn dispatched`, then `agent turn finished` (`outcome`,
  `duration`): a queued turn handed to an agent, named by its `role`,
  `profile` and `unit`, with no prompt or transcript.
- `pause set` (`scope`, `mode`, `reason`) and `pause cleared` (`scope`).
- `tailnet joined`, a join failure and `tailnet listener stopped; rejoining`:
  the tailnet's own state changes, as distinct from the `tailnet message`
  records embedded Tailscale's own logging produces.
- `notification post attempt succeeded` (`kind`, `duration`) and
  `notification post attempt failed` (`kind`, `attempts`, `gave_up`,
  `duration`, `error`): never the webhook URL.
- `reconciliation pass hook failed` (`hook`, `error`): a schedule hook that
  stopped a reconciliation pass.

A failed or error-level outcome logs at `ERROR` or `WARN`, higher than the
matching routine record's `INFO`.

## API reference

[`openapi.json`](openapi.json) is an OpenAPI 3.1 description of every endpoint
under `/v1`, with its path parameters, request body, response and error shape.
Open it in any OpenAPI viewer, such as Swagger UI, Redoc or Scalar, or generate
a client from it. The command line's `--json` output is built from these
responses; see the [command line](cli.md) for each command's shape.

`GET /v1/climb/{workstream}/attempts` returns a `hill-climb` workstream's
attempt log: every recorded attempt in order, as stored at
`climb/attempts/<n>.json`. `GET /v1/climb/{workstream}/progress` returns what
the climb panel draws: the goal and metric, baseline, best, target and noise
band, the budget meters, the attempt in flight, one point per attempt for the
chart, and the one-line `summary` and `spark` points that `GET /v1/status` also
carries as `progress` on a `hill-climb` workstream (with `work_kind` set to
`hill-climb`). Both refuse a workstream of another kind. The event stream
carries `climb.attempt-started`, `climb.phase`, `climb.attempt-recorded`,
`climb.kept`, `climb.plateau` and `climb.stop`; each names the workstream and
asks a client to read the climb again.

`GET /v1/workgroups/{id}/feed` returns the shared manager conversation,
statuses and actions in `entries`, and one current summary per member in
`members`. Each summary includes `workstream`, `repo`, `state`,
`display_state`, unit counts by state in `units`, `wait`, `pr_link`,
`running`, `archived` and, for an archived member, `archived_by` (`owner` or
`manager`). Archived cards use pinned archive facts; their
unit counts are empty. Entries about one member include its `workstream`
and `repo`. `POST /v1/workgroups/{id}/conversation` accepts `{"text":"..."}`
and acknowledges the message after it is durable, without a member-address
note. These endpoints support both single-member and multi-member groups.
Reading the feed needs no live member: once every member is archived it still
returns the retained shared conversation, including each automatic-archive
entry, for as long as the shared thread survives, while sending to the group is
refused because no live member remains to supply context. Authority locks and
membership or retirement holds return an error.

For a member of a multi-member workgroup, `GET /v1/feed/{workstream}`
contains only member activity: transitions, worker sessions, checks and final
reviews. Shared manager conversation, statuses, actions and manager sessions
belong to the workgroup feed. Single-member feeds also contain those manager
entries. `GET` and `POST /v1/conversation/{workstream}` keep the member's
conversation address and member note for CLI and API clients.

Project views include the project's single repo in the `repos` API field;
member status includes workgroup membership.
Workstream status separates the stored workflow `state` from `display_state`
and its named `wait`;
publication state `delivered` alone does not establish merge. Runtime archive
records expose `resolution_evidence` (`merged`, `cancelled` or `unresolved`)
and `resolved`, pinned from history before cleanup. Only merge or cancel
evidence resolves an archived member; a missing pin keeps the workgroup and
workgroup spec active with a visible diagnostic. An archive record also names
its actor, `manager` when the manager archived the workstream
because its pull request merged and nothing for the owner's archive; the
status, archive and member-summary responses expose it as `archived_by`. See
[resolution and retention](configuration.md#resolution-retention-and-shared-lifecycle).

Every failure returns `{"error": {"code": ..., "message": ...}}`. `GET
/v1/events` is a `text/event-stream`: each frame names the event's kind and
carries the event as JSON, and the first event of every stream is `resync`,
which asks the client to read every view again. A Hill Climb workstream also
announces its attempts with `climb.attempt-started`, `climb.phase`,
`climb.attempt-recorded`, `climb.kept`, `climb.plateau` and `climb.stop`. Each
names the project and workstream, never the new state. A commit that writes
`climb/attempts/<n>.json` raises `climb.attempt-recorded`.

`GET /v1/health` reports the API as available whenever it answers at all,
separately from the backend, which is `ready`, `not_ready` while startup or
project recovery runs, or `degraded` while a backend operation has failed or
stalled, naming the operation when it is not simply ready. `GET /v1/activity`
lists every operation the backend activity record holds: its kind, the
project and workstream it concerns, its phase, its progress when measurable,
the time of its last progress and any failure. Both answer promptly without
waiting on the trace or on a factory effect in progress, which is what makes
them useful while something else is slow.

Every core read endpoint (`/status` and a workstream's status, `/config`,
`/runtime`, `/inbox`, a conversation, a feed, trace views, and the first read
behind `/events`) answers within a short bound even while a Git operation, a
check, an agent turn, reconciliation or recovery is blocked, because none of
them waits on that work. `/status` alone goes further: when a fresh answer
cannot be assembled within that bound, it falls back to its last snapshot
instead, carrying an `X-Osmia-Stale: true` response header; a client that
cares should retry rather than treat that body as current.

Every owner-action write (hand-in, ratify, a shed action, an amendment
decision, answering an inbox entry, moving a unit, delivery approval,
abandon, pause, priority and archive) answers with one of three outcomes: a
success response once the command is durably
accepted; an error with a `4xx` code and a reason when it is rejected, which
includes a command whose request or revision is now stale against current
state; or `503 unavailable` naming the backend operation in the way when a
bounded wait for something the write needs does not clear in time. None of
the three is ever silently dropped, and resubmitting the same command,
including after a restart, never applies it twice.
