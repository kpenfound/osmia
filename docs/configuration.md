# Configuration

The service reads `config.toml` in its root. The root defaults to
`~/.local/share/osmia`; every command takes `--root <dir>`. A root without the
file runs with the defaults below. A key the file sets that the service does
not read is an error, so a typing mistake never passes silently.

Projects are not in the file. Register one with `osmia project add`; it is
stored with the factory's state.

```toml
[listen]
socket = "osmia.sock"      # Unix socket, relative to the root
web = ""                   # optional loopback host:port for the same API

[capacity]
turns = 4                  # agent sessions at once, across every project
checks = 2                 # unit check runs at once
per_workstream = 3         # sessions one workstream may hold

[budget]
retries = 3                # times a failed turn or operation runs again
send_backs = 3             # times a unit returns to its mason
stall_after = "45m"        # how long a decision waits on the manager
per_workstream_usd = 0     # cost a workstream may reach; 0 is no limit

[shed]
committee = 2              # committee members in a debate round
max_rounds = 2             # debate rounds; 0 skips debate

[poll]
pull_request = "10m"       # how often a pull request and its checks are read
upstream = "6h"            # how often a feature branch is rebased onto upstream
checks_grace = "2m"        # wait for a first check status after a push

[dagger]
engine = ""                # the engine checks run on; empty uses the CLI's own
version = ""               # the Dagger CLI release a mason's sandbox installs

[profiles.default]
agent = "claude"           # claude, codex or dagger
model = ""
effort = ""
fallback = ""              # another profile's name
timeout = "0s"

[roles.mason]              # designer, manager, architect, committee, mason, reviewer, foreman
profile = "default"
cpus = 0                   # sandbox size; 0 and "" leave it to sbx
memory = ""
skills = []                # git references every turn type of the role loads

[turns.review-unit]        # any turn type
skills = []                # loaded beside the role's skills

[jev]
url = ""
model = ""
api_key_env = ""           # unset, or naming an unset variable, turns Jev off
threshold = 0.9            # confidence a pick needs to decide
owner_threshold = 0.9      # the same for the owner's own decisions

[hearsay]
url = ""
token_env = ""

[notify]
webhook = ""
```

## What each budget does

A failed turn or operation runs again until `retries` is spent. A unit whose
checks fail or whose reviewer has findings returns to its mason until
`send_backs` is spent. Either one then opens a decision for the manager, and a
decision the manager leaves for `stall_after` moves to you
([design](design.md#45-one-stuck-policy)).

## Skills

A skill is named by a git reference, `<url>[@<ref>][#<sub/dir>]`. Skills under
`[roles.<role>]` load on every turn type of the role, and skills under
`[turns.<type>]` load on that turn type as well. The turn types are `design`,
`manage`, `draft`, `debate`, `debate-reply`, `implement`, `review-unit` and
`review-final`.

## Environment

| Variable | Use |
| --- | --- |
| `GITHUB_TOKEN` | Opening and updating pull requests and reading their check statuses. Without it nothing is pushed. |
| The variable `jev.api_key_env` names | Jev's API key. |
