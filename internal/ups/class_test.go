package ups

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestProcessClass(t *testing.T) {
	home := "/Users/a"
	for _, c := range []struct {
		name string
		p    proc
		want string
	}{
		{"vite", proc{listener: listener{ports: []int{5173}}, cwd: home + "/code/p", exe: "node",
			args: "node /x/node_modules/vite/bin/vite.js"}, "dev"},
		{"node server by name, outside $HOME", proc{listener: listener{ports: []int{4466}},
			cwd: "/private/tmp/claude-501/s/1/scratchpad", exe: "node", args: "node serve.mjs 4466"}, "dev"},
		{"go run binary", proc{listener: listener{ports: []int{8080}}, cwd: home + "/code/api",
			exe: filepath.Join(os.TempDir(), "go-build123/b001/exe/api"), args: "api"}, "dev"},
		{"another user's temp folder", proc{listener: listener{ports: []int{8081}}, cwd: "/private/var/folders/zz/zyxv/T",
			exe: "/private/var/folders/zz/zyxv/T/updater", args: "updater"}, "system"},
		{"./bin/server", proc{listener: listener{ports: []int{8082}}, cwd: home + "/code/api",
			exe: home + "/code/api/bin/server", args: "./bin/server"}, "dev"},
		{"next-server", proc{listener: listener{cmd: "next-server", ports: []int{3000}}, cwd: home + "/code/app",
			exe: "next-server (v15.1.0)", args: "next-server (v15.1.0)"}, "dev"},
		{"cargo build", proc{listener: listener{ports: []int{3000}}, cwd: home + "/code/rs/crates/web",
			exe: home + "/code/rs/target/debug/web", args: "web"}, "dev"},
		{"watcher", proc{cwd: home + "/code/w", exe: "node", args: "node tsc --watch"}, "dev"},
		{"agent CLI from a cask", proc{listener: listener{ports: []int{51486}}, cwd: home + "/code/p",
			exe: "/opt/homebrew/Caskroom/antigravity-cli/1.5.22,1/antigravity", args: "/opt/homebrew/Caskroom/antigravity-cli/1.5.22,1/antigravity"}, "tool"},
		{"brew postgres", proc{listener: listener{ports: []int{5432}}, cwd: "/opt/homebrew/var/postgresql@17",
			exe: "/opt/homebrew/opt/postgresql@17/bin/postgres"}, "service"},
		{"app", proc{listener: listener{ports: []int{7878}}, cwd: "/",
			exe: home + "/Applications/llmtodo.app/Contents/MacOS/llmtodo"}, "app"},
		{"claude", proc{listener: listener{cmd: "claude", ports: []int{55112}}, cwd: home + "/code/x", exe: "claude"}, "tool"},
		{"rapportd", proc{listener: listener{ports: []int{49312}}, cwd: "/", exe: "/usr/libexec/rapportd"}, "system"},
		{"brew php-fpm from /", proc{listener: listener{ports: []int{9000}}, cwd: "/",
			exe: "/opt/homebrew/opt/php/sbin/php-fpm"}, "service"},
		{"brew rabbitmq on beam.smp", proc{listener: listener{ports: []int{5672}}, cwd: "/opt/homebrew/var/lib/rabbitmq",
			exe: "/opt/homebrew/Cellar/erlang/28/lib/erlang/erts/bin/beam.smp"}, "service"},
		{"brew mailpit from /", proc{listener: listener{ports: []int{8025}}, cwd: "/",
			exe: "/opt/homebrew/opt/mailpit/bin/mailpit"}, "service"},
		{"LaunchAgent daemon in ~/.local/bin", proc{listener: listener{ports: []int{7777}}, cwd: "/",
			exe: home + "/.local/bin/syncd"}, "tool"},
		{"LaunchAgent on mise node", proc{listener: listener{ports: []int{7778}}, cwd: "/",
			exe: home + "/.local/share/mise/installs/node/26/bin/node", args: "node daemon.js"}, "tool"},
		{"brew node in a project", proc{listener: listener{ports: []int{3000}}, cwd: home + "/code/p",
			exe: "/opt/homebrew/bin/node", args: "node server.js"}, "dev"},
		{"started by Claude from /", proc{listener: listener{ports: []int{8000}}, cwd: "/", exe: "python3",
			args: "python3 -m http.server", claude: true}, "dev"},
	} {
		if got := processClass(c.p, home); got != c.want {
			t.Errorf("%s: class %q, want %q", c.name, got, c.want)
		}
	}
}

// Servers an agent ran from its scratchpad were hidden as system listeners:
// ps gives the executable as typed ("node") and the folder is in /tmp.
func TestTempFolderServersAreYours(t *testing.T) {
	home := "/Users/a"
	dir := "/private/tmp/claude-501/s/1/scratchpad"
	got := groupProcesses([]proc{
		{listener: listener{pid: 1, cmd: "node", ports: []int{4466}}, cwd: dir, exe: "node", args: "node serve.mjs 4466"},
		{listener: listener{pid: 2, cmd: "node", ports: []int{4467}}, cwd: dir, exe: "node", args: "node serve2.mjs 4467"},
	}, home)
	if len(got) != 1 {
		t.Fatalf("want one item for the folder, got %+v", got)
	}
	it := got[0]
	if it.System || it.Name != "scratchpad" || it.Class != "dev" || !reflect.DeepEqual(it.PIDs, []int{1, 2}) {
		t.Errorf("item = %+v", it)
	}
}

