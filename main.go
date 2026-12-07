// Command ups lists running local projects: DDEV sites, Docker containers,
// and processes listening on TCP ports, with their URLs and folders.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/xavortm/ups/internal/ups"
)

const usage = `ups — what's up and running locally

Usage:
  ups               list running projects
  ups <path>        only the project at path, e.g. "ups ." (its git repo; worktrees separate)
  ups url [path]    print the best URL for the project at path (default ".")
  ups port <n>      show what is listening on port n
  ups stop <path|port>...
                    stop the dev servers, containers and DDEV sites of a project
                    (or on a port); apps, services and agent CLIs are left alone
  ups stop --all    stop every dev item, and DDEV's router (ddev poweroff)

Flags (anywhere on the line):
  -v, --verbose     details per project: what started it, terminal pane, every port
                    with what it serves and where it's bound
  -a, --all         include system/app listeners (AirPlay, Raycast, …)
      --json        JSON output: name, kind, class (dev/service/app/tool/system),
                    stop (command, dev only), url, ports[{port,url,role,bind,lan_url,http}],
                    runs, pids, command, launched_by, script, terminal, orphaned(_pids),
                    folder_missing, expected_port, bumped_to, image, container, started,
                    path, git{…}
  -q, --quiet       no output, exit status only
  -n, --dry-run     ups stop: show what would be stopped, stop nothing

Exit status: 0 found, 1 nothing running / port free (a lone watcher, a database
container or a login callback doesn't count),
2 usage error. ups stop: 0 stopped, 1 nothing to stop or a stop failed.

Agents: "ups . --json" before starting a dev server; "ups port <n>" on "address in use".
`

// Exit codes.
const (
	exitFound    = 0
	exitNotFound = 1
	exitUsage    = 2
)

type options struct {
	all, json, quiet, verbose, dryRun bool
}

func main() {
	os.Exit(cli(os.Args[1:], os.Stdout, os.Stderr))
}

func cli(args []string, stdout, stderr io.Writer) int {
	opt, pos, err := parseArgs(args)
	if err == flag.ErrHelp {
		fmt.Fprint(stdout, usage)
		return exitFound
	}
	if err != nil {
		fmt.Fprintf(stderr, "ups: %v\n\n%s", err, usage)
		return exitUsage
	}
	if opt.quiet {
		stdout = io.Discard
	}
	home, _ := os.UserHomeDir()

	switch {
	case len(pos) > 0 && pos[0] == "port":
		if len(pos) != 2 {
			fmt.Fprintf(stderr, "ups: usage: ups port <number>\n")
			return exitUsage
		}
		port, err := strconv.Atoi(pos[1])
		if err != nil || port < 1 || port > 65535 {
			fmt.Fprintf(stderr, "ups: invalid port %q\n", pos[1])
			return exitUsage
		}
		return cmdPort(port, opt, home, stdout)

	case len(pos) > 0 && pos[0] == "url":
		if len(pos) > 2 {
			fmt.Fprintf(stderr, "ups: usage: ups url [path]\n")
			return exitUsage
		}
		dir := "."
		if len(pos) == 2 {
			dir = pos[1]
		}
		return cmdURL(dir, opt, home, stdout, stderr)

	case len(pos) > 0 && pos[0] == "stop":
		if opt.json {
			fmt.Fprintf(stderr, "ups: stop has no --json; use \"ups --json\" and each item's stop field\n")
			return exitUsage
		}
		if opt.all && slices.ContainsFunc(args, shortAll) {
			// -a means "show more" everywhere else; stopping everything
			// needs the long flag. With a target, don't suggest it at all.
			if len(pos) > 1 {
				fmt.Fprintf(stderr, "ups: -a does nothing for stop; leave it out\n")
			} else {
				fmt.Fprintf(stderr, "ups: to stop every dev server, spell it out: ups stop --all\n")
			}
			return exitUsage
		}
		if (len(pos) == 1) == !opt.all {
			fmt.Fprintf(stderr, "ups: usage: ups stop <path|port>... or ups stop --all\n")
			return exitUsage
		}
		return cmdStop(pos[1:], opt, home, stdout, stderr)

	case len(pos) > 1:
		fmt.Fprintf(stderr, "ups: too many arguments: %s\n", strings.Join(pos, " "))
		return exitUsage
	}

	dir := ""
	if len(pos) == 1 {
		dir = pos[0]
	}
	return cmdList(dir, opt, home, stdout, stderr)
}

