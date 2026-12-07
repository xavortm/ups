<div align="center">

# ups

**What's up and running on this machine?**

One table of your local projects (dev servers, DDEV sites, containers, watchers) and the URL to open.

`macOS` · `Go` · `stdlib only`

</div>

```
$ ups
NAME             URL                                  RUNS             FOLDER       PID
shop             https://shop.ddev.site           +5  ddev wordpress   ~/code/shop
api              postgres://localhost:54329           docker postgres  ~/code/api
web              http://localhost:5173            +5  vite, workerd    ~/code/web   7933 +1

Claude Code sessions: api, web
⚠ old-demo: left running, the terminal that started it is gone (kill 26580)
```

It finds **DDEV** sites, **Docker/OrbStack** containers, **processes** listening on TCP ports
(grouped by folder, dev tool detected, the port serving a web page ranked first), **watchers**
like `tsc --watch`, and **Homebrew services**. Warnings appear only when you can act on them:
an orphaned server, a deleted folder, a bumped port.

## Usage

```sh
ups               # everything running
ups .             # just this project (git repo; worktrees are separate projects)
ups url           # best URL for this project: curl "$(ups url)/api/health"
ups port 5173     # who holds a port: folder, branch, command, start time
ups stop .        # stop this project's dev servers, containers and DDEV sites
ups stop --all    # stop every dev item, plus DDEV's router
```

Flags go anywhere: `-v` details (script, launcher, terminal pane, every port), `-a` include
system/app listeners, `--json`, `-q` exit status only, `-n` dry run for `stop`.

> [!TIP]
> Exit status is `0` when something is running, `1` when nothing is, `2` on bad usage,
> so `ups . -q || pnpm dev` starts a server only when needed.

> [!IMPORTANT]
> `ups stop` only stops **dev** items (your dev servers, watchers, a project's containers or DDEV
> site), never apps, services or agent CLIs. Processes get SIGTERM and 5 seconds; one that won't
> exit is reported with the `kill -9` to run, never killed hard.

## For agents

Run `ups . --json` before starting a dev server to reuse one that's already up (`url`, `pids`,
`command`), and `ups port <n>` to explain "address already in use".

> [!NOTE]
> The JSON is a stable interface: fields may be added, never renamed or removed.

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

> [!WARNING]
> macOS only for now (`lsof`, `ps`, `sysctl`). Missing tools (no Docker, no DDEV) are skipped.