func TestGroupKeepsClassesApart(t *testing.T) {
	home := "/Users/a"
	got := groupProcesses([]proc{
		{listener: listener{pid: 1, cmd: "node", ports: []int{5173}}, cwd: home + "/code/q", exe: "node", args: "node vite.js"},
		{listener: listener{pid: 2, cmd: "antigravity", ports: []int{51486}}, cwd: home + "/code/q",
			exe: "/opt/homebrew/Caskroom/antigravity-cli/1/antigravity"},
	}, home)
	if len(got) != 2 || got[0].Class != "dev" || got[1].Class != "tool" {
		t.Fatalf("an agent CLI must not merge into the dev server: %+v", got)
	}
}

func TestStopCommandAndPlan(t *testing.T) {
	items := []Item{
		{Name: "pg", Kind: "process", Class: "dev", PIDs: []int{10, 11}},
		{Name: "q", Kind: "docker", Class: "dev", Container: "q-api-1"},
		{Name: "q", Kind: "docker", Class: "dev", Container: "q-db-1"},
		{Name: "site", Kind: "ddev", Class: "dev"},
		{Name: "llmtodo", Kind: "process", Class: "app", PIDs: []int{20}},
		{Name: "agent", Kind: "process", Class: "tool", PIDs: []int{21}},
		{Name: "ddev-router", Kind: "docker", Class: "system", Container: "ddev-router", Internal: true},
	}
	want := []string{"kill 10 11", "docker stop q-api-1", "docker stop q-db-1", "ddev stop site", "", "", ""}
	for i := range items {
		items[i].Stop = stopCommand(items[i])
		if items[i].Stop != want[i] {
			t.Errorf("%s: stop %q, want %q", items[i].Name, items[i].Stop, want[i])
		}
	}

	p := PlanStop(items, false)
	if !reflect.DeepEqual(p, StopPlan{PIDs: []int{10, 11}, Containers: []string{"q-api-1", "q-db-1"}, Sites: []string{"site"}}) {
		t.Errorf("plan = %+v", p)
	}
	// Under poweroff the sites go with DDEV itself.
	if p := PlanStop(items, true); p.Sites != nil || !p.Poweroff {
		t.Errorf("poweroff plan = %+v", p)
	}
	if !PlanStop(items[4:], false).Empty() {
		t.Error("apps, tools and infra must never be in a plan")
	}
	if !IsDDEVInfra(items[6]) || IsDDEVInfra(items[1]) {
		t.Error("IsDDEVInfra")
	}
}

func TestOrphanedPIDsAndPortOwners(t *testing.T) {
	home := "/Users/a"
	got := groupProcesses([]proc{
		{listener: listener{pid: 111, cmd: "node", ports: []int{4321}}, cwd: home + "/code/x", exe: "node", args: "node astro.mjs dev", orphaned: true},
		{listener: listener{pid: 222, cmd: "node", ports: []int{5173}}, cwd: home + "/code/x", exe: "node", args: "node vite.js"},
	}, home)
	if len(got) != 1 {
		t.Fatalf("got %+v", got)
	}
	it := got[0]
	if !it.Orphaned || !reflect.DeepEqual(it.OrphanedPIDs, []int{111}) {
		t.Errorf("orphaned = %v %v", it.Orphaned, it.OrphanedPIDs)
	}
	owners := map[int]int{}
	for _, p := range it.Ports {
		owners[p.Port] = p.PID
	}
	if !reflect.DeepEqual(owners, map[int]int{4321: 111, 5173: 222}) {
		t.Errorf("port owners = %v", owners)
	}
}

// Agents, daemons and global installs on a runtime are never "dev", so
// `ups stop` can't take them down.
func TestDevNeedsEvidence(t *testing.T) {
	home := "/Users/a"
	mise := home + "/.local/share/mise/installs/node/26/bin/node"
	for _, c := range []struct {
		name string
		p    proc
		want string
	}{
		{"npm-installed Claude Code", proc{listener: listener{cmd: "node", ports: []int{55112}}, cwd: home + "/code/p", exe: mise,
			args: "node " + home + "/.local/share/mise/installs/node/26/lib/node_modules/@anthropic-ai/claude-code/cli.js"}, "tool"},
		// Agent CLIs listen on port 0: the OS picks a random high port.
		{"global gemini CLI", proc{listener: listener{ports: []int{50001}}, cwd: home + "/code/p", exe: mise,
			args: "node " + home + "/.local/share/mise/installs/node/26/lib/node_modules/@google/gemini-cli/dist/index.js"}, "tool"},
		{"npx MCP server Claude started", proc{listener: listener{ports: []int{8931}}, cwd: home + "/code/p", exe: mise, claude: true, mcp: true,
			args: "node " + home + "/.npm/_npx/abc/node_modules/.bin/some-mcp"}, "tool"},
		{"Gradle daemon", proc{listener: listener{ports: []int{50100}}, cwd: home + "/.gradle/daemon/8.5",
			exe: "/opt/homebrew/opt/openjdk/bin/java", args: "java -cp x org.gradle.launcher.daemon.bootstrap.GradleDaemon 8.5"}, "service"},
		{"turbo daemon", proc{cwd: home + "/code/mono", exe: home + "/code/mono/node_modules/turbo-darwin-arm64/bin/turbo",
			args: home + "/code/mono/node_modules/turbo-darwin-arm64/bin/turbo daemon --idle-time 4h0m0s"}, "tool"},
		{"kubectl watch", proc{cwd: home + "/code/p", exe: "/opt/homebrew/bin/kubectl", args: "kubectl get pods --watch"}, "tool"},
		{"vite behind -r", proc{listener: listener{ports: []int{5174}}, cwd: home + "/code/p", exe: mise,
			args: "node -r dotenv/config ./node_modules/vite/bin/vite.js"}, "dev"},
		{"monorepo script", proc{listener: listener{ports: []int{4000}}, cwd: home + "/code/mono/apps/api", exe: mise,
			args: "node " + home + "/code/mono/scripts/dev-server.mjs"}, "dev"},
	} {
		if got := processClass(c.p, home); got != c.want {
			t.Errorf("%s: class %q, want %q", c.name, got, c.want)
		}
	}
	if !isClaudeProc(proc{listener: listener{cmd: "node"}, exe: mise,
		args: "node /x/lib/node_modules/@anthropic-ai/claude-code/cli.js"}) {
		t.Error("npm Claude Code is Claude")
	}
}

