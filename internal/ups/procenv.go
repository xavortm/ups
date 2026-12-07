package ups

import (
	"bytes"
	"encoding/binary"
	"slices"
	"strings"
	"syscall"
	"unsafe"
)

// Environment variables that say where a process was started, and the
// port variables a dev server reads.
var envKeys = map[string]bool{
	"HERDR_PANE_ID": true, "TMUX_PANE": true, "ZELLIJ_SESSION_NAME": true, "TERM_PROGRAM": true,
	"XPC_SERVICE_NAME": true, "npm_lifecycle_event": true, "npm_package_name": true,
	"PORT": true, "NUXT_PORT": true, "NITRO_PORT": true, "CI": true,
}

// readEnvs reads the envKeys variables of each pid. It asks the kernel
// (sysctl kern.procargs2), which gives each variable whole: `ps eww` joins
// them with spaces, so PORT=8080 inside npm_lifecycle_script's text looked
// like a variable. Only your own processes' environments are readable,
// which is all ups needs; others get no entry.
func readEnvs(pids []int) map[int]map[string]string {
	m := map[int]map[string]string{}
	for _, pid := range pids {
		// No entry when the environment can't be read: another user's
		// process, or an Apple-signed binary (/usr/bin/python3), for which
		// macOS returns argv only. Absent means unknown, not empty.
		if b, err := procArgs(pid); err == nil {
			if entries := parseProcArgs(b); len(entries) > 0 {
				m[pid] = pickEnv(entries)
			}
		}
	}
	return m
}

// procArgs returns sysctl {CTL_KERN, KERN_PROCARGS2, pid}: argc, the exec
// path, argv and the environment, each NUL-terminated.
func procArgs(pid int) ([]byte, error) {
	mib := [3]int32{1, 49, int32(pid)}
	n := uintptr(0)
	if _, _, e := syscall.Syscall6(syscall.SYS___SYSCTL, uintptr(unsafe.Pointer(&mib[0])), 3,
		0, uintptr(unsafe.Pointer(&n)), 0, 0); e != 0 {
		return nil, e
	}
	buf := make([]byte, n)
	if n == 0 {
		return buf, nil
	}
	if _, _, e := syscall.Syscall6(syscall.SYS___SYSCTL, uintptr(unsafe.Pointer(&mib[0])), 3,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)), 0, 0); e != 0 {
		return nil, e
	}
	return buf[:n], nil
}

// parseProcArgs returns the environment from a KERN_PROCARGS2 buffer.
func parseProcArgs(b []byte) []string {
	if len(b) < 4 {
		return nil
	}
	argc := int(binary.LittleEndian.Uint32(b))
	rest := b[4:]
	i := bytes.IndexByte(rest, 0) // the exec path
	if i < 0 {
		return nil
	}
	// argv starts at the next 8-byte boundary after the exec path's NUL
	// (measured on macOS 27). Skipping every NUL instead, as ps does, would
	// eat an empty argv[0] and count the first variable as an argument.
	start := (i + 1 + 7) &^ 7
	if start > len(rest) || slices.ContainsFunc(rest[i:start], func(c byte) bool { return c != 0 }) {
		start = i // not the layout measured: skip the NULs
		for start < len(rest) && rest[start] == 0 {
			start++
		}
	}
	rest = rest[start:]
	var env []string
	for n := 0; len(rest) > 0; n++ {
		i := bytes.IndexByte(rest, 0)
		if i < 0 {
			i = len(rest)
		}
		s := string(rest[:i])
		rest = rest[min(i+1, len(rest)):]
		if n < argc {
			continue
		}
		if s == "" || !bytes.ContainsRune([]byte(s), '=') {
			break // the end of the environment
		}
		env = append(env, s)
	}
	return env
}

// pickEnv keeps the envKeys variables of "KEY=value" entries.
func pickEnv(entries []string) map[string]string {
	env := map[string]string{}
	for _, e := range entries {
		k, v, _ := strings.Cut(e, "=")
		if envKeys[k] {
			env[k] = v
		}
	}
	return env
}
