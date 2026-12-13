// SPDX-License-Identifier: AGPL-3.0-only

// Package version says which build of ngcdb is running. Release builds set
// Version and Commit with -ldflags (scripts/release.sh); other builds fall
// back to the VCS revision Go records, or "dev".
package version

import "runtime/debug"

// Set at link time: -X github.com/soupyframe/ngcdb/internal/version.Version=v0.1.0
var (
	Version = "dev"
	Commit  = ""
)

// Info is the build, as GET /api/version returns it.
type Info struct {
	Version string `json:"version"`
	Commit  string `json:"commit,omitempty"`
}

// Get returns the build info. Without a Commit from the linker it uses the
// revision Go embeds when building from a Git checkout ("+dirty" if there
// were uncommitted changes).
func Get() Info {
	i := Info{Version: Version, Commit: Commit}
	if i.Commit != "" {
		return i
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return i
	}
	var rev string
	dirty := false
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	if rev != "" && dirty {
		rev += "+dirty"
	}
	i.Commit = rev
	return i
}

// String is "v0.1.0 (abc123def456)", or the version alone.
func String() string {
	i := Get()
	if i.Commit == "" {
		return i.Version
	}
	return i.Version + " (" + i.Commit + ")"
}