func TestParseCommand(t *testing.T) {
	for args, want := range map[string]command{
		"node -r dotenv/config node_modules/vite/bin/vite.js dev": {raw: "node_modules/vite/bin/vite.js", prog: "node_modules/vite/bin/vite.js", next: "dev", script: true},
		"node --inspect-port 9230 server.js":                      {raw: "server.js", prog: "server.js", script: true},
		"python3 -m http.server 8000":                             {raw: "http.server", prog: "http.server", next: "8000", script: true},
		"node -e console.log(1)":                                  {raw: "node", prog: "node", next: "-e"},
		"/opt/homebrew/bin/hugo server":                           {raw: "/opt/homebrew/bin/hugo", prog: "hugo", next: "server"},
	} {
		if got := parseCommand(args); got != want {
			t.Errorf("parseCommand(%q) = %+v, want %+v", args, got, want)
		}
	}
	for args, want := range map[string]bool{
		"node /x/.local/share/mise/installs/node/26/bin/npx tsc --watch": true,
		"node /x/corepack/dist/pnpm.js dev":                              true,
		"node /x/node_modules/typescript/bin/tsc --watch":                false,
	} {
		if got := jsWrapper(args); got != want {
			t.Errorf("jsWrapper(%q) = %v", args, got)
		}
	}
}

func TestYours(t *testing.T) {
	home := "/Users/a"
	for path, want := range map[string]bool{
		home + "/code/p": true, home + "/code/p/.claude/worktrees/x": true, "/private/tmp/s": true,
		home + "/.gradle/daemon": false, home + "/.local/share/x": false, home + "/Library/pnpm/global": false,
		"/": false, home: true, // `cd ~ && python3 -m http.server`
	} {
		if got := yours(path, home); got != want {
			t.Errorf("yours(%q) = %v", path, got)
		}
	}
}

func TestDDEVSiteContainerStopsViaDDEV(t *testing.T) {
	defer func(f func() bool) { haveDDEV = f }(haveDDEV)
	haveDDEV = func() bool { return true }
	it := Item{Name: "ddev-site", Kind: "docker", Class: "dev", Container: "ddev-site-web", ddevSite: "site"}
	if it.Stop = stopCommand(it); it.Stop != "ddev stop site" {
		t.Errorf("stop = %q", it.Stop)
	}
	db := Item{Kind: "docker", Class: "dev", Container: "ddev-site-db", ddevSite: "site"}
	db.Stop = stopCommand(db)
	if p := PlanStop([]Item{it, db}, false); !reflect.DeepEqual(p, StopPlan{Sites: []string{"site"}}) {
		t.Errorf("plan = %+v", p)
	}
}

func TestAbsExe(t *testing.T) {
	for _, c := range [][3]string{
		{"./bin/server", "/Users/a/code/api", "/Users/a/code/api/bin/server"},
		{"node", "/Users/a/code/api", "node"},
		{"/opt/homebrew/bin/hugo", "/x", "/opt/homebrew/bin/hugo"},
	} {
		if got := absExe(c[0], c[1]); got != c[2] {
			t.Errorf("absExe(%q, %q) = %q", c[0], c[1], got)
		}
	}
}

func TestWatching(t *testing.T) {
	for args, want := range map[string]bool{
		"node /x/node_modules/vite/bin/vite.js build":           false, // one-shot build
		"node /x/node_modules/vite/bin/vite.js build --watch":   true,
		"node /x/node_modules/typescript/bin/tsc -b":            false,
		"node /x/node_modules/typescript/bin/tsc -w":            true,
		"node /x/node_modules/jest/bin/jest.js":                 false,
		"node /x/node_modules/vitest/vitest.mjs run":            false,
		"node /x/node_modules/vitest/vitest.mjs":                true, // vitest watches by default
		"node /x/node_modules/.bin/next dev":                    true,
		"node /x/node_modules/tsx/dist/cli.mjs watch src/a.ts":  true,
		"node /x/node_modules/nodemon/bin/nodemon.js server.js": true,
		"nvim vite.config.ts":                                   false,
		"node /x/node_modules/vitest/vitest.mjs --watch=false":  false,
		"node /x/node_modules/vitest/vitest.mjs --run":          false,
		"node /x/node_modules/jest/bin/jest.js --watchAll":      true,
	} {
		if got := watching(args, true); got != want { // in a terminal
			t.Errorf("watching(%q) = %v, want %v", args, got, want)
		}
	}
}

