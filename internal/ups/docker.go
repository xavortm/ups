package ups

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Scheme and role for well-known container ports, so a Postgres port isn't
// shown as http://.
var containerPorts = map[int]struct{ scheme, role string }{
	80: {"http", "web"}, 8080: {"http", "web"}, 3000: {"http", "web"},
	5173: {"http", "web"}, 8000: {"http", "web"},
	443: {"https", "web"}, 8443: {"https", "web"},
	5432: {"postgres", "db"}, 3306: {"mysql", "db"}, 27017: {"mongodb", "db"},
	6379: {"redis", "cache"},
	8025: {"http", "mail"}, 8026: {"https", "mail"}, // Mailpit
}

type dockerPS struct {
	Names  string
	Image  string
	Ports  string
	Labels string
	Status string
}

func collectDocker(ctx context.Context, opt Options) ([]Item, error) {
	out, err := run(ctx, "docker", "ps", "--format", "json")
	if err != nil {
		return nil, err
	}
	items := parseDockerPS(out)
	classifyDocker(items, opt.Home)
	if !opt.NoProbe {
		probeDocker(ctx, items)
	}
	return items, nil
}

// classifyDocker: a compose stack outside your folders (a Docker Desktop
// extension, /opt/monitoring) is a service, never stopped as dev.
func classifyDocker(items []Item, home string) {
	for i, it := range items {
		if it.Class == "dev" && it.ddevSite == "" && !yours(it.Path, home) {
			items[i].Class = "service"
		}
	}
}

// probeDocker fills Port.HTTP for published http:// ports of containers.
func probeDocker(ctx context.Context, items []Item) {
	var targets []probeTarget
	for _, it := range items {
		for _, p := range it.Ports {
			if !it.Internal && (strings.HasPrefix(p.URL, "http://") || p.Role == "other") {
				targets = append(targets, probeTarget{port: p.Port, binds: p.Bind})
			}
		}
	}
	if len(targets) == 0 {
		return
	}
	got := probeAll(ctx, targets)
	for i := range items {
		for j := range items[i].Ports {
			p := items[i].Ports[j]
			if h, ok := got[probeTarget{port: p.Port, binds: p.Bind}.key()]; ok && !items[i].Internal {
				items[i].Ports[j].HTTP = h
				if p.Role == "other" && (h.Page() || speaksHTTP(h)) {
					// An unknown port that answers HTTP: the app's.
					items[i].Ports[j].Role = "web"
					items[i].Ports[j].URL = fmt.Sprintf("http://localhost:%d", p.Port)
				}
				if p.Role == "web" && h.NotHTTP {
					items[i].Ports[j].Role = "other" // gRPC or raw TCP on 8080
				}
				if h.TLS {
					items[i].Ports[j].URL = strings.Replace(items[i].Ports[j].URL, "http://", "https://", 1)
				}
			}
		}
		items[i].URL = bestPortURL(items[i].Ports)
	}
}

func parseDockerPS(out []byte) []Item {
	var items []Item
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024) // label lines get long
	for sc.Scan() {
		var c dockerPS
		if json.Unmarshal(sc.Bytes(), &c) != nil {
			continue
		}
		labels := parseLabels(c.Labels)
		name, runs := c.Names, "docker"
		if p, s := labels["com.docker.compose.project"], labels["com.docker.compose.service"]; p != "" && s != "" {
			name, runs = p, "docker "+s
		}
		it := Item{
			Name:      name,
			Kind:      "docker",
			Class:     "service", // a standalone container (ollama, a buildx builder)
			Container: c.Names,
			Runs:      []string{runs},
			Ports:     dockerPorts(c.Ports),
			Image:     c.Image,
			Path:      labels["com.docker.compose.project.working_dir"],
			Status:    c.Status,
		}
		it.URL = bestPortURL(it.Ports)
		if it.Path != "" || labels["com.ddev.site-name"] != "" {
			it.Class = "dev" // a compose project's or DDEV site's container
		}
		// DDEV site containers get merged into the DDEV site (see mergeDDEV);
		// the shared ones (router, ssh-agent) are infrastructure.
		if labels["com.ddev.platform"] == "ddev" {
			if site := labels["com.ddev.site-name"]; site != "" {
				it.ddevSite = site
			} else {
				it.Internal, it.Class = true, "system"
			}
		}
		items = append(items, it)
	}
	return items
}

// parseLabels parses "k=v,k2=v2". Values can contain commas, so a segment
// without "=" is glued back onto the previous value.
func parseLabels(s string) map[string]string {
	m := map[string]string{}
	last := ""
	for _, seg := range strings.Split(s, ",") {
		if k, v, ok := strings.Cut(seg, "="); ok {
			m[k], last = v, k
		} else if last != "" {
			m[last] += "," + seg
		}
	}
	return m
}

// dockerPorts turns "127.0.0.1:8025-8026->8025-8026/tcp, :::5432->5432/tcp"
// into one Port per published host port. Unpublished ports are skipped.
func dockerPorts(ports string) []Port {
	var out []Port
	seen := map[int]int{} // host port -> index in out
	for _, mapping := range strings.Split(ports, ", ") {
		host, container, ok := strings.Cut(mapping, "->")
		if !ok {
			continue
		}
		hostFrom, hostTo, ok := portRange(host[strings.LastIndex(host, ":")+1:])
		if !ok {
			continue
		}
		cFrom, _, _ := portRange(strings.SplitN(container, "/", 2)[0])
		bind := hostOf(host) // "127.0.0.1", "0.0.0.0", "::"
		for p := hostFrom; p <= hostTo; p++ {
			if i, ok := seen[p]; ok { // same port on IPv4 and IPv6
				if !slices.Contains(out[i].Bind, bind) {
					out[i].Bind = append(out[i].Bind, bind)
				}
				continue
			}
			seen[p] = len(out)
			port := Port{Port: p, URL: fmt.Sprintf("localhost:%d", p), Role: "other", Bind: []string{bind}}
			if known, ok := containerPorts[cFrom+(p-hostFrom)]; ok {
				port.URL = fmt.Sprintf("%s://localhost:%d", known.scheme, p)
				port.Role = known.role
			}
			out = append(out, port)
		}
	}
	return out
}

// bestPortURL is the first web port's URL, else the first port's.
func bestPortURL(ports []Port) string {
	for _, p := range ports {
		if p.Role == "web" {
			return p.URL
		}
	}
	if len(ports) > 0 {
		return ports[0].URL
	}
	return ""
}

// portRange parses "8025" or "8025-8026".
func portRange(s string) (from, to int, ok bool) {
	a, b, isRange := strings.Cut(s, "-")
	from, err := strconv.Atoi(a)
	if err != nil {
		return 0, 0, false
	}
	if !isRange {
		return from, from, true
	}
	to, err = strconv.Atoi(b)
	if err != nil || to < from {
		return 0, 0, false
	}
	return from, to, true
}
