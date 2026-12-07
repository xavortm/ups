package ups

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Name prefixes of processes that only proxy ports for containers
// ("OrbStack Helper", "com.docker.backend"); the Docker collector covers them.
var containerRuntimes = []string{"OrbStack", "com.docker.", "vpnkit"}

func isContainerRuntime(cmd string) bool {
	for _, p := range containerRuntimes {
		if strings.HasPrefix(cmd, p) {
			return true
		}
	}
	return false
}

// Dev tools recognised in a process's command line, most specific first
// (storybook and vite both pull in esbuild, so order matters). The last
// group are watchers and test runners that usually don't listen on a port.
var tools = []string{
	"storybook", "vite", "next", "astro", "nuxt", "remix", "react-router",
	"wrangler", "workerd", "webpack", "parcel", "turbo", "nodemon", "tsx",
	"hugo", "uvicorn", "gunicorn", "flask", "rails",
	"tsc", "tsup", "vitest", "jest", "air", "watchexec", "cargo-watch",
	"serve", "http-server", "live-server", // static servers, often via npx
}

var toolRes = func() []*regexp.Regexp {
	rs := make([]*regexp.Regexp, len(tools))
	for i, t := range tools {
		// A path segment or word: ".../node_modules/vite/bin", "vite@8.3", "next dev".
		// …or "npm:vite" (deno).
		rs[i] = regexp.MustCompile(`(^|[/\s:])` + regexp.QuoteMeta(t) + `([/@\s.]|$)`)
	}
	return rs
}()

// Only the flag: a bare "watch" word also matches `watch -n2 …` and
// `gh run watch`, which aren't dev watchers.
var (
	watchRe    = regexp.MustCompile(`(^|\s)--watch(All)?(\s|=|$)`)
	watchOffRe = regexp.MustCompile(`(^|\s)(--watch(All)?=(false|0)|--no-watch(All)?|--run)(\s|$)`)
)

// Well-known service ports, so a native Postgres isn't shown as http://.
var servicePorts = map[int]struct{ scheme, role string }{
	5432: {"postgres", "db"}, 3306: {"mysql", "db"}, 27017: {"mongodb", "db"},
	6379: {"redis", "cache"}, 11211: {"memcached", "cache"},
	1025: {"smtp", "mail"},
}

type listener struct {
	pid   int
	cmd   string
	ports []int
	binds map[int][]string // port -> listen addresses ("127.0.0.1", "::1", "*")
}

func collectProcesses(ctx context.Context, opt Options) ([]Item, error) {
	out, err := run(ctx, "lsof", "-nP", "+c", "0", "-iTCP", "-sTCP:LISTEN", "-F", "pcn")
	if err != nil {
		return nil, err
	}
	ls := parseLsofListen(out)
	table := readProcTable(ctx, "")
	// The full table can come back short (ps timed out on a loaded machine);
	// look up the listeners it missed one by one rather than drop them.
	var missing []string
	for _, l := range ls {
		if r, ok := table[l.pid]; !ok || r.comm == "" || r.args == "" {
			missing = append(missing, strconv.Itoa(l.pid))
		}
	}
	if len(missing) > 0 {
		maps.Copy(table, readProcTable(ctx, strings.Join(missing, ",")))
	}
	ls = append(ls, watchers(table, ls)...)
	if len(ls) == 0 {
		return nil, nil
	}

	// Look up cwd/start/env for every listener and watcher, plus the Claude
	// Code sessions above them (to name the session).
	want := map[int]bool{}
	claudeOf := map[int]int{}
	for _, l := range ls {
		want[l.pid] = true
		if c := claudeAbove(table[l.pid].ppid, table); c != 0 {
			claudeOf[l.pid], want[c] = c, true
		}
	}
	pids := make([]string, 0, len(want))
	pidNums := make([]int, 0, len(want))
	for pid := range want {
		pids = append(pids, strconv.Itoa(pid))
		pidNums = append(pidNums, pid)
	}
	pidList := strings.Join(pids, ",")
	cwdOut, _ := run(ctx, "lsof", "-a", "-d", "cwd", "-F", "pn", "-p", pidList)
	startOut, _ := run(ctx, "ps", "-o", "pid=,lstart=", "-p", pidList)
	cwds, starts, envs := parseLsofCwd(cwdOut), parsePs(startOut), readEnvs(pidNums)

	procs := make([]proc, 0, len(ls))
	for _, l := range ls {
		row := table[l.pid]
		p := proc{listener: l, cwd: cwds[l.pid], exe: row.comm, args: row.args, tty: ttyOf(l.pid, row, table),
			ancestors: ancestors(l.pid, table)}
		if p.exe == "" {
			if !alive(l.pid) { // exited between lsof and ps
				continue
			}
			p.exe = l.cmd // ps timed out: lsof's name will do
		}
		p.exe = absExe(p.exe, p.cwd)
		// lstart is local time, e.g. "Mon Nov 23 18:45:33 2026".
		if t, err := time.ParseInLocation("Mon Jan _2 15:04:05 2006", starts[l.pid], time.Local); err == nil {
			p.started = &t
		}
		p.claude = claudeOf[l.pid] != 0
		// Claude Code starts MCP servers itself; your commands run through
		// its shell, one level further down.
		p.mcp = p.claude && mcpServer(p.ancestors, claudeOf[l.pid], table)
		if len(l.ports) == 0 && !yours(p.cwd, opt.Home) && !p.claude {
			continue // a watcher outside your projects isn't yours
		}
		if len(l.ports) == 0 && processClass(p, opt.Home) != "dev" {
			continue // `kubectl get pods --watch`, `turbo daemon`: not a dev watcher
		}
		describe(&p, table, envs, cwds, claudeOf[l.pid], opt.Home)
		procs = append(procs, p)
	}

	if !opt.NoProbe {
		probePorts(ctx, procs, opt.Home)
	}
	return groupProcesses(procs, opt.Home), nil
}