func TestBareVitestWithoutTerminalRunsOnce(t *testing.T) {
	if watching("node /x/node_modules/vitest/vitest.mjs", false) {
		t.Error("`pnpm test` from an agent (no TTY) runs once: not a watcher")
	}
	if !watching("node /x/node_modules/vitest/vitest.mjs watch", false) {
		t.Error("`vitest watch` watches anywhere")
	}
}

func TestClassifyDocker(t *testing.T) {
	home := "/Users/a"
	items := []Item{
		{Container: "app-db-1", Class: "dev", Path: home + "/code/app"},
		{Container: "ext-1", Class: "dev", Path: home + "/Library/Containers/com.docker.docker/x"},
		{Container: "mon-1", Class: "dev", Path: "/opt/monitoring"},
		{Container: "ddev-site-web", Class: "dev", ddevSite: "site"},
	}
	classifyDocker(items, home)
	for i, want := range []string{"dev", "service", "service", "dev"} {
		if items[i].Class != want {
			t.Errorf("%s: class %q, want %q", items[i].Container, items[i].Class, want)
		}
	}
}

func TestOnPortKeepsSupervisor(t *testing.T) {
	// nodemon (10) runs `sh -c node server.js` (15, not in the item), which
	// runs node (11) on :3000; vite (20) shares the folder.
	it := Item{Kind: "process", Class: "dev", PIDs: []int{10, 11, 20}, Stop: "kill 10 11 20",
		Ports:     []Port{{Port: 3000, PID: 11}, {Port: 5173, PID: 20}},
		ancestors: map[int][]int{10: {7}, 11: {15, 10, 7}, 20: {7}}}
	if got := it.OnPort(3000); !reflect.DeepEqual(got.PIDs, []int{10, 11}) || got.Stop != "kill 10 11" {
		t.Errorf(":3000 = %v %q", got.PIDs, got.Stop)
	}
	if got := it.OnPort(5173); !reflect.DeepEqual(got.PIDs, []int{20}) {
		t.Errorf(":5173 = %v", got.PIDs)
	}
}

func TestToolAliasesAndNotServing(t *testing.T) {
	for args, want := range map[string]string{
		"node /x/node_modules/.pnpm/@react-router+dev@7/node_modules/@react-router/dev/bin.js dev": "react-router",
		"node /x/node_modules/@remix-run/dev/dist/cli.js dev":                                      "remix",
		"node /x/node_modules/nuxi/bin/nuxi.mjs dev":                                               "nuxt",
		"next-server (v15.1.0)": "next",
	} {
		if got := detectTool(args, "node", ""); got != want {
			t.Errorf("detectTool(%q) = %q, want %q", args, got, want)
		}
	}
	login := proc{listener: listener{ports: []int{8976}}, cwd: "/Users/a/code/w", exe: "node",
		args: "node /x/node_modules/wrangler/bin/wrangler.js login"}
	if c := processClass(login, "/Users/a"); c == "dev" {
		t.Errorf("wrangler login is %q, not a dev server", c)
	}
}

func TestClassEdgeCases(t *testing.T) {
	home := "/Users/a"
	for _, c := range []struct {
		name string
		p    proc
		want string
	}{
		{"local wrangler login", proc{listener: listener{ports: []int{8976}}, cwd: home + "/code/p", exe: "node",
			args: "node " + home + "/code/p/node_modules/wrangler/bin/wrangler.js login"}, "tool"},
		{"vite in iCloud Drive", proc{listener: listener{ports: []int{5173}}, cwd: home + "/Library/Mobile Documents/com~apple~CloudDocs/site",
			exe: "node", args: "node ./node_modules/vite/bin/vite.js"}, "dev"},
		{"deno vite", proc{listener: listener{ports: []int{5173}}, cwd: home + "/code/d", exe: "deno",
			args: "deno run -A npm:vite"}, "dev"},
	} {
		if got := processClass(c.p, home); got != c.want {
			t.Errorf("%s: class %q, want %q", c.name, got, c.want)
		}
	}
	if isSystem(proc{cwd: home + "/Library/Mobile Documents/x", exe: "node"}, home) {
		t.Error("a folder in $HOME is never system")
	}
	for args, want := range map[string]string{"deno run -A npm:vite": "vite", "bun x vite": "vite", "bun run server.ts": "bun"} {
		if got := detectTool(args, strings.Fields(args)[0], ""); got != want {
			t.Errorf("detectTool(%q) = %q, want %q", args, got, want)
		}
	}
}

func TestPythonAppIsARuntime(t *testing.T) {
	home := "/Users/a"
	py := "/Library/Developer/CommandLineTools/Library/Frameworks/Python3.framework/Versions/3.9/Resources/Python.app/Contents/MacOS/Python"
	p := proc{listener: listener{ports: []int{8000}}, cwd: home + "/code/site", exe: py, args: py + " -m http.server"}
	if c := processClass(p, home); c != "dev" {
		t.Errorf("macOS python3 -m http.server: class %q, want dev", c)
	}
	if isHost(psRow{comm: py}) {
		t.Error("Python.app is not a host")
	}
}

