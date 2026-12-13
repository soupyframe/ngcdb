// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/soupyframe/ngcdb/ingest"
)

// services lists the host's systemd service units, each with its process,
// the TCP ports its processes listen on (by cgroup, so a worker's socket
// counts), the package its program belongs to and that package's version
// from pkgs. Units of the operating system (osService) are kept but
// marked builtin, for filterServices. A host not booted with systemd has
// none (nil, no error); an error means the list couldn't be read, so the
// last one is kept.
func (h linuxHost) services(ctx context.Context, tcp []socket, pkgs []ingest.Package) ([]hostService, error) {
	// sd_booted(): systemd is the init only if this directory exists.
	if st, err := os.Stat(filepath.Join(h.Root, "run", "systemd", "system")); err != nil || !st.IsDir() {
		return nil, nil
	}
	files, err := h.Run(ctx, "systemctl", "list-unit-files", "--type=service", "--no-legend", "--no-pager", "--plain")
	if err != nil {
		return nil, err
	}
	loaded, err := h.Run(ctx, "systemctl", "list-units", "--type=service", "--all", "--no-legend", "--no-pager", "--plain")
	if err != nil {
		return nil, err
	}
	names := append(parseUnitNames(files), parseUnitNames(loaded)...)
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) == 0 {
		return []hostService{}, nil
	}
	out, err := h.Run(ctx, "systemctl", append([]string{"show", "--no-pager", "-p", showProperties, "--"}, names...)...)
	if err != nil && out == "" {
		return nil, err
	}

	type unitRun struct {
		u       unitInfo
		program string
		process string
	}
	var units []unitRun
	seen := map[string]bool{}
	for _, u := range parseShow(out) {
		// Aliases show their unit again; masked, missing and
		// transient units (systemd-run) and ones without a program
		// are not installed services.
		if seen[u.ID] || u.LoadState != "loaded" || u.Transient || u.ExecPath == "" {
			continue
		}
		seen[u.ID] = true
		u.ExecPath = h.execPath(u.ExecPath)
		r := unitRun{u: u, program: u.ExecPath, process: commName(u.ExecPath)}
		if u.MainPID > 0 {
			pid := strconv.FormatUint(uint64(u.MainPID), 10)
			exe, _ := h.readLink(filepath.Join(h.Root, "proc", pid, "exe"))
			r.program = programPath(u.ExecPath, exe)
			if comm, err := h.read("proc/" + pid + "/comm"); err == nil && comm != "" {
				r.process = comm
			}
		}
		units = append(units, r)
	}

	var lookup []string
	for _, r := range units {
		if !osService(r.program, "", "") {
			lookup = append(lookup, r.program)
		}
	}
	owners := h.pathOwners(ctx, lookup)
	priorities := h.priorities(ctx, owners)
	versions := map[string]string{}
	for _, p := range pkgs {
		if _, ok := versions[p.Name]; !ok {
			versions[p.Name] = p.Version
		}
	}
	ports := h.unitPorts(tcp)

	svcs := []hostService{}
	for _, r := range units {
		pkg := owners[r.program]
		svcs = append(svcs, hostService{
			Name:        r.u.ID,
			DisplayName: r.u.Description,
			Process:     r.process,
			ListenPorts: ports[r.u.ID],
			Version:     versions[pkg],
			Package:     pkg,
			State:       unitState(r.u.ActiveState, r.u.SubState, r.u.OneShot),
			Start:       unitStart(r.u.UnitFileState),
			builtin:     osService(r.program, pkg, priorities[pkg]),
		})
	}
	return sortServices(svcs), nil
}

// execPath is an ExecStart program as a full path: one named without a
// slash is looked up in systemd's search path, as systemd runs it, so
// its package (and whether it is the operating system's) can be found.
// One found nowhere stays as it is.
func (h linuxHost) execPath(p string) string {
	if p == "" || strings.Contains(p, "/") {
		return p
	}
	for _, d := range execSearchPath {
		full := d + "/" + p
		if st, err := os.Stat(filepath.Join(h.Root, filepath.FromSlash(full))); err == nil && !st.IsDir() {
			return full
		}
	}
	return p
}