// describe fills in where a process came from and whether it's been left behind.
func describe(p *proc, table map[int]psRow, envs map[int]map[string]string, cwds map[int]string, claude int, home string) {
	env := envs[p.pid]
	launcher, orphan, _ := lineage(p.pid, table)
	if launcher != p.pid {
		p.launchedBy = shortCommand(table[launcher].args, home)
	}
	p.script = env["npm_lifecycle_event"]
	session := ""
	if claude != 0 && under(cwds[claude], home) {
		session = filepath.Base(cwds[claude])
	}
	p.terminal = terminalOf(env, session, claude != 0)
	if appBundle(p.exe) != "" || isClaudeProc(*p) {
		p.terminal = "" // an app's inherited env says nothing useful
	}

	mine := yours(p.cwd, home) && appBundle(p.exe) == ""
	// An unreadable environment can't rule out a LaunchAgent, so no orphan
	// warning: a wrong "left running (kill …)" is worse than none.
	if mine && orphan && env != nil && launchdJob(env) == "" {
		p.orphaned = true
		if p.terminal != "" {
			p.terminal = "none (was " + p.terminal + ")"
		}
	}
	if mine {
		// Only "doesn't exist": a privacy-protected folder (~/Documents)
		// fails stat with EPERM while it's still there.
		if _, err := os.Stat(p.cwd); errors.Is(err, fs.ErrNotExist) {
			p.folderMissing = true
		}
	}
	// Only once it's serving: while starting up, a dev server may have bound
	// just its inspector port, which isn't a sign it was bumped.
	if got := servingPort(p.ports); got != 0 {
		tool := detectTool(p.args, p.exe, p.cmd)
		port := envPort(tool, env)
		renamed := strings.HasPrefix(p.args, "next-server") && port == "" // its -p is gone
		if e := expectedPort(tool, p.args, p.cwd, port); e != 0 && !renamed && !slices.Contains(p.ports, e) {
			p.expected, p.bumped = e, got
		}
	}
}

// absExe resolves `./bin/server`, which ps gives as it was typed, against
// the folder it runs in. A bare name ("node") stays as it is.
func absExe(exe, cwd string) string {
	if filepath.IsAbs(exe) || !strings.Contains(exe, "/") || cwd == "" {
		return exe
	}
	return filepath.Join(cwd, exe)
}

// servingPort is the port a dev server serves on: the best-ranked one that
// isn't an inspector or OS-assigned port (lowest number on a tie); 0 if none.
func servingPort(ports []int) int {
	best := 0
	for _, p := range ports {
		if r := portRank(p); r <= 1 && (best == 0 || r < portRank(best) || r == portRank(best) && p < best) {
			best = p
		}
	}
	return best
}