func TestDashWOnlyForDevTools(t *testing.T) {
	for args, want := range map[string]bool{
		"python3 train.py -w 8":                      false, // workers
		"node scripts/sync.js -w":                    false,
		"node /x/node_modules/typescript/bin/tsc -w": true,
	} {
		if got := watching(args, true); got != want {
			t.Errorf("watching(%q) = %v, want %v", args, got, want)
		}
	}
}

func TestColdDevPortKeepsTheURL(t *testing.T) {
	home := "/Users/a"
	// vite's :5173 timed out (cold start), its workerd child answered HTML.
	got := groupProcesses([]proc{
		{listener: listener{pid: 1, cmd: "node", ports: []int{5173}}, cwd: home + "/code/pg", exe: "node", args: "node vite.js"},
		{listener: listener{pid: 2, cmd: "workerd", ports: []int{49450}}, cwd: home + "/code/pg", exe: home + "/code/pg/node_modules/.bin/workerd",
			args: "workerd serve", http: map[int]*HTTPInfo{49450: {Status: 200, ContentType: "text/html"}}},
	}, home)
	if len(got) != 1 || got[0].URL != "http://localhost:5173" {
		t.Errorf("URL = %q", got[0].URL)
	}
}

func TestBumpCheckUsesTheWholeItem(t *testing.T) {
	home := "/Users/a"
	// Nuxt's parent holds :3000; its child (also nuxt) holds Vite's HMR port.
	got := groupProcesses([]proc{
		{listener: listener{pid: 1, cmd: "node", ports: []int{3000}}, cwd: home + "/code/n", exe: "node", args: "node nuxi.mjs dev"},
		{listener: listener{pid: 2, cmd: "node", ports: []int{24678}}, cwd: home + "/code/n", exe: "node", args: "node nuxi.mjs dev",
			expected: 3000, bumped: 24678},
	}, home)
	if len(got) != 1 || got[0].ExpectedPort != 0 {
		t.Errorf("no bump when the item holds :3000: %+v", got[0])
	}
}

func TestNotDevFromHomeOrBrew(t *testing.T) {
	home := "/Users/a"
	mise := home + "/.local/share/mise/installs/node/26/bin/node"
	for _, c := range []struct {
		name string
		p    proc
		want string
	}{
		{"global CLI run from ~", proc{listener: listener{ports: []int{40003}}, cwd: home, exe: mise,
			args: "node " + home + "/.local/share/mise/installs/node/26/lib/node_modules/some-agent/cli.js"}, "tool"},
		{"cargo-installed binary from ~", proc{listener: listener{ports: []int{40004}}, cwd: home,
			exe: home + "/.cargo/bin/tool", args: home + "/.cargo/bin/tool"}, "tool"},
		{"firebase login on brew node in a project", proc{listener: listener{ports: []int{9005}}, cwd: home + "/code/p",
			exe: "/opt/homebrew/bin/node", args: "/opt/homebrew/bin/node /opt/homebrew/lib/node_modules/firebase-tools/lib/bin/firebase.js login"}, "tool"},
		{"server.js from ~ is still dev", proc{listener: listener{ports: []int{8000}}, cwd: home, exe: "node",
			args: "node server.js"}, "dev"},
	} {
		if got := processClass(c.p, home); got != c.want {
			t.Errorf("%s: class %q, want %q", c.name, got, c.want)
		}
	}
	for args, want := range map[string]bool{
		"node /x/node_modules/jest/bin/jest.js -w 4":             false, // --maxWorkers
		"node /x/node_modules/jest/bin/jest.js --watchAll=false": false,
		"node /x/node_modules/jest/bin/jest.js --no-watchAll":    false,
		"node /x/node_modules/vitest/vitest.mjs -w":              true,
	} {
		if got := watching(args, false); got != want {
			t.Errorf("watching(%q) = %v, want %v", args, got, want)
		}
	}
	for args, want := range map[string]bool{
		"bun run dev": true, "bun x vite": true, "bun --watch src/a.ts": false, "bun run src/a.ts": false,
	} {
		if got := jsWrapper(args); got != want {
			t.Errorf("jsWrapper(%q) = %v, want %v", args, got, want)
		}
	}
}

func TestOnPortLeavesSharedParent(t *testing.T) {
	// tsx watch dev.ts (10) starts vite (11, :5173) and storybook (12, :6006).
	it := Item{Kind: "process", Class: "dev", PIDs: []int{10, 11, 12}, Stop: "kill 10 11 12",
		Ports:     []Port{{Port: 5173, PID: 11}, {Port: 6006, PID: 12}},
		ancestors: map[int][]int{10: {7}, 11: {10, 7}, 12: {10, 7}}}
	if got := it.OnPort(6006); !reflect.DeepEqual(got.PIDs, []int{12}) {
		t.Errorf(":6006 = %v; the shared parent must stay", got.PIDs)
	}
}

func TestBunRunWatchIsARuntime(t *testing.T) {
	for args, want := range map[string]bool{"bun run --watch src/worker.ts": false, "bun run --hot dev": true} {
		if got := jsWrapper(args); got != want {
			t.Errorf("jsWrapper(%q) = %v, want %v", args, got, want)
		}
	}
}