func (h linuxHost) readLink(p string) (string, error) {
	if h.ReadLink != nil {
		return h.ReadLink(p)
	}
	return os.Readlink(p)
}

// pathOwners maps programs to the packages that own them: dpkg-query -S
// on a Debian-like host (asking for each program's /usr-merge alias and
// link target too), else rpm -qf. A program no package owns is absent.
func (h linuxHost) pathOwners(ctx context.Context, programs []string) map[string]string {
	owners := map[string]string{}
	slices.Sort(programs)
	programs = slices.Compact(programs)
	if len(programs) == 0 {
		return owners
	}
	if _, err := os.Stat(filepath.Join(h.Root, "var", "lib", "dpkg", "status")); err == nil {
		cands := map[string][]string{}
		var all []string
		for _, p := range programs {
			c := usrMergeAliases(p)
			if t, err := filepath.EvalSymlinks(filepath.Join(h.Root, filepath.FromSlash(p))); err == nil {
				if rel, err := filepath.Rel(h.Root, t); err == nil && !strings.HasPrefix(rel, "..") {
					if t := "/" + filepath.ToSlash(rel); t != p {
						c = append(c, usrMergeAliases(t)...)
					}
				}
			}
			cands[p] = c
			all = append(all, c...)
		}
		// Exits 1 if any path is unowned, still printing the others.
		out, err := h.Run(ctx, "dpkg-query", append([]string{"-S"}, all...)...)
		if errors.Is(err, errNotFound) {
			return owners
		}
		found := parseDpkgSearch(out)
		for _, p := range programs {
			for _, c := range cands[p] {
				if pkg, ok := found[c]; ok {
					owners[p] = pkg
					break
				}
			}
		}
		return owners
	}
	var exist []string
	for _, p := range programs {
		if _, err := os.Stat(filepath.Join(h.Root, filepath.FromSlash(p))); err == nil {
			exist = append(exist, p)
		}
	}
	if len(exist) == 0 {
		return owners
	}
	args := append([]string{"-qf", "--qf", `%{NAME}\n`, "--"}, exist...)
	out, err := h.Run(ctx, "rpm", args...)
	if errors.Is(err, errNotFound) {
		return owners
	}
	if got, ok := parseRPMOwners(out, exist); ok {
		return got
	}
	for _, p := range exist { // a file two packages own: ask one by one
		out, _ := h.Run(ctx, "rpm", "-qf", "--qf", `%{NAME}\n`, "--", p)
		if name, _, _ := strings.Cut(strings.TrimSpace(out), "\n"); name != "" && !strings.Contains(name, " ") {
			owners[p] = name
		}
	}
	return owners
}

// priorities reads the Debian priority of each owning package; nil on
// other hosts.
func (h linuxHost) priorities(ctx context.Context, owners map[string]string) map[string]string {
	if _, err := os.Stat(filepath.Join(h.Root, "var", "lib", "dpkg", "status")); err != nil || len(owners) == 0 {
		return nil
	}
	var names []string
	for _, p := range owners {
		names = append(names, p)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	out, _ := h.Run(ctx, "dpkg-query", append([]string{"-W", "-f", `${Package}\t${Priority}\n`}, names...)...)
	return parsePriorities(out)
}

// unitPorts maps service units to the TCP ports their processes listen
// on, finding each listening process's unit in /proc/<pid>/cgroup.
func (h linuxHost) unitPorts(tcp []socket) map[string][]int {
	out := map[string][]int{}
	for pid, ports := range listenPortsByPID(tcp) {
		text, err := h.read("proc/" + strconv.FormatUint(uint64(pid), 10) + "/cgroup")
		if err != nil {
			continue
		}
		unit := cgroupUnit(text)
		if unit == "" {
			continue
		}
		for _, p := range ports {
			if !slices.Contains(out[unit], p) {
				out[unit] = append(out[unit], p)
			}
		}
	}
	for _, p := range out {
		slices.Sort(p)
	}
	return out
}
