package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/xavortm/ups/internal/ups"
)

// How long stopped processes get to exit after SIGTERM.
const stopWait = 5 * time.Second

// cmdStop stops the dev items of the given projects or ports (or all of
// them with --all). Only class "dev" items are stopped; apps, services and
// agent CLIs found there are listed as left running, so you see why.
func cmdStop(targets []string, opt options, home string, stdout, stderr io.Writer) int {
	if opt.quiet {
		stdout = io.Discard // -q: exit status only; errors still go to stderr
	}
	items := ups.Collect(context.Background(), ups.Options{Home: home, NoProbe: true})
	picked, skipped, poweroff, err := selectStop(items, targets, opt.all, ups.HaveDDEV(), home)
	if err != nil {
		fmt.Fprintf(stderr, "ups: %v\n", err)
		return exitUsage
	}
	plan := ups.PlanStop(picked, poweroff)
	if plan.Empty() {
		fmt.Fprintln(stdout, "Nothing to stop.")
		printStopRows(stdout, "Left running (not dev servers):", skipped, home)
		return exitNotFound
	}

	head := "Stopping:"
	if opt.dryRun {
		head = "Would stop:"
	}
	// Show what will run: under poweroff, sites go with `ddev poweroff`.
	rows, sites := []ups.Item{}, false
	for _, it := range picked {
		if poweroff && (it.Kind == "ddev" || ups.IsDDEVSiteContainer(it)) {
			it.Stop, sites = "ddev poweroff", true
		}
		rows = append(rows, it)
	}
	if poweroff && !sites {
		rows = append(rows, ups.Item{Name: "DDEV", Stop: "ddev poweroff"})
	}
	printStopRows(stdout, head, rows, home)
	printStopRows(stdout, "Left running (not dev servers):", skipped, home)
	if opt.dryRun {
		return exitFound
	}
	if err := plan.Run(context.Background(), stopWait); err != nil {
		fmt.Fprintf(stderr, "ups: %v\n", err)
		return exitNotFound
	}
	fmt.Fprintln(stdout, "Done.")
	return exitFound
}

// selectStop picks the items to stop and the ones left alone. A DDEV site is
// stopped with `ddev stop`, except under --all, where `ddev poweroff` also
// takes down the router and ssh-agent.
func selectStop(items []ups.Item, targets []string, all, ddev bool, home string) (picked, skipped []ups.Item, poweroff bool, err error) {
	// One row per item: `ups stop . :5173` names vite twice, once whole and
	// once narrowed to the port; the whole one wins.
	at := map[string]int{}
	consider := func(it ups.Item, explicit bool) {
		if (it.Kind == "claude" || it.Internal || it.System) && !explicit {
			return
		}
		if it.Internal { // named by port (DDEV's router on :80): say what it is
			it.Stop = ""
		}
		key := it.Key()
		if it.Stop == "" {
			if _, ok := at[key]; !ok {
				at[key] = -1
				skipped = append(skipped, it)
			}
			return
		}
		switch i, ok := at[key]; {
		case !ok:
			at[key] = len(picked)
			picked = append(picked, it)
		case i >= 0 && it.Kind == "process":
			// `ups stop :5173 :6006`: both narrowed parts of one item.
			pids := slices.Clone(picked[i].PIDs)
			for _, p := range it.PIDs {
				if !slices.Contains(pids, p) {
					pids = append(pids, p)
				}
			}
			slices.Sort(pids)
			picked[i].PIDs = pids
			picked[i].Stop = "kill " + strings.Trim(fmt.Sprint(pids), "[]")
		}
	}

	if all {
		for _, it := range items {
			if ups.IsDDEVInfra(it) && !ddev {
				// No ddev CLI for `ddev poweroff`: stop DDEV's router and
				// ssh-agent like the rest of its containers.
				it.Internal, it.Stop = false, "docker stop "+it.Container
			}
			consider(it, false)
			poweroff = poweroff || ddev && (it.Kind == "ddev" || ups.IsDDEVInfra(it))
		}
		return picked, skipped, poweroff, nil
	}
	for _, t := range targets {
		if port, ok := portArg(t); ok && !strings.HasPrefix(t, ":") {
			if fi, err := os.Stat(t); err == nil && fi.IsDir() {
				return nil, nil, false, fmt.Errorf("%s is both a port and a folder here; say :%d or ./%s", t, port, t)
			}
		}
		if port, ok := portArg(t); ok {
			for _, it := range ups.ByPort(items, port) {
				consider(it.OnPort(port), true) // you named the port: say what's on it
			}
			continue
		}
		in, root, err := scoped(items, t, home)
		if err != nil {
			return nil, nil, false, err
		}
		// Listing a subfolder shows its whole repo; stopping one stops only
		// what runs in it, or above it (a server at the repo root serves
		// it too): `ups stop apps/site` leaves apps/publisher running.
		abs, _ := ups.Clean(t)
		own := slices.DeleteFunc(slices.Clone(in), func(it ups.Item) bool {
			return !(it.Path == abs || within(it.Path, abs))
		})
		if len(own) > 0 {
			// A server above it (`turbo dev` at the root) runs other apps
			// too: `ups stop apps/site` stops only what runs in apps/site.
			in = own
		} else {
			// Nothing runs in the folder itself (`ups stop src`): the server
			// above it is the one serving it.
			in = slices.DeleteFunc(in, func(it ups.Item) bool { return !within(abs, it.Path) })
		}
		if err := oneProject(in, root, home); err != nil {
			return nil, nil, false, err
		}
		for _, it := range in {
			consider(it, false)
		}
	}
	return picked, skipped, false, nil
}