func TestDDEVSiteWithoutCLI(t *testing.T) {
	defer func(f func() bool) { haveDDEV = f }(haveDDEV)
	haveDDEV = func() bool { return false }
	it := Item{Kind: "docker", Class: "dev", Container: "ddev-x-web", ddevSite: "x"}
	if it.Stop = stopCommand(it); it.Stop != "docker stop ddev-x-web" {
		t.Errorf("stop = %q", it.Stop)
	}
	if p := PlanStop([]Item{it}, false); !reflect.DeepEqual(p.Containers, []string{"ddev-x-web"}) {
		t.Errorf("plan = %+v", p)
	}
}

func TestOnPortTakesItsChildren(t *testing.T) {
	// wrangler (20, :8787) runs workerd (21); vite (30, :5173) is separate.
	it := Item{Kind: "process", Class: "dev", PIDs: []int{20, 21, 30}, Stop: "kill 20 21 30",
		Ports:     []Port{{Port: 8787, PID: 20}, {Port: 5173, PID: 30}},
		ancestors: map[int][]int{20: {1}, 21: {20, 1}, 30: {1}}}
	if got := it.OnPort(8787); !reflect.DeepEqual(got.PIDs, []int{20, 21}) {
		t.Errorf(":8787 = %v, want wrangler and workerd", got.PIDs)
	}
}

func TestExternalDriveIsYours(t *testing.T) {
	p := proc{listener: listener{ports: []int{5173}}, cwd: "/Volumes/Work/site", exe: "/opt/homebrew/bin/node",
		args: "node /Volumes/Work/site/node_modules/vite/bin/vite.js"}
	if got := processClass(p, "/Users/a"); got != "dev" {
		t.Errorf("class %q, want dev", got)
	}
}

func TestNotDevLoginsAndTestRuns(t *testing.T) {
	home := "/Users/a"
	for _, c := range []struct {
		name string
		p    proc
		want string
	}{
		{"pnpm vercel login", proc{listener: listener{ports: []int{51234}}, cwd: home + "/code/x", exe: "node",
			args: "node " + home + "/code/x/node_modules/vercel/dist/index.js login"}, "tool"},
		{"vitest run --browser", proc{listener: listener{ports: []int{63315}}, cwd: home + "/code/x", exe: "node",
			args: "node " + home + "/code/x/node_modules/vitest/vitest.mjs run --browser"}, "tool"},
		{"bare vitest without a terminal", proc{listener: listener{ports: []int{63315}}, cwd: home + "/code/x", exe: "node",
			args: "node " + home + "/code/x/node_modules/vitest/vitest.mjs"}, "tool"},
		{"vitest --ui in a terminal", proc{listener: listener{ports: []int{51204}}, cwd: home + "/code/x", exe: "node", tty: true,
			args: "node " + home + "/code/x/node_modules/vitest/vitest.mjs --ui"}, "dev"},
		{"vite dev", proc{listener: listener{ports: []int{5173}}, cwd: home + "/code/x", exe: "node",
			args: "node " + home + "/code/x/node_modules/vite/bin/vite.js"}, "dev"},
	} {
		if got := processClass(c.p, home); got != c.want {
			t.Errorf("%s: class %q, want %q", c.name, got, c.want)
		}
	}
}

func TestUserTempWhateverTMPDIR(t *testing.T) {
	out, err := exec.Command("getconf", "DARWIN_USER_TEMP_DIR").Output()
	if err != nil {
		t.Skip("no getconf")
	}
	dir := strings.TrimSuffix(strings.TrimSpace(string(out)), "/")
	t.Setenv("TMPDIR", "/private/tmp/elsewhere")
	exe := dir + "/go-build123/b001/exe/server"
	if !inTemp(exe) || !inTemp("/private"+exe) {
		t.Errorf("%s is your temp folder", exe)
	}
	if inTemp("/var/folders/zz/nobody/T/x") {
		t.Error("a missing or foreign temp folder isn't yours")
	}
}

func TestBestURLLooksPastADBPort(t *testing.T) {
	it := Item{Kind: "docker", Path: "/p", URL: "http://localhost:8080",
		Ports: []Port{{Port: 5432, Role: "db", URL: "postgres://localhost:5432"}, {Port: 8080, Role: "web", URL: "http://localhost:8080"}}}
	if got := BestURL([]Item{it}, "/p"); got != "http://localhost:8080" {
		t.Errorf("BestURL = %q", got)
	}
}

func TestServersWithoutAKnownTool(t *testing.T) {
	home := "/Users/a"
	mise := home + "/.local/share/mise/installs/node/26/bin/node"
	for _, c := range []struct {
		name string
		p    proc
		want string
	}{
		{"npx serve dist", proc{listener: listener{ports: []int{3000}}, cwd: home + "/code/site", exe: mise,
			args: "node " + home + "/.npm/_npx/9f/node_modules/serve/build/main.js dist"}, "dev"},
		{"gradle bootRun", proc{listener: listener{ports: []int{8080}}, cwd: home + "/code/api",
			exe: home + "/.local/share/mise/installs/java/21/bin/java", args: "java -cp build/classes com.example.App"}, "dev"},
		{"phoenix", proc{listener: listener{ports: []int{4000}}, cwd: home + "/code/web",
			exe: "/opt/homebrew/Cellar/erlang/27/lib/erlang/erts-15/bin/beam.smp", args: "beam.smp -- -root /opt/homebrew -- mix phx.server"}, "dev"},
		{"native tool on a random port", proc{listener: listener{ports: []int{58123}}, cwd: home + "/code/web",
			exe: "/opt/homebrew/bin/some-agent", args: "some-agent"}, "tool"},
		{"firebase login", proc{listener: listener{ports: []int{9005}}, cwd: home + "/code/p",
			exe: "/opt/homebrew/bin/firebase", args: "/opt/homebrew/bin/firebase login"}, "tool"},
	} {
		if got := processClass(c.p, home); got != c.want {
			t.Errorf("%s: class %q, want %q", c.name, got, c.want)
		}
	}
}

