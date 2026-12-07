package ups

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// A process tree shaped like the real one: Ghostty → login → zsh → herdr →
// zsh → mise run play → pnpm → sh -c → vite → workerd; an orphaned astro;
// Claude Code running a background vitest; a brew service.
var fixtureTable = buildProcTable(
	map[int]string{
		40802: "1", 40803: "40802", 40805: "40803", 47631: "40805", 47632: "47631", 7863: "47632",
		17637: "7863", 17638: "17637", 17639: "17638", 17641: "17639", 28904: "17641",
		26580: "1",
		82512: "7863", 90001: "82512", 90002: "90001", 90003: "90002",
		700:   "1",
		17800: "17641", // esbuild under vite
	},
	map[int]string{
		40802: "/Applications/Ghostty.app/Contents/MacOS/ghostty", 40803: "/usr/bin/login", 40805: "-/bin/zsh",
		47631: "herdr", 47632: "/opt/homebrew/bin/herdr", 7863: "-zsh",
		17637: "/opt/homebrew/bin/mise", 17638: "pnpm", 17639: "sh", 17641: "node", 28904: "/x/workerd",
		26580: "/Users/a/.local/share/mise/installs/node/26/bin/node",
		82512: "claude", 90001: "/bin/zsh", 90002: "/Users/a/.local/share/mise/installs/node/26/bin/pnpm", 90003: "node",
		700:   "/opt/homebrew/opt/postgresql@17/bin/postgres",
		17800: "/x/esbuild",
	},
	map[int]string{
		40802: "/Applications/Ghostty.app/Contents/MacOS/ghostty", 40803: "/usr/bin/login -flp a", 40805: "-/bin/zsh",
		47631: "herdr", 47632: "/opt/homebrew/bin/herdr server", 7863: "-zsh",
		17637: "/opt/homebrew/bin/mise run play", 17638: "pnpm --filter playground dev",
		17639: "sh -c vite", 17641: "node /x/node_modules/vite/bin/vite.js", 28904: "/x/workerd serve",
		26580: "node /x/node_modules/astro/bin/astro.mjs dev",
		82512: "claude", 90001: "/bin/zsh -c pnpm vitest --watch", 90002: "pnpm vitest --watch",
		90003: "node /y/node_modules/vitest/vitest.mjs --watch",
		700:   "/opt/homebrew/opt/postgresql@17/bin/postgres -D /opt/homebrew/var/postgresql@17",
		17800: "/x/esbuild --service=0.28 --ping",
	},
)

func TestLineage(t *testing.T) {
	for _, c := range []struct {
		pid, launcher int
		orphan        bool
		claude        int
	}{
		{17641, 17637, false, 0},     // vite: you typed "mise run play"
		{28904, 17637, false, 0},     // workerd under vite: same launcher
		{26580, 26580, true, 0},      // astro whose terminal is gone
		{90003, 90002, false, 82512}, // started by Claude Code via zsh -c
		{700, 700, true, 0},          // launchd service (caller filters these out)
		{12345, 12345, false, 0},     // unknown pid
	} {
		l, o, cl := lineage(c.pid, fixtureTable)
		if l != c.launcher || o != c.orphan || cl != c.claude {
			t.Errorf("lineage(%d) = %d, %v, %d; want %d, %v, %d", c.pid, l, o, cl, c.launcher, c.orphan, c.claude)
		}
	}
}

func TestWatchRe(t *testing.T) {
	for args, want := range map[string]bool{
		"tsup --watch": true, "node build.mjs --watch=src": true,
		"watch -n2 ups": false, "gh run watch 123": false, "pnpm run watch": false,
	} {
		if got := watchRe.MatchString(args); got != want {
			t.Errorf("watchRe(%q) = %v", args, got)
		}
	}
}

func TestServingPort(t *testing.T) {
	for _, c := range []struct {
		ports []int
		want  int
	}{
		{[]int{9229, 62264, 5174}, 5174}, {[]int{6007, 5173}, 5173}, {[]int{7000, 7001}, 7000},
		{[]int{9229, 62264}, 0},
	} {
		if got := servingPort(c.ports); got != c.want {
			t.Errorf("servingPort(%v) = %d, want %d", c.ports, got, c.want)
		}
	}
}

func TestWatchers(t *testing.T) {
	// vite 17641 listens; workerd/esbuild below it don't count. The Claude
	// vitest counts once, as the node process, not the pnpm wrapper.
	got := watchers(fixtureTable, []listener{{pid: 17641, ports: []int{5173}}, {pid: 26580, ports: []int{4321}}})
	if len(got) != 1 || got[0].pid != 90003 || len(got[0].ports) != 0 {
		t.Fatalf("watchers = %+v", got)
	}
}

