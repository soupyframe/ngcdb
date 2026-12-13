// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// This file holds the Linux service collector's parsing and rules, kept
// free of system calls so they are tested on every platform;
// linux_services.go asks systemctl and the package manager.

// unitInfo is one service unit as systemctl show describes it.
type unitInfo struct {
	ID, Description       string
	LoadState             string // "loaded", "not-found", "masked", ...
	ActiveState, SubState string
	UnitFileState         string // "enabled", "disabled", "static", ...
	ExecPath              string // the first ExecStart's program
	MainPID               uint32
	Transient             bool
	OneShot               bool // Type=oneshot
}

// showProperties are the properties the agent asks systemctl show for.
const showProperties = "Id,Description,LoadState,ActiveState,SubState,UnitFileState,ExecStart,MainPID,Transient,Type"

// parseUnitNames reads the first column of systemctl list-unit-files or
// list-units (--plain --no-legend): the service units, leaving out
// templates ("getty@.service"), which only run as instances
// (list-units lists those).
func parseUnitNames(out string) []string {
	var names []string
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		n := strings.TrimPrefix(f[0], "●") // a failed unit without --plain
		if n == "" && len(f) > 1 {
			n = f[1]
		}
		if !strings.HasSuffix(n, ".service") || strings.HasSuffix(n, "@.service") {
			continue
		}
		names = append(names, n)
	}
	return names
}

// parseShow reads systemctl show output for several units: blocks of
// key=value lines separated by a blank line.
func parseShow(out string) []unitInfo {
	var units []unitInfo
	for _, block := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n\n") {
		var u unitInfo
		for _, line := range strings.Split(block, "\n") {
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			switch k {
			case "Id":
				u.ID = v
			case "Description":
				u.Description = unquote(v)
			case "LoadState":
				u.LoadState = v
			case "ActiveState":
				u.ActiveState = v
			case "SubState":
				u.SubState = v
			case "UnitFileState":
				u.UnitFileState = v
			case "ExecStart":
				if u.ExecPath == "" {
					u.ExecPath = execStartPath(v)
				}
			case "MainPID":
				if n, err := strconv.ParseUint(v, 10, 32); err == nil {
					u.MainPID = uint32(n)
				}
			case "Transient":
				u.Transient = v == "yes"
			case "Type":
				u.OneShot = v == "oneshot"
			}
		}
		if u.ID != "" {
			units = append(units, u)
		}
	}
	return units
}

// unquote drops one pair of double quotes around a whole value. systemd
// keeps them in a Description ("Description=\"Regenerate …\""), where a
// unit author meant them as quoting.
func unquote(v string) string {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		return v[1 : len(v)-1]
	}
	return v
}

// execSearchPath is where systemd looks for an ExecStart program named
// without a slash ("ExecStart=udevadm trigger"), in order
// (systemd.service(5)). systemctl show reports such a program by its bare
// name until the unit runs.
var execSearchPath = []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}

// execStartPath is the program of the first command in an ExecStart
// value: "{ path=/usr/sbin/nginx ; argv[]=/usr/sbin/nginx -g … ; … }".
func execStartPath(v string) string {
	_, rest, ok := strings.Cut(v, "path=")
	if !ok {
		return ""
	}
	if i := strings.Index(rest, " ;"); i >= 0 {
		rest = rest[:i]
	}
	return strings.TrimSpace(rest)
}

// cgroupUnit is the service unit a process belongs to, from
// /proc/<pid>/cgroup: the last path element ending in ".service" of the
// unified hierarchy ("0::/system.slice/nginx.service"), else of the
// systemd one (cgroup v1, "1:name=systemd:/…"). A container's agent sees
// its own units (cgroup namespace) or the host's prefix before them
// ("/lxc/101/system.slice/nginx.service"); either way the last one is the
// container's.
func cgroupUnit(text string) string {
	var unified, named string
	for _, line := range strings.Split(text, "\n") {
		parts := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(parts) != 3 {
			continue
		}
		switch {
		case parts[0] == "0" && parts[1] == "":
			unified = parts[2]
		case slices.Contains(strings.Split(parts[1], ","), "name=systemd"):
			named = parts[2]
		}
	}
	for _, p := range []string{unified, named} {
		elems := strings.Split(p, "/")
		for i := len(elems) - 1; i >= 0; i-- {
			if strings.HasSuffix(elems[i], ".service") {
				return elems[i]
			}
		}
	}
	return ""
}

