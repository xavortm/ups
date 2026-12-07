# ups

Go CLI listing running local projects (DDEV sites, Docker containers, TCP listeners).

- Work is tracked in llmtodo (`.llmtodo.toml`: team LLM, project `ups`). Use the llmtodo skill.
- Go pinned in `mise.toml`. Commands: `mise run test`, `mise run dev [-- args]`, `mise run build`.
- `main.go`: arg parsing (flags allowed after positionals), subcommands (list / `<path>` / `url` / `port`;
  `stop` in `stop.go`),
  table + detail + JSON output, exit codes (0 found, 1 none, 2 usage).
- `internal/ups/`: one collector per source (`ddev.go`, `docker.go`, `process.go`) shelling out to
  `ddev list -j`, `docker ps --format json`, `lsof`, `ps` (stdlib only). `tree.go`: `ps -ax` process
  table, `lineage` (launcher / orphan / Claude ancestor), env via sysctl kern.procargs2 in `procenv.go` (terminal pane, npm
  script, PORT; `ps eww` joins variables with spaces, so a PORT=… inside npm_lifecycle_script looked real).
  `probe.go`: parallel `GET /` per port (600ms; timeouts = unknown, never demote), bind/LAN helpers.
  `expect.go`: a dev tool's requested port (flag → config → default) to spot auto-bumped ports. `ups.go` `Collect` merges
  them; `git.go` reads `.git` from disk (no git subprocess); `query.go` has Scope/ByPort/BestURL;
  `stop.go` has `stopCommand` (Item.Stop) and `StopPlan` (SIGTERM, `docker stop`, `ddev stop/poweroff`).
- `Item` JSON is a public interface for agents: add fields, don't rename/remove.
- Parsing lives in pure functions tested with real-output fixtures (`*_test.go`); add one per new shape.
- Rules: DDEV site containers merge into the DDEV item (`mergeDDEV`); DDEV router/ssh-agent and
  OrbStack's proxy are `Internal` (only `ups port` shows them); processes sharing a folder merge;
  `portRank` orders ports; `Scope` compares git roots so worktrees stay separate projects.
- Claude Code sessions are kind `claude`, shown as a footer line, not table rows.
- Default table stays compact; new detail goes to `-v`/`ups port` and JSON. Footer `⚠` lines only
  for actionable things (orphaned, folder deleted, port bumped, DDEV router up with no site).
- Port-bump warnings stay quiet when unsure: `expectedPort` returns 0 (no warning) for a config it
  can't read (`--config`, a positional root, `server: opts`, a shorthand or expression port). A
  missed warning is cheap; a false one tells you to restart a healthy server.
- `ups stop` safety: only `dev` is stopped, and `dev` needs evidence (known tool, binary built in the
  project, a script of yours on a runtime). One-shot runs (`vite build`, `jest`, `vitest` without a
  TTY) are never watchers.
- Probe: plain HTTP first; on a 400 or a dropped connection, retry HTTPS (self-signed OK) and mark
  `TLS` so the URL is https://. Exit status 0 needs something serving, not a lone watcher.
- Port order: probe class (HTML page > unknown/other HTTP > not HTTP), then `portRank`, then number.
- `Class` (`processClass`): dev / service / app / tool / system. Only `dev` gets a `Stop` and only
  `dev` is ever stopped, with one exception: `ups stop --all` also takes DDEV's router and
  ssh-agent (`ddev poweroff`, or `docker stop` without the ddev CLI) (a process run from outside your folders is a launchd job: service or
  tool, never dev; a container is dev only in a compose project or DDEV site); class is part of the process grouping key so an agent CLI never merges
  into a dev server in the same folder. "Yours" = under $HOME or a temp folder, or started by
  Claude Code (`yours`, `isSystem`); `ps` comm is the exe as typed ("node"), not a full path.
- macOS only (`lsof` flags, `ps -o comm=/lstart=`).
