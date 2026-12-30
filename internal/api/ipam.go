// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"net/http"

	"github.com/soupyframe/ngcdb/internal/store"
)

// ipamRoutes registers IPAM: VLANs, prefixes, address records, and
// GET /api/resolve?ip=… (what ngcdb knows about an address).
func (s *Server) ipamRoutes() {
	m := s.mux
	m.Handle("GET /api/vlans", s.auth(s.listVLANs))
	m.Handle("POST /api/vlans", s.auth(create[vlanBody](s, s.store.CreateVLAN, "/api/v1/vlans/", func(v store.VLAN) string { return v.ID })))
	m.Handle("GET /api/vlans/{id}", s.auth(get(s, s.store.GetVLAN)))
	m.Handle("PATCH /api/vlans/{id}", s.auth(patch[vlanBody](s, s.store.UpdateVLAN)))
	m.Handle("DELETE /api/vlans/{id}", s.auth(remove(s, s.store.DeleteVLAN)))
	m.Handle("GET /api/vlans/{id}/history", s.auth(s.entityHistory(store.EntityVLAN)))

	m.Handle("GET /api/prefixes", s.authorize(allowReadOrScan, s.listPrefixes))
	m.Handle("POST /api/prefixes", s.auth(create[prefixBody](s, s.store.CreatePrefix, "/api/v1/prefixes/", func(p store.Prefix) string { return p.ID })))
	m.Handle("GET /api/prefixes/{id}", s.auth(get(s, s.store.GetPrefix)))
	m.Handle("PATCH /api/prefixes/{id}", s.auth(patch[prefixBody](s, s.store.UpdatePrefix)))
	m.Handle("DELETE /api/prefixes/{id}", s.auth(remove(s, s.store.DeletePrefix)))
	m.Handle("GET /api/prefixes/{id}/usage", s.auth(get(s, s.store.PrefixUsage)))
	m.Handle("GET /api/prefixes/{id}/free", s.auth(s.freeAddresses))
	m.Handle("GET /api/prefixes/{id}/map", s.auth(s.prefixMap))
	m.Handle("POST /api/prefixes/{id}/allocate", s.auth(s.allocateAddress))
	m.Handle("GET /api/prefixes/{id}/free-prefixes", s.auth(s.freePrefixes))
	m.Handle("POST /api/prefixes/{id}/allocate-prefix", s.auth(s.allocatePrefix))
	m.Handle("GET /api/prefixes/{id}/history", s.auth(s.entityHistory(store.EntityPrefix)))
	// Prefixes another system masters, sent whole per scope (collect-azure).
	m.Handle("PUT /api/managed-prefixes/{source}", s.authorize(allowCollect, s.putManagedPrefixes))

	m.Handle("GET /api/ip-ranges", s.auth(s.listIPRanges))
	m.Handle("POST /api/ip-ranges", s.auth(create[rangeBody](s, s.store.CreateIPRange, "/api/v1/ip-ranges/", func(r store.IPRange) string { return r.ID })))
	m.Handle("GET /api/ip-ranges/{id}", s.auth(get(s, s.store.GetIPRange)))
	m.Handle("PATCH /api/ip-ranges/{id}", s.auth(patch[rangeBody](s, s.store.UpdateIPRange)))
	m.Handle("DELETE /api/ip-ranges/{id}", s.auth(remove(s, s.store.DeleteIPRange)))
	m.Handle("GET /api/ip-ranges/{id}/history", s.auth(s.entityHistory(store.EntityIPRange)))

	m.Handle("GET /api/ip-addresses", s.auth(s.listIPAddresses))
	m.Handle("POST /api/ip-addresses", s.auth(create[addressBody](s, s.store.CreateIPAddress, "/api/v1/ip-addresses/", func(a store.IPAddress) string { return a.ID })))
	m.Handle("GET /api/ip-addresses/{id}", s.auth(get(s, s.store.GetIPAddress)))
	m.Handle("PATCH /api/ip-addresses/{id}", s.auth(patch[addressBody](s, s.store.UpdateIPAddress)))
	m.Handle("DELETE /api/ip-addresses/{id}", s.auth(remove(s, s.store.DeleteIPAddress)))
	m.Handle("GET /api/ip-addresses/{id}/history", s.auth(s.entityHistory(store.EntityIPAddress)))

	m.Handle("GET /api/resolve", s.auth(s.resolve))
}

// A create or patch body is the record's fields plus the optional "source"
// every write takes; unknown fields are rejected.
type body[In any] interface {
	input() In
	source() string
}

type vlanBody struct {
	store.VLANInput
	Source string `json:"source"`
}

func (b vlanBody) input() store.VLANInput { return b.VLANInput }
func (b vlanBody) source() string         { return b.Source }

type prefixBody struct {
	store.PrefixInput
	Source string `json:"source"`
}

func (b prefixBody) input() store.PrefixInput { return b.PrefixInput }
func (b prefixBody) source() string           { return b.Source }

type addressBody struct {
	store.IPAddressInput
	Source string `json:"source"`
}

func (b addressBody) input() store.IPAddressInput { return b.IPAddressInput }
func (b addressBody) source() string              { return b.Source }

type rangeBody struct {
	store.IPRangeInput
	Source string `json:"source"`
}

func (b rangeBody) input() store.IPRangeInput { return b.IPRangeInput }
func (b rangeBody) source() string            { return b.Source }