func TestParseEnvAndTerminal(t *testing.T) {
	env := map[int]map[string]string{
		17641: pickEnv([]string{"TERM_PROGRAM=herdr", "HERDR_PANE_ID=w4:p8", "XPC_SERVICE_NAME=0", "npm_lifecycle_event=dev", "HOME=/x"}),
		700:   pickEnv([]string{"XPC_SERVICE_NAME=homebrew.mxcl.redis"}),
		98830: pickEnv([]string{"XPC_SERVICE_NAME=application.dev.x.1", "HERDR_PANE_ID=w3:p3"}),
		5:     pickEnv([]string{"TMUX_PANE=%3", "TERM_PROGRAM=tmux"}),
		6:     pickEnv([]string{"TERM_PROGRAM=vscode"}),
	}
	if env[17641]["npm_lifecycle_event"] != "dev" || env[17641]["HERDR_PANE_ID"] != "w4:p8" {
		t.Fatalf("env = %v", env[17641])
	}
	for _, c := range []struct {
		pid     int
		session string
		claude  bool
		want    string
	}{
		{17641, "", false, "herdr w4:p8"},
		{17641, "fueled", true, "Claude Code (fueled)"},
		{700, "", false, "launchd homebrew.mxcl.redis"},
		{5, "", false, "tmux %3"},
		{6, "", false, "VS Code terminal"},
	} {
		if got := terminalOf(env[c.pid], c.session, c.claude); got != c.want {
			t.Errorf("terminalOf(%d) = %q, want %q", c.pid, got, c.want)
		}
	}
	if launchdJob(env[17641]) != "" || launchdJob(env[700]) != "homebrew.mxcl.redis" {
		t.Error("launchdJob")
	}
}

func TestShortCommand(t *testing.T) {
	if got := shortCommand("/opt/homebrew/bin/mise run play", "/Users/a"); got != "mise run play" {
		t.Errorf("got %q", got)
	}
	if got := shortCommand("node /Users/a/code/x/server.js", "/Users/a"); got != "node ~/code/x/server.js" {
		t.Errorf("got %q", got)
	}
}

func TestExpectedPort(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vite.config.ts"),
		[]byte("export default defineConfig({\n  server: { port: 5180 },\n})"), 0o644); err != nil {
		t.Fatal(err)
	}
	empty := t.TempDir()
	preview := t.TempDir()
	if err := os.WriteFile(filepath.Join(preview, "vite.config.ts"),
		[]byte("export default { server: { port: 5180 }, preview: { port: 4300 } }"), 0o644); err != nil {
		t.Fatal(err)
	}
	wjson, wtoml := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(wjson, "wrangler.jsonc"), []byte(`{ "name": "x", // c
  "dev": { "ip": "localhost", "port": 8790 } }`), 0o644)
	os.WriteFile(filepath.Join(wtoml, "wrangler.toml"), []byte("name = \"x\"\n[dev]\nport = 8791\n"), 0o644)
	for _, c := range []struct {
		tool, args, cwd string
		want            int
		env             string
	}{
		{"next", "node next dev", empty, 3005, "3005"}, // PORT=3005 next dev
		{"next", "node next dev -p 3006", empty, 3006, "3005"},
		{"vite", "node vite.js", empty, 5173, "3005"},   // vite ignores $PORT
		{"vite", "node vite.js preview", dir, 4173, ""}, // server.port is not preview's
		{"vite", "node vite.js preview", preview, 4300, ""},
		{"wrangler", "node wrangler dev", wjson, 8790, ""},
		{"wrangler", "node wrangler dev", wtoml, 8791, ""},
		{"wrangler", "node wrangler dev", empty, 0, ""}, // config may be in a parent folder
		{"vite", "node vite.js", empty, 5173, ""},
		{"vite", "node vite.js --port 5300", dir, 5300, ""},
		{"vite", "node vite.js --port=5301", empty, 5301, ""},
		{"vite", "node vite.js", dir, 5180, ""},
		{"vite", "node vite.js preview", empty, 4173, ""},
		{"next", "node next dev -p 3005", empty, 3005, ""},
		{"storybook", "node storybook dev --port 6006", empty, 6006, ""},
		{"workerd", "workerd serve", empty, 0, ""},
	} {
		if got := expectedPort(c.tool, c.args, c.cwd, c.env); got != c.want {
			t.Errorf("expectedPort(%q, %q) = %d, want %d", c.tool, c.args, got, c.want)
		}
	}
}

