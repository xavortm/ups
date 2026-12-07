// Package ups collects "what's running locally" from several sources
// (listening processes, Docker containers, DDEV sites) into one list.
package ups

import (
	"context"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Item is one running thing you can reach: a DDEV site, a container, or a
// group of processes sharing a folder. Its JSON form is what `ups --json`
// prints, so field names are a public interface: add, don't rename.
type Item struct {
	Name string `json:"name"`
	Kind string `json:"kind"` // "ddev", "docker", "process" or "claude"
	// Class: what it is to you. "dev" (a dev server, watcher, or a compose
	// project's container or DDEV site: safe to stop), "service" (a Homebrew
	// service, or a container outside a project), "app" (a .app bundle),
	// "tool" (an agent or CLI you run, Claude Code) or "system" (the OS's,
	// or infrastructure).
	Class string `json:"class"`
	// Stop: the shell command that stops it; set for class "dev" only.
	Stop string `json:"stop,omitempty"`
	// A "process" item may have no ports: a watcher like `tsc --watch`.
	URL       string     `json:"url,omitempty"`       // the one to open; best of Ports
	Ports     []Port     `json:"ports,omitempty"`     // best first
	Runs      []string   `json:"runs,omitempty"`      // e.g. ["vite", "workerd"], ["ddev wordpress"]
	PIDs      []int      `json:"pids,omitempty"`      // processes only
	Command   string     `json:"command,omitempty"`   // full command line of the process serving URL
	Image     string     `json:"image,omitempty"`     // docker only
	Container string     `json:"container,omitempty"` // docker only: the container's name
	Started   *time.Time `json:"started,omitempty"`   // processes only; earliest in the group
	Path      string     `json:"path,omitempty"`      // project folder (or .app for GUI apps)
	Git       *Git       `json:"git,omitempty"`
	Status    string     `json:"status,omitempty"`

	// Where it came from (processes only).
	LaunchedBy string `json:"launched_by,omitempty"` // the command you typed, e.g. "mise run play"
	Script     string `json:"script,omitempty"`      // package.json script, e.g. "dev"
	Terminal   string `json:"terminal,omitempty"`    // "herdr w4:p8", "tmux %3", "Claude Code (x)", "launchd <label>"
	// Orphaned: the terminal or command that started it is gone, so it's
	// easy to forget about. Stop it with `kill <pid>`.
	Orphaned bool `json:"orphaned,omitempty"`
	// OrphanedPIDs: which of PIDs were left running; the item may also hold
	// a live process from the same folder, which must not be killed.
	OrphanedPIDs []int `json:"orphaned_pids,omitempty"`
	// FolderMissing: its working folder was deleted (e.g. a removed worktree).
	FolderMissing bool `json:"folder_missing,omitempty"`
	// ExpectedPort: the port its dev tool asked for (flag, config or default)
	// when it ended up on another one because that port was taken.
	ExpectedPort int `json:"expected_port,omitempty"`
	// BumpedTo: the port that tool got instead (not always the item's URL:
	// storybook bumped to 6007 next to a vite on 5173).
	BumpedTo int `json:"bumped_to,omitempty"`
	// System: outside $HOME (AirPlay, Raycast, …). Hidden unless --all.
	System bool `json:"system,omitempty"`
	// Internal: infrastructure such as the DDEV router or OrbStack's port
	// proxy. Never listed; only reported by `ups port`.
	Internal bool `json:"internal,omitempty"`

	ddevSite  string        // docker containers belonging to a DDEV site, merged in Collect
	ancestors map[int][]int // processes only: pid -> its ancestors, for OnPort
	holders   map[int][]int // processes only: port -> every pid listening on it
	key       string        // processes only: what groups them (folder, or one pid)
	runtime   bool          // container runtime proxy; lowest priority in ByPort
}

// Port is one listening port of an item.
type Port struct {
	Port int    `json:"port"`
	URL  string `json:"url"`
	// Role: "web", "db", "cache", "mail", "inspector" (Node debugger),
	// "ephemeral" (OS-assigned, usually internal) or "other".
	Role string `json:"role"`
	// Bind: addresses it listens on: "127.0.0.1", "::1", "*" (all interfaces).
	// "::1" alone means http://127.0.0.1:<port> is refused.
	Bind   []string  `json:"bind,omitempty"`
	LANURL string    `json:"lan_url,omitempty"` // when bound to all interfaces: URL from another device
	HTTP   *HTTPInfo `json:"http,omitempty"`    // answer to GET /; absent if not probed or timed out
	PID    int       `json:"pid,omitempty"`     // processes only: the process listening on it
}

// Options controls collection.
type Options struct {
	Home string // processes outside this folder are marked System
	// NoProbe skips the HTTP probe of ports (faster, no requests sent).
	NoProbe bool
}

// Collect runs all collectors concurrently. A source whose CLI is missing or
// fails is skipped, so ups still works without Docker or DDEV installed.
func Collect(ctx context.Context, opt Options) []Item {
	collectors := []func(context.Context, Options) ([]Item, error){
		collectDDEV, collectDocker, collectProcesses,
	}
	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		items []Item
	)
	for _, c := range collectors {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := c(ctx, opt)
			if err != nil {
				return
			}
			mu.Lock()
			items = append(items, got...)
			mu.Unlock()
		}()
	}
	wg.Wait()

	items = mergeDDEV(items)
	for i := range items {
		items[i].Stop = stopCommand(items[i])
	}
	setLAN(items, lanIP())
	git := gitCache{home: opt.Home, m: map[string]*Git{}}
	for i := range items {
		if !items[i].FolderMissing {
			// A deleted worktree's folder has no .git, and the walk up
			// would land in the main checkout's.
			items[i].Git = git.info(items[i].Path)
		}
	}

	// DDEV and Docker first, then processes; within a kind, by folder so a
	// repo's processes sit together.
	kindOrder := map[string]int{"ddev": 0, "docker": 1, "process": 2, "claude": 3}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.Kind != b.Kind {
			return kindOrder[a.Kind] < kindOrder[b.Kind]
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.Name < b.Name
	})
	return items
}

