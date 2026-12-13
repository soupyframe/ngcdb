// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

// /api/v1/… reaches the routes registered as /api/…; nothing else moves.
func TestUnversioned(t *testing.T) {
	for _, tc := range []struct{ in, path, raw string }{
		{"/api/v1/cis", "/api/cis", ""},
		{"/api/v1/cis/abc/impact?depth=2", "/api/cis/abc/impact", ""},
		{"/api/v1", "/api", ""},
		{"/api/v1/agent/a%2Fb", "/api/agent/a/b", "/api/agent/a%2Fb"},
		{"/api/cis", "/api/cis", ""},
		{"/api/v1x/cis", "/api/v1x/cis", ""},
		{"/api/v2/cis", "/api/v2/cis", ""},
		{"/healthz", "/healthz", ""},
		{"/v1/api/cis", "/v1/api/cis", ""},
	} {
		r := httptest.NewRequest("GET", tc.in, nil)
		before := r.URL.Path
		got := unversioned(r)
		assert.Equal(t, tc.path, got.URL.Path, tc.in)
		assert.Equal(t, tc.raw, got.URL.RawPath, tc.in)
		assert.Equal(t, before, r.URL.Path, "the caller's request is not changed")
	}
}
