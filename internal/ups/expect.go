package ups

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Default ports of dev tools that silently pick the next free port when
// theirs is taken (Vite 5173 -> 5174), so ups can say why.
var toolPorts = map[string]int{
	"vite": 5173, "astro": 4321, "storybook": 6006, "next": 3000, "nuxt": 3000,
	"remix": 5173, "react-router": 5173, "wrangler": 8787, "hugo": 1313,
}

// Config files that may set a server port, per tool: a name read with any
// extension (vite.config.ts, .mts, .cjs, …).
var toolConfigs = map[string][]string{
	"vite": {"vite.config"}, "remix": {"vite.config"}, "react-router": {"vite.config"},
	"astro": {"astro.config"}, "nuxt": {"nuxt.config"},
	"wrangler": {"wrangler.json", "wrangler.jsonc", "wrangler.toml"}, // wrangler's own order
}

// configFiles lists the tool's config files that exist in dir, in the
// order the tool itself looks (Vite: .js, .mjs, .ts, .cjs, .mts, .cts).
// Exact names only: vite.config.e2e.ts is some other config.
func configFiles(tool, dir string) []string {
	var out []string
	for _, name := range toolConfigs[tool] {
		names := []string{name}
		if !strings.HasPrefix(name, "wrangler.") {
			names = nil
			for _, ext := range []string{".js", ".mjs", ".ts", ".cjs", ".mts", ".cts"} {
				names = append(names, name+ext)
			}
		}
		for _, n := range names {
			if _, err := os.Stat(filepath.Join(dir, n)); err == nil {
				out = append(out, filepath.Join(dir, n))
			}
		}
	}
	return out
}

// hasEnvFile: a .env file Nuxt or Next load themselves after start, so a
// PORT in it never shows in ps. Only its existence is checked: .env files
// hold secrets and ups never reads them.
func hasEnvFile(dir string) bool {
	for _, n := range []string{".env", ".env.local", ".env.development", ".env.development.local"} {
		if _, err := os.Stat(filepath.Join(dir, n)); err == nil {
			return true
		}
	}
	return false
}

// envPort is the port a tool reads from its environment: $PORT for Next
// and Nuxt, and Nuxt's own NUXT_PORT and NITRO_PORT first.
func envPort(tool string, env map[string]string) string {
	if tool == "nuxt" {
		for _, k := range []string{"NUXT_PORT", "NITRO_PORT"} {
			if env[k] != "" {
				return env[k]
			}
		}
	}
	return env["PORT"]
}

// Tools that take their port from $PORT.
var envPortTools = map[string]bool{"next": true, "nuxt": true}

var (
	portFlagRe = regexp.MustCompile(`(?:^|\s)(?:--port|-p)(?:=|\s+)(\d{2,5})(?:\s|$)`)
	portKeyRe  = regexp.MustCompile(`\bport\s*:\s*([^\s,}]*)`)
	// wrangler: "dev": { "port": 8790 } (JSON) or [dev] port = 8790 (TOML).
	wranglerPortRe  = regexp.MustCompile(`(?s)(?:"dev"\s*:\s*\{[^}]*?"port"\s*:\s*|\[dev\][^\[]*?\bport\s*=\s*)(\d{2,5})`)
	configFlagRe    = regexp.MustCompile(`(^|\s)(--config|-c)(=|\s)`)
	rootFlagRe      = regexp.MustCompile(`(^|\s)--root(=|\s)`)
	tomlCommentRe   = regexp.MustCompile(`(?m)#.*$`)
	borrowsConfigRe = regexp.MustCompile(`mergeConfig\(|\.\.\.\s*[A-Za-z_$]|from\s+['"]\.\.?/`)
)

