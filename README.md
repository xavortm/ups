# ups

What's up and running on this machine? One table of local projects:

- **DDEV** sites with their `*.ddev.site` URL (plus Mailpit and DB ports)
- **Docker / OrbStack** containers with published ports and their compose folder
- **Processes** listening on TCP ports, grouped by the folder they run from, with the dev tool
  detected (vite, storybook, next, …) and the port you'd open ranked first: each port gets a quick
  `GET /`, so a port serving a web page beats one that merely has a "dev-looking" number
- **Watchers** that don't listen on a port (`tsc --watch`, `vitest`, `vite build --watch`) in your folders;
  one-shot runs (`vite build`, `tsc -b`, `jest`, `vitest run`) are not watchers
- **Homebrew services** (postgres, redis, …), shown with `postgres://`-style URLs, not `http://`

Below the table, only when it matters:

```
⚠ boardgame-cf-sketch: left running, the terminal that started it is gone (kill 26580)
⚠ playground: wanted :5173, got :5174 (:5173 is used by other-app)
⚠ old-feature: its folder was deleted (kill 4242)
```

```
$ ups
NAME             URL                                  RUNS             FOLDER                                   PID
astro-wp-test    https://astro-wp-test.ddev.site  +5  ddev wordpress   ~/code/fueled/astro-wp-test
llmtodo          postgres://localhost:54329           docker postgres  ~/code/personal/llmtodo
playground       http://localhost:5173            +5  vite, workerd    ~/code/personal/boardgame-cf/playground  7933 +1

Claude Code sessions: boardgame-cf, scriber
4 system/app listeners hidden (ups -a to show)
```

## Usage

```sh
ups               # everything running
ups .             # just this project (its git repo; worktrees count as separate projects)
ups url [path]    # print the best URL for a project, e.g. curl "$(ups url)/api/health"
ups port 5173     # who is listening on a port (folder, git branch, command, start time)
ups stop .        # stop this project's dev servers, containers and DDEV sites
ups stop :5173    # stop only the process on a port (not the rest of its folder)
ups stop --all    # stop every dev item, plus DDEV's router (ddev poweroff)
```

`ups stop` only stops class `dev` items (below) and lists what it left alone, e.g. an agent CLI
running in the same folder. `-n/--dry-run` shows the plan. Processes get SIGTERM and 5 seconds;
one that won't exit is reported with the `kill -9` to use, never killed hard.

Flags, anywhere on the line: `-v/--verbose` (details, below), `-a/--all` (include system/app
listeners; `ups stop` takes only the long `--all`, so a habitual `-a` stops nothing), `--json`, `-q/--quiet` (exit status only; it probes like a plain run, so both agree),
`-n/--dry-run` (`stop` only).

Each item has a class: `dev` (dev server, watcher, a project's container or DDEV site),
`service` (Homebrew service, a container outside a compose project), `app` (a `.app`), `tool` (an agent CLI, Claude Code) or `system`.
Your processes are the ones running from `$HOME` or a temp folder (`/tmp`, `$TMPDIR`, where
agents start one-off servers) or started by Claude Code; the rest are system listeners.

`ups -v` and `ups port <n>` show where each thing came from and every port:

```
playground
  runs        vite, workerd
  script      dev (package.json)
  started by  mise run play          ← walked up the process tree to what you typed
  terminal    herdr w4:p8            ← herdr/tmux/zellij pane, Claude Code session, or launchd job
  ports
    :5173   web        200 "boardgame-cf playground"  [::1] only (127.0.0.1 won't connect)
    :49450  web        200 "boardgame-cf playground"
    :9229   inspector  404
    :49451  ephemeral  not HTTP
```

Ports bound to all interfaces also get a `lan` URL (your Wi-Fi IP) for testing from a phone.
Exit status: `0` found, `1` nothing running / port free, `2` usage error, so `ups . -q || pnpm dev` works.
"Found" means something you'd otherwise start: a dev server, a DDEV site, a container serving more than a
database, cache or mail catcher. A lone watcher, a compose Postgres or a `login` callback port doesn't count.
A watcher alone (`vitest --watch`, no port) doesn't count as running.

## For agents

`ups . --json` gives each item's `url`, `ports[{port,url,role,bind,lan_url,http{status,content_type,title,not_http,tls},pid}]`
(roles: web, db, cache, mail, inspector, ephemeral, other), `runs`, `pids`, full `command`,
`launched_by`, `script`, `terminal`, `orphaned` (and `orphaned_pids`, the ones to kill), `folder_missing`, `expected_port` and `bumped_to` (the port asked for and the one got), `started`,
`path`, `git{root,branch,worktree,main_root}`, `class`, `container` (docker), and `stop`: the
command that stops it, on `dev` items only, so running every item's `stop` never quits an app. A `process` item with no `ports` is a watcher. Use it to reuse an already-running dev server instead of
starting a second one, and `ups port <n>` to explain an "address already in use" error.
JSON field names are stable; new fields may be added.

## Develop

```sh
mise run test     # go vet + go test
mise run dev      # go run . (pass flags after --)
mise run build    # -> bin/ups
mise run install  # -> ~/.local/bin/ups (on PATH)
```

macOS only for now. Missing tools (no Docker, no DDEV) are skipped, not errors.
