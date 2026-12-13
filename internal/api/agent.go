// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/soupyframe/ngcdb/internal/version"
)

// The agent directory: ngcdb-agent builds on the server (NGCDB_AGENT_DIR; the
// image has them), so a host can fetch the agent from the server it will
// report to, with nothing but its enrolment token.
// Every valid token may, narrow ones too: the builds are open source, and a
// host may fetch a newer one with its own ingest token.

// WithAgentDir serves the agent builds under dir. Empty serves none.
func WithAgentDir(dir string) Option {
	return func(s *Server) { s.agentDir = dir }
}

// agentDownloadTime is how long one download may take: longer than the
// server's write timeout, for hosts behind a slow link.
const agentDownloadTime = 15 * time.Minute

// agentFile is what a build in the agent directory is named; nothing else in
// it is listed or served.
var agentFile = regexp.MustCompile(`^ngcdb-agent_([a-z0-9]+)_([a-z0-9]+)(\.exe)?$`)

// AgentBuilds is the reply of GET /api/agent.
type AgentBuilds struct {
	Version string       `json:"version"` // the server's, which the image's builds share
	Builds  []AgentBuild `json:"builds"`  // none if the server holds none
}

// AgentBuild is one agent build, downloaded at GET /api/agent/{file}.
type AgentBuild struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
	File string `json:"file"`
	Size int64  `json:"size"`
	// SHA256 is the build's checksum (hex), so an installer can check what
	// it fetched (the Ansible role's ngcdb_agent_source: server does).
	SHA256 string `json:"sha256"`
}

// agentSums caches each build's checksum by name, size and modification
// time, so listing the builds hashes each one once.
var agentSums sync.Map // agentSumKey → string

type agentSumKey struct {
	name string
	size int64
	mod  time.Time
}

// agentSum is the SHA-256 of the build name in root, cached.
func agentSum(root *os.Root, name string, info os.FileInfo) (string, error) {
	key := agentSumKey{name, info.Size(), info.ModTime()}
	if v, ok := agentSums.Load(key); ok {
		return v.(string), nil
	}
	f, err := root.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	agentSums.Store(key, sum)
	return sum, nil
}

func (s *Server) agentRoutes() {
	s.mux.Handle("GET /api/agent", s.authorize(allowAny, s.listAgents))
	s.mux.Handle("GET /api/agent/{file}", s.authorize(allowAny, s.getAgent))
}

func (s *Server) listAgents(w http.ResponseWriter, _ *http.Request) {
	out := AgentBuilds{Version: version.Get().Version, Builds: []AgentBuild{}}
	if s.agentDir != "" {
		entries, err := os.ReadDir(s.agentDir)
		if err != nil {
			s.serverError(w, err)
			return
		}
		root, err := os.OpenRoot(s.agentDir)
		if err != nil {
			s.serverError(w, err)
			return
		}
		defer root.Close()
		for _, e := range entries {
			m := agentFile.FindStringSubmatch(e.Name())
			if m == nil {
				continue
			}
			info, err := root.Stat(e.Name()) // follows a symlink inside the folder, as a download does
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			sum, err := agentSum(root, e.Name(), info)
			if err != nil {
				s.serverError(w, err)
				return
			}
			out.Builds = append(out.Builds, AgentBuild{OS: m[1], Arch: m[2], File: e.Name(), Size: info.Size(), SHA256: sum})
		}
		slices.SortFunc(out.Builds, func(a, b AgentBuild) int { return strings.Compare(a.File, b.File) })
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getAgent(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	if s.agentDir == "" || !agentFile.MatchString(name) {
		writeError(w, http.StatusNotFound, "no such agent build", nil)
		return
	}
	root, err := os.OpenRoot(s.agentDir) // keeps a symlink in it from leading out
	if err != nil {
		s.serverError(w, err)
		return
	}
	defer root.Close()
	f, err := root.Open(name)
	if err != nil {
		writeError(w, http.StatusNotFound, "no such agent build", nil)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		writeError(w, http.StatusNotFound, "no such agent build", nil)
		return
	}
	// Not every ResponseWriter has a deadline to move (tests' recorder).
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(agentDownloadTime))
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", `attachment; filename="`+name+`"`)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	http.ServeContent(w, r, name, info.ModTime(), f)
}