// interpreter matches the programs a script runs in. A service whose main
// process is one is named by its ExecStart program instead (the script,
// a virtualenv's gunicorn), so its package is not just "python3".
var interpreter = regexp.MustCompile(`^(python|perl|ruby|node|nodejs|java|bash|sh|dash|ksh|zsh|php|lua|tclsh|pwsh|dotnet|mono)[0-9.]*$`)

// programPath is the file a service runs, whose package it belongs to:
// its main process's executable while it runs (the daemon a wrapper
// script starts, such as postgres from pg_ctlcluster), unless that is an
// interpreter or unknown; else its ExecStart program.
func programPath(execPath, exe string) string {
	exe = strings.TrimSuffix(exe, " (deleted)") // replaced by an upgrade since it started
	if exe == "" || interpreter.MatchString(path.Base(exe)) {
		return execPath
	}
	return exe
}

// commName is a process name as the kernel's comm holds it: the first 15
// bytes of the program's file name. Endpoints name their process so, and
// an application's processes are matched with those.
func commName(file string) string {
	n := path.Base(file)
	if n == "." || n == "/" {
		return ""
	}
	if len(n) > 15 {
		n = n[:15]
	}
	return n
}

// systemdOwnDirs hold systemd's own helpers (systemd-journald, -logind,
// -udevd, user@.service's manager); a unit running one is the operating
// system's without asking the package manager.
var systemdOwnDirs = []string{"/usr/lib/systemd/", "/lib/systemd/"}

// osPackages are packages whose services are the operating system's: the
// base services of the Debian, Ubuntu, RHEL and SUSE families (init,
// login, logging, time, network, storage, security, package updates,
// hypervisor and cloud guest tools). Globs, matched against the owning
// package's name. On Debian-like hosts packages of priority required,
// important or standard count too. A service whose program no package
// owns (/opt, /usr/local) is never the operating system's.
var osPackages = []string{
	// init, login, D-Bus, devices
	"systemd", "systemd-*", "udev", "dbus", "dbus-broker", "dbus-daemon", "polkit", "polkitd", "policykit-1",
	"util-linux", "util-linux-*", "kbd", "console-setup", "keyboard-setup", "plymouth", "kmod",
	"initscripts", "sysvinit-utils", "procps", "procps-ng", "coreutils", "bash", "dash",
	// remote login, scheduling, logging, time
	"openssh-server", "openssh", "cron", "cronie", "cronie-anacron", "anacron", "rsyslog", "logrotate",
	"chrony", "ntp", "ntpsec", "systemd-timesyncd",
	// network
	"network-manager", "NetworkManager", "NetworkManager-*", "networkd-dispatcher", "netplan.io",
	"ifupdown", "ifupdown2", "dhcpcd*", "isc-dhcp-client", "dhcp-client", "wpasupplicant", "wpa_supplicant",
	"iptables", "iptables-*", "nftables", "firewalld", "ufw", "avahi", "avahi-daemon", "rpcbind",
	"nfs-common", "nfs-utils", "ModemManager", "modemmanager", "bluez",
	// storage and hardware
	"lvm2", "mdadm", "multipath-tools", "device-mapper-multipath", "e2fsprogs", "xfsprogs", "btrfs-progs",
	"udisks2", "upower", "smartmontools", "irqbalance", "tuned", "thermald", "acpid", "lm-sensors",
	"lm_sensors", "rng-tools", "rng-tools5", "haveged", "fwupd", "microcode_ctl", "kdump-tools",
	"kexec-tools", "sysstat", "accountsservice", "rtkit",
	// security and identity
	"apparmor", "selinux-policy*", "policycoreutils", "audit", "auditd", "sssd", "sssd-*", "realmd",
	"oddjob", "oddjob-mkhomedir", "gssproxy", "sudo",
	// package management and updates
	"apt", "unattended-upgrades", "packagekit", "PackageKit", "dnf", "dnf-automatic", "dnf-data",
	"yum", "yum-cron", "zypper", "snapd", "man-db", "mlocate", "plocate", "apport", "whoopsie",
	"ubuntu-advantage-tools", "ubuntu-pro-client", "update-notifier-common", "base-files", "motd-news-config",
	"subscription-manager", "rhsm*", "insights-client", "pollinate",
	// guest agents and cloud
	"cloud-init", "cloud-guest-utils", "qemu-guest-agent", "open-vm-tools", "hyperv-daemons",
	"walinuxagent", "WALinuxAgent", "google-guest-agent", "lxcfs",
}

// osPriorities are the Debian priorities of the base system.
var osPriorities = map[string]bool{"required": true, "important": true, "standard": true}

