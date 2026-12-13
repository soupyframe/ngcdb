// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/netif"
)

// runFunc runs a command and returns its standard output; a command that
// is not installed returns an error matching errNotFound.
type runFunc func(ctx context.Context, name string, args ...string) (string, error)

var errNotFound = errors.New("command not found")

// linuxHost reads a Linux host's facts from the files under Root (normally
// "/") and the commands Run runs, so tests can point it at a fake tree.
type linuxHost struct {
	Root string
	Run  runFunc
	// Addrs lists the host's interface addresses (net.InterfaceAddrs).
	Addrs func() ([]netip.Prefix, error)
	// LookupFQDN resolves the host name to an FQDN when the name has no
	// domain and hostname -f gives none.
	LookupFQDN func(host string) string
	// SocketOwners maps socket inodes to processes; nil reads
	// /proc/<pid>/fd.
	SocketOwners func() map[string]sockOwner
	// EngineSockets are the container engines' API sockets; nil is
	// engineSockets under Root.
	EngineSockets []string
	// ReadLink reads a symbolic link (the /proc/<pid>/exe of a service's
	// main process); nil is os.Readlink.
	ReadLink func(string) (string, error)
}

func (h linuxHost) read(path string) (string, error) {
	b, err := os.ReadFile(filepath.Join(h.Root, filepath.FromSlash(path)))
	return strings.TrimSpace(string(b)), err
}

// readFact reads a one-line fact; a file that exists but can't be read
// (DMI serials are root-only) is recorded in unreadable as name.
func (h linuxHost) readFact(path, name string, unreadable *[]string) string {
	v, err := h.read(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		*unreadable = append(*unreadable, name)
	}
	return v
}

// gather reads everything the agent reports. It fails if the host name or
// the TCP socket table can't be read; other facts are left out when
// missing.
func (h linuxHost) gather(ctx context.Context) (hostFacts, error) {
	var f hostFacts
	name, err := h.read("proc/sys/kernel/hostname")
	if err != nil || name == "" {
		if name, err = os.Hostname(); err != nil {
			return f, err
		}
	}
	f.Hostname, _, _ = strings.Cut(name, ".")
	f.FQDN = h.fqdn(ctx, name)

	// In a container DMI describes the host: its UUID would make every
	// container on the host one CI, and its vendor and model are not the
	// container's. So none of it is read, and nothing is kept either.
	if f.Container = h.container(ctx); f.Container == "" {
		dmi := "sys/class/dmi/id/"
		f.ProductUUID = h.readFact(dmi+"product_uuid", "product_uuid", &f.Unreadable)
		f.ProductSerial = h.readFact(dmi+"product_serial", "product_serial", &f.Unreadable)
		f.Vendor, _ = h.read(dmi + "sys_vendor")
		f.Model, _ = h.read(dmi + "product_name")
		f.Virt = h.virt(ctx, f.Vendor, f.Model)
	}

	f.OS = h.osName()
	f.Kernel, _ = h.read("proc/sys/kernel/osrelease")
	f.CPUModel, f.Sockets, f.Cores, f.Threads = h.cpu()
	f.MemoryMB = h.memoryMB()
	if h.Addrs != nil {
		if prefixes, err := h.Addrs(); err == nil {
			f.IPs = hostIPs(prefixes)
		}
	}
	f.Packages = h.packages(ctx)
	if f.TCP, err = h.sockets(); err != nil {
		return f, fmt.Errorf("read sockets: %w", err)
	}
	f.TCPRead = true
	if svcs, err := h.services(ctx, f.TCP, f.Packages); err == nil {
		f.Services = svcs
	} else {
		f.Unreadable = append(f.Unreadable, "services")
	}
	// A container sees its host's PCI bus, so only the GPUs nvidia-smi
	// can open in it (one shared into it) are its own.
	if f.Container == "" {
		if f.GPUs = h.gpus(ctx); f.GPUs == nil {
			f.Unreadable = append(f.Unreadable, "gpus")
		}
	} else if smi := nvidiaSMI(ctx, h.Run); smi != nil {
		f.GPUs = addNvidiaSMI([]hostGPU{}, smi)
	} else {
		f.GPUs = []hostGPU{}
	}
	// Only bare metal has a management controller of its own.
	if f.Container == "" && (f.Virt == "none" || f.Virt == "") {
		f.BMC = h.bmc(ctx)
	}
	// A host that is itself a container (LXC) sends no containers.
	if f.Container == "" {
		socks := h.EngineSockets
		if socks == nil {
			for _, s := range engineSockets {
				socks = append(socks, filepath.Join(h.Root, s))
			}
		}
		f.Containers, f.EngineErr = readContainers(ctx, socks)
	}
	return f, nil
}

