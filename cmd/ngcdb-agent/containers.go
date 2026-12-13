// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	pathpkg "path"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/soupyframe/ngcdb/ingest"
)

// engineSockets are the container engines' API sockets, under the host's
// root, tried in order: the first with an engine behind it is read. Podman
// answers the same /containers/json.
var engineSockets = []string{"var/run/docker.sock", "run/podman/podman.sock"}

// errEngineDown says nothing accepts connections on an engine's socket: the
// engine is stopped, or was removed and left its socket behind. Any other
// error is an engine that is there but could not be read.
var errEngineDown = errors.New("not accepting connections")

// hostContainer is one container as the engine lists it. A scaled Compose
// service is several of these under one ref; see groupContainers.
type hostContainer struct {
	Name     string // the engine's name, without the leading "/"
	Project  string // Compose project, "" if not started by Compose
	Service  string // Compose service, "" if not started by Compose
	Image    string
	ImageID  string
	State    string
	Created  time.Time
	Ports    []int // ports published on the host
	Networks []string
}

// engineContainer is the part of GET /containers/json that is used.
type engineContainer struct {
	Names   []string          `json:"Names"`
	Image   string            `json:"Image"`
	ImageID string            `json:"ImageID"`
	State   string            `json:"State"`
	Created int64             `json:"Created"`
	Labels  map[string]string `json:"Labels"`
	Ports   []struct {
		PublicPort int `json:"PublicPort"`
	} `json:"Ports"`
	NetworkSettings struct {
		Networks map[string]json.RawMessage `json:"Networks"`
	} `json:"NetworkSettings"`
}

// readContainers lists every container (running or not) of the first engine
// that accepts a connection, so a socket left behind by one doesn't hide
// another. A host with no engine socket has none and no error. If every
// socket is dead the error is errEngineDown; an engine that answers badly,
// or too late, is another error.
func readContainers(ctx context.Context, sockets []string) ([]hostContainer, error) {
	var down []error
	for _, sock := range sockets {
		if _, err := os.Stat(sock); err != nil {
			continue
		}
		cs, err := readEngine(ctx, sock)
		if err == nil || !errors.Is(err, errEngineDown) {
			return cs, err
		}
		down = append(down, err)
	}
	return nil, errors.Join(down...)
}

func readEngine(ctx context.Context, sock string) ([]hostContainer, error) {
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, "unix", sock)
			// Out of time, or a full backlog (EAGAIN): busy, not down.
			if err != nil && ctx.Err() == nil && !errors.Is(err, syscall.EAGAIN) {
				err = fmt.Errorf("%w: %w", errEngineDown, err)
			}
			return c, err
		},
	}}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://engine/containers/json?all=1", nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("container engine %s: %w", sock, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("container engine %s: %s", sock, resp.Status)
	}
	var list []engineContainer
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return nil, fmt.Errorf("container engine %s: %w", sock, err)
	}
	return convertContainers(list), nil
}

// podInfra is the name of a Podman pod's infra container, which only holds
// the pod's namespaces and is named by the pod's ID.
var podInfra = regexp.MustCompile(`^[0-9a-f]{12}-infra$`)

// orchestrated are labels of containers an orchestrator made (Swarm,
// Kubernetes): it names each one by a task or pod ID, so every redeploy
// would be new CIs. They are not modelled.
var orchestrated = []string{"com.docker.swarm.task.id", "com.docker.swarm.service.id", "io.kubernetes.pod.uid", "io.kubernetes.pod.name"}

// transient reports whether a container's name says nothing lasting about
// it: an orchestrator's, a pod's infra container, or a one-off `compose
// run`, which has its service's labels but is not one of its replicas.
func transient(name string, labels map[string]string) bool {
	for _, l := range orchestrated {
		if _, ok := labels[l]; ok {
			return true
		}
	}
	return strings.EqualFold(labels["com.docker.compose.oneoff"], "true") || podInfra.MatchString(name)
}