func TestProbe(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "localhost:"+portStr(r) {
			http.Error(w, "blocked host "+r.Host, 403) // like Vite's host check
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<html><head><title>\n  My &amp; App </title></head></html>")
	}))
	defer page.Close()
	// A TCP server that answers garbage: not HTTP.
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	// vite with server.https: the plain-HTTP probe fails, HTTPS answers.
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<title>Secure</title>")
	}))
	defer secure.Close()
	securePort := secure.Listener.Addr().(*net.TCPAddr).Port
	// Node's TLS server hangs up on a plain request instead of answering 400.
	nodeTLS, err := tls.Listen("tcp", "127.0.0.1:0", secure.TLS)
	if err != nil {
		t.Fatal(err)
	}
	defer nodeTLS.Close()
	go func() {
		for {
			c, err := nodeTLS.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				if c.(*tls.Conn).Handshake() != nil {
					return
				}
				http.ReadRequest(bufio.NewReader(c))
				fmt.Fprint(c, "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\nContent-Length: 19\r\nConnection: close\r\n\r\n<title>Node</title>")
			}()
		}
	}()
	nodePort := nodeTLS.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, err := raw.Accept()
			if err != nil {
				return
			}
			c.Write([]byte("\x00\x01garbage\n"))
			c.Close()
		}
	}()

	pagePort := page.Listener.Addr().(*net.TCPAddr).Port
	rawPort := raw.Addr().(*net.TCPAddr).Port
	got := probeAll(context.Background(), []probeTarget{
		{port: pagePort, binds: []string{"127.0.0.1"}},
		{port: rawPort, binds: []string{"127.0.0.1"}},
		{port: securePort, binds: []string{"127.0.0.1"}},
		{port: nodePort, binds: []string{"127.0.0.1"}},
	})
	if h := got[probeKey{"127.0.0.1", nodePort}]; h == nil || !h.TLS || h.Title != "Node" {
		t.Errorf("node https = %+v", h)
	}
	if h := got[probeKey{"127.0.0.1", securePort}]; h == nil || !h.TLS || !h.HTML() || h.Title != "Secure" || h.NotHTTP {
		t.Errorf("https = %+v", h)
	}
	if h := got[probeKey{"127.0.0.1", pagePort}]; h == nil || h.Status != 200 || !h.HTML() || h.Title != "My & App" {
		t.Errorf("page = %+v", h)
	}
	if h := got[probeKey{"127.0.0.1", rawPort}]; h == nil || !h.NotHTTP {
		t.Errorf("raw = %+v", h)
	}
}

func portStr(r *http.Request) string {
	_, p, _ := net.SplitHostPort(r.Context().Value(http.LocalAddrContextKey).(net.Addr).String())
	return p
}

func TestProbeHost(t *testing.T) {
	for binds, want := range map[string]string{
		"::1": "::1", "127.0.0.1": "127.0.0.1", "*": "127.0.0.1", "::1,127.0.0.1": "127.0.0.1", "": "127.0.0.1",
	} {
		var b []string
		if binds != "" {
			b = strings.Split(binds, ",")
		}
		if got := probeHost(b); got != want {
			t.Errorf("probeHost(%v) = %q, want %q", b, got, want)
		}
	}
}

func TestSetLAN(t *testing.T) {
	items := []Item{{Ports: []Port{
		{Port: 5173, URL: "http://localhost:5173", Bind: []string{"*"}},
		{Port: 6006, URL: "http://localhost:6006", Bind: []string{"127.0.0.1"}},
	}}}
	setLAN(items, "192.168.0.80")
	if items[0].Ports[0].LANURL != "http://192.168.0.80:5173" || items[0].Ports[1].LANURL != "" {
		t.Errorf("ports = %+v", items[0].Ports)
	}
}

func TestGroupProcessesProbeAndServices(t *testing.T) {
	home := "/Users/a"
	got := groupProcesses([]proc{
		{listener: listener{pid: 1, cmd: "node", ports: []int{9229, 49450, 64202}}, cwd: home + "/code/p", exe: "node",
			args: "node vite.js", launchedBy: "mise run play", terminal: "herdr w4:p8", script: "dev", expected: 5173,
			http: map[int]*HTTPInfo{49450: {Status: 200, ContentType: "text/html"}, 64202: {Status: 403}}},
		{listener: listener{pid: 2, cmd: "postgres", ports: []int{5432}}, cwd: "/opt/homebrew/var/postgresql@17",
			exe: "/opt/homebrew/opt/postgresql@17/bin/postgres"},
		{listener: listener{pid: 3, cmd: "node"}, cwd: home + "/code/w", exe: "node",
			args: "node tsc --watch", orphaned: true},
	}, home)
	if len(got) != 3 {
		t.Fatalf("got %+v", got)
	}
	p := got[0]
	// The ephemeral port serving HTML wins over the inspector.
	if p.URL != "http://localhost:49450" || p.Ports[0].Role != "web" || p.LaunchedBy != "mise run play" ||
		p.Terminal != "herdr w4:p8" || p.Script != "dev" || p.ExpectedPort != 5173 {
		t.Errorf("vite = %+v", p)
	}
	if pg := got[1]; pg.System || pg.URL != "postgres://localhost:5432" || pg.Ports[0].Role != "db" {
		t.Errorf("brew postgres = %+v", pg)
	}
	if w := got[2]; w.URL != "" || len(w.Ports) != 0 || !w.Orphaned || w.Command != "node tsc --watch" ||
		!reflect.DeepEqual(w.Runs, []string{"tsc"}) {
		t.Errorf("watcher = %+v", w)
	}
}