// fqdn is the host name if it has a domain, else hostname -f, else what
// the resolver says.
func (h linuxHost) fqdn(ctx context.Context, name string) string {
	if strings.Contains(name, ".") {
		return name
	}
	if out, err := h.Run(ctx, "hostname", "-f"); err == nil {
		if fq := strings.TrimSpace(out); strings.Contains(fq, ".") {
			return fq
		}
	}
	if h.LookupFQDN != nil {
		return h.LookupFQDN(name)
	}
	return ""
}

// container asks systemd-detect-virt for the container runtime the agent
// runs in, "" for none; without systemd it reads what the runtime leaves:
// /run/systemd/container, container= in PID 1's environment (LXC sets
// both), /.dockerenv.
func (h linuxHost) container(ctx context.Context) string {
	out, err := h.Run(ctx, "systemd-detect-virt", "--container")
	if v := strings.TrimSpace(out); v != "" {
		if v == "none" { // exits 1 but still prints
			return ""
		}
		return v
	}
	if err != nil && !errors.Is(err, errNotFound) {
		return ""
	}
	if v, _ := h.read("run/systemd/container"); v != "" {
		return v
	}
	if env, err := h.read("proc/1/environ"); err == nil {
		for _, kv := range strings.Split(env, "\x00") {
			if v, ok := strings.CutPrefix(kv, "container="); ok && v != "" {
				return v
			}
		}
	}
	if _, err := os.Stat(filepath.Join(h.Root, ".dockerenv")); err == nil {
		return "docker"
	}
	return ""
}

// virt asks systemd-detect-virt for the hypervisor (only VMs, not
// containers); without systemd it guesses from DMI.
func (h linuxHost) virt(ctx context.Context, vendor, model string) string {
	out, err := h.Run(ctx, "systemd-detect-virt", "--vm")
	if v := strings.TrimSpace(out); v != "" {
		return v // "none" exits 1 but still prints
	}
	if err != nil && !errors.Is(err, errNotFound) {
		return ""
	}
	switch {
	case strings.Contains(model, "KVM"):
		return "kvm"
	case vendor == "QEMU":
		return "qemu"
	}
	return ""
}

// osName is NAME and VERSION_ID from os-release, for example
// "Rocky Linux 9.4".
func (h linuxHost) osName() string {
	text, err := h.read("etc/os-release")
	if err != nil {
		if text, err = h.read("usr/lib/os-release"); err != nil {
			return ""
		}
	}
	vals := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok {
			vals[k] = strings.Trim(v, `"'`)
		}
	}
	return strings.TrimSpace(vals["NAME"] + " " + vals["VERSION_ID"])
}

// cpu reads /proc/cpuinfo: the model, sockets (distinct physical ids),
// physical cores across sockets and logical CPUs.
func (h linuxHost) cpu() (model string, sockets, cores, threads int) {
	text, err := h.read("proc/cpuinfo")
	if err != nil {
		return "", 0, 0, 0
	}
	coresPer := map[string]int{}
	phys := ""
	for _, line := range strings.Split(text, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch k {
		case "processor":
			threads++
		case "model name":
			if model == "" {
				model = v
			}
		case "physical id":
			phys = v
			if _, ok := coresPer[phys]; !ok {
				coresPer[phys] = 0
			}
		case "cpu cores":
			if n, err := strconv.Atoi(v); err == nil {
				coresPer[phys] = n
			}
		}
	}
	sockets = len(coresPer)
	for _, n := range coresPer {
		cores += n
	}
	return model, sockets, cores, threads
}