// parseArgs accepts flags before or after positional arguments
// ("ups . --json" and "ups --json ." both work), which the flag package
// alone doesn't do.
func parseArgs(args []string) (options, []string, error) {
	var opt options
	fs := flag.NewFlagSet("ups", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&opt.all, "all", false, "")
	fs.BoolVar(&opt.all, "a", false, "")
	fs.BoolVar(&opt.json, "json", false, "")
	fs.BoolVar(&opt.quiet, "quiet", false, "")
	fs.BoolVar(&opt.quiet, "q", false, "")
	fs.BoolVar(&opt.verbose, "verbose", false, "")
	fs.BoolVar(&opt.verbose, "v", false, "")
	fs.BoolVar(&opt.dryRun, "dry-run", false, "")
	fs.BoolVar(&opt.dryRun, "n", false, "")

	var flags, pos []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
		} else {
			pos = append(pos, a)
		}
	}
	return opt, pos, fs.Parse(flags)
}

// collect gathers everything, probing ports: what they answer decides URLs,
// roles and the exit status. (ups stop skips the probe: it only needs PIDs.)
func collect(home string) []ups.Item {
	return ups.Collect(context.Background(), ups.Options{Home: home})
}

// scoped resolves dir and returns the items of that project, or all items
// when dir is empty.
func scoped(items []ups.Item, dir, home string) ([]ups.Item, string, error) {
	if dir == "" {
		return items, "", nil
	}
	abs, err := ups.Clean(dir)
	if err != nil {
		return nil, "", err
	}
	if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
		return nil, "", fmt.Errorf("not a folder: %s", dir)
	}
	root, _ := ups.ProjectRoot(abs, home)
	return ups.Scope(items, abs, home), root, nil
}

func cmdList(dir string, opt options, home string, stdout, stderr io.Writer) int {
	// Probed even with -q: whether something serves depends on what its
	// ports answer, and `ups . -q` must agree with `ups .`.
	all := collect(home) // warnings look across projects: who holds :5173
	items, root, err := scoped(all, dir, home)
	if err != nil {
		fmt.Fprintf(stderr, "ups: %v\n", err)
		return exitUsage
	}

	shown := []ups.Item{} // JSON: [] rather than null when empty
	hidden, found := 0, false
	for _, it := range items {
		if it.Internal {
			continue
		}
		if !ups.Listed(it, opt.all) {
			hidden++
			continue
		}
		shown = append(shown, it)
		found = found || serving(it)
	}

	switch {
	case opt.json:
		writeJSON(stdout, shown)
	case opt.verbose:
		printVerbose(stdout, shown, all, hidden, home, root)
	default:
		printTable(stdout, shown, all, hidden, home, root)
	}
	if found {
		return exitFound
	}
	return exitNotFound
}

// shortAll: -a in any spelling the flag package takes (-a, --a, -a=true).
func shortAll(arg string) bool {
	name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
	return strings.HasPrefix(arg, "-") && name == "a"
}

// serving decides the exit status: something you'd reach, not a lone
// watcher, so `ups . -q || pnpm dev` still starts the server next to a
// `vitest --watch`.
//
// Only what you'd otherwise start: a DDEV site, a dev server or service,
// a container serving more than a database or cache. So `ups . -q || pnpm
// dev` still starts the app when only its compose Postgres is up, and a
// `wrangler login` callback port doesn't count.
func serving(it ups.Item) bool {
	switch it.Kind {
	case "ddev":
		return true
	case "docker":
		// Postgres or Mailpit next to the app aren't the app; any other port
		// is, even one that didn't answer in time (a timeout is unknown,
		// never a demotion).
		return slices.ContainsFunc(it.Ports, notStore)
	case "process":
		return (it.Class == "dev" || it.Class == "service") && slices.ContainsFunc(it.Ports, notStore)
	}
	return false
}

// shortHome writes $HOME as ~ in a command line.
func shortHome(s, home string) string {
	if home == "" {
		return s
	}
	return strings.ReplaceAll(s, strings.TrimSuffix(home, "/")+"/", "~/")
}