func TestObjectPort(t *testing.T) {
	for _, c := range []struct {
		src, block string
		p          int
		set        bool
	}{
		{"server: { port: 5180 }", "server", 5180, true},
		{"server: { watch: { usePolling: true }, port: 3001 }", "server", 3001, true},
		{"server: { hmr: { port: 24678 } }", "server", 0, false},          // not the server's port
		{"server: { port: Number(process.env.PORT) }", "server", 0, true}, // unknown
		{"export default {}", "server", 0, false},
		{"server: { port: 5180 }, preview: { port: 4300 }", "preview", 4300, true},
	} {
		if p, set := objectPort(c.src, c.block); p != c.p || set != c.set {
			t.Errorf("objectPort(%q, %s) = %d, %v; want %d, %v", c.src, c.block, p, set, c.p, c.set)
		}
	}
	// End to end: an env-driven port gives no "wanted" port at all.
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "vite.config.ts"), []byte("export default { server: { port: +process.env.PORT } }"), 0o644)
	if got := expectedPort("vite", "node vite.js", dir, ""); got != 0 {
		t.Errorf("env-driven port: expected %d, want 0 (unknown)", got)
	}
}

func TestDaemonsAreNotOrphans(t *testing.T) {
	table := buildProcTable(
		map[int]string{10: "1", 20: "1", 21: "20", 30: "1"},
		map[int]string{10: "/x/turbo", 20: "node", 21: "node", 30: "node"},
		map[int]string{10: "/x/turbo daemon --idle-time 4h", 20: "PM2 v5.4.2: God Daemon (/Users/a/.pm2)",
			21: "node /p/node_modules/vite/bin/vite.js", 30: "node /p/node_modules/vite/bin/vite.js"},
	)
	for pid, want := range map[int]bool{10: false, 21: false, 30: true} {
		if _, orphan, _ := lineage(pid, table); orphan != want {
			t.Errorf("lineage(%d) orphan = %v, want %v", pid, orphan, want)
		}
	}
}

func TestLaunchdJobIgnoresAppLabels(t *testing.T) {
	vscode := map[string]string{"XPC_SERVICE_NAME": "application.com.microsoft.VSCode.123.456", "TERM_PROGRAM": "vscode"}
	if j := launchdJob(vscode); j != "" {
		t.Errorf("launchdJob = %q", j)
	}
	if got := terminalOf(vscode, "", false); got != "VS Code terminal" {
		t.Errorf("terminalOf = %q", got)
	}
	if j := launchdJob(map[string]string{"XPC_SERVICE_NAME": "homebrew.mxcl.redis"}); j != "homebrew.mxcl.redis" {
		t.Errorf("brew label lost: %q", j)
	}
}

func TestProgramAndTool(t *testing.T) {
	for args, want := range map[string]string{
		"nvim vite.config.ts":                          "nvim", // a file argument isn't the tool
		"tail -f /Users/a/code/next/dev.log":           "tail",
		"node /Users/a/code/next/server.js":            "node", // a folder called next isn't Next.js
		"python3 -m uvicorn app:app --reload":          "uvicorn",
		"/venv/bin/python /venv/bin/gunicorn app":      "gunicorn",
		"node --inspect /x/node_modules/.bin/next dev": "next",
		"hugo server": "hugo",
	} {
		if got := detectTool(args, filepath.Base(strings.Fields(args)[0]), ""); got != want {
			t.Errorf("detectTool(%q) = %q, want %q", args, got, want)
		}
	}
	for args, want := range map[string]int{
		"node /x/node_modules/vite/bin/vite.js preview":        4173,
		"node /x/node_modules/vite/bin/vite.js --mode preview": 5173, // a dev server in preview mode
	} {
		if got := expectedPort("vite", args, t.TempDir(), ""); got != want {
			t.Errorf("expectedPort(%q) = %d, want %d", args, got, want)
		}
	}
}