// memoryMB is MemTotal from /proc/meminfo.
func (h linuxHost) memoryMB() int {
	text, err := h.read("proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(text, "\n") {
		if rest, ok := strings.CutPrefix(line, "MemTotal:"); ok {
			kb, err := strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "kB")))
			if err == nil {
				return kb / 1024
			}
		}
	}
	return 0
}

// hostIPs keeps the addresses that identify the host: not loopback, not
// link-local, sorted and without duplicates.
func hostIPs(prefixes []netip.Prefix) []string {
	var out []string
	for _, p := range prefixes {
		a := p.Addr().Unmap()
		if a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsUnspecified() || a.IsMulticast() {
			continue
		}
		out = append(out, a.WithZone("").String())
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// packages lists installed packages with dpkg-query on a Debian-like host,
// else rpm; nil if neither works, which leaves the CI's list alone.
func (h linuxHost) packages(ctx context.Context) []ingest.Package {
	if _, err := os.Stat(filepath.Join(h.Root, "var", "lib", "dpkg", "status")); err == nil {
		out, err := h.Run(ctx, "dpkg-query", "-W", "-f", `${Package}\t${Version}\t${Architecture}\t${db:Status-Abbrev}\n`)
		if err == nil {
			return parseDpkg(out)
		}
	}
	out, err := h.Run(ctx, "rpm", "-qa", "--qf", `%{NAME}\t%{EPOCH}\t%{VERSION}\t%{RELEASE}\t%{ARCH}\n`)
	if err == nil {
		return parseRPM(out)
	}
	return nil
}

// maxField is the server's limit per package field.
const maxField = 512

// parseRPM reads rpm -qa lines "name\tepoch\tversion\trelease\tarch" into
// packages versioned epoch:version-release (no epoch when it is 0 or
// "(none)"), as the facts role does.
func parseRPM(out string) []ingest.Package {
	pkgs := []ingest.Package{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		if len(f) != 5 || f[0] == "" || f[2] == "" {
			continue
		}
		v := f[2]
		if f[3] != "" && f[3] != "(none)" {
			v += "-" + f[3]
		}
		if f[1] != "" && f[1] != "0" && f[1] != "(none)" {
			v = f[1] + ":" + v
		}
		pkgs = appendPackage(pkgs, ingest.Package{Name: f[0], Version: v, Arch: none(f[4])})
	}
	return sortPackages(pkgs)
}

// parseDpkg reads dpkg-query lines "name\tversion\tarch\tstatus" and keeps
// installed packages (status flag "i" in second place: "ii", "hi").
func parseDpkg(out string) []ingest.Package {
	pkgs := []ingest.Package{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		if len(f) != 4 || f[0] == "" || f[1] == "" || len(f[3]) < 2 || f[3][1] != 'i' {
			continue
		}
		pkgs = appendPackage(pkgs, ingest.Package{Name: f[0], Version: f[1], Arch: none(f[2])})
	}
	return sortPackages(pkgs)
}

func none(s string) string {
	if s == "(none)" {
		return ""
	}
	return s
}

func appendPackage(pkgs []ingest.Package, p ingest.Package) []ingest.Package {
	if len(p.Name) > maxField || len(p.Version) > maxField || len(p.Arch) > maxField {
		return pkgs
	}
	return append(pkgs, p)
}

func sortPackages(pkgs []ingest.Package) []ingest.Package {
	slices.SortFunc(pkgs, func(a, b ingest.Package) int {
		return strings.Compare(a.Name+"\x00"+a.Version+"\x00"+a.Arch, b.Name+"\x00"+b.Version+"\x00"+b.Arch)
	})
	return slices.Compact(pkgs)
}

// skipInterface reports whether an interface's addresses are left out of
// ip_addresses (container and virtual bridges; see internal/netif).
func skipInterface(name string) bool { return netif.Virtual(name) }
