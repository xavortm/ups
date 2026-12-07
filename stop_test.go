package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/xavortm/ups/internal/ups"
)

func names(items []ups.Item) []string {
	out := []string{}
	for _, it := range items {
		out = append(out, it.Name+"/"+it.Class)
	}
	return out
}

func TestSelectStop(t *testing.T) {
	// Clean resolves symlinks (/var -> /private/var), so the fixture must too.
	proj, _ := filepath.EvalSymlinks(t.TempDir())
	other, _ := filepath.EvalSymlinks(t.TempDir())
	items := []ups.Item{
		{Name: "web", Kind: "process", Class: "dev", Path: proj + "/client", PIDs: []int{1}, Stop: "kill 1",
			Ports: []ups.Port{{Port: 5173}}},
		{Name: "agent", Kind: "process", Class: "tool", Path: proj, PIDs: []int{2}, Ports: []ups.Port{{Port: 51486}}},
		{Name: "db", Kind: "docker", Class: "dev", Path: proj, Container: "db-1", Stop: "docker stop db-1"},
		{Name: "sess", Kind: "claude", Class: "tool", Path: proj, PIDs: []int{3}},
		{Name: "else", Kind: "process", Class: "dev", Path: other, PIDs: []int{4}, Stop: "kill 4"},
		{Name: "app", Kind: "process", Class: "app", Path: "/Applications/X.app", PIDs: []int{5}},
		{Name: "airplay", Kind: "process", Class: "system", Path: "/", System: true, PIDs: []int{6}, Ports: []ups.Port{{Port: 5000}}},
		{Name: "ddev-router", Kind: "docker", Class: "system", Container: "ddev-router", Internal: true},
	}

	picked, skipped, poweroff, err := selectStop(items, []string{proj}, false, true, "")
	if err != nil || poweroff {
		t.Fatal(err, poweroff)
	}
	if !reflect.DeepEqual(names(picked), []string{"web/dev", "db/dev"}) ||
		!reflect.DeepEqual(names(skipped), []string{"agent/tool"}) {
		t.Errorf("project: picked %v, skipped %v", names(picked), names(skipped))
	}

	// A named port reports even a system listener, but never stops it.
	picked, skipped, _, _ = selectStop(items, []string{":5000", "5173", proj}, false, true, "")
	if !reflect.DeepEqual(names(picked), []string{"web/dev", "db/dev"}) ||
		!reflect.DeepEqual(names(skipped), []string{"airplay/system", "agent/tool"}) {
		t.Errorf("ports: picked %v, skipped %v", names(picked), names(skipped))
	}

	picked, skipped, poweroff, _ = selectStop(items, nil, true, true, "")
	if !poweroff || !reflect.DeepEqual(names(picked), []string{"web/dev", "db/dev", "else/dev"}) ||
		!reflect.DeepEqual(names(skipped), []string{"agent/tool", "app/app"}) {
		t.Errorf("all: picked %v, skipped %v, poweroff %v", names(picked), names(skipped), poweroff)
	}

	if _, _, _, err := selectStop(items, []string{"/definitely/not/a/folder"}, false, true, ""); err == nil {
		t.Error("missing folder should error")
	}
}

func TestStopByPortTakesOnlyItsProcess(t *testing.T) {
	ui := ups.Item{Name: "ui", Kind: "process", Class: "dev", PIDs: []int{1, 2}, Stop: "kill 1 2",
		Ports: []ups.Port{{Port: 5173, PID: 1}, {Port: 6006, PID: 2}}}
	picked, _, _, _ := selectStop([]ups.Item{ui}, []string{":6006"}, false, true, "")
	if len(picked) != 1 || !reflect.DeepEqual(picked[0].PIDs, []int{2}) || picked[0].Stop != "kill 2" {
		t.Errorf("picked %+v", picked)
	}
}

func TestOrphanWarningKillsOnlyOrphans(t *testing.T) {
	it := ups.Item{Name: "x", PIDs: []int{111, 222}, Orphaned: true, OrphanedPIDs: []int{111}}
	if w := warnings([]ups.Item{it}, nil); len(w) != 1 || !strings.HasSuffix(w[0], "(kill 111)") {
		t.Errorf("warning = %v", w)
	}
}