// oneProject refuses a folder that holds several projects ($HOME, ~/code):
// stopping everything needs `--all` spelled out, not `ups stop ~`.
func oneProject(in []ups.Item, root, home string) error {
	many := fmt.Errorf("%s holds several projects; name one, or stop everything with: ups stop --all",
		prettyPath(root, home))
	if root == "/" || root == strings.TrimSuffix(home, "/") || ups.IsTempRoot(root) {
		return many
	}
	if isProject(root) {
		// A repo or a folder with a project file is one project, even with
		// servers in client/ and server/; only separate repos in it differ.
		repos := map[string]bool{}
		for _, it := range in {
			if it.Git != nil && it.Kind != "claude" {
				repos[it.Git.Root] = true
			}
		}
		if len(repos) > 1 {
			return many
		}
		return nil
	}
	// Any other folder (~/code, a scratch folder): each server belongs to
	// the outermost project folder on its way down (personal/ups and
	// personal/llmtodo are two; a monorepo's packages are one), or else to
	// its top-level folder.
	projects := map[string]bool{}
	for _, it := range in {
		if it.Kind != "claude" && it.Path != root { // a server at the root is the root's
			projects[projectUnder(it.Path, root)] = true
		}
	}
	if len(projects) > 1 {
		return many
	}
	return nil
}

// projectUnder returns the outermost project folder between root and path,
// or the first folder under root on the way to path.
func projectUnder(path, root string) string {
	segs := strings.Split(strings.TrimPrefix(path, root+"/"), "/")
	dir := root
	for _, s := range segs {
		dir = filepath.Join(dir, s)
		if isProject(dir) {
			return dir
		}
	}
	return filepath.Join(root, segs[0])
}

// within: path is inside dir.
func within(path, dir string) bool {
	return dir != "" && strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}

// isProject: a folder that is one project: a git repo or one with a
// project file in it.
func isProject(dir string) bool {
	for _, f := range []string{".git", "package.json", "go.mod", "Cargo.toml", "pyproject.toml",
		"compose.yaml", "compose.yml", "docker-compose.yml", "mise.toml", "composer.json", "Gemfile"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			return true
		}
	}
	return false
}

// portArg reads "5173" or ":5173" as a port.
func portArg(s string) (int, bool) {
	s = strings.TrimPrefix(s, ":")
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return 0, false
	}
	p, err := strconv.Atoi(s)
	return p, err == nil && p >= 1 && p <= 65535
}

func printStopRows(w io.Writer, head string, items []ups.Item, home string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintln(w, head)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, it := range items {
		what := it.Stop
		switch {
		case what != "":
		case ups.IsDDEVInfra(it):
			what = strings.Join(it.Runs, ", ") + " (DDEV's; stop it with: ddev poweroff)"
		case it.Internal:
			what = strings.Join(it.Runs, ", ") + " (infrastructure)"
		default:
			what = strings.Join(it.Runs, ", ") + " (" + it.Class + ")"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", it.Name, what, prettyPath(it.Path, home))
	}
	tw.Flush()
}