func TestConfigPortEdgeCases(t *testing.T) {
	for src, want := range map[string]int{
		"export default {\n  // server: { port: 3000 },\n  server: { port: 5180 },\n}":             5180,
		"export default { test: { server: { deps: { inline: ['x'] } } }, server: { port: 5180 } }": 5180,
		"const opts = { port: 3001 }\nexport default { server: opts }":                             0,
		"/* server: { port: 1 } */ export default { plugins: [] }":                                 5173,
	} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "vite.config.ts"), []byte(src), 0o644)
		if got := expectedPort("vite", "node vite.js", dir, ""); got != want {
			t.Errorf("config %q: expected %d, want %d", src, got, want)
		}
	}
}

func TestWatcherCandidates(t *testing.T) {
	table := buildProcTable(
		map[int]string{1: "1", 2: "1", 3: "2", 4: "3", 5: "4", 10: "1", 11: "10"},
		map[int]string{1: "claude", 2: "claude", 3: "/bin/zsh", 4: "pnpm", 5: "node", 10: "-zsh", 11: "/opt/homebrew/bin/nvim"},
		map[int]string{1: "claude", 2: "claude", 3: "/bin/zsh -c pnpm vitest --watch", 4: "pnpm vitest --watch",
			5: "node /p/node_modules/vitest/vitest.mjs --watch", 10: "-zsh", 11: "nvim vite.config.ts"},
	)
	// Claude Code (2) listens on a port; its vitest is still a watcher. The
	// editor open on vite.config.ts is not.
	got := watchers(table, []listener{{pid: 2, ports: []int{55112}}})
	if len(got) != 1 || got[0].pid != 5 {
		t.Fatalf("watchers = %+v", got)
	}
}

func TestProbeResetIsUnknown(t *testing.T) {
	// A dev server mid-restart: accepts, then closes without a byte.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	if h := probeAll(context.Background(), []probeTarget{{port: port, binds: []string{"127.0.0.1"}}}); h[probeKey{"127.0.0.1", port}] != nil {
		t.Errorf("an empty close must stay unknown, got %+v", h)
	}
}

func TestLineageUnknownAncestor(t *testing.T) {
	// ps's comm call came back short: the shell above vite has no comm.
	table := buildProcTable(map[int]string{5: "4", 4: "3", 3: "1"},
		map[int]string{5: "node", 4: "", 3: ""},
		map[int]string{5: "node vite.js", 4: "", 3: ""})
	if _, orphan, _ := lineage(5, table); orphan {
		t.Error("an unknown ancestor must not make it an orphan")
	}
}

func TestNuxtDevServerPort(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "nuxt.config.ts"), []byte("export default defineNuxtConfig({ devServer: { port: 3005 } })"), 0o644)
	if got := expectedPort("nuxt", "node /x/node_modules/nuxi/bin/nuxi.mjs dev", dir, ""); got != 3005 {
		t.Errorf("nuxt expected %d, want 3005", got)
	}
}

func TestOrphanBehindScriptShell(t *testing.T) {
	// Claude ran `/bin/zsh -c pnpm vitest --watch`, then the session ended:
	// the zsh -c wrapper is now under launchd.
	table := buildProcTable(
		map[int]string{90001: "1", 90002: "90001", 90003: "90002", 7000: "6999", 6999: "1"},
		map[int]string{90001: "/bin/zsh", 90002: "pnpm", 90003: "node", 7000: "node", 6999: "-zsh"},
		map[int]string{90001: "/bin/zsh -c pnpm vitest --watch", 90002: "pnpm vitest --watch",
			90003: "node /y/node_modules/vitest/vitest.mjs --watch", 7000: "node vite.js", 6999: "-zsh"},
	)
	if _, orphan, _ := lineage(90003, table); !orphan {
		t.Error("a zsh -c wrapper under launchd: left running")
	}
	if _, orphan, _ := lineage(7000, table); orphan {
		t.Error("a login shell is a live terminal")
	}
}

func TestExpectedPortStaysQuietWhenUnsure(t *testing.T) {
	dir := t.TempDir()
	glob := "export default {\n  test: { exclude: ['**/node_modules/**', 'e2e/**'] },\n  server: { port: 3000 },\n  build: { input: 'src/*/index.html' },\n}"
	os.WriteFile(filepath.Join(dir, "vite.config.ts"), []byte(glob), 0o644)
	if got := expectedPort("vite", "node vite.js", dir, ""); got != 3000 {
		t.Errorf("globs in strings: expected %d, want 3000", got)
	}
	short := t.TempDir()
	os.WriteFile(filepath.Join(short, "vite.config.ts"), []byte("const port = 3000\nexport default { server: { port } }"), 0o644)
	empty := t.TempDir()
	for _, c := range []struct {
		args, cwd string
		want      int
	}{
		{"node vite.js", short, 0},                              // shorthand: unknown
		{"node vite.js --config configs/vite.dev.ts", empty, 0}, // config elsewhere
		{"node vite.js -c configs/vite.dev.ts", empty, 0},
		{"node vite.js apps/web", empty, 0}, // positional root
		{"node vite.js dev", empty, 5173},
	} {
		if got := expectedPort("vite", c.args, c.cwd, ""); got != c.want {
			t.Errorf("expectedPort(%q) = %d, want %d", c.args, got, c.want)
		}
	}
}

