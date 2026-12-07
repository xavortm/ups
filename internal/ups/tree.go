package ups

import (
	"context"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// psRow is one process from `ps -ax`.
type psRow struct {
	ppid       int
	comm, args string // comm is the executable path on macOS
	tty        bool   // attached to a terminal (ps tty isn't "??")
}

// readProcTable lists every process, or only pids ("1,2,3") when given
// (pid -> parent, executable, command line). Three calls because comm and
// args may both contain spaces.
func readProcTable(ctx context.Context, pids string) map[int]psRow {
	sel := []string{"-ax"}
	if pids != "" {
		sel = []string{"-p", pids}
	}
	ps := func(field string) map[int]string {
		out, _ := run(ctx, "ps", append(slices.Clone(sel), "-o", "pid=,"+field+"=")...)
		return parsePs(out)
	}
	t := buildProcTable(ps("ppid"), ps("comm"), ps("args"))
	setTTY(t, ps("tty"))
	return t
}

// setTTY marks the processes attached to a terminal: `ps -o tty=` prints
// "ttys003" for those and "??" for the rest.
func setTTY(t map[int]psRow, ttys map[int]string) {
	for pid, tty := range ttys {
		if r, ok := t[pid]; ok && tty != "" && tty != "??" {
			r.tty = true
			t[pid] = r
		}
	}
}

func buildProcTable(ppids, comms, args map[int]string) map[int]psRow {
	t := make(map[int]psRow, len(ppids))
	for pid, pp := range ppids {
		ppid, err := strconv.Atoi(pp)
		if err != nil {
			continue
		}
		t[pid] = psRow{ppid: ppid, comm: comms[pid], args: args[pid]}
	}
	return t
}

// isShell: an interactive or script shell (zsh, bash, fish, a login "-sh").
// Plain "sh" is not one: package managers run scripts through "sh -c".
func isShell(comm string) bool {
	if strings.HasPrefix(comm, "-") {
		return true
	}
	switch filepath.Base(comm) {
	case "zsh", "bash", "fish", "nu", "tcsh", "ksh":
		return true
	}
	return false
}

// isClaude: Claude Code, native or installed with npm (then its comm is
// "node" and only the script says so).
func isClaude(r psRow) bool {
	prog, _ := program(r.args)
	return filepath.Base(r.comm) == "claude" || strings.Contains(r.comm, "/claude/versions/") ||
		strings.HasPrefix(prog, "node_modules/@anthropic-ai/claude-code/")
}

// isHost: something that runs commands for you (multiplexer, terminal app,
// Claude Code), so its child is "what you started".
func isHost(r psRow) bool {
	switch filepath.Base(r.comm) {
	case "herdr", "tmux", "zellij", "screen", "login", "sshd":
		return true
	}
	return isClaude(r) || appBundle(r.comm) != ""
}

// lineage walks up from pid. launcher is the ancestor (or pid itself) that a
// shell or host started: the command you typed, e.g. "mise run play" above
// "pnpm dev" above vite. orphan is true when the walk reached launchd (pid 1)
// without passing a shell or host: whatever started it has exited.
// claude is the Claude Code process above pid, or 0.
func lineage(pid int, t map[int]psRow) (launcher int, orphan bool, claude int) {
	cur := pid
	for i := 0; i < 64; i++ {
		r, ok := t[cur]
		if !ok {
			return pid, false, 0 // exited mid-walk: unknown
		}
		if r.ppid <= 1 {
			return cur, !isDaemon(r), 0
		}
		par := t[r.ppid]
		if par.comm == "" { // exited, or ps came back short: unknown, never "orphaned"
			return pid, false, 0
		}
		if isShell(par.comm) && !strings.HasPrefix(par.comm, "-") && par.ppid <= 1 {
			// A `zsh -c …` or `bash dev.sh` wrapper outlives the terminal
			// or Claude session that started it: still left behind.
			return cur, true, 0
		}
		if isShell(par.comm) || isHost(par) {
			return cur, false, claudeAbove(r.ppid, t)
		}
		cur = r.ppid
	}
	return pid, false, 0
}

// Process managers and build daemons that detach on purpose: their
// processes reach launchd without being forgotten.
// Helpers that detach on purpose and serve your builds, not you: turbo's and
// Gradle's daemons, pm2, compiler caches (sccache, buck2d), the _d editor
// daemons (eslint_d, prettierd).
var daemonRe = regexp.MustCompile(`(^|[/\s])turbo(\.exe)?\s+daemon\b|PM2 v[\d.]+: God Daemon|` +
	`\bGradleDaemon\b|\bKotlinCompileDaemon\b|(^|[/\s])pm2(\s|$)|` +
	`(^|/)(sccache|buck2d|eslint_d|prettierd|eslint_d\.js)(\s|$)|(^|[/\s])buck2\s+daemon\b`)

func isDaemon(r psRow) bool {
	return daemonRe.MatchString(r.args)
}

// ancestors lists pid's parent, its parent, … up to launchd.
func ancestors(pid int, t map[int]psRow) []int {
	var out []int
	for p, i := t[pid].ppid, 0; p > 1 && i < 64; p, i = t[p].ppid, i+1 {
		out = append(out, p)
	}
	return out
}

func claudeAbove(pid int, t map[int]psRow) int {
	for i := 0; i < 64 && pid > 1; i++ {
		r, ok := t[pid]
		if !ok {
			return 0
		}
		if isClaude(r) {
			return pid
		}
		pid = r.ppid
	}
	return 0
}

// launchdJob is the launchd label of a process started as a service
// (brew services, a LaunchAgent, an app); "" for terminal-started ones.
// GUI apps pass "application.<bundle id>…" down to their terminals' shells
// (VS Code's), so that label says nothing about being a service.
func launchdJob(env map[string]string) string {
	if v := env["XPC_SERVICE_NAME"]; v != "0" && !strings.HasPrefix(v, "application.") {
		return v
	}
	return ""
}

// terminalOf names where a process was started: "Claude Code (fueled)",
// "herdr w4:p8", "tmux %3", "Ghostty", "launchd homebrew.mxcl.redis".
func terminalOf(env map[string]string, claudeSession string, claude bool) string {
	switch {
	case claude && claudeSession != "":
		return "Claude Code (" + claudeSession + ")"
	case claude:
		return "Claude Code"
	case env["HERDR_PANE_ID"] != "":
		return "herdr " + env["HERDR_PANE_ID"]
	case env["TMUX_PANE"] != "":
		return "tmux " + env["TMUX_PANE"]
	case env["ZELLIJ_SESSION_NAME"] != "":
		return "zellij " + env["ZELLIJ_SESSION_NAME"]
	case launchdJob(env) != "":
		return "launchd " + launchdJob(env)
	}
	switch tp := env["TERM_PROGRAM"]; tp {
	case "":
		return ""
	case "vscode":
		return "VS Code terminal"
	case "Apple_Terminal":
		return "Terminal"
	case "iTerm.app":
		return "iTerm"
	case "ghostty":
		return "Ghostty"
	default:
		return tp
	}
}

// shortCommand makes a launcher's command line readable:
// "/opt/homebrew/bin/mise run play" -> "mise run play", $HOME -> "~".
func shortCommand(args, home string) string {
	exe, rest, _ := strings.Cut(args, " ")
	if filepath.IsAbs(exe) {
		exe = filepath.Base(exe)
	}
	s := strings.TrimSpace(exe + " " + rest)
	if home != "" {
		s = strings.ReplaceAll(s, home+"/", "~/")
	}
	return s
}