// notStore: a port that's the thing itself, not a database or cache
// (Postgres, Redis), a mail catcher, a debugger, or a random helper port
// (workerd's).
func notStore(p ups.Port) bool {
	switch p.Role {
	case "db", "cache", "mail", "inspector", "ephemeral":
		return false
	}
	return true
}

func cmdURL(dir string, opt options, home string, stdout, stderr io.Writer) int {
	items, root, err := scoped(collect(home), dir, home)
	if err != nil {
		fmt.Fprintf(stderr, "ups: %v\n", err)
		return exitUsage
	}
	abs, _ := ups.Clean(dir)
	u := ups.BestURL(items, abs)
	if u == "" {
		if !opt.quiet {
			fmt.Fprintf(stderr, "ups: no web URL running for %s\n", prettyPath(root, home))
		}
		return exitNotFound
	}
	if opt.json {
		writeJSON(stdout, map[string]string{"url": u})
	} else {
		fmt.Fprintln(stdout, u)
	}
	return exitFound
}

func cmdPort(port int, opt options, home string, stdout io.Writer) int {
	items := collect(home)
	matches := ups.ByPort(items, port) // includes system & internal on purpose
	for i := range matches {
		// Its stop is for this port only (vite on :5173 in the same item
		// keeps running); pids and the rest still describe the whole item.
		matches[i].Stop = matches[i].OnPort(port).Stop
	}
	var sites []string
	for _, it := range items {
		if it.Kind == "ddev" {
			sites = append(sites, it.Name)
		}
	}
	if opt.json {
		if matches == nil {
			matches = []ups.Item{}
		}
		writeJSON(stdout, matches)
	} else if len(matches) == 0 {
		fmt.Fprintf(stdout, "Port %d is free.\n", port)
	} else {
		for i, it := range matches {
			if i > 0 {
				fmt.Fprintln(stdout)
			}
			printDetail(stdout, it, port, home, sites, items)
		}
	}
	if len(matches) == 0 {
		return exitNotFound
	}
	return exitFound
}

func writeJSON(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false) // keep "->" and "&" readable in commands
	_ = enc.Encode(v)
}

// printTable is the default view: one row per project, and below it only the
// things that need your attention.
func printTable(w io.Writer, items, all []ups.Item, hidden int, home, root string) {
	var rows, claude []ups.Item
	for _, it := range items {
		if it.Kind == "claude" {
			claude = append(claude, it)
		} else {
			rows = append(rows, it)
		}
	}

	if len(rows) == 0 {
		if root != "" {
			fmt.Fprintf(w, "Nothing running in %s.\n", prettyPath(root, home))
		} else {
			fmt.Fprintln(w, "Nothing running.")
		}
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tURL\t\tRUNS\tFOLDER\tPID")
		for _, it := range rows {
			url, more := it.URL, ""
			if url == "" {
				url = "-"
			}
			if n := extraPorts(it); n > 0 {
				more = fmt.Sprintf("+%d", n)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
				it.Name, url, more, strings.Join(it.Runs, ", "), prettyPath(it.Path, home), pids(it.PIDs))
		}
		tw.Flush()
	}

	notes := warnings(rows, all)
	if root == "" {
		notes = append(notes, infraNotes(all)...)
	}
	if len(claude) > 0 {
		names := make([]string, len(claude))
		for i, c := range claude {
			names[i] = c.Name
		}
		notes = append(notes, "Claude Code sessions: "+strings.Join(names, ", "))
	}
	if hidden > 0 {
		notes = append(notes, fmt.Sprintf("%d system/app listeners hidden (ups -a to show)", hidden))
	}
	if len(notes) > 0 {
		fmt.Fprintln(w)
		for _, n := range notes {
			fmt.Fprintln(w, n)
		}
	}
}

