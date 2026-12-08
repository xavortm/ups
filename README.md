<div align="center">

# ups

**What's up and running on this machine?**

`macOS` · `Go` · `stdlib only`

</div>

You start a dev server in one terminal, a DDEV site in another, a database in Docker, and an hour
later you can't remember what's still running or which port it ended up on. `ups` puts it all in
one table, with the URL to open.

```
$ ups
NAME             URL                                  RUNS             FOLDER       PID
shop             https://shop.ddev.site           +5  ddev wordpress   ~/code/shop
api              postgres://localhost:54329           docker postgres  ~/code/api
web              http://localhost:5173            +5  vite, workerd    ~/code/web   7933 +1

Claude Code sessions: api, web
⚠ old-demo: left running, the terminal that started it is gone (kill 26580)
```

It picks up DDEV sites, Docker and OrbStack containers, dev servers and anything else listening on
a port, watchers like `tsc --watch`, and Homebrew services. If something needs your attention, such
as a server left running after its terminal closed, it tells you underneath.

## Install

```sh
go install github.com/xavortm/ups@latest
```

This puts `ups` in `~/go/bin` (or your `$GOBIN`), so make sure that folder is on your `PATH`.

## Usage

```sh
ups               # everything running
ups .             # just this project
ups url           # the URL to open for this project
ups port 5173     # what's using a port
ups stop .        # stop this project's dev servers, containers and DDEV sites
ups stop --all    # stop all of them
```

Add `-v` for more detail, `-a` to include system listeners, or `--json` for scripts.

`ups stop` only touches your dev work: dev servers, watchers, and a project's containers and DDEV
sites. Apps, background services and agent CLIs are left alone. Add `-n` to see what it would stop.

The exit status says whether anything is running, so `ups . -q || pnpm dev` starts your server only
when it isn't up already.

## For agents

Coding agents can run `ups . --json` to reuse a dev server that's already running instead of
starting a second one, and `ups port <n>` to find out what's holding a port. The JSON fields are
stable: new ones may be added, existing ones won't change.

<details>
<summary><b>Full agent reference</b>: commands, exit codes, JSON fields</summary>

### Workflows

| Situation | Run | Then |
|---|---|---|
| About to start a dev server | `ups . --json` | An item with `class: "dev"` and a `url` → reuse that URL, don't start another. |
| Just need the URL | `ups url` | Prints one URL; exit `1` (and nothing on stdout) when no web server runs. |
| Start only if needed | `ups . -q \|\| pnpm dev` | `-q` probes like a plain run, so the exit status is reliable. |
| "address already in use" | `ups port <n> --json` | Shows who holds it (including system listeners). Stop it only if it's `dev`. |
| Clean up after yourself | `ups stop . -n`, then `ups stop .` | Stops only `dev` items; prints what it left alone. |
| Stop one server, not its folder | `ups stop :5173` | Narrowed to the process on that port. |
| Server was left running | item `orphaned: true` | `kill` the `orphaned_pids`, not every pid in `pids`. |

### Commands