// engineState is an engine's state in Docker's words, the ones the container
// type allows; Podman has more. One it doesn't know is "", not sent, so a
// new engine state can't get the container rejected.
func engineState(s string) string {
	switch s = strings.ToLower(s); s {
	case "created", "running", "paused", "restarting", "removing", "exited", "dead":
		return s
	case "configured", "initialized":
		return "created"
	case "stopping":
		return "running"
	case "stopped":
		return "exited"
	}
	return ""
}

func convertContainers(list []engineContainer) []hostContainer {
	out := make([]hostContainer, 0, len(list))
	for _, e := range list {
		c := hostContainer{Image: e.Image, ImageID: e.ImageID, State: engineState(e.State),
			Project: e.Labels["com.docker.compose.project"], Service: e.Labels["com.docker.compose.service"]}
		for _, n := range e.Names {
			// Names under another container ("/web/db", a legacy link) are aliases.
			if n = strings.TrimPrefix(n, "/"); n != "" && !strings.Contains(n, "/") {
				c.Name = n
				break
			}
		}
		if c.Name == "" || transient(c.Name, e.Labels) {
			continue
		}
		if e.Created > 0 {
			c.Created = time.Unix(e.Created, 0).UTC()
		}
		for _, p := range e.Ports {
			if p.PublicPort > 0 && !slices.Contains(c.Ports, p.PublicPort) {
				c.Ports = append(c.Ports, p.PublicPort)
			}
		}
		slices.Sort(c.Ports)
		for n := range e.NetworkSettings.Networks {
			c.Networks = append(c.Networks, n)
		}
		slices.Sort(c.Networks)
		out = append(out, c)
	}
	return out
}

// keepContainer says whether a container is worth a CI. Compose manages a
// service for good, so it always is; any other is a long-lived container
// only while it runs: an exited one-off (`docker run --rm`'s leftovers, a
// job) is left out, so short-lived containers don't become CIs.
func keepContainer(c hostContainer) bool {
	if c.Service != "" {
		return true
	}
	switch c.State {
	case "created", "exited", "dead", "removing":
		return false
	}
	return true
}

// containerGroup is every container that is one CI: a Compose service
// (scaled or not) or one named container.
type containerGroup struct {
	Ref      string // identity, without the host: "project/service" or "name"
	Label    string // the new CI's label, without the host: "service" or "name"
	Rep      hostContainer
	Replicas int // how many are running
	Ports    []int
	Networks []string
}

// groupContainers makes one group per CI, in ref order: a Compose service
// is "project/service" (its containers' names change as it scales or is
// recreated), any other container its name. The representative is the
// running container, else the newest one.
func groupContainers(cs []hostContainer, exclude []string) []containerGroup {
	byRef := map[string]*containerGroup{}
	var refs []string
	for _, c := range cs {
		if !keepContainer(c) {
			continue
		}
		g := containerGroup{Ref: c.Name, Label: c.Name}
		if c.Service != "" {
			g.Ref, g.Label = c.Service, c.Service
			if c.Project != "" {
				g.Ref = c.Project + "/" + c.Service
			}
		}
		if excluded(exclude, c.Name, c.Service) {
			continue
		}
		cur, ok := byRef[g.Ref]
		if !ok {
			g.Rep = c
			cur = &g
			byRef[g.Ref] = cur
			refs = append(refs, g.Ref)
		} else if better(c, cur.Rep) {
			cur.Rep = c
		}
		if c.State == "running" {
			cur.Replicas++
		}
		for _, p := range c.Ports {
			if !slices.Contains(cur.Ports, p) {
				cur.Ports = append(cur.Ports, p)
			}
		}
		for _, n := range c.Networks {
			if !slices.Contains(cur.Networks, n) {
				cur.Networks = append(cur.Networks, n)
			}
		}
	}
	slices.Sort(refs)
	out := make([]containerGroup, 0, len(refs))
	for _, r := range refs {
		g := byRef[r]
		slices.Sort(g.Ports)
		slices.Sort(g.Networks)
		out = append(out, *g)
	}
	return out
}