func TestSetTTY(t *testing.T) {
	table := buildProcTable(map[int]string{1: "0", 2: "0"}, map[int]string{1: "node", 2: "node"}, map[int]string{1: "a", 2: "b"})
	setTTY(table, map[int]string{1: "ttys003", 2: "??", 3: "ttys004"})
	if !table[1].tty || table[2].tty {
		t.Errorf("tty: %v %v", table[1].tty, table[2].tty)
	}
	if _, ok := table[3]; ok {
		t.Error("a tty row must not invent a process")
	}
}

func TestConfigReadingMore(t *testing.T) {
	cases := []struct {
		tool, file, src string
		want            int
	}{
		{"react-router", "vite.config.mts", "export default { server: { port: 3000 } }", 3000}, // any extension
		{"vite", "vite.config.cjs", "module.exports = { server: { port: 3001 } }", 3001},
		{"vite", "vite.config.ts", "export default mergeConfig(shared, { plugins: [react()] })", 0},
		{"vite", "vite.config.ts", "import shared from '../../vite.shared'\nexport default defineConfig({ ...shared })", 0},
		{"vite", "vite.config.ts", "import react from '@vitejs/plugin-react'\nexport default { plugins: [react()] }", 5173},
		{"vite", "vite.config.ts", "export default { server: { open: true, // port: 4000 (was taken)\n } }", 0},
	}
	for _, c := range cases {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, c.file), []byte(c.src), 0o644)
		if got := expectedPort(c.tool, "node x.js", dir, ""); got != c.want {
			t.Errorf("%s %q: expected %d, want %d", c.file, c.src, got, c.want)
		}
	}
	if p := envPort("nuxt", map[string]string{"NUXT_PORT": "4000", "PORT": "5000"}); p != "4000" {
		t.Errorf("nuxt env port = %q", p)
	}
	if p := envPort("next", map[string]string{"NUXT_PORT": "4000", "PORT": "5000"}); p != "5000" {
		t.Errorf("next env port = %q", p)
	}
}

func TestExpectedPortSubcommands(t *testing.T) {
	empty := t.TempDir() // a wrangler.toml with no port, and no vite.config
	os.WriteFile(filepath.Join(empty, "wrangler.toml"), []byte("name = \"w\"\n"), 0o644)
	for _, c := range []struct {
		tool, args string
		want       int
	}{
		{"wrangler", "node /x/node_modules/wrangler/bin/wrangler.js pages dev ./dist", 8788},
		{"wrangler", "node /x/node_modules/wrangler/bin/wrangler.js dev", 8787},
		{"wrangler", "node /x/node_modules/wrangler/bin/wrangler.js tail", 0},
		{"remix", "node /x/node_modules/@remix-run/dev/dist/cli.js dev", 0}, // classic compiler
		{"remix", "node /x/node_modules/@remix-run/dev/dist/cli.js vite:dev", 5173},
	} {
		if got := expectedPort(c.tool, c.args, empty, ""); got != c.want {
			t.Errorf("expectedPort(%q) = %d, want %d", c.args, got, c.want)
		}
	}
}

func TestPageTitle(t *testing.T) {
	long := strings.Repeat("я", 100)
	for body, want := range map[string]string{
		"<html><head><title>\n  My &amp; App </title></head>": "My & App",
		"<TITLE lang=bg>Игра</TITLE>":                         "Игра",
		"<p>no title</p>":                                     "",
		"<title>" + long + "</title>":                         strings.Repeat("я", 79) + "…",
	} {
		if got := pageTitle([]byte(body)); got != want {
			t.Errorf("pageTitle(%.30q) = %q, want %q", body, got, want)
		}
	}
}

func TestExpectedPortQuietCases(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "vite.config.ts"), []byte("export default { server: { port: 5180 } }"), 0o644)
	os.WriteFile(filepath.Join(dir, "vite.config.e2e.ts"), []byte("export default {}"), 0o644)
	if got := expectedPort("vite", "node vite.js", dir, ""); got != 5180 {
		t.Errorf("vite.config.e2e.ts must not be read: %d", got)
	}
	empty := t.TempDir()
	for _, args := range []string{"node vite.js --root apps/web", "node vite.js --root=apps/web", "node vite.js dev apps/web", "node vite.js serve apps/web"} {
		if got := expectedPort("vite", args, empty, ""); got != 0 {
			t.Errorf("%q: expected %d, want 0", args, got)
		}
	}
	nuxt := t.TempDir()
	os.WriteFile(filepath.Join(nuxt, ".env"), []byte("API=x\nPORT=3005\n"), 0o644)
	if got := expectedPort("nuxt", "node nuxi.mjs dev", nuxt, ""); got != 0 {
		t.Errorf("nuxt with .env PORT: %d, want 0", got)
	}
}