func TestOnPortKeepsAParentThatServes(t *testing.T) {
	// tsx (10) runs dev.ts (11, :3000), which spawns vite (12, :5173).
	it := Item{Kind: "process", Class: "dev", PIDs: []int{10, 11, 12}, Stop: "kill 10 11 12",
		Ports:     []Port{{Port: 3000, PID: 11}, {Port: 5173, PID: 12}},
		ancestors: map[int][]int{10: {1}, 11: {10, 1}, 12: {11, 10, 1}}}
	if got := it.OnPort(5173); !reflect.DeepEqual(got.PIDs, []int{12}) {
		t.Errorf(":5173 = %v, want only vite", got.PIDs)
	}
}

func TestVitestModeFollowsStdin(t *testing.T) {
	defer func(f func(int) bool) { interactive = f }(interactive)
	r := psRow{tty: true, args: "node /x/node_modules/vitest/vitest.mjs related src/a.ts"}
	interactive = func(int) bool { return false } // a git hook: stdin is /dev/null
	if ttyOf(1, r, nil) || watching(r.args, ttyOf(1, r, nil)) {
		t.Error("a hook's vitest runs once")
	}
	interactive = func(int) bool { return true }
	if !watching(r.args, ttyOf(1, r, nil)) {
		t.Error("vitest in a terminal watches")
	}
	if !ttyOf(1, psRow{tty: true, args: "node /x/node_modules/vite/bin/vite.js"}, nil) {
		t.Error("only vitest needs the stdin check")
	}
}

func TestYarnBerryIsAWrapper(t *testing.T) {
	for _, args := range []string{"node /p/.yarn/releases/yarn-4.1.0.cjs tsc --watch", "node /x/pnpm/bin/pnpm.cjs dev"} {
		if !jsWrapper(args) {
			t.Errorf("jsWrapper(%q) = false", args)
		}
	}
}

func TestGlobalToolServingAProject(t *testing.T) {
	home := "/Users/a"
	p := proc{listener: listener{ports: []int{8000}}, cwd: home + "/code/docs",
		exe:  home + "/.local/share/uv/tools/mkdocs/bin/python",
		args: home + "/.local/share/uv/tools/mkdocs/bin/python " + home + "/.local/bin/mkdocs serve"}
	if got := processClass(p, home); got != "dev" {
		t.Errorf("mkdocs serve: class %q, want dev", got)
	}
	p.claude = true // the same server started by Claude's shell is still dev
	if got := processClass(p, home); got != "dev" {
		t.Errorf("mkdocs serve from Claude: class %q, want dev", got)
	}
}

func TestOnPortTwoHolders(t *testing.T) {
	// Two vites on :5173 (127.0.0.1 and ::1) and storybook on :6006.
	it := Item{Kind: "process", Class: "dev", PIDs: []int{11, 12, 13}, Stop: "kill 11 12 13",
		Ports:     []Port{{Port: 5173, PID: 11}, {Port: 6006, PID: 13}},
		holders:   map[int][]int{5173: {11, 12}, 6006: {13}},
		ancestors: map[int][]int{11: {1}, 12: {1}, 13: {1}}}
	if got := it.OnPort(5173); !reflect.DeepEqual(got.PIDs, []int{11, 12}) {
		t.Errorf(":5173 = %v, want both vites", got.PIDs)
	}
}

func TestInspectorIsNotAPage(t *testing.T) {
	insp := &HTTPInfo{Status: 400, ContentType: "text/html"}
	api := &HTTPInfo{Status: 200, ContentType: "application/json"}
	if httpClass(insp, 9229) <= httpClass(api, 3007) {
		t.Error("the inspector's 400 must not rank above the API")
	}
	if role := processPortRole(9339, insp); role == "web" {
		t.Error("an inspector on another port isn't web")
	}
}

func TestJSONAPIIsWeb(t *testing.T) {
	api := &HTTPInfo{Status: 200, ContentType: "application/json"}
	if r := processPortRole(3017, api); r != "web" {
		t.Errorf("a JSON API on :3017 is %q, want web", r)
	}
	if r := processPortRole(58123, api); r == "web" {
		t.Error("a random port answering JSON stays a helper port")
	}
}

func TestOnPortSupervisorOfATwoPortServer(t *testing.T) {
	// nodemon (10) -> sh (15) -> node (11) on :3000 and its inspector :9229.
	it := Item{Kind: "process", Class: "dev", PIDs: []int{10, 11}, Stop: "kill 10 11",
		Ports:     []Port{{Port: 3000, PID: 11}, {Port: 9229, PID: 11}},
		holders:   map[int][]int{3000: {11}, 9229: {11}},
		ancestors: map[int][]int{10: {7}, 11: {15, 10, 7}}}
	if got := it.OnPort(3000); !reflect.DeepEqual(got.PIDs, []int{10, 11}) {
		t.Errorf(":3000 = %v, want the server and nodemon", got.PIDs)
	}
}