// watchers finds dev processes that don't listen on a port (tsc --watch,
// vite build --watch, vitest): a known tool or a watch flag, not a shell or
// package-manager wrapper, and not part of a listener's or another watcher's
// process tree. They're returned as port-less listeners; collectProcesses
// drops the ones outside $HOME once it knows their folders.
func watchers(table map[int]psRow, ls []listener) []listener {
	listening := map[int]bool{}
	for _, l := range ls {
		listening[l.pid] = true
	}
	memo := map[int]bool{}
	isCandidate := func(pid int) bool {
		if v, ok := memo[pid]; ok {
			return v
		}
		r, v := table[pid], false
		if !listening[pid] && r.args != "" && !isShell(r.comm) && !isHost(r) && !isWrapper(r.comm) && !jsWrapper(r.args) {
			v = watching(r.args, ttyOf(pid, r, table))
		}
		memo[pid] = v
		return v
	}
	var out []listener
	for pid := range table {
		if !isCandidate(pid) {
			continue
		}
		top := true
		for a, i := table[pid].ppid, 0; a > 1 && i < 64; a, i = table[a].ppid, i+1 {
			// Above a shell or host is someone else's tree: Claude Code
			// listens on a port, and its `vitest --watch` is still a watcher.
			if isShell(table[a].comm) || isHost(table[a]) {
				break
			}
			if listening[a] || isCandidate(a) {
				top = false
				break
			}
		}
		if top {
			out = append(out, listener{pid: pid, cmd: filepath.Base(table[pid].comm)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].pid < out[j].pid })
	return out
}

// Tools that only ever watch, and subcommands that start a long-running dev
// mode (next dev, wrangler dev, tsx watch, hugo serve).
var (
	alwaysWatching = map[string]bool{"nodemon": true, "air": true, "watchexec": true, "cargo-watch": true}
	devSubcommands = map[string]bool{"dev": true, "serve": true, "server": true, "watch": true, "start": true}
)

// watching: a dev tool in watch or dev mode, not a one-shot build or test
// run (`vite build`, `tsc -b`, `jest`, `vitest run`), which ends by itself
// and must not be stopped mid-run.
// ttyOf: the process runs interactively, as vitest decides watch mode: its
// stdin is a terminal and CI is unset. A terminal alone isn't enough: a
// git hook's vitest has one, with stdin from /dev/null. Checked only for
// vitest, the one tool whose mode depends on it.
func ttyOf(pid int, r psRow, table map[int]psRow) bool {
	if !r.tty {
		return false
	}
	if !isVitest(r.args) {
		return true
	}
	if isVitest(table[r.ppid].args) {
		return false // a fork-pool worker: the vitest above it decides, no lsof each
	}
	return interactive(pid)
}

func isVitest(args string) bool {
	i := toolIndex(args)
	return i >= 0 && tools[i] == "vitest"
}

// interactive: stdin is a terminal device and CI is unset. A var so tests
// can stand in for lsof.
var interactive = func(pid int) bool {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	out, _ := run(ctx, "lsof", "-a", "-p", strconv.Itoa(pid), "-d", "0", "-F", "n")
	return stdinIsTTY(out) && readEnvs([]int{pid})[pid]["CI"] == ""
}

// stdinIsTTY parses `lsof -a -p <pid> -d 0 -F n`: fd 0's name is a
// terminal device ("n/dev/ttys005"), not "n/dev/null" or a pipe.
func stdinIsTTY(out []byte) bool {
	for _, line := range strings.Split(string(out), "\n") {
		if name, ok := strings.CutPrefix(line, "n"); ok {
			return strings.HasPrefix(name, "/dev/tty")
		}
	}
	return false
}

// oneShot: a run that ends by itself, though it may listen meanwhile
// (`vitest run --browser`, `jest --inspect`, `vite build`).
func oneShot(args string, tty bool) bool {
	i := toolIndex(args)
	if i < 0 || watching(args, tty) {
		return false
	}
	_, sub := program(args)
	return tools[i] == "vitest" || tools[i] == "jest" || sub == "build"
}

func watching(args string, tty bool) bool {
	if watchOffRe.MatchString(args) { // vitest --watch=false, vitest --run
		return false
	}
	i := toolIndex(args)
	// --watch is unambiguous; -w means "workers" to many scripts, so it
	// counts only for a known dev tool (tsc -w).
	if watchRe.MatchString(args) || i >= 0 && wMeansWatch[tools[i]] && wFlagRe.MatchString(args) {
		return true
	}
	if i < 0 {
		return false
	}
	_, sub := program(args)
	switch tool := tools[i]; {
	case alwaysWatching[tool]:
		return true
	case tool == "vitest":
		// Bare vitest watches only in a terminal; from an agent or a script
		// (no TTY) it runs once, like `vitest run`.
		return sub == "watch" || sub == "dev" || tty && sub != "run" && sub != "list" && sub != "bench"
	}
	return devSubcommands[sub]
}

// Tools whose -w is --watch (jest's -w is --maxWorkers).
var wMeansWatch = map[string]bool{"tsc": true, "tsup": true, "webpack": true, "hugo": true, "vitest": true}

var wFlagRe = regexp.MustCompile(`\s-w(\s|$)`)

// jsWrapper: npx, npm, pnpm or yarn running as a node script (comm "node"),
// or bun running a package.json script or package (`bun run dev`, `bun x
// vite`). bun running a file (`bun --watch src/a.ts`) is the runtime.
func jsWrapper(args string) bool {
	if f := strings.Fields(args); len(f) > 1 && filepath.Base(f[0]) == "bun" {
		if f[1] == "x" {
			return true
		}
		if f[1] == "run" {
			for _, a := range f[2:] { // past flags: `bun run --watch src/a.ts` runs a file
				if !strings.HasPrefix(a, "-") {
					return !strings.ContainsAny(a, "./")
				}
			}
		}
		return false
	}
	prog, _ := program(args)
	name := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(filepath.Base(prog), ".js"), ".cjs"), ".mjs")
	// npm-cli.js, pnpm.cjs, and Yarn Berry's checked-in .yarn/releases/yarn-4.1.0.cjs.
	return pmScriptRe.MatchString(name)
}