// osService reports whether a service is part of the operating system:
// its program is one of systemd's own, or its package is an OS package
// (osPackages, or a Debian priority of the base system).
func osService(program, pkg, priority string) bool {
	for _, d := range systemdOwnDirs {
		if strings.HasPrefix(program, d) {
			return true
		}
	}
	if pkg == "" {
		return false
	}
	if osPriorities[priority] {
		return true
	}
	return matchAny(osPackages, pkg)
}

// matchAny reports whether name matches one of the globs (path.Match;
// a bad pattern matches nothing, loadConfig refuses one).
func matchAny(globs []string, name string) bool {
	for _, g := range globs {
		if ok, _ := path.Match(g, name); ok {
			return true
		}
	}
	return false
}

// unitState is a unit's state in the words Windows services use, so one
// component's hosts read alike: running, stopped, starting, stopping,
// failed, or systemd's sub-state for the rest ("exited" for a one-shot
// that ran). A one-shot is "activating" for as long as its command runs, so
// a timer-fired one caught mid-run would flip the list every time it ran;
// it reads as stopped, its state between runs (not while it is retrying).
func unitState(active, sub string, oneShot bool) string {
	if oneShot && active == "activating" && sub != "auto-restart" {
		return "stopped"
	}
	switch active {
	case "active", "reloading":
		if sub == "running" || sub == "" || active == "reloading" {
			return "running"
		}
		return sub
	case "inactive":
		return "stopped"
	case "activating":
		return "starting"
	case "deactivating":
		return "stopping"
	}
	return active
}

// unitStart is a unit's start type in Windows' words where they mean the
// same: enabled starts at boot (auto), disabled only by hand (manual);
// others (static, indirect, generated) as systemd names them.
func unitStart(fileState string) string {
	switch fileState {
	case "enabled", "enabled-runtime":
		return "auto"
	case "disabled":
		return "manual"
	case "masked", "masked-runtime":
		return "disabled"
	}
	return fileState
}

// usrMergeAliases are the other names of a program on a host where /bin,
// /sbin and /lib are links into /usr: the package database records one
// of them, the unit file may name the other.
func usrMergeAliases(p string) []string {
	out := []string{p}
	for _, d := range []string{"/bin/", "/sbin/", "/lib/", "/lib64/"} {
		if rest, ok := strings.CutPrefix(p, "/usr"+d); ok {
			out = append(out, d+rest)
		} else if rest, ok := strings.CutPrefix(p, d); ok {
			out = append(out, "/usr"+d+rest)
		}
	}
	return out
}

// parseDpkgSearch reads dpkg-query -S lines "pkg[:arch][, pkg2]: /path"
// into path → the first package (without its architecture). Diversion
// lines are left out.
func parseDpkgSearch(out string) map[string]string {
	owners := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "diversion by") {
			continue
		}
		i := strings.Index(line, ": /")
		if i <= 0 {
			continue
		}
		pkg, _, _ := strings.Cut(line[:i], ", ")
		pkg, _, _ = strings.Cut(pkg, ":")
		p := strings.TrimSpace(line[i+2:])
		if _, seen := owners[p]; !seen && pkg != "" {
			owners[p] = pkg
		}
	}
	return owners
}

// parseRPMOwners reads rpm -qf --qf '%{NAME}\n' output for paths, one
// line each: "" for a file no package owns. ok is false if the lines
// don't line up with the paths (a file two packages own prints two).
func parseRPMOwners(out string, paths []string) (map[string]string, bool) {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != len(paths) {
		return nil, false
	}
	owners := map[string]string{}
	for i, l := range lines {
		if l = strings.TrimSpace(l); l != "" && !strings.Contains(l, " ") {
			owners[paths[i]] = l
		}
	}
	return owners, true
}

// parsePriorities reads dpkg-query -W -f '${Package}\t${Priority}\n'.
func parsePriorities(out string) map[string]string {
	pr := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if name, p, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok {
			pr[name] = p
		}
	}
	return pr
}

// filterServices applies the config's globs, matched against a unit's
// name with and without ".service": exclude drops a service, include
// keeps one the agent took for the operating system's. Without services
// (nil) there is nothing to filter.
func filterServices(svcs []hostService, include, exclude []string) []hostService {
	if svcs == nil {
		return nil
	}
	out := []hostService{}
	for _, s := range svcs {
		names := []string{s.Name, strings.TrimSuffix(s.Name, ".service")}
		matches := func(globs []string) bool {
			return slices.ContainsFunc(names, func(n string) bool { return matchAny(globs, n) })
		}
		if matches(exclude) || (s.builtin && !matches(include)) {
			continue
		}
		out = append(out, s)
	}
	return out
}
