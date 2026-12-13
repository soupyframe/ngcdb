// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// hostService is one installed service as the host's observed "services"
// attribute holds it. The UI offers these when an application is created
// on the host: the display name is what people recognise, the process is
// what the agent links ports by (an application's processes).
type hostService struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
	Process     string `json:"process,omitempty"`
	// ListenPorts are the TCP ports its process listens on, matched by
	// process ID, so two instances of one program are told apart. The
	// key is the application's, so the UI fills that field from it.
	ListenPorts []int `json:"listen_ports,omitempty"`
	// Product and Version come from the executable's version
	// information (ProductName, ProductVersion).
	Product string `json:"product,omitempty"`
	Version string `json:"version,omitempty"`
	// FileVersion is the executable's own file version (the fixed
	// numbers), which a hotfix that replaces the file moves while the
	// product version and the package's stay.
	FileVersion string `json:"file_version,omitempty"`
	// Package is the installed program (one of the host's packages) whose
	// folder holds the executable, so its version is the package's.
	Package string `json:"package,omitempty"`
	State   string `json:"state,omitempty"`
	Start   string `json:"start,omitempty"`
	// builtin marks a service of the operating system that is gathered
	// but not sent unless the config includes it (Linux; Windows leaves
	// its own out while reading).
	builtin bool
}

// This part is kept free of system calls so it is tested on every
// platform; host_windows.go reads the service manager.

// imagePath is the executable in a service's command line
// (QUERY_SERVICE_CONFIG.BinaryPathName): the quoted part, else up to
// ".exe", else up to the first space.
func imagePath(cmdline string) string {
	s := strings.TrimSpace(cmdline)
	if rest, ok := strings.CutPrefix(s, `"`); ok {
		if i := strings.IndexByte(rest, '"'); i >= 0 {
			return rest[:i]
		}
		return rest
	}
	if i := strings.Index(strings.ToLower(s), ".exe"); i >= 0 {
		return s[:i+4]
	}
	if i := strings.IndexByte(s, ' '); i >= 0 {
		return s[:i]
	}
	return s
}

// baseName is the last element of a Windows or Unix path.
func baseName(path string) string {
	if i := strings.LastIndexAny(path, `\/`); i >= 0 {
		return path[i+1:]
	}
	return path
}

// builtinService reports whether a service's executable is part of
// Windows: under the system root (C:\Windows), written out or as the
// \SystemRoot\, %SystemRoot% or bare system32\ forms the registry uses.
// These are left out: hundreds of them, none an application.
func builtinService(path, systemRoot string) bool {
	p := strings.ToLower(strings.ReplaceAll(path, "/", `\`))
	root := strings.ToLower(strings.TrimRight(systemRoot, `\`))
	for _, prefix := range []string{`\systemroot\`, `%systemroot%\`, `%windir%\`, `system32\`, `syswow64\`} {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return root != "" && strings.HasPrefix(p, root+`\`)
}

// serviceState names a SERVICE_STATUS.dwCurrentState value.
func serviceState(code uint32) string {
	switch code {
	case 1:
		return "stopped"
	case 2:
		return "starting"
	case 3:
		return "stopping"
	case 4:
		return "running"
	case 5:
		return "resuming"
	case 6:
		return "pausing"
	case 7:
		return "paused"
	}
	return ""
}

// startType names a QUERY_SERVICE_CONFIG.dwStartType value.
func startType(code uint32) string {
	switch code {
	case 0:
		return "boot"
	case 1:
		return "system"
	case 2:
		return "auto"
	case 3:
		return "manual"
	case 4:
		return "disabled"
	}
	return ""
}

// sortServices orders services by display name, then name, so a snapshot
// that sees the same services writes nothing.
func sortServices(s []hostService) []hostService {
	slices.SortFunc(s, func(a, b hostService) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.DisplayName), strings.ToLower(b.DisplayName)), cmp.Compare(a.Name, b.Name))
	})
	return s
}

// listenPortsByPID maps each process ID to the TCP ports it listens on,
// sorted and without repeats (one port is often held on IPv4 and IPv6).
// Sockets without a process ID are left out.
func listenPortsByPID(sockets []socket) map[uint32][]int {
	out := map[uint32][]int{}
	for _, s := range sockets {
		if !s.Listen || s.PID == 0 || s.LocalPort == 0 {
			continue
		}
		if !slices.Contains(out[s.PID], s.LocalPort) {
			out[s.PID] = append(out[s.PID], s.LocalPort)
		}
	}
	for _, p := range out {
		slices.Sort(p)
	}
	return out
}

// fixedVersion formats VS_FIXEDFILEINFO's ProductVersionMS and LS as
// "major.minor.build.revision", or "" for 0.0.0.0 (not set).
func fixedVersion(ms, ls uint32) string {
	if ms == 0 && ls == 0 {
		return ""
	}
	return fmt.Sprintf("%d.%d.%d.%d", ms>>16, ms&0xffff, ls>>16, ls&0xffff)
}

// cleanVersion tidies a ProductVersion string: old resource compilers
// wrote "1, 2, 3, 4" for 1.2.3.4.
func cleanVersion(s string) string {
	s = strings.TrimSpace(s)
	if strings.Contains(s, ", ") {
		s = strings.ReplaceAll(s, ", ", ".")
	}
	return s
}