var pmScriptRe = regexp.MustCompile(`^(npx|npm|pnpm|yarn)(-cli|-[0-9][0-9.]*)?$`)

// isWrapper: launchers that run the real tool as a child.
func isWrapper(comm string) bool {
	switch filepath.Base(comm) {
	case "sh", "pnpm", "npm", "npx", "yarn", "bunx", "mise", "make", "env", "nohup", "caffeinate", "uv":
		return true
	}
	return false
}

// probePorts asks each port of your own processes "GET /", so ranking and
// roles come from what the port serves rather than its number.
func probePorts(ctx context.Context, procs []proc, home string) {
	var targets []probeTarget
	for _, p := range procs {
		// Only what you'd open: a stray GET / to an app's or CLI's loopback
		// port (an OAuth login callback) can break it.
		if c := processClass(p, home); c != "dev" && c != "service" {
			continue
		}
		for _, port := range p.ports {
			if _, svc := servicePorts[port]; !svc {
				targets = append(targets, probeTarget{port: port, binds: p.binds[port]})
			}
		}
	}
	if len(targets) == 0 {
		return
	}
	got := probeAll(ctx, targets)
	for i := range procs {
		for _, port := range procs[i].ports {
			if h, ok := got[probeTarget{port: port, binds: procs[i].binds[port]}.key()]; ok {
				if procs[i].http == nil {
					procs[i].http = map[int]*HTTPInfo{}
				}
				procs[i].http[port] = h
			}
		}
	}
}

type proc struct {
	listener
	cwd, exe, args string
	ancestors      []int // parent first, up to launchd
	started        *time.Time

	launchedBy, script, terminal string
	orphaned, folderMissing      bool
	claude                       bool // started from a Claude Code session
	mcp                          bool // started by Claude Code itself: an MCP server
	tty                          bool // has a terminal (bare vitest watches only then)
	expected, bumped             int  // the port its tool asked for, and the one it got
	http                         map[int]*HTTPInfo
}

func isClaudeProc(p proc) bool {
	return p.cmd == "claude" || isClaude(psRow{comm: p.exe, args: p.args})
}

// isSystem: neither its folder nor its executable is yours, it isn't a
// Homebrew service (brew postgres, redis, ollama are dev services), and no
// Claude Code session started it. ps gives the executable as it was typed
// ("node"), so a server run by name from /tmp is caught by its folder.
func isSystem(p proc, home string) bool {
	return !inHome(p.cwd, home) && !inTemp(p.cwd) && !under(p.cwd, "/Volumes") &&
		!under(p.exe, home) && !homebrew(p.exe) && !p.claude
}

// inHome: $HOME or anything in it, hidden and Library folders included.
func inHome(path, home string) bool {
	return home != "" && (path == strings.TrimSuffix(home, "/") || under(path, home))
}

// yours: a folder you work in: under $HOME, or a temp folder, where agents
// and scripts run one-off servers. System daemons run from "/". Hidden and
// Library folders right under $HOME (~/.gradle, ~/.npm, ~/.local,
// ~/Library) hold tools' data and global installs, not projects.
func yours(path, home string) bool {
	if under(path, "/Volumes") {
		return true // a project on an external drive
	}
	if home != "" && path == strings.TrimSuffix(home, "/") {
		return true // `cd ~ && python3 -m http.server`
	}
	if under(path, home) {
		first, _, _ := strings.Cut(strings.TrimPrefix(path, strings.TrimSuffix(home, "/")+"/"), "/")
		return !strings.HasPrefix(first, ".") && first != "Library"
	}
	return inTemp(path)
}

// Temp folders that are yours: /tmp and your own $TMPDIR. All of
// /var/folders would include root's and daemons' temp folders.
var tempDirs = func() []string {
	ds := []string{"/tmp", "/private/tmp"}
	if t := filepath.Clean(os.TempDir()); t != "/tmp" && strings.HasPrefix(t, "/var/folders/") {
		ds = append(ds, t, "/private"+t)
	}
	return ds
}()

func inTemp(path string) bool {
	for _, d := range tempDirs {
		if under(path, d) {
			return true
		}
	}
	return userTemp(path) != ""
}