| Command | Output with `--json` | Exit status |
|---|---|---|
| `ups` | `[]Item` (`[]` when empty) | `0` something serving, `1` nothing |
| `ups <path>` | `[]Item` for that project's git root | same |
| `ups url [path]` | `{"url": "…"}` | `0` found, `1` no web URL |
| `ups port <n>` | `[]Item` holding the port, system and internal included; `stop` is narrowed to that port | `0` taken, `1` free |
| `ups stop <path\|:port>… \| --all` | no JSON (use each item's `stop` field instead) | `0` stopped, `1` nothing to stop or a stop failed |

Any command exits `2` on a usage error (bad flag, path that isn't a folder).

"Something serving" means a DDEV site, a `dev`/`service` process with a non-store port, or a
container with a non-store port. A lone watcher, a compose Postgres or Mailpit, or a login
callback port doesn't count. Timeouts count as serving (unknown is never a demotion).

### Item

| Field | Type | Meaning |
|---|---|---|
| `name` | string | Project name (folder, DDEV site, or container). |
| `kind` | string | `ddev`, `docker`, `process`, or `claude` (a Claude Code session). |
| `class` | string | `dev` (dev server, watcher, compose container, DDEV site: safe to stop), `service` (Homebrew service, container outside a project), `app` (`.app`), `tool` (agent CLI, Claude Code), `system`. |
| `stop` | string | Shell command that stops it. Set on `dev` items only, so running every `stop` never quits an app. |
| `url` | string | The URL to open: the best of `ports`. |
| `ports` | Port[] | Best first: HTML page > other HTTP > not HTTP, then by role, then number. |
| `runs` | string[] | Detected tools, e.g. `["vite", "workerd"]`, `["ddev wordpress"]`. |
| `pids` | int[] | Processes only. |
| `command` | string | Full command line of the process serving `url`. |
| `started` | RFC 3339 | Processes only; earliest in the group. |
| `path` | string | Project folder (or the `.app` bundle). |
| `git` | object | `root`, `branch` (or `detached@abc1234`), `worktree` (bool), `main_root` (worktrees only). |
| `status` | string | DDEV/Docker status. |
| `image`, `container` | string | Docker only. |
| `launched_by` | string | What was typed to start it, e.g. `mise run dev`. |
| `script` | string | `package.json` script, e.g. `dev`. |
| `terminal` | string | Where it runs: `herdr w4:p8`, `tmux %3`, `Claude Code (…)`, `launchd <label>`. |
| `orphaned` | bool | The terminal or command that started it is gone. |
| `orphaned_pids` | int[] | Which of `pids` were left running; kill these, not the rest. |
| `folder_missing` | bool | Its working folder was deleted (e.g. a removed worktree). |
| `expected_port` | int | Port its dev tool asked for, when it got another one. |
| `bumped_to` | int | Port it got instead (not always the item's `url`). |
| `system` | bool | Outside `$HOME`; hidden unless `-a`. |
| `internal` | bool | Infrastructure (DDEV router, OrbStack proxy); only `ups port` shows it. |

A `process` item with no `ports` is a watcher (`tsc --watch`, `vitest`). Empty fields are omitted.

### Port

| Field | Type | Meaning |
|---|---|---|
| `port` | int | Port number. |
| `url` | string | `http://`, `https://` (if it answered over TLS), or `postgres://`-style for stores. |
| `role` | string | `web`, `db`, `cache`, `mail`, `inspector` (Node debugger), `ephemeral` (OS-assigned), `other`. |
| `bind` | string[] | `127.0.0.1`, `::1`, `*`. `::1` alone means `127.0.0.1` is refused; use `localhost`. |
| `lan_url` | string | When bound to all interfaces: the URL from another device. |
| `http` | object | Answer to `GET /`: `status`, `content_type`, `title`, `not_http`, `tls`. Absent if not probed or timed out. |
| `pid` | int | Processes only: the process listening on it. |

### Example

```json
[
  {
    "name": "web",
    "kind": "process",
    "class": "dev",
    "stop": "kill 7933 7941",
    "url": "http://localhost:5173",
    "ports": [
      {
        "port": 5173,
        "url": "http://localhost:5173",
        "role": "web",
        "bind": ["::1"],
        "http": { "status": 200, "content_type": "text/html", "title": "Web" },
        "pid": 7933
      }
    ],
    "runs": ["vite"],
    "pids": [7933, 7941],
    "command": "node ~/code/web/node_modules/.bin/vite",
    "started": "2026-12-07T09:12:44+02:00",
    "path": "/Users/me/code/web",
    "git": { "root": "/Users/me/code/web", "branch": "main" },
    "launched_by": "pnpm dev",
    "script": "dev",
    "terminal": "tmux %3"
  }
]
```

</details>

## Develop

```sh
mise run test      # go vet + go test
mise run dev       # go run . (args after --)
mise run install   # build to ~/.local/bin/ups
```

It's macOS only for now. Docker and DDEV are optional: whatever isn't installed is skipped.