func TestProbeDockerSwitchesToHTTPS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<title>Keycloak</title>")
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	u := fmt.Sprintf("http://localhost:%d", port)
	items := []Item{{Kind: "docker", URL: u, Ports: []Port{{Port: port, URL: u, Role: "web", Bind: []string{"127.0.0.1"}}}}}
	probeDocker(context.Background(), items)
	want := fmt.Sprintf("https://localhost:%d", port)
	if items[0].Ports[0].URL != want || items[0].URL != want {
		t.Errorf("urls = %q, %q; want %q", items[0].URL, items[0].Ports[0].URL, want)
	}
}

func TestStripComments(t *testing.T) {
	for src, want := range map[string]string{
		"server: { /* port: 3000, */ host: true }":        "server: {  host: true }",
		"exclude: ['**/node_modules/**', 'e2e/**'], a: 1": "exclude: ['**/node_modules/**', 'e2e/**'], a: 1",
		"url: 'http://x', // port: 4000\nb: 2":            "url: 'http://x', \nb: 2",
		"s: \"a \\\" // not a comment\" /* c\nd */ e":     "s: \"a \\\" // not a comment\" \n e",
	} {
		if got := stripComments(src); got != want {
			t.Errorf("stripComments(%q)\n got %q\nwant %q", src, got, want)
		}
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "vite.config.ts"), []byte("export default { server: { /* port: 3000, */ host: true } }"), 0o644)
	if got := expectedPort("vite", "node vite.js", dir, ""); got != 0 && got != 5173 {
		t.Errorf("a commented-out port must not be read: %d", got)
	}
}

func TestEnvFileIsNeverRead(t *testing.T) {
	dir := t.TempDir()
	// Unreadable on purpose: only its existence may matter.
	os.WriteFile(filepath.Join(dir, ".env"), []byte("PORT=3005"), 0o000)
	if !hasEnvFile(dir) {
		t.Error("an existing .env counts")
	}
	if got := expectedPort("next", "node next dev", dir, ""); got != 0 {
		t.Errorf("next with a .env: %d, want 0 (unsure)", got)
	}
}

func TestWranglerCommentedPort(t *testing.T) {
	for name, src := range map[string]string{
		"wrangler.jsonc": "{\n \"dev\": { // \"port\": 8790\n \"ip\": \"localhost\" }\n}",
		"wrangler.toml":  "[dev]\n# port = 8790\nip = \"localhost\"\n",
	} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644)
		if got := expectedPort("wrangler", "node wrangler.js dev", dir, ""); got != 8787 {
			t.Errorf("%s: expected %d, want 8787", name, got)
		}
	}
}

func TestPickLANIP(t *testing.T) {
	ipn := func(s string) net.Addr { return &net.IPNet{IP: net.ParseIP(s), Mask: net.CIDRMask(24, 32)} }
	addrs := map[string][]net.Addr{
		"bridge0": {ipn("192.168.64.1")}, "utun3": {ipn("10.8.0.2")},
		"en1": {ipn("169.254.12.3")}, "en10": {ipn("192.168.1.20")},
	}
	if got := pickLANIP([]string{"utun3", "bridge0", "en10", "en1"}, addrs); got != "192.168.1.20" {
		t.Errorf("got %q, want the USB adapter's 192.168.1.20", got)
	}
	addrs["en0"] = []net.Addr{ipn("192.168.1.5")}
	if got := pickLANIP([]string{"en10", "en0", "en1"}, addrs); got != "192.168.1.5" {
		t.Errorf("got %q, want en0 first", got)
	}
}