// userTemp returns your per-user temp folder (/var/folders/xx/yyyy/T) that
// path is in, or "". It doesn't go by $TMPDIR, which an agent session sets
// elsewhere: `go run` from a terminal builds in this folder, and ups run
// from Claude Code must still see that binary as yours.
func userTemp(path string) string {
	rest, ok := strings.CutPrefix(strings.TrimPrefix(path, "/private"), "/var/folders/")
	if !ok {
		return ""
	}
	parts := strings.SplitN(rest, "/", 4)
	if len(parts) < 3 || parts[2] != "T" {
		return ""
	}
	dir := path[:len(path)-len(rest)] + strings.Join(parts[:3], "/") // keeps /private if given
	st, err := os.Stat(dir)
	if err != nil {
		return ""
	}
	if s, ok := st.Sys().(*syscall.Stat_t); !ok || s.Uid != uint32(os.Getuid()) {
		return "" // another user's temp folder
	}
	return dir
}

// Subcommands of a dev tool that listen only for a moment: `wrangler login`
// waits on an OAuth callback port. Not a dev server: not probed or stopped.
var notServing = map[string]bool{"login": true, "logout": true, "auth": true, "whoami": true,
	"deploy": true, "publish": true}

// speaksHTTP: an HTTP answer to GET / that isn't a 400 (another protocol:
// the inspector, TLS) or a 5xx.
func speaksHTTP(h *HTTPInfo) bool {
	return h != nil && !h.NotHTTP && h.Status > 0 && h.Status != http.StatusBadRequest && h.Status < 500
}

// tunnel: a port forward or tunnel, which listens for somewhere else.
func tunnel(exe string) bool {
	switch filepath.Base(exe) {
	case "ssh", "autossh", "kubectl", "cloudflared", "ngrok", "socat", "gcloud", "aws",
		"session-manager-plugin", "tailscale", "bore", "frpc", "sshuttle":
		return true
	}
	return false
}

// mcpServer: Claude Code started it itself, maybe through npx, uvx or
// `sh -c`, with no interactive shell between. Your commands run through
// Claude's shell (zsh), so they don't count.
func mcpServer(ancestors []int, claude int, table map[int]psRow) bool {
	for _, a := range ancestors {
		if a == claude {
			return true
		}
		if isShell(table[a].comm) {
			return false
		}
	}
	return false
}

// servesFixedPort: some port is below the ephemeral range (49152+), where
// the OS hands out random ports.
func servesFixedPort(ports []int) bool {
	return slices.ContainsFunc(ports, func(p int) bool { return p < 49152 })
}

// projectDir: a folder that can hold "a binary built here". $HOME and "/"
// hold everything (~/.cargo/bin, ~/.local), so they don't count.
func projectDir(cwd, home string) bool {
	return cwd != "/" && cwd != "" && cwd != strings.TrimSuffix(home, "/")
}

// projectScript: a runtime running a script of yours (node server.js,
// python -m http.server, node ~/code/p/scripts/dev.mjs), not a global
// install (~/.local/…/lib/node_modules, /opt/homebrew/lib/node_modules).
func projectScript(p proc, home string) bool {
	c := parseCommand(p.args)
	if !c.script {
		return false
	}
	if !filepath.IsAbs(c.raw) {
		return true // relative to the folder it runs in, or a module
	}
	return projectDir(p.cwd, home) && under(c.raw, p.cwd) || yours(c.raw, home)
}

// processClass sorts a process into Item.Class. The order matters: node
// inside Raycast.app is an app, a known dev tool is dev wherever it was
// installed, and anything else from Homebrew is a service, except casks
// (agent CLIs and apps).
func processClass(p proc, home string) string {
	exe := p.exe
	brewService := homebrew(exe) && !strings.Contains(exe, "/Caskroom/")
	switch {
	case isClaudeProc(p):
		return "tool"
	case isSystem(p, home):
		return "system"
	case appBundle(exe) != "":
		return "app"
	case notServing[parseCommand(p.args).next]:
		// `wrangler login`, `pnpm vercel login`, `firebase login`: an OAuth
		// callback, however it was installed. Never probed: a GET / can
		// break the login.
		return "tool"
	case oneShot(p.args, p.tty):
		return "tool" // `vitest run --browser`: a test run, never stopped mid-run
	case !yours(p.cwd, home) && !p.claude:
		// Run from "/" or a service folder: launchd started it (brew
		// services, a LaunchAgent), even when it runs on node or java. A
		// dev tool in iCloud Drive (~/Library/Mobile Documents) is still dev.
		switch {
		case inHome(p.cwd, home) && knownTool(p.args):
			return "dev"
		case brewService:
			return "service"
		}
		return "tool"
	case isDaemon(psRow{args: p.args}):
		return "tool" // turbo daemon, Gradle: detached on purpose
	// dev needs evidence it's your project's code: a dev tool, a binary
	// built here, or a script of yours on a runtime. A global agent CLI on
	// node (npm's Claude Code, gemini) is none of these.
	case knownTool(p.args),
		projectDir(p.cwd, home) && under(exe, p.cwd), inTemp(exe), // ./bin/server, `go run`
		strings.Contains(exe, "/target/debug/"), strings.Contains(exe, "/target/release/"),
		projectScript(p, home):
		return "dev"
	case p.mcp:
		// Claude's MCP server (a dev tool or project script it runs itself
		// was judged dev above): stopping it breaks the session.
		return "tool"
	case tunnel(exe):
		return "tool" // ssh -L, kubectl port-forward: a way to somewhere else
	case projectDir(p.cwd, home) && servesFixedPort(p.ports):
		// A server you started in a project folder, whatever it runs:
		// `./gradlew bootRun`'s java, Phoenix, caddy, `mkdocs serve` from
		// `uv tool`. Agent CLIs listen only on random high ports (IDE
		// bridges, port 0), so a global one stays a tool.
		return "dev"
	}
	// Anything else run in your folders is a CLI you ran (`firebase login`
	// on Homebrew's node), even from Homebrew: a tool, never probed.
	return "tool"
}