// allocatePrefixBody is a new prefix without its "prefix", plus its
// length.
type allocatePrefixBody struct {
	store.PrefixInput
	Bits   int    `json:"bits"`
	Source string `json:"source"`
}

func decodeBody[B body[In], In any](s *Server, w http.ResponseWriter, r *http.Request) (In, store.Actor, bool) {
	var b B
	var in In
	if !decode(w, r, &b) {
		return in, store.Actor{}, false
	}
	a, err := actor(r, b.source())
	if err != nil {
		s.fail(w, err)
		return in, store.Actor{}, false
	}
	return b.input(), a, true
}

func create[B body[In], In, Out any](s *Server, fn func(context.Context, store.Actor, In) (Out, error), base string, id func(Out) string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		in, a, ok := decodeBody[B](s, w, r)
		if !ok {
			return
		}
		out, err := fn(r.Context(), a, in)
		if err != nil {
			s.fail(w, err)
			return
		}
		w.Header().Set("Location", base+id(out))
		writeJSON(w, http.StatusCreated, out)
	}
}

func get[Out any](s *Server, fn func(context.Context, string) (Out, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		out, err := fn(r.Context(), id)
		if err != nil {
			s.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}

func patch[B body[In], In, Out any](s *Server, fn func(context.Context, store.Actor, string, In) (Out, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		in, a, ok := decodeBody[B](s, w, r)
		if !ok {
			return
		}
		out, err := fn(r.Context(), a, id, in)
		if err != nil {
			s.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}

func remove(s *Server, fn func(context.Context, store.Actor, string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		a, err := actor(r, r.URL.Query().Get("source"))
		if err != nil {
			s.fail(w, err)
			return
		}
		if err := fn(r.Context(), a, id); err != nil {
			s.fail(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) entityHistory(entity string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		h, err := s.store.EntityHistory(r.Context(), entity, id, queryInt(r, "limit", 100))
		if err != nil {
			s.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, h)
	}
}

// optional returns a pointer to the query value, or nil if absent, so
// ?site= (empty) can mean "no site".
func optional(r *http.Request, key string) *string {
	if v, ok := r.URL.Query()[key]; ok {
		return &v[0]
	}
	return nil
}

func (s *Server) listVLANs(w http.ResponseWriter, r *http.Request) {
	out, err := s.store.ListVLANs(r.Context(), optional(r, "site"), queryInt(r, "vid", 0))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) listPrefixes(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	scan, err := scanParam(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	out, err := s.store.ListPrefixes(r.Context(), store.PrefixFilter{
		Within: q.Get("within"), Contains: q.Get("contains"), Site: optional(r, "site"),
		VLANID: q.Get("vlan_id"), Status: q.Get("status"), Scan: scan,
	})
	if err == nil {
		err = s.store.CountSeen(r.Context(), out)
	}
	if err == nil {
		err = s.store.SetUsedPercent(r.Context(), out)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) listIPAddresses(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	out, err := s.store.ListIPAddresses(r.Context(), store.AddressFilter{
		Within: q.Get("within"), CIID: q.Get("ci_id"), Status: q.Get("status"), DNSName: q.Get("dns_name"),
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// resolve is GET /api/resolve?ip=…: the address's prefixes and VLAN, its
// record and the CIs that use it.
func (s *Server) resolve(w http.ResponseWriter, r *http.Request) {
	res, err := s.store.Resolve(r.Context(), r.URL.Query().Get("ip"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// freeAddresses is GET /api/prefixes/{id}/free?limit=N (default 1): the
// prefix's first free addresses.
func (s *Server) freeAddresses(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	out, err := s.store.FreeAddresses(r.Context(), id, queryInt(r, "limit", 1))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// prefixMap is GET /api/prefixes/{id}/map?block=ADDRESS: the 256-address
// block of the prefix holding ADDRESS (default its first), each address
// with its use.
func (s *Server) prefixMap(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	out, err := s.store.PrefixMap(r.Context(), id, r.URL.Query().Get("block"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// allocateAddress is POST /api/prefixes/{id}/allocate: an address record
// (the body) on the prefix's first free address, or on its "address" if
// that one is free (409 otherwise).
func (s *Server) allocateAddress(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	in, a, ok := decodeBody[addressBody](s, w, r)
	if !ok {
		return
	}
	out, err := s.store.AllocateAddress(r.Context(), a, id, in)
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/ip-addresses/"+out.ID)
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) listIPRanges(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	out, err := s.store.ListIPRanges(r.Context(), store.RangeFilter{
		Overlaps: q.Get("overlaps"), Contains: q.Get("contains"), Status: q.Get("status"),
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// freePrefixes is GET /api/prefixes/{id}/free-prefixes?bits=N&limit=M
// (limit default 1): the prefix's first free child prefixes of length N.
func (s *Server) freePrefixes(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	out, err := s.store.FreePrefixes(r.Context(), id, queryInt(r, "bits", 0), queryInt(r, "limit", 1))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// allocatePrefix is POST /api/prefixes/{id}/allocate-prefix: a child
// prefix of length "bits" (the body, a prefix without "prefix") on the
// parent's first free block.
func (s *Server) allocatePrefix(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var b allocatePrefixBody
	if !decode(w, r, &b) {
		return
	}
	a, err := actor(r, b.Source)
	if err != nil {
		s.fail(w, err)
		return
	}
	out, err := s.store.AllocatePrefix(r.Context(), a, id, b.Bits, b.PrefixInput)
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/prefixes/"+out.ID)
	writeJSON(w, http.StatusCreated, out)
}
