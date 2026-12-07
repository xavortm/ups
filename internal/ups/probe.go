package ups

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// HTTPInfo is what a port answered to `GET /`. It replaces guessing from the
// port number: a page that returns text/html is the one you'd open.
type HTTPInfo struct {
	Status      int    `json:"status,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	Title       string `json:"title,omitempty"`
	// NotHTTP: the port accepted a connection but didn't answer in HTTP.
	NotHTTP bool `json:"not_http,omitempty"`
	// TLS: it answered over HTTPS (vite with server.https), not plain HTTP.
	TLS bool `json:"tls,omitempty"`
}

// HTML reports a web page (any status, so a 404 page still counts).
func (h *HTTPInfo) HTML() bool {
	return h != nil && strings.HasPrefix(h.ContentType, "text/html")
}

// Page: an HTML answer that is a page. A 400 to a plain GET / means the
// port speaks something else: Node's inspector answers with a 400 HTML
// error, and so do TLS servers spoken to in plain HTTP.
func (h *HTTPInfo) Page() bool {
	return h.HTML() && h.Status != http.StatusBadRequest
}

const probeTimeout = 600 * time.Millisecond

// probeTarget is one port to probe, at the address it's bound to.
type probeTarget struct {
	port  int
	binds []string
}

// probeKey identifies a probed socket: two processes can hold the same port
// on different addresses (127.0.0.1:3000 and [::1]:3000).
type probeKey struct {
	host string
	port int
}

func (t probeTarget) key() probeKey { return probeKey{probeHost(t.binds), t.port} }

// probeAll GETs each target in parallel. Ports that time out are left out
// (a cold dev server may just be slow), so a missing entry means "unknown".
func probeAll(ctx context.Context, targets []probeTarget) map[probeKey]*HTTPInfo {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DisableKeepAlives: true, Proxy: nil,
			// Local HTTPS dev servers use self-signed certificates.
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
	}
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		out = map[probeKey]*HTTPInfo{}
	)
	for _, t := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if h := probe(ctx, client, t); h != nil {
				mu.Lock()
				out[t.key()] = h
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return out
}

func probe(ctx context.Context, client *http.Client, t probeTarget) *HTTPInfo {
	h, err := get(ctx, client, "http", t)
	if err == nil {
		// Go and nginx answer a plain request on a TLS port with a 400.
		if h.Status == http.StatusBadRequest {
			if s, err := get(ctx, client, "https", t); err == nil {
				s.TLS = true
				return s
			}
		}
		return h
	}
	if unknown(err) {
		return nil
	}
	// Node (vite with server.https) drops a plain request on a TLS port.
	h, tlsErr := get(ctx, client, "https", t)
	if tlsErr == nil {
		h.TLS = true
		return h
	}
	// Only an answer in another protocol says "not HTTP". A reset or an
	// empty EOF happens to a dev server mid-restart: unknown, never demote.
	if protocolError(err) && !unknown(tlsErr) {
		return &HTTPInfo{NotHTTP: true}
	}
	return nil
}

// unknown: the probe learned nothing (timed out, or nothing listening now).
func unknown(err error) bool {
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) ||
		strings.Contains(err.Error(), "connection refused")
}

// protocolError: the port answered, but not in HTTP.
func protocolError(err error) bool {
	return strings.Contains(err.Error(), "malformed HTTP")
}

func get(ctx context.Context, client *http.Client, scheme string, t probeTarget) (*HTTPInfo, error) {
	u := fmt.Sprintf("%s://%s/", scheme, net.JoinHostPort(probeHost(t.binds), fmt.Sprint(t.port)))
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	// Dev servers (Vite, Next) reject unknown Host headers; localhost is always allowed.
	req.Host = fmt.Sprintf("localhost:%d", t.port)
	req.Header.Set("User-Agent", "ups")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	h := &HTTPInfo{Status: resp.StatusCode, ContentType: strings.TrimSpace(strings.SplitN(resp.Header.Get("Content-Type"), ";", 2)[0])}
	if h.HTML() {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		h.Title = pageTitle(body)
	}
	return h, nil
}

// probeHost picks an address the server actually listens on: Vite often
// binds only [::1], where 127.0.0.1 is refused.
func probeHost(binds []string) string {
	for _, b := range binds {
		if b == "127.0.0.1" || isWildcard(b) {
			return "127.0.0.1"
		}
	}
	for _, b := range binds {
		if b == "::1" {
			return "::1"
		}
	}
	if len(binds) > 0 {
		return binds[0]
	}
	return "127.0.0.1"
}

var titleRe = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

func pageTitle(body []byte) string {
	m := titleRe.FindSubmatch(body)
	if m == nil {
		return ""
	}
	t := strings.Join(strings.Fields(html.UnescapeString(string(m[1]))), " ")
	if r := []rune(t); len(r) > 80 {
		t = string(r[:79]) + "…"
	}
	return t
}

// isWildcard: bound to every interface, so reachable from the LAN.
func isWildcard(bind string) bool {
	switch bind {
	case "*", "0.0.0.0", "::", "":
		return true
	}
	return false
}

func exposed(binds []string) bool {
	for _, b := range binds {
		if isWildcard(b) {
			return true
		}
	}
	return false
}

// lanIP is this Mac's address on the local network (Wi-Fi or Ethernet), for
// opening a dev server from a phone. "" when offline.
func lanIP() string {
	ifcs, _ := net.Interfaces()
	var names []string
	addrsOf := map[string][]net.Addr{}
	for _, ifc := range ifcs {
		if ifc.Flags&net.FlagUp != 0 && ifc.Flags&net.FlagLoopback == 0 {
			names = append(names, ifc.Name)
			addrsOf[ifc.Name], _ = ifc.Addrs()
		}
	}
	return pickLANIP(names, addrsOf)
}

// pickLANIP picks the address a phone on the same network can reach: an
// enN interface (Wi-Fi, Ethernet, USB/Thunderbolt adapters; en0 first),
// IPv4, not self-assigned 169.254.x.x (DHCP failed, Thunderbolt Bridge).
// VPN tunnels and VM bridges aren't enN, so they're skipped.
func pickLANIP(names []string, addrsOf map[string][]net.Addr) string {
	slices.SortFunc(names, func(a, b string) int {
		if len(a) != len(b) {
			return len(a) - len(b) // en2 before en10
		}
		return strings.Compare(a, b)
	})
	for _, name := range names {
		if !strings.HasPrefix(name, "en") {
			continue
		}
		for _, a := range addrsOf[name] {
			ipn, ok := a.(*net.IPNet)
			if ok && ipn.IP.To4() != nil && !ipn.IP.IsLoopback() && !ipn.IP.IsLinkLocalUnicast() {
				return ipn.IP.String()
			}
		}
	}
	return ""
}

// setLAN fills Port.LANURL for ports bound to all interfaces.
func setLAN(items []Item, ip string) {
	if ip == "" {
		return
	}
	for i := range items {
		for j := range items[i].Ports {
			p := &items[i].Ports[j]
			if exposed(p.Bind) && strings.Contains(p.URL, "://localhost:") {
				p.LANURL = strings.Replace(p.URL, "://localhost:", "://"+ip+":", 1)
			}
		}
	}
}