func knownTool(args string) bool {
	return toolIndex(args) >= 0
}

// Programs that are a tool under another name: Next renames its server
// ("next-server (v15.1.0)"); scoped packages and Nuxt 3's CLI.
var toolAliases = map[string]string{
	"next-server": "next", "@react-router/dev": "react-router", "@remix-run/dev": "remix",
	"node_modules/nuxi/": "nuxt",
}

// toolIndex is the index in tools of the dev tool a command line runs, or -1.
// Only the program is matched, never a file argument: `nvim vite.config.ts`
// isn't vite.
func toolIndex(args string) int {
	prog, _ := program(args)
	for alias, tool := range toolAliases {
		if strings.Contains(prog, alias) {
			return slices.Index(tools, tool)
		}
	}
	for i, re := range toolRes {
		if re.MatchString(prog) {
			return i
		}
	}
	return -1
}

// Runtimes whose next argument is the script that runs (tsx is a tool
// itself, so it isn't one).
var runnerRe = regexp.MustCompile(`(?i)^(node|bun|deno|python[0-9.]*|ruby|php|perl)$`)

// Runtime options whose value is the next argument, so the value isn't
// taken for the script (`node -r dotenv/config vite.js`).
var valueFlags = map[string]bool{
	"-r": true, "--require": true, "--import": true, "--loader": true, "--experimental-loader": true,
	"--inspect-port": true, "--env-file": true, "--conditions": true, "-C": true, "-X": true, "-W": true,
}

// bun and deno take a subcommand before the script.
var bunDenoSubcommands = map[string]map[string]bool{
	"bun":  {"run": true, "x": true, "exec": true},
	"deno": {"run": true, "task": true, "serve": true},
}

// command is what a command line runs.
type command struct {
	raw    string // as written: the script, module or executable
	prog   string // raw cut to its node_modules/… part, or to its file name
	next   string // the argument after it: a subcommand such as `preview`
	script bool   // raw is a script or module run by a runtime
}

// parseCommand finds the program in a command line: the script after a
// runtime (node …/node_modules/vite/bin/vite.js), the module after
// `python -m`, else the executable. prog keeps a package path's
// node_modules part (the tool is the package) and only the file name of any
// other path, so a project folder called "next" isn't Next.js.
func parseCommand(args string) command {
	f := strings.Fields(args)
	if len(f) == 0 {
		return command{}
	}
	i, script := 0, false
	if runnerRe.MatchString(filepath.Base(f[0])) {
		subcommands := bunDenoSubcommands[filepath.Base(f[0])]
	scan:
		for j := 1; j < len(f); j++ {
			switch {
			case subcommands[f[j]]: // `deno run -A npm:vite`, `bun x vite`
			case valueFlags[f[j]]:
				j++
			case f[j] == "-m":
				if j+1 < len(f) {
					i, script = j+1, true
				}
				break scan
			case f[j] == "-e", f[j] == "--eval", f[j] == "-p", f[j] == "--print", f[j] == "-c":
				break scan // inline code: the runtime is the program
			case strings.HasPrefix(f[j], "-"):
			default:
				i, script = j, true
				break scan
			}
		}
	}
	c := command{raw: f[i], prog: f[i], script: script}
	if k := strings.Index(c.prog, "node_modules/"); k >= 0 {
		c.prog = c.prog[k:]
	} else {
		c.prog = filepath.Base(c.prog)
	}
	if i+1 < len(f) {
		c.next = f[i+1]
	}
	return c
}

func program(args string) (prog, next string) {
	c := parseCommand(args)
	return c.prog, c.next
}

func homebrew(exe string) bool {
	return strings.HasPrefix(exe, "/opt/homebrew/") || strings.HasPrefix(exe, "/usr/local/Cellar/") ||
		strings.HasPrefix(exe, "/usr/local/opt/")
}