// better reports whether a stands for its group over b: running first,
// then the newest.
func better(a, b hostContainer) bool {
	if (a.State == "running") != (b.State == "running") {
		return a.State == "running"
	}
	return a.Created.After(b.Created)
}

// excluded reports whether any glob matches the container's name or its
// Compose service.
func excluded(globs []string, name, service string) bool {
	for _, g := range globs {
		if ok, _ := pathpkg.Match(g, name); ok {
			return true
		}
		if ok, _ := pathpkg.Match(g, service); ok && service != "" {
			return true
		}
	}
	return false
}

// containerItems is a container item per group, on the host: identified by
// "<host>/<ref>" (never the container ID, which changes on every recreate)
// and container_on the host item. Not sent at all (nil) without containers.
func containerItems(host ingest.Item, f hostFacts, exclude []string) []ingest.Item {
	groups := groupContainers(f.Containers, exclude)
	if len(groups) == 0 {
		return nil
	}
	hostRef := ingest.Ref{Type: host.Type, Identity: host.Identity}
	label := hostLabel(f)
	items := make([]ingest.Item, 0, len(groups))
	for _, g := range groups {
		obs := map[string]json.RawMessage{}
		set := func(k string, v any) {
			b, _ := json.Marshal(v)
			obs[k] = b
		}
		set("container_name", g.Rep.Name)
		set("image", g.Rep.Image)
		if g.Rep.ImageID != "" {
			set("image_id", g.Rep.ImageID)
		}
		if g.Rep.State != "" {
			set("state", g.Rep.State)
		}
		if g.Rep.Service != "" {
			set("compose_service", g.Rep.Service)
			if g.Rep.Project != "" {
				set("compose_project", g.Rep.Project)
			}
		}
		if !g.Rep.Created.IsZero() {
			set("created_at", g.Rep.Created.Format(time.RFC3339))
		}
		set("replicas", g.Replicas)
		set("published_ports", orEmpty(g.Ports))
		set("networks", orEmpty(g.Networks))
		ref, _ := json.Marshal(label + "/" + g.Ref)
		items = append(items, ingest.Item{
			Type: "container", Name: f.Hostname + "/" + g.Label,
			Identity:      map[string]json.RawMessage{"container_ref": ref},
			Observed:      obs,
			Relationships: []ingest.Edge{{Type: "container_on", To: hostRef}},
		})
	}
	return items
}

func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// optionalTypes are the item types besides the host's that a host may
// not be allowed to send (an older enrolment token) or the server may
// not know (an older schema pack); the snapshot goes without them then.
var optionalTypes = []string{"container", controllerType}

// withoutTypes drops the items of the given types from req and returns
// the types it dropped, in the order given.
func withoutTypes(req *ingest.Request, types ...string) []string {
	var dropped []string
	for _, t := range types {
		n := len(req.Items)
		req.Items = slices.DeleteFunc(req.Items, func(it ingest.Item) bool { return it.Type == t })
		if len(req.Items) != n {
			dropped = append(dropped, t)
		}
	}
	return dropped
}

// unknownTypes returns those of types the server has no CI type for (an
// older schema pack). An item refused for its own values is not that: the
// others stay, and its error is reported like any item's.
func unknownTypes(req ingest.Request, resp ingest.Response, types ...string) []string {
	var out []string
	for _, t := range types {
		for _, e := range resp.Errors {
			if e.Edge == nil && e.Index >= 0 && e.Index < len(req.Items) && req.Items[e.Index].Type == t &&
				slices.Contains(e.Details, fmt.Sprintf("unknown CI type %q", t)) {
				out = append(out, t)
				break
			}
		}
	}
	return out
}