func TestPortArg(t *testing.T) {
	for in, want := range map[string]int{"5173": 5173, ":8080": 8080, ".": 0, "70000": 0, "": 0, ":": 0, "a1": 0} {
		got, ok := portArg(in)
		if ok != (want != 0) || got != want && ok {
			t.Errorf("portArg(%q) = %d, %v", in, got, ok)
		}
	}
}

func TestStopUsageErrors(t *testing.T) {
	var out, errb strings.Builder
	for _, args := range [][]string{{"stop"}, {"stop", ".", "--all"}, {"stop", "--all", "--json"}, {"stop", "-a"}} {
		if code := cli(args, &out, &errb); code != exitUsage {
			t.Errorf("cli(%v) = %d, want %d", args, code, exitUsage)
		}
	}
}

func TestInfraNotes(t *testing.T) {
	router := ups.Item{Kind: "docker", Container: "ddev-router", Internal: true}
	if n := infraNotes([]ups.Item{router}); len(n) != 1 || !strings.Contains(n[0], "ddev poweroff") {
		t.Errorf("idle router: %v", n)
	}
	if n := infraNotes([]ups.Item{router, {Kind: "ddev", Name: "site"}}); n != nil {
		t.Errorf("router with a site is fine: %v", n)
	}
}

func TestStopRowsDedup(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	vite := ups.Item{Name: "web", Kind: "process", Class: "dev", Path: dir, PIDs: []int{1, 2}, Stop: "kill 1 2",
		Ports: []ups.Port{{Port: 5173, PID: 1}, {Port: 6006, PID: 2}}}
	picked, _, _, _ := selectStop([]ups.Item{vite}, []string{":5173", dir}, false, true, "")
	if len(picked) != 1 || len(picked[0].PIDs) != 2 {
		t.Errorf("want one whole row, got %+v", picked)
	}
}

func TestStopSameFolderToolAndDev(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	items := []ups.Item{
		{Name: "p", Kind: "process", Class: "tool", Path: dir, PIDs: []int{100}, Ports: []ups.Port{{Port: 51486, PID: 100}}},
		{Name: "p", Kind: "process", Class: "dev", Path: dir, PIDs: []int{1, 2}, Stop: "kill 1 2",
			Ports: []ups.Port{{Port: 5173, PID: 1}, {Port: 6006, PID: 2}}},
	}
	picked, skipped, _, _ := selectStop(items, []string{dir}, false, true, "")
	if len(picked) != 1 || picked[0].Class != "dev" || len(skipped) != 1 {
		t.Errorf("the tool must not hide the dev server: picked %v skipped %v", names(picked), names(skipped))
	}
	// Both ports of one item: both servers stop.
	picked, _, _, _ = selectStop(items, []string{":5173", ":6006"}, false, true, "")
	if len(picked) != 1 || !reflect.DeepEqual(picked[0].PIDs, []int{1, 2}) || picked[0].Stop != "kill 1 2" {
		t.Errorf("two ports: %+v", picked)
	}
}

func TestStopAllSpellings(t *testing.T) {
	// Dry runs (-n): nothing is stopped. Only the usage check is under test.
	var out, errb strings.Builder
	for _, args := range [][]string{{"stop", "--all=true", "-n"}, {"stop", "-all", "-n"}, {"stop", "--all", "-n"}} {
		if code := cli(args, &out, &errb); code == exitUsage {
			t.Errorf("cli(%v) refused the long flag: %s", args, errb.String())
		}
	}
	if code := cli([]string{"stop", "-a", "-n"}, &out, &errb); code != exitUsage {
		t.Errorf("-a must be refused, got %d", code)
	}
}

