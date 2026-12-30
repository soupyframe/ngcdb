// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
)

// callerKey holds the *caller of a request, which ServeHTTP makes and
// logs, and whatever identifies the asker fills in.
type callerKey struct{}

// caller is who made a request, for its log line.
type caller struct{ actor string }

// setCaller records who r is from, as change_log names them
// ("token:<name>", "user:<handle>"), also when the request is then refused.
func setCaller(ctx context.Context, actor string) {
	if c, ok := ctx.Value(callerKey{}).(*caller); ok {
		c.actor = actor
	}
}

// callerAttrs are the log attributes that say who made a request and from
// where. actor is left out when nobody was identified (no credentials, or
// bad ones). remote is the address of the connection, which can't be faked
// but is the proxy's when there is one; forwarded_for is the address that
// proxy says it was asked from. They are two attributes because a client
// that reaches the server's own port can send any X-Forwarded-For.
func callerAttrs(r *http.Request, c *caller) []slog.Attr {
	var out []slog.Attr
	if c.actor != "" {
		out = append(out, slog.String("actor", c.actor))
	}
	if ip := hostIP(r.RemoteAddr); ip != "" {
		out = append(out, slog.String("remote", ip))
	}
	if ip := forwardedFor(r.Header); ip != "" {
		out = append(out, slog.String("forwarded_for", ip))
	}
	return out
}

// forwardedFor is the last address of X-Forwarded-For: the one the nearest
// proxy added. Those before it are whatever the client sent.
func forwardedFor(h http.Header) string {
	vals := h.Values("X-Forwarded-For")
	if len(vals) == 0 {
		return ""
	}
	last := vals[len(vals)-1]
	return hostIP(strings.TrimSpace(last[strings.LastIndex(last, ",")+1:]))
}

// hostIP is the IP address in s, which may have a port; "" if there is
// none, so a header never puts text of its own in the log.
func hostIP(s string) string {
	ip, err := netip.ParseAddr(s)
	if err != nil {
		ap, err := netip.ParseAddrPort(s)
		if err != nil {
			return ""
		}
		ip = ap.Addr()
	}
	return ip.Unmap().WithZone("").String()
}
