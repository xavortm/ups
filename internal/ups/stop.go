package ups

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// stopCommand is Item.Stop: how to stop a dev item by hand. Anything that
// isn't class "dev" gets none, so an agent can't take an app down by
// running every item's stop command.
func stopCommand(it Item) string {
	if it.Class != "dev" || it.Internal || it.System {
		return ""
	}
	switch it.Kind {
	case "process":
		if len(it.PIDs) > 0 {
			return "kill " + joinPIDs(it.PIDs)
		}
	case "docker":
		if it.ddevSite != "" && haveDDEV() { // `ddev list` failed: still stop it DDEV's way
			return "ddev stop " + it.ddevSite
		}
		if it.Container != "" {
			return "docker stop " + it.Container
		}
	case "ddev":
		return "ddev stop " + it.Name
	}
	return ""
}

// OnPort narrows a process item to what serves port:
//   - its listeners (two processes may hold one port number, on 127.0.0.1
//     and ::1) and everything under them, ports or not (workerd under vite);
//   - the item's processes above them (through any `sh -c` or pnpm), so a
//     supervisor (nodemon, tsx watch) doesn't start them again, unless it
//     also runs another of the item's servers: vite and storybook in one
//     folder are one item, and stopping :6006 must leave vite running.
func (it Item) OnPort(port int) Item {
	if it.Kind != "process" || it.Stop == "" {
		return it
	}
	holders := it.holders[port]
	if len(holders) == 0 {
		for _, p := range it.Ports {
			if p.Port == port && p.PID != 0 {
				holders = []int{p.PID}
			}
		}
	}
	if len(holders) == 0 {
		return it
	}
	isUnder := func(pid int) bool { // a target holder, or below one
		return slices.Contains(holders, pid) ||
			slices.ContainsFunc(it.ancestors[pid], func(a int) bool { return slices.Contains(holders, a) })
	}
	// Servers outside the target, and everything above them, stay.
	keep := map[int]bool{}
	others := []int{}
	for _, hs := range it.holders {
		others = append(others, hs...)
	}
	for _, p := range it.Ports { // items built without holders
		others = append(others, p.PID)
	}
	for _, o := range others {
		if o == 0 || isUnder(o) {
			continue
		}
		keep[o] = true
		for _, a := range it.ancestors[o] {
			keep[a] = true
		}
	}
	var pids []int
	for _, pid := range it.PIDs {
		above := slices.ContainsFunc(holders, func(h int) bool { return slices.Contains(it.ancestors[h], pid) })
		if isUnder(pid) || above && !keep[pid] {
			pids = append(pids, pid)
		}
	}
	for _, h := range holders { // a holder not in PIDs (tests)
		if !slices.Contains(pids, h) {
			pids = append(pids, h)
		}
	}
	slices.Sort(pids)
	it.PIDs = pids
	it.Stop = "kill " + joinPIDs(pids)
	return it
}

// StopPlan is what `ups stop` does: SIGTERM to processes, one `docker stop`
// for all containers, one `ddev stop` for all sites, or `ddev poweroff`
// for all of DDEV (sites, router and ssh-agent).
type StopPlan struct {
	PIDs       []int
	Containers []string
	Sites      []string
	Poweroff   bool
}

// PlanStop collects the items' stop actions. Items without a Stop command
// are left out. With poweroff, DDEV sites go through `ddev poweroff`.
func PlanStop(items []Item, poweroff bool) StopPlan {
	p := StopPlan{Poweroff: poweroff}
	for _, it := range items {
		if it.Stop == "" {
			continue
		}
		switch it.Kind {
		case "process":
			for _, pid := range it.PIDs {
				if !slices.Contains(p.PIDs, pid) {
					p.PIDs = append(p.PIDs, pid)
				}
			}
		case "docker":
			if it.ddevSite != "" && haveDDEV() {
				if !poweroff && !slices.Contains(p.Sites, it.ddevSite) {
					p.Sites = append(p.Sites, it.ddevSite)
				}
				continue
			}
			if !slices.Contains(p.Containers, it.Container) {
				p.Containers = append(p.Containers, it.Container)
			}
		case "ddev":
			if !poweroff && !slices.Contains(p.Sites, it.Name) {
				p.Sites = append(p.Sites, it.Name)
			}
		}
	}
	return p
}