// mergeDDEV folds a DDEV site's containers (web, db) into the site's item so
// their host ports (e.g. the MySQL port) belong to the site. Containers whose
// site isn't in the list (DDEV CLI missing) stay as plain docker items.
func mergeDDEV(items []Item) []Item {
	sites := map[string]int{}
	for i, it := range items {
		if it.Kind == "ddev" {
			sites[it.Name] = i
		}
	}
	merged := func(it Item) (int, bool) {
		i, ok := sites[it.ddevSite]
		return i, ok && it.ddevSite != ""
	}
	for _, it := range items {
		if i, ok := merged(it); ok {
			items[i].Ports = append(items[i].Ports, it.Ports...)
		}
	}
	kept := make([]Item, 0, len(items))
	for _, it := range items {
		if _, ok := merged(it); !ok {
			kept = append(kept, it)
		}
	}
	return kept
}

// run executes a CLI with a timeout. It returns stdout even when the exit code
// is non-zero, because lsof exits 1 when some processes can't be inspected.
func run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if _, err := exec.LookPath(name); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	// A UTF-8 locale, whatever ups was started with (launchd, `env -i`):
	// without one lsof writes a Cyrillic folder name as \xd0\x9f… escapes.
	cmd.Env = append(os.Environ(), "LC_ALL=en_US.UTF-8")
	out, err := cmd.Output()
	if len(out) > 0 {
		return out, nil
	}
	return out, err
}

// hostOf returns the address part of "127.0.0.1:6006", "*:80" or "[::1]:3000"
// ("127.0.0.1", "*", "::1").
func hostOf(addr string) string {
	i := strings.LastIndex(addr, ":")
	if i < 0 {
		return ""
	}
	return strings.Trim(addr[:i], "[]")
}

// portOf returns the port from "127.0.0.1:6006", "*:80" or "[::1]:3000".
func portOf(addr string) (int, bool) {
	i := strings.LastIndex(addr, ":")
	if i < 0 {
		return 0, false
	}
	p, err := strconv.Atoi(addr[i+1:])
	return p, err == nil
}

// Key identifies the item among one collection's items: two system `node`
// processes in "/" share a name and path but not a key. OnPort's narrowed
// copy keeps the key of the item it came from.
func (it Item) Key() string {
	if it.key != "" {
		return it.key
	}
	return strings.Join([]string{it.Kind, it.Class, it.Name, it.Container, it.Path}, "\x00")
}