// groupProcesses turns listeners into items, merging processes that share a
// project folder (e.g. vite + its workerd child) into one item.
func groupProcesses(procs []proc, home string) []Item {
	type group struct {
		item    Item
		ports   []int
		portPID map[int]int // which process owns each port
		procs   map[int]*proc
		first   int // pid of the first process, for port-less groups
	}
	var (
		groups []*group
		byKey  = map[string]*group{}
	)
	for i := range procs {
		p := &procs[i]
		kind := "process"
		if isClaudeProc(*p) {
			kind = "claude"
		}
		runtime := isContainerRuntime(p.cmd)
		system := isSystem(*p, home)
		class := processClass(*p, home)

		name, path := p.cmd, p.cwd
		switch {
		case yours(p.cwd, home):
			name = filepath.Base(p.cwd)
		case appBundle(p.exe) != "":
			// GUI apps run from "/"; the .app is the useful location.
			path = appBundle(p.exe)
			name = strings.TrimSuffix(filepath.Base(path), ".app")
		}

		// Class is in the key so `ups stop` never takes an agent CLI along
		// with the dev server that shares its folder.
		key := kind + "\x00" + class + "\x00" + path
		if system || runtime || path == "" || path == "/" || !(under(path, home) || inTemp(path) || under(path, "/Volumes")) {
			key = "pid\x00" + strconv.Itoa(p.pid) // never merge unrelated system processes
		}
		g := byKey[key]
		if g == nil {
			g = &group{
				item:    Item{Name: name, Kind: kind, Class: class, Path: path, System: system, Internal: runtime, runtime: runtime, key: key},
				portPID: map[int]int{},
				procs:   map[int]*proc{},
				first:   p.pid,
			}
			byKey[key] = g
			groups = append(groups, g)
		}

		it := &g.item
		it.PIDs = append(it.PIDs, p.pid)
		runs := detectTool(p.args, p.exe, p.cmd)
		if runtime {
			runs = "container runtime"
		}
		if !contains(it.Runs, runs) {
			it.Runs = append(it.Runs, runs)
		}
		if p.started != nil && (it.Started == nil || p.started.Before(*it.Started)) {
			it.Started = p.started
		}
		if p.orphaned {
			it.Orphaned = true
			it.OrphanedPIDs = append(it.OrphanedPIDs, p.pid)
		}
		it.FolderMissing = it.FolderMissing || p.folderMissing
		g.procs[p.pid] = p
		if it.ancestors == nil {
			it.ancestors = map[int][]int{}
		}
		it.ancestors[p.pid] = p.ancestors
		if it.holders == nil {
			it.holders = map[int][]int{}
		}
		for _, port := range p.ports {
			it.holders[port] = append(it.holders[port], p.pid)
			if _, ok := g.portPID[port]; !ok {
				g.portPID[port] = p.pid
				g.ports = append(g.ports, port)
			}
		}
	}

	items := make([]Item, len(groups))
	for i, g := range groups {
		info := func(port int) *HTTPInfo { return g.procs[g.portPID[port]].http[port] }
		sort.SliceStable(g.ports, func(a, b int) bool {
			pa, pb := g.ports[a], g.ports[b]
			if ca, cb := httpClass(info(pa), pa), httpClass(info(pb), pb); ca != cb {
				return ca < cb
			}
			if ra, rb := portRank(pa), portRank(pb); ra != rb {
				return ra < rb
			}
			return pa < pb
		})
		it := g.item
		for _, port := range g.ports {
			owner := g.procs[g.portPID[port]]
			scheme, role := "http", processPortRole(port, info(port))
			if svc, ok := servicePorts[port]; ok {
				scheme = svc.scheme
			} else if h := info(port); h != nil && h.TLS {
				scheme = "https"
			}
			it.Ports = append(it.Ports, Port{
				Port: port, URL: fmt.Sprintf("%s://localhost:%d", scheme, port), Role: role,
				Bind: owner.binds[port], HTTP: info(port), PID: owner.pid,
			})
		}
		primary := g.procs[g.first]
		if len(g.ports) > 0 {
			it.URL = it.Ports[0].URL
			primary = g.procs[g.portPID[g.ports[0]]] // the process serving URL
		}
		it.Command = primary.args
		it.LaunchedBy, it.Script, it.Terminal = primary.launchedBy, primary.script, primary.terminal
		for _, pid := range it.PIDs { // in order, so the same one is reported every run
			// Another process of the item may hold the port (Nuxt's parent
			// on :3000, its child on Vite's HMR port): not bumped.
			if p := g.procs[pid]; p.expected != 0 && it.ExpectedPort == 0 && !slices.Contains(g.ports, p.expected) {
				it.ExpectedPort, it.BumpedTo = p.expected, p.bumped
			}
		}
		items[i] = it
	}
	return items
}