// printVerbose is `-v`: the detail view for every project.
func printVerbose(w io.Writer, items, all []ups.Item, hidden int, home, root string) {
	var claude []string
	n := 0
	for _, it := range items {
		if it.Kind == "claude" {
			claude = append(claude, it.Name)
			continue
		}
		if n > 0 {
			fmt.Fprintln(w)
		}
		printDetail(w, it, 0, home, nil, all)
		n++
	}
	if n == 0 {
		printTable(w, items, all, hidden, home, root) // "Nothing running" + footer
		return
	}
	var footer []string
	if root == "" {
		footer = infraNotes(all)
	}
	if len(claude) > 0 {
		footer = append(footer, "Claude Code sessions: "+strings.Join(claude, ", "))
	}
	if hidden > 0 {
		footer = append(footer, fmt.Sprintf("%d system/app listeners hidden (ups -a to show)", hidden))
	}
	if len(footer) > 0 {
		fmt.Fprintln(w, "\n"+strings.Join(footer, "\n"))
	}
}

// infraNotes: DDEV's router and ssh-agent left up after the last site
// stopped. They aren't listed, so say so once, below the table.
func infraNotes(all []ups.Item) []string {
	infra, sites := false, false
	for _, it := range all {
		infra = infra || ups.IsDDEVInfra(it)
		sites = sites || it.Kind == "ddev" || ups.IsDDEVSiteContainer(it)
	}
	if infra && !sites {
		return []string{"⚠ DDEV's router is running with no site up (ddev poweroff)"}
	}
	return nil
}

// warnings are one-line notes about things you probably want to act on:
// forgotten servers, deleted folders, dev servers pushed off their port.
func warnings(items, all []ups.Item) []string {
	var out []string
	for _, it := range items {
		kill := "kill " + strings.Trim(fmt.Sprint(it.PIDs), "[]")
		switch {
		case it.Orphaned:
			if len(it.OrphanedPIDs) > 0 { // not the live processes sharing its folder
				kill = "kill " + strings.Trim(fmt.Sprint(it.OrphanedPIDs), "[]")
			}
			out = append(out, fmt.Sprintf("⚠ %s: left running, the terminal that started it is gone (%s)", it.Name, kill))
		case it.FolderMissing:
			out = append(out, fmt.Sprintf("⚠ %s: its folder was deleted (%s)", it.Name, kill))
		}
		if it.ExpectedPort != 0 && len(it.Ports) > 0 {
			got := it.BumpedTo
			if got == 0 {
				got = it.Ports[0].Port
			}
			msg := fmt.Sprintf("⚠ %s: wanted :%d, got :%d", it.Name, it.ExpectedPort, got)
			if by := ups.ByPort(all, it.ExpectedPort); len(by) > 0 {
				msg += fmt.Sprintf(" (:%d is used by %s)", it.ExpectedPort, by[0].Name)
			} else if portFree(it.ExpectedPort) {
				msg += fmt.Sprintf(" (:%d is free now; restart to get it)", it.ExpectedPort)
			} else {
				// lsof sees only your processes: root's or another user's
				// listener holds it.
				msg += fmt.Sprintf(" (:%d is taken by a process ups can't see)", it.ExpectedPort)
			}
			out = append(out, msg)
		}
	}
	return out
}

// portFree: nothing accepts connections on the port, on IPv4 or IPv6.
func portFree(port int) bool {
	for _, host := range []string{"127.0.0.1", "::1"} {
		c, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 150*time.Millisecond)
		if err == nil {
			c.Close()
			return false
		}
	}
	return true
}

// extraPorts counts ports beyond the one shown in the URL column.
func extraPorts(it ups.Item) int {
	n := 0
	for _, p := range it.Ports {
		if p.URL != it.URL {
			n++
		}
	}
	return n
}