func TestStopRefusesFolderOfProjects(t *testing.T) {
	home, _ := filepath.EvalSymlinks(t.TempDir())
	code := filepath.Join(home, "code")
	os.MkdirAll(code, 0o755)
	items := []ups.Item{
		{Name: "a", Kind: "process", Class: "dev", Path: code + "/a", PIDs: []int{1}, Stop: "kill 1", Git: &ups.Git{Root: code + "/a"}},
		{Name: "b", Kind: "process", Class: "dev", Path: code + "/b", PIDs: []int{2}, Stop: "kill 2", Git: &ups.Git{Root: code + "/b"}},
	}
	for _, target := range []string{home, code} {
		if _, _, _, err := selectStop(items, []string{target}, false, true, home); err == nil || !strings.Contains(err.Error(), "--all") {
			t.Errorf("ups stop %s: want a refusal pointing to --all, got %v", target, err)
		}
	}
}

func TestStopDashAWithTarget(t *testing.T) {
	var out, errb strings.Builder
	if code := cli([]string{"stop", ".", "-a", "-n"}, &out, &errb); code != exitUsage || strings.Contains(errb.String(), "--all") {
		t.Errorf("code %d, stderr %q: must not suggest --all", code, errb.String())
	}
}

func TestStopAllWithoutDDEVCLI(t *testing.T) {
	items := []ups.Item{
		{Name: "x", Kind: "docker", Class: "dev", Container: "ddev-x-web", Stop: "docker stop ddev-x-web"},
		{Name: "ddev-router", Kind: "docker", Class: "system", Container: "ddev-router", Internal: true},
	}
	picked, _, poweroff, _ := selectStop(items, nil, true, false, "")
	if poweroff || !reflect.DeepEqual(names(picked), []string{"x/dev", "ddev-router/system"}) || picked[1].Stop != "docker stop ddev-router" {
		t.Errorf("picked %v, poweroff %v", names(picked), poweroff)
	}
}

func TestStopRefusesLooseProjects(t *testing.T) {
	home, _ := filepath.EvalSymlinks(t.TempDir())
	scratch := filepath.Join(home, "scratch")
	items := []ups.Item{
		{Name: "a", Kind: "process", Class: "dev", Path: scratch + "/a", PIDs: []int{1}, Stop: "kill 1"},
		{Name: "b", Kind: "process", Class: "dev", Path: scratch + "/b/web", PIDs: []int{2}, Stop: "kill 2"},
	}
	os.MkdirAll(scratch+"/a", 0o755)
	os.MkdirAll(scratch+"/b/web", 0o755)
	if _, _, _, err := selectStop(items, []string{scratch}, false, true, home); err == nil {
		t.Error("two non-git projects in a plain folder must be refused")
	}
	// One project with a package.json and servers in client/ and server/.
	os.WriteFile(filepath.Join(scratch, "b", "package.json"), []byte("{}"), 0o644)
	items[0].Path = scratch + "/b/server"
	os.MkdirAll(scratch+"/b/server", 0o755)
	if _, _, _, err := selectStop(items, []string{scratch + "/b"}, false, true, home); err != nil {
		t.Errorf("one project: %v", err)
	}
}

func TestStopRefusesNestedProjects(t *testing.T) {
	home, _ := filepath.EvalSymlinks(t.TempDir())
	code := filepath.Join(home, "code")
	for _, p := range []string{"personal/ups", "personal/llmtodo", "mono/packages/a", "mono/packages/b"} {
		os.MkdirAll(filepath.Join(code, p), 0o755)
		os.WriteFile(filepath.Join(code, p, "package.json"), []byte("{}"), 0o644)
	}
	os.WriteFile(filepath.Join(code, "mono", "package.json"), []byte("{}"), 0o644)
	item := func(name, path string) ups.Item {
		return ups.Item{Name: name, Kind: "process", Class: "dev", Path: path, PIDs: []int{len(path)}, Stop: "kill 1"}
	}
	two := []ups.Item{item("ups", code+"/personal/ups"), item("llmtodo", code+"/personal/llmtodo")}
	if _, _, _, err := selectStop(two, []string{code}, false, true, home); err == nil {
		t.Error("two projects under ~/code/personal must be refused")
	}
	mono := []ups.Item{item("a", code+"/mono/packages/a"), item("b", code+"/mono/packages/b")}
	if _, _, _, err := selectStop(mono, []string{code}, false, true, home); err != nil {
		t.Errorf("one monorepo: %v", err)
	}
}

