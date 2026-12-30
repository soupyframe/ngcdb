// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestForwardedFor(t *testing.T) {
	for _, tc := range []struct {
		name string
		vals []string
		want string
	}{
		{"none", nil, ""},
		{"one", []string{"192.0.2.10"}, "192.0.2.10"},
		{"the proxy's own is last", []string{"203.0.113.9, 192.0.2.10"}, "192.0.2.10"},
		{"last header line", []string{"203.0.113.9", "198.51.100.1,192.0.2.10"}, "192.0.2.10"},
		{"with a port", []string{"192.0.2.10:51000"}, "192.0.2.10"},
		{"IPv6 with a port", []string{"[2001:db8::10]:51000"}, "2001:db8::10"},
		{"IPv4 in IPv6", []string{"::ffff:192.0.2.10"}, "192.0.2.10"},
		{"a zone is dropped", []string{`2001:db8::10%x" actor="token:admin`}, "2001:db8::10"},
		{"not an address", []string{"192.0.2.10, unknown"}, ""},
		{"text", []string{"x\nlevel=INFO"}, ""},
		{"empty", []string{""}, ""},
	} {
		h := http.Header{}
		for _, v := range tc.vals {
			h.Add("X-Forwarded-For", v)
		}
		assert.Equal(t, tc.want, forwardedFor(h), tc.name)
	}
}