func TestProcArgsEnv(t *testing.T) {
	// argc 2, exec path, padding, argv, env, then the end.
	b := []byte{2, 0, 0, 0}
	b = append(b, "/usr/local/bin/node\x00\x00\x00\x00\x00node\x00dev.js\x00"+ // the path padded to 24
		"npm_lifecycle_script=NODE_ENV=x PORT=8080 next start\x00TERM_PROGRAM=herdr\x00\x00ptr_munge=\x00"...)
	env := pickEnv(parseProcArgs(b))
	if env["PORT"] != "" || env["TERM_PROGRAM"] != "herdr" {
		t.Errorf("env = %v: PORT inside another variable's value isn't PORT", env)
	}
	// Live: this test process's own environment (set at exec time).
	b2, err := procArgs(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if got := parseProcArgs(b2); len(got) == 0 {
		t.Error("no environment read for this process")
	}
}

func TestStripCommentsRegex(t *testing.T) {
	src := "server: { proxy: { '^/api': { rewrite: p => p.replace(/^\\/\\//, '/') } }, port: 5180 }, a = b / c // x"
	want := "server: { proxy: { '^/api': { rewrite: p => p.replace(/^\\/\\//, '/') } }, port: 5180 }, a = b / c \n"
	if got := stripComments(src); strings.TrimRight(got, "\n") != strings.TrimRight(want, "\n") {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestExpectedPortRootArgument(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "vite.config.ts"), []byte("export default { server: { port: 5180 } }"), 0o644)
	os.WriteFile(filepath.Join(dir, "nuxt.config.ts"), []byte("export default { devServer: { port: 3005 } }"), 0o644)
	for _, c := range []struct {
		tool, args string
		want       int
	}{
		{"nuxt", "node /x/node_modules/nuxi/bin/nuxi.mjs dev apps/web", 0},
		{"nuxt", "node /x/node_modules/nuxi/bin/nuxi.mjs dev", 3005},
		{"react-router", "node /x/node_modules/@react-router/dev/bin.js dev apps/web", 0},
		{"vite", "node /x/node_modules/vite/bin/vite.js --host apps/web", 5180}, // --host takes a value
		{"vite", "node /x/node_modules/vite/bin/vite.js --host 0.0.0.0", 5180},
		{"vite", "node /x/node_modules/vite/bin/vite.js --strictPort apps/web", 0},
		{"vite", "node /x/node_modules/vite/bin/vite.js dev --mode staging", 5180},
	} {
		if got := expectedPort(c.tool, c.args, dir, ""); got != c.want {
			t.Errorf("expectedPort(%q) = %d, want %d", c.args, got, c.want)
		}
	}
}

func TestStdinAndZombieParsers(t *testing.T) {
	for out, want := range map[string]bool{
		"p8538\nf0\nn/dev/ttys005\n": true, // real output, a process under `script`
		"p8488\nf0\nn/dev/null\n":    false,
		"p9\nf0\nnpipe\n":            false,
		"":                           false,
	} {
		if got := stdinIsTTY([]byte(out)); got != want {
			t.Errorf("stdinIsTTY(%q) = %v", out, got)
		}
	}
	for out, want := range map[string]bool{"Z+  \n": true, "Z\n": true, "S+\n": false, "Ss \n": false, "": false} {
		if got := isZombie([]byte(out)); got != want {
			t.Errorf("isZombie(%q) = %v", out, got)
		}
	}
}

func TestProcArgsEmptyArgv0(t *testing.T) {
	// Measured: /bin/sleep exec'd with argv {"", "3"}: argv starts at the
	// 8-byte boundary, and its empty argv[0] is one more NUL.
	b := []byte{2, 0, 0, 0}
	b = append(b, "/bin/sleep\x00\x00\x00\x00\x00\x00\x003\x00PORT=4000\x00A=b\x00\x00"...)
	if env := pickEnv(parseProcArgs(b)); env["PORT"] != "4000" {
		t.Errorf("env = %v: PORT lost to an empty argv[0]", env)
	}
}

func TestStripCommentsRegexAfterArrowAndReturn(t *testing.T) {
	for _, src := range []string{
		"filter: (u) => /^https?:\\/\\//.test(u), server: { port: 5180 },",
		"f() { return /\\/\\//.test(u) } server: { port: 5180 }",
	} {
		if got := stripComments(src); !strings.Contains(got, "port: 5180") {
			t.Errorf("stripComments(%q) = %q", src, got)
		}
	}
	if got := stripComments("a = total / 2 // half"); strings.Contains(got, "half") {
		t.Errorf("division then a comment: %q", got)
	}
}

func TestDaemonsAreNotDevServers(t *testing.T) {
	for _, args := range []string{"/Users/a/.cargo/bin/sccache", "/opt/homebrew/bin/eslint_d", "buck2d --isolation-dir v2"} {
		if !isDaemon(psRow{args: args}) {
			t.Errorf("%q is a daemon", args)
		}
	}
}

func TestStripCommentsKeepsLinesAfterDivision(t *testing.T) {
	if got := stripComments("x = {a} / 2\nserver: { port: 5180 }"); !strings.Contains(got, "2\nserver") {
		t.Errorf("newline lost: %q", got)
	}
}

func TestWranglerConfigOrder(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "wrangler.json"), []byte(`{"dev": {"port": 8790}}`), 0o644)
	os.WriteFile(filepath.Join(dir, "wrangler.jsonc"), []byte(`{}`), 0o644)
	if got := expectedPort("wrangler", "node wrangler.js dev", dir, ""); got != 8790 {
		t.Errorf("expected %d: wrangler reads wrangler.json first", got)
	}
}