// expectedPort is the port a dev tool asked for: --port/-p, else $PORT (for
// tools that read it), else its config file, else the tool's default.
// 0 if unknown.
func expectedPort(tool, args, cwd, envPort string) int {
	def, ok := toolPorts[tool]
	if !ok {
		return 0
	}
	if m := portFlagRe.FindStringSubmatch(args); m != nil {
		p, _ := strconv.Atoi(m[1])
		return p
	}
	if p, err := strconv.Atoi(envPort); err == nil && envPortTools[tool] {
		return p
	}
	// The config lives elsewhere: unknown. A wrong "wanted" port is worse
	// than none, since it tells you to restart a server that's fine.
	if configFlagRe.MatchString(args) || rootFlagRe.MatchString(args) {
		return 0
	}
	if envPortTools[tool] && hasEnvFile(cwd) {
		return 0
	}
	if tool == "wrangler" && len(configFiles(tool, cwd)) == 0 {
		return 0 // wrangler also finds a config in a parent folder
	}
	block := "server"
	if tool == "nuxt" {
		block = "devServer"
	}
	switch _, sub := program(args); {
	case tool == "wrangler" && sub == "pages":
		def = 8788 // `wrangler pages dev`
	case tool == "wrangler" && sub != "dev":
		return 0
	case tool == "remix" && sub != "vite:dev":
		return 0 // classic `remix dev` serves on 3000/3001, not Vite's port
	case tool == "vite" && sub == "preview":
		block, def = "preview", 4173 // vite preview reads preview.port
	}
	if tool != "wrangler" && rootArg(tool, args) {
		return 0 // `vite apps/web`, `nuxi dev apps/web`: the config is in that root
	}
	for _, name := range configFiles(tool, cwd) {
		b, err := os.ReadFile(name)
		if err != nil {
			continue
		}
		if tool == "wrangler" {
			src := stripComments(string(b)) // wrangler.jsonc
			if strings.HasSuffix(name, ".toml") {
				src = tomlCommentRe.ReplaceAllString(string(b), "")
			}
			if m := wranglerPortRe.FindStringSubmatch(src); m != nil {
				p, _ := strconv.Atoi(string(m[1]))
				return p
			}
			return def
		}
		src := stripComments(string(b))
		if p, set := objectPort(src, block); set {
			return p // 0 when it's an expression: unknown, so no warning
		}
		if regexp.MustCompile(`\b`+block+`\b`).MatchString(src) || borrowsConfigRe.MatchString(src) {
			// `server: opts`, `{ server }`, `server: { port }`, or the port may
			// come from another file (mergeConfig, a spread, a local import).
			return 0
		}
		return def
	}
	return def
}

// stripComments removes // and /* */ comments from JS/TS source, leaving
// strings alone: the glob '**/node_modules/**' and 'http://x' are not
// comments. Newlines in comments are kept, so line structure stays.
func stripComments(src string) string {
	var b strings.Builder
	var quote rune  // the open string's quote, or 0
	last := rune(0) // the last code character: a regex can follow ( , = : [ ! & | ? { } ; or nothing
	rs := []rune(src)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		next := rune(0)
		if i+1 < len(rs) {
			next = rs[i+1]
		}
		switch {
		case quote != 0:
			b.WriteRune(r)
			if r == '\\' && i+1 < len(rs) {
				i++
				b.WriteRune(rs[i])
			} else if r == quote {
				quote, last = 0, r
			}
			continue
		case r == '\'', r == '"', r == '`':
			quote = r
			b.WriteRune(r)
			continue
		case r == '/' && next == '/':
			for i < len(rs) && rs[i] != '\n' {
				i++
			}
			if i < len(rs) {
				b.WriteRune('\n')
			}
			continue
		case r == '/' && next == '*':
			for i += 2; i < len(rs) && !(rs[i] == '*' && i+1 < len(rs) && rs[i+1] == '/'); i++ {
				if rs[i] == '\n' {
					b.WriteRune('\n')
				}
			}
			i++ // past the closing '/'
			continue
		case r == '/' && (last == 0 || strings.ContainsRune("(,=:[!&|?{};>", last) || afterKeyword(b.String())):
			// A regex literal (/^\/\//): copy it whole, its // is no comment.
			class := false
			b.WriteRune(r)
			for i++; i < len(rs) && rs[i] != '\n'; i++ {
				b.WriteRune(rs[i])
				if rs[i] == '\\' && i+1 < len(rs) {
					i++
					b.WriteRune(rs[i])
					continue
				}
				if rs[i] == '[' {
					class = true
				} else if rs[i] == ']' {
					class = false
				} else if rs[i] == '/' && !class {
					break
				}
			}
			if i < len(rs) && rs[i] == '\n' {
				i-- // no closing '/' on the line (a division): the newline stays
			}
			last = '/'
			continue
		}
		b.WriteRune(r)
		if r != ' ' && r != '\t' && r != '\n' && r != '\r' {
			last = r
		}
	}
	return b.String()
}