func TestOnPortChildWithItsOwnPort(t *testing.T) {
	// vite (20, :5173) runs workerd (21, :61234); storybook (30, :6006) is separate.
	it := Item{Kind: "process", Class: "dev", PIDs: []int{20, 21, 30}, Stop: "kill 20 21 30",
		holders:   map[int][]int{5173: {20}, 61234: {21}, 6006: {30}},
		ancestors: map[int][]int{20: {1}, 21: {20, 1}, 30: {1}}}
	if got := it.OnPort(5173); !reflect.DeepEqual(got.PIDs, []int{20, 21}) {
		t.Errorf(":5173 = %v, want vite and workerd", got.PIDs)
	}
}

func TestMCPServerThroughAWrapper(t *testing.T) {
	table := map[int]psRow{
		100: {comm: "claude"}, 200: {comm: "uvx"}, 300: {comm: "/bin/zsh"}, 400: {comm: "sh"},
	}
	if !mcpServer([]int{200, 100}, 100, table) {
		t.Error("uvx between Claude and the server: an MCP server")
	}
	if !mcpServer([]int{400, 200, 100}, 100, table) {
		t.Error("sh -c and npx between: still an MCP server")
	}
	if mcpServer([]int{300, 100}, 100, table) {
		t.Error("through Claude's zsh: your command, not an MCP server")
	}
}

func TestKeySeparatesPerPIDItems(t *testing.T) {
	a := Item{Kind: "process", Name: "node", Path: "/", key: "pid\x001"}
	b := Item{Kind: "process", Name: "node", Path: "/", key: "pid\x002"}
	if a.Key() == b.Key() {
		t.Error("two system node processes must not share a key")
	}
	if a.OnPort(1).Key() != a.Key() {
		t.Error("a narrowed copy keeps its item's key")
	}
}

func TestTunnelsAndClaudeDevServers(t *testing.T) {
	home := "/Users/a"
	for _, c := range []struct {
		name string
		p    proc
		want string
	}{
		{"ssh -L", proc{listener: listener{ports: []int{8080}}, cwd: home + "/code/app", exe: "/usr/bin/ssh",
			args: "ssh -N -L 8080:db:5432 host"}, "tool"},
		{"kubectl port-forward", proc{listener: listener{ports: []int{8081}}, cwd: home + "/code/app",
			exe: "/opt/homebrew/bin/kubectl", args: "kubectl port-forward svc/api 8081:80"}, "tool"},
		{"vite Claude runs through sh -c", proc{listener: listener{ports: []int{5173}}, cwd: home + "/code/app",
			exe: "node", claude: true, mcp: true, args: "node " + home + "/code/app/node_modules/vite/bin/vite.js"}, "dev"},
	} {
		if got := processClass(c.p, home); got != c.want {
			t.Errorf("%s: class %q, want %q", c.name, got, c.want)
		}
	}
}

func TestUnknownOnlyRanksHighOnDevPorts(t *testing.T) {
	api := &HTTPInfo{Status: 404, ContentType: "application/json"}
	if httpClass(nil, 24680) <= httpClass(api, 3000) {
		t.Error("a timed-out side port must not beat the API that answered")
	}
	if httpClass(nil, 3000) != 0 {
		t.Error("Next compiling on :3000 still ranks as a page")
	}
}

func TestScopeLeavesOutDeletedFolders(t *testing.T) {
	dir := t.TempDir()
	gone := Item{Kind: "process", Path: dir + "/.claude/worktrees/agent-x", FolderMissing: true}
	here := Item{Kind: "process", Path: dir}
	if got := Scope([]Item{gone, here}, dir, ""); len(got) != 1 || got[0].Path != dir {
		t.Errorf("Scope = %v: a deleted worktree's server belongs to no project", got)
	}
}

func TestVitestWorkersSkipLsof(t *testing.T) {
	defer func(f func(int) bool) { interactive = f }(interactive)
	calls := 0
	interactive = func(int) bool { calls++; return true }
	table := map[int]psRow{
		10: {tty: true, args: "node /x/node_modules/vitest/vitest.mjs"},
		11: {tty: true, ppid: 10, args: "node /x/node_modules/vitest/dist/workers/forks.js"},
	}
	ttyOf(11, table[11], table)
	if calls != 0 {
		t.Error("a fork-pool worker must not run lsof")
	}
	if !ttyOf(10, table[10], table) || calls != 1 {
		t.Error("the top vitest is checked once")
	}
}

func TestHiddenEnvIsNoOrphanWarning(t *testing.T) {
	// /usr/bin/python3 under launchd (a LaunchAgent): macOS shows no env.
	table := map[int]psRow{1: {comm: "launchd"}, 50: {ppid: 1, comm: "/usr/bin/python3", args: "/usr/bin/python3 -m http.server"}}
	p := proc{listener: listener{pid: 50, ports: []int{8000}}, cwd: "/Users/a/code/x", exe: "/usr/bin/python3"}
	describe(&p, table, map[int]map[string]string{}, nil, 0, "/Users/a")
	if p.orphaned {
		t.Error("an unreadable environment can't tell a LaunchAgent from an orphan")
	}
}