// printDetail shows everything known about one item. With port != 0 it's the
// `ups port` view, headed by that port; otherwise the `-v` view.
func printDetail(w io.Writer, it ups.Item, port int, home string, ddevSites []string, all []ups.Item) {
	role, portURL := "", ""
	for _, p := range it.Ports {
		if p.Port == port {
			portURL = p.URL
			if p.Role != "web" {
				role = " (" + p.Role + " port)"
			}
		}
	}
	url := it.URL
	if it.Internal {
		url = portURL // infra has no "main" URL; show the one asked about
	}
	if port != 0 {
		fmt.Fprintf(w, ":%d%s → %s\n", port, role, it.Name)
	} else {
		fmt.Fprintln(w, it.Name)
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	field := func(k, v string) {
		if v != "" {
			fmt.Fprintf(tw, "  %s\t%s\n", k, v)
		}
	}
	kind := it.Kind
	if it.Internal {
		kind += ", infrastructure"
	}
	field("kind", kind)
	if it.Class != "" && it.Class != "system" {
		field("class", it.Class)
	}
	field("url", url)
	for _, p := range it.Ports {
		if p.URL == url && p.LANURL != "" {
			field("lan", p.LANURL+"  (from your phone or another device)")
		}
	}
	if it.Internal && it.Name == "ddev-router" && len(ddevSites) > 0 {
		field("serves", "DDEV sites: "+strings.Join(ddevSites, ", "))
	}
	field("runs", strings.Join(it.Runs, ", "))
	if it.Script != "" {
		field("script", it.Script+" (package.json)")
	}
	field("started by", it.LaunchedBy)
	field("terminal", it.Terminal)
	field("pid", joinInts(it.PIDs))
	field("folder", prettyPath(it.Path, home))
	if g := it.Git; g != nil {
		v := prettyPath(g.Root, home) + " @ " + g.Branch
		if g.Worktree {
			v += " (worktree of " + prettyPath(g.MainRoot, home) + ")"
		}
		field("git", v)
	}
	if it.Started != nil {
		field("started", it.Started.Format("2006-01-02 15:04")+" ("+ago(time.Since(*it.Started))+" ago)")
	}
	field("status", it.Status)
	field("image", it.Image)
	field("command", shortHome(it.Command, home))
	field("stop", it.Stop)
	tw.Flush()

	if len(it.Ports) > 0 && !it.Internal {
		fmt.Fprintln(w, "  ports")
		var buf strings.Builder
		pw := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0)
		for _, p := range it.Ports {
			fmt.Fprintf(pw, "    :%d\t%s\t%s\t%s\n", p.Port, p.Role, httpSummary(p.HTTP), bindNote(p))
		}
		pw.Flush()
		for _, line := range strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n") {
			fmt.Fprintln(w, strings.TrimRight(line, " "))
		}
	}
	for _, n := range warnings([]ups.Item{it}, all) {
		fmt.Fprintln(w, "  "+n)
	}
}

// httpSummary: `200 "Page title"`, `404 application/json`, `not HTTP`.
func httpSummary(h *ups.HTTPInfo) string {
	switch {
	case h == nil:
		return ""
	case h.NotHTTP:
		return "not HTTP"
	case h.Title != "":
		return fmt.Sprintf("%d %q", h.Status, h.Title)
	case h.ContentType != "":
		return fmt.Sprintf("%d %s", h.Status, h.ContentType)
	}
	return strconv.Itoa(h.Status)
}

// bindNote flags binds that surprise: IPv6-only localhost (127.0.0.1 is
// refused) and all-interfaces (reachable from the network).
func bindNote(p ups.Port) string {
	switch {
	case p.LANURL != "":
		return "open to network: " + p.LANURL
	case len(p.Bind) > 0 && exposedBind(p.Bind):
		return "open to network"
	case len(p.Bind) == 1 && p.Bind[0] == "::1":
		return "[::1] only (127.0.0.1 won't connect)"
	}
	return ""
}

func exposedBind(binds []string) bool {
	for _, b := range binds {
		switch b {
		case "*", "0.0.0.0", "::":
			return true
		}
	}
	return false
}

func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func joinInts(ns []int) string {
	s := make([]string, len(ns))
	for i, n := range ns {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, ", ")
}

// pids shows the first PID and how many more are merged into the row.
func pids(ps []int) string {
	switch len(ps) {
	case 0:
		return ""
	case 1:
		return strconv.Itoa(ps[0])
	}
	return fmt.Sprintf("%d +%d", ps[0], len(ps)-1)
}

var worktreeRe = regexp.MustCompile(`/\.claude/worktrees/([^/]+)`)

// prettyPath shortens $HOME to ~ and ".claude/worktrees/agent-a0ce567bf89…" to "⎇agent-a0ce567".
func prettyPath(p, home string) string {
	if home != "" && (p == home || strings.HasPrefix(p, home+"/")) {
		p = "~" + strings.TrimPrefix(p, home)
	}
	return worktreeRe.ReplaceAllStringFunc(p, func(m string) string {
		name := worktreeRe.FindStringSubmatch(m)[1]
		if len(name) > 13 {
			name = name[:13]
		}
		return "/⎇" + name
	})
}