// afterKeyword: the code so far ends with a keyword a regex can follow
// (`return /x/`), not a name being divided (`total / 2`).
func afterKeyword(code string) bool {
	code = strings.TrimRight(code, " \t\n\r")
	for _, k := range []string{"return", "typeof", "case", "in", "of", "void", "yield", "await"} {
		if strings.HasSuffix(code, k) {
			before := strings.TrimSuffix(code, k)
			if before == "" || !isIdent(rune(before[len(before)-1])) {
				return true
			}
		}
	}
	return false
}

func isIdent(r rune) bool {
	return r == '_' || r == '$' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

// Tool flags whose value is the next argument (`vite --mode staging`).
var toolValueFlags = map[string]bool{"--host": true, "--mode": true, "-m": true, "--base": true,
	"--logLevel": true, "-l": true, "--open": true, "--filter": true, "--dotenv": true, "--envName": true}

// Subcommands that serve from the current folder.
var serveSubcommands = map[string]bool{"dev": true, "serve": true, "preview": true, "vite:dev": true, "start": true}

// rootArg: the tool is given a project folder (`vite apps/web`, `vite
// --strictPort apps/web`, `nuxi dev apps/web`), so its config is there, not
// in cwd. A value flag's value isn't one: `vite --host 0.0.0.0`.
func rootArg(tool, args string) bool {
	f := strings.Fields(args)
	at := -1
	for i, a := range f {
		if t := toolIndex(a); t >= 0 && tools[t] == tool { // nuxi.mjs is nuxt
			at = i
			break
		}
	}
	if at < 0 {
		return false
	}
	rest := f[at+1:]
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case toolValueFlags[a]:
			i++ // its value
		case strings.HasPrefix(a, "-"):
		case i == 0 && serveSubcommands[a]:
		default:
			return true
		}
	}
	return false
}

// objectPort reads `port: 5180` written directly in `<block>: { … }` (not
// in a nested object such as `hmr: { port }`). Of several such blocks, the
// least nested is the config's own (vitest's `test: { server }` isn't).
// set reports a port key was there; p is 0 when its value isn't a number
// (`Number(process.env.PORT)`).
func objectPort(src, block string) (p int, set bool) {
	var loc []int
	best := -1
	for _, l := range regexp.MustCompile(`\b`+block+`\s*:\s*\{`).FindAllStringIndex(src, -1) {
		d := strings.Count(src[:l[0]], "{") - strings.Count(src[:l[0]], "}")
		if best < 0 || d < best {
			loc, best = l, d
		}
	}
	if loc == nil {
		return 0, false
	}
	// Keep only the block's own level: nested objects become spaces.
	var top strings.Builder
	depth := 1
	for _, r := range src[loc[1]:] {
		switch r {
		case '{':
			depth++
		case '}':
			depth--
		}
		if depth == 0 {
			break
		}
		if depth == 1 && r != '}' {
			top.WriteRune(r)
		} else {
			top.WriteRune(' ')
		}
	}
	m := portKeyRe.FindStringSubmatch(top.String())
	if m == nil {
		return 0, false
	}
	p, err := strconv.Atoi(m[1])
	if err != nil || p < 1 || p > 65535 {
		return 0, true
	}
	return p, true
}