func TestStopNamesInfraOnItsPort(t *testing.T) {
	router := ups.Item{Name: "ddev-router", Kind: "docker", Class: "system", Container: "ddev-router", Internal: true,
		Runs: []string{"docker traefik"}, Ports: []ups.Port{{Port: 80}}}
	picked, skipped, _, _ := selectStop([]ups.Item{router}, []string{":80"}, false, true, "")
	if len(picked) != 0 || len(skipped) != 1 {
		t.Fatalf("picked %v, skipped %v", names(picked), names(skipped))
	}
	var b strings.Builder
	printStopRows(&b, "Left running:", skipped, "")
	if !strings.Contains(b.String(), "ddev poweroff") {
		t.Errorf("rows: %q", b.String())
	}
	if _, skipped, _, _ := selectStop([]ups.Item{router}, nil, true, true, ""); len(skipped) != 0 {
		t.Error("--all must not list infra it didn't name")
	}
}

func TestStopQuiet(t *testing.T) {
	var out, errb strings.Builder
	cli([]string{"stop", "/definitely/not/here", "-q", "-n"}, &out, &errb)
	cli([]string{"stop", ":1", "-q", "-n"}, &out, &errb)
	if out.Len() != 0 {
		t.Errorf("-q printed %q", out.String())
	}
}

func TestStopNamesClaudeOnItsPort(t *testing.T) {
	sess := ups.Item{Name: "boardgame-cf", Kind: "claude", Class: "tool", Runs: []string{"claude"}, Ports: []ups.Port{{Port: 55112}}}
	_, skipped, _, _ := selectStop([]ups.Item{sess}, []string{":55112"}, false, true, "")
	if len(skipped) != 1 {
		t.Errorf("skipped %v: the session holding the named port must be named", names(skipped))
	}
	if _, skipped, _, _ := selectStop([]ups.Item{sess}, nil, true, true, ""); len(skipped) != 0 {
		t.Error("--all doesn't list sessions")
	}
}

func TestStopSubfolderOnly(t *testing.T) {
	repo, _ := filepath.EvalSymlinks(t.TempDir())
	for _, d := range []string{"apps/site", "apps/publisher", ".git"} {
		os.MkdirAll(filepath.Join(repo, d), 0o755)
	}
	g := &ups.Git{Root: repo}
	item := func(name, path string, pid int) ups.Item {
		return ups.Item{Name: name, Kind: "process", Class: "dev", Path: path, PIDs: []int{pid}, Stop: fmt.Sprint("kill ", pid), Git: g}
	}
	items := []ups.Item{item("site", repo+"/apps/site", 1), item("publisher", repo+"/apps/publisher", 2), item("root", repo, 3)}
	picked, _, _, err := selectStop(items, []string{repo + "/apps/site"}, false, true, "")
	if err != nil || !reflect.DeepEqual(names(picked), []string{"site/dev"}) {
		t.Errorf("picked %v, err %v: want only site; the root server (turbo dev) runs publisher too", names(picked), err)
	}
	// Nothing runs in src itself: the servers above it serve it.
	os.MkdirAll(repo+"/apps/site/src", 0o755)
	picked, _, _, _ = selectStop(items, []string{repo + "/apps/site/src"}, false, true, "")
	if !reflect.DeepEqual(names(picked), []string{"site/dev", "root/dev"}) {
		t.Errorf("from src: picked %v", names(picked))
	}
}

func TestStopNumberThatIsAFolder(t *testing.T) {
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "3000"), 0o755)
	t.Chdir(dir)
	if _, _, _, err := selectStop(nil, []string{"3000"}, false, true, ""); err == nil || !strings.Contains(err.Error(), ":3000") {
		t.Errorf("err = %v: a bare 3000 that is also a folder must be refused", err)
	}
	if _, _, _, err := selectStop(nil, []string{":3000"}, false, true, ""); err != nil {
		t.Errorf(":3000 is a port: %v", err)
	}
}