// Empty: nothing to stop.
func (p StopPlan) Empty() bool {
	return len(p.PIDs) == 0 && len(p.Containers) == 0 && len(p.Sites) == 0 && !p.Poweroff
}

// Run performs the plan. Processes get SIGTERM and up to wait to exit; any
// still running are reported (with the `kill -9` to use), never killed hard.
// Every step runs even if an earlier one failed; the errors are joined.
func (p StopPlan) Run(ctx context.Context, wait time.Duration) error {
	var errs []error
	if len(p.PIDs) > 0 {
		errs = append(errs, terminate(p.PIDs, wait))
	}
	if len(p.Containers) > 0 {
		errs = append(errs, runCmd(ctx, "docker", append([]string{"stop"}, p.Containers...)...))
	}
	if len(p.Sites) > 0 {
		errs = append(errs, runCmd(ctx, "ddev", append([]string{"stop"}, p.Sites...)...))
	}
	if p.Poweroff {
		errs = append(errs, runCmd(ctx, "ddev", "poweroff"))
	}
	return errors.Join(errs...)
}

func terminate(pids []int, wait time.Duration) error {
	var errs []error
	alive := []int{}
	for _, pid := range pids {
		err := syscall.Kill(pid, syscall.SIGTERM)
		switch {
		case err == nil:
			alive = append(alive, pid)
		case errors.Is(err, syscall.ESRCH): // already gone
		default:
			errs = append(errs, fmt.Errorf("kill %d: %w", pid, err))
		}
	}
	for deadline := time.Now().Add(wait); len(alive) > 0 && time.Now().Before(deadline); {
		time.Sleep(100 * time.Millisecond)
		alive = slices.DeleteFunc(alive, gone)
	}
	alive = slices.DeleteFunc(alive, gone) // one last look: it may have just exited
	if len(alive) > 0 {
		errs = append(errs, fmt.Errorf("still running after %s: %s (force it: kill -9 %[2]s)",
			wait, joinPIDs(alive)))
	}
	return errors.Join(errs...)
}

// HaveDDEV reports whether the ddev CLI is on PATH (for `ddev poweroff`).
func HaveDDEV() bool { return haveDDEV() }

// IsTempRoot: a temp folder itself (/tmp, your /var/folders/…/T), which
// holds anyone's one-off servers, not one project.
func IsTempRoot(path string) bool { return slices.Contains(tempDirs, path) || userTemp(path) == path }

// haveDDEV: the ddev CLI is on PATH. Without it, a DDEV site's containers
// are stopped with docker. A var so tests can pretend either way.
var haveDDEV = func() bool {
	_, err := exec.LookPath("ddev")
	return err == nil
}

// alive: the process exists (EPERM: it does, but isn't ours).
func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// gone: the process has exited, or is a zombie waiting for its parent to
// reap it (ps state Z), which kill(pid, 0) still finds.
func gone(pid int) bool {
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) // exited just now
	}
	return isZombie(out)
}

// isZombie parses `ps -o stat= -p <pid>`: state Z ("Z ", "Z+").
func isZombie(out []byte) bool {
	return strings.HasPrefix(strings.TrimSpace(string(out)), "Z")
}

func runCmd(ctx context.Context, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func joinPIDs(pids []int) string {
	s := make([]string, len(pids))
	for i, p := range pids {
		s[i] = strconv.Itoa(p)
	}
	return strings.Join(s, " ")
}

// IsDDEVSiteContainer: a DDEV site's own container, left as a docker item
// when `ddev list` failed or timed out. The site is still up.
func IsDDEVSiteContainer(it Item) bool {
	return it.ddevSite != ""
}

// IsDDEVInfra: DDEV's shared containers (router, ssh-agent), which keep
// running after the last site stops until `ddev poweroff`.
func IsDDEVInfra(it Item) bool {
	return it.Internal && (it.Container == "ddev-router" || it.Container == "ddev-ssh-agent")
}
