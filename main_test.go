package main

import (
	"net"
	"strings"
	"testing"

	"github.com/xavortm/ups/internal/ups"
)

func TestPrettyPath(t *testing.T) {
	for in, want := range map[string]string{
		"/Users/a/code/x": "~/code/x",
		"/Users/ab/x":     "/Users/ab/x",
		"/Users/a/code/bg/.claude/worktrees/agent-a0ce567bf89ee92c5/examples/ttt": "~/code/bg/⎇agent-a0ce567/examples/ttt",
	} {
		if got := prettyPath(in, "/Users/a"); got != want {
			t.Errorf("prettyPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseArgs(t *testing.T) {
	opt, pos, err := parseArgs([]string{".", "--json", "-a"})
	if err != nil || !opt.json || !opt.all || opt.quiet || len(pos) != 1 || pos[0] != "." {
		t.Fatalf("opt=%+v pos=%v err=%v", opt, pos, err)
	}
	if _, _, err := parseArgs([]string{"--nope"}); err == nil {
		t.Error("unknown flag should error")
	}
}

func TestCLIUsageErrors(t *testing.T) {
	var out, errb strings.Builder
	for _, args := range [][]string{
		{"port"}, {"port", "abc"}, {"port", "70000"}, {"url", "a", "b"}, {"a", "b"}, {"--nope"},
		{"/definitely/not/a/folder"},
	} {
		if code := cli(args, &out, &errb); code != exitUsage {
			t.Errorf("cli(%v) = %d, want %d", args, code, exitUsage)
		}
	}
	if code := cli([]string{"-h"}, &out, &errb); code != exitFound || !strings.Contains(out.String(), "Usage:") {
		t.Errorf("-h: code %d, out %q", code, out.String())
	}
}

func TestWarnings(t *testing.T) {
	all := []ups.Item{
		{Name: "a", PIDs: []int{1, 2}, Orphaned: true},
		{Name: "b", ExpectedPort: 5173, Ports: []ups.Port{{Port: 5174}}},
		{Name: "c", Ports: []ups.Port{{Port: 5173}}},
		{Name: "d", ExpectedPort: 3000, Ports: []ups.Port{{Port: 3001}}, FolderMissing: true, PIDs: []int{9}},
	}
	got := strings.Join(warnings(all, all), "\n")
	for _, want := range []string{
		"a: left running, the terminal that started it is gone (kill 1 2)",
		"b: wanted :5173, got :5174 (:5173 is used by c)",
		"d: its folder was deleted (kill 9)",
		"d: wanted :3000, got :3001 (:3000 is free now; restart to get it)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	// Storybook bumped to 6007 next to vite on 5173: report the port it got.
	sb := ups.Item{Name: "ui", ExpectedPort: 6006, BumpedTo: 6007, Ports: []ups.Port{{Port: 5173}, {Port: 6007}}}
	if w := warnings([]ups.Item{sb}, nil); len(w) != 1 || !strings.Contains(w[0], "wanted :6006, got :6007") {
		t.Errorf("bumped: %v", w)
	}
	if w := warnings(all[2:3], all); len(w) != 0 {
		t.Errorf("healthy item warned: %v", w)
	}
}

func TestBindNote(t *testing.T) {
	for _, c := range []struct {
		p    ups.Port
		want string
	}{
		{ups.Port{Bind: []string{"::1"}}, "[::1] only (127.0.0.1 won't connect)"},
		{ups.Port{Bind: []string{"127.0.0.1", "::1"}}, ""},
		{ups.Port{Bind: []string{"*"}, LANURL: "http://192.168.0.80:5173"}, "open to network: http://192.168.0.80:5173"},
	} {
		if got := bindNote(c.p); got != c.want {
			t.Errorf("bindNote(%+v) = %q, want %q", c.p, got, c.want)
		}
	}
}

func TestShortAll(t *testing.T) {
	for arg, want := range map[string]bool{
		"-a": true, "--a": true, "-a=true": true, "--a=1": true,
		"--all": false, "-all": false, "--all=true": false, "a": false, "-n": false,
	} {
		if got := shortAll(arg); got != want {
			t.Errorf("shortAll(%q) = %v", arg, got)
		}
	}
}

func TestServing(t *testing.T) {
	for _, c := range []struct {
		it   ups.Item
		want bool
	}{
		{ups.Item{Kind: "docker", Ports: []ups.Port{{Port: 54329, Role: "db"}}}, false},
		{ups.Item{Kind: "docker", Ports: []ups.Port{{Port: 54329, Role: "db"}, {Port: 8080, Role: "web"}}}, true},
		{ups.Item{Kind: "process", Class: "tool", Ports: []ups.Port{{Port: 9005}}}, false}, // a login callback
		{ups.Item{Kind: "process", Class: "dev", Ports: []ups.Port{{Port: 5000, Role: "other"}}}, true},
		{ups.Item{Kind: "process", Class: "dev"}, false}, // a watcher
		{ups.Item{Kind: "ddev"}, true},
		{ups.Item{Kind: "process", Class: "dev", Ports: []ups.Port{{Port: 9229, Role: "inspector"}}}, false}, // node --watch --inspect
		{ups.Item{Kind: "process", Class: "service", Ports: []ups.Port{{Port: 5432, Role: "db"}}}, false},    // brew postgres
		{ups.Item{Kind: "claude", Ports: []ups.Port{{Port: 55112}}}, false},
	} {
		if got := serving(c.it); got != c.want {
			t.Errorf("serving(%+v) = %v", c.it, got)
		}
	}
}

func TestPortFree(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	if portFree(port) {
		t.Error("a listening port isn't free")
	}
	l.Close()
	if !portFree(port) {
		t.Error("a closed port is free")
	}
}

func TestServingContainers(t *testing.T) {
	mail := ups.Item{Kind: "docker", Ports: []ups.Port{{Port: 5432, Role: "db"}, {Port: 8025, Role: "mail"}}}
	if serving(mail) {
		t.Error("postgres and mailpit aren't the app")
	}
	if shortHome("node /x/a.js", "") != "node /x/a.js" || shortHome("node /Users/a/x", "/Users/a") != "node ~/x" {
		t.Error("shortHome")
	}
}

func TestServingComposeAppStillCompiling(t *testing.T) {
	app := ups.Item{Kind: "docker", Ports: []ups.Port{{Port: 5432, Role: "db"}, {Port: 4000, Role: "other"}}} // probe timed out
	if !serving(app) {
		t.Error("a compose app that didn't answer in time is unknown, so it counts")
	}
	grpc := ups.Item{Kind: "docker", Ports: []ups.Port{{Port: 50051, Role: "other", HTTP: &ups.HTTPInfo{NotHTTP: true}}}}
	if !serving(grpc) {
		t.Error("a container's own non-HTTP service is still the app")
	}
}