// httpClass orders an item's ports by what they answered:
//  0. a page, or no answer in time on a dev-server port (:3000, :5173:
//     Next compiling its first page), so portRank decides among them;
//  1. other HTTP (a JSON API);
//  2. no answer elsewhere (a side port that timed out);
//  3. not HTTP, or a 400 to a plain GET / (the inspector, TLS).
func httpClass(h *HTTPInfo, port int) int {
	switch {
	case h.Page(), h == nil && portRank(port) == 0:
		return 0
	case h == nil:
		return 2
	case h.NotHTTP || h.Status == http.StatusBadRequest:
		return 3
	}
	return 1
}

// processPortRole is portRole corrected by the probe: an ephemeral port that
// serves a page is "web" (Miniflare's workerd), a "web"-numbered port that
// doesn't speak HTTP isn't.
func processPortRole(port int, h *HTTPInfo) string {
	if svc, ok := servicePorts[port]; ok {
		return svc.role
	}
	role := portRole(port)
	switch {
	case h.Page() && (role == "ephemeral" || role == "other"):
		return "web"
	case speaksHTTP(h) && role == "other":
		return "web" // a JSON API on :3017: the URL you'd reach
	case h != nil && h.NotHTTP && role == "web":
		return "other"
	}
	return role
}

// portRank orders a process's ports so the one you'd open in a browser comes
// first: well-known dev-server ports, then ordinary ports, then Node
// inspector ports, then OS-assigned ephemeral ports.
func portRank(p int) int {
	switch {
	case p == 1313, p == 4000, p == 4173, p == 4200, p == 4321, p == 6006,
		p >= 3000 && p <= 3010, p >= 5173 && p <= 5199, p >= 8000 && p <= 8100,
		p == 8787, p == 8888:
		return 0
	case p >= 9229 && p <= 9239:
		return 2
	case p >= 49152:
		return 3
	}
	return 1
}

func portRole(p int) string {
	return [...]string{"web", "other", "inspector", "ephemeral"}[portRank(p)]
}

// detectTool names what a process is running: a known dev tool from its
// command line, else the executable's name.
func detectTool(args, exe, cmd string) string {
	if i := toolIndex(args); i >= 0 {
		return tools[i]
	}
	if exe != "" {
		return filepath.Base(exe)
	}
	return cmd
}

// appBundle returns "/Applications/Foo.app" for an executable inside it.
// Python.app (macOS's own python3, framework builds) is a runtime, not an
// app: `python3 -m http.server` is a dev server.
func appBundle(exe string) string {
	if strings.Contains(exe, "/Python.app/") {
		return ""
	}
	if i := strings.Index(exe, ".app/"); i >= 0 {
		return exe[:i+len(".app")]
	}
	return ""
}

// under reports whether path is strictly inside dir (dir itself doesn't count).
func under(path, dir string) bool {
	return dir != "" && strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// parseLsofListen parses `lsof -F pcn` output: one "p<pid>" line per process,
// then "c<command>", then "f<fd>"/"n<address>" pairs per socket.
func parseLsofListen(out []byte) []listener {
	var (
		ls   []listener
		cur  *listener
		seen map[int]bool
	)
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		switch line[0] {
		case 'p':
			pid, err := strconv.Atoi(line[1:])
			if err != nil {
				cur = nil
				continue
			}
			ls = append(ls, listener{pid: pid})
			cur, seen = &ls[len(ls)-1], map[int]bool{}
		case 'c':
			if cur != nil {
				cur.cmd = line[1:]
			}
		case 'n':
			// IPv4 and IPv6 sockets on the same port show up twice; keep
			// one port but both addresses.
			p, ok := portOf(line[1:])
			if !ok || cur == nil {
				continue
			}
			if !seen[p] {
				seen[p] = true
				cur.ports = append(cur.ports, p)
			}
			if cur.binds == nil {
				cur.binds = map[int][]string{}
			}
			if h := hostOf(line[1:]); !slices.Contains(cur.binds[p], h) {
				cur.binds[p] = append(cur.binds[p], h)
			}
		}
	}
	return ls
}

// parseLsofCwd parses `lsof -d cwd -F pn` into pid -> working directory.
func parseLsofCwd(out []byte) map[int]string {
	m := map[int]string{}
	pid := 0
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		switch line[0] {
		case 'p':
			pid, _ = strconv.Atoi(line[1:])
		case 'n':
			if pid != 0 {
				m[pid] = line[1:]
			}
		}
	}
	return m
}

// parsePs parses `ps -o pid=,<field>=` into pid -> field (which may contain spaces).
func parsePs(out []byte) map[int]string {
	m := map[int]string{}
	// A Reader, not a Scanner: a Scanner stops at its line cap without an
	// error, and one huge command line (a Java classpath, a whole
	// environment in `ps eww`) would silently drop every row after it.
	r := bufio.NewReader(bytes.NewReader(out))
	for {
		line, err := r.ReadString('\n')
		if pidStr, rest, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
			if pid, err := strconv.Atoi(pidStr); err == nil {
				m[pid] = strings.TrimSpace(rest)
			}
		}
		if err != nil {
			return m
		}
	}
}
