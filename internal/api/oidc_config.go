// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Environment variables that turn on sign-in through an OpenID Connect
// provider. All four of the first group go together; with none
// set, sign-in is off and nothing about bearer-token behaviour changes.
const (
	EnvOIDCIssuer       = "NGCDB_OIDC_ISSUER"        // for Entra ID: https://login.microsoftonline.com/<tenant id>/v2.0
	EnvOIDCClientID     = "NGCDB_OIDC_CLIENT_ID"     // the app registration's application (client) ID
	EnvOIDCClientSecret = "NGCDB_OIDC_CLIENT_SECRET" // a client secret of that registration
	EnvExternalURL      = "NGCDB_EXTERNAL_URL"       // where browsers reach ngcdb, e.g. https://ngcdb.example.com
	EnvSessionLength    = "NGCDB_SESSION_LENGTH"     // optional, default 8h
	EnvCookieSecure     = "NGCDB_COOKIE_SECURE"      // optional "false": plain-HTTP localhost only
)

// OIDCConfig is the sign-in configuration. A nil *OIDCConfig is "off".
type OIDCConfig struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	// ExternalURL is the origin at which browsers reach ngcdb (no path); the
	// redirect URI is ExternalURL + /auth/callback.
	ExternalURL    string
	SessionLength  time.Duration
	InsecureCookie bool // no Secure attribute and no __Host- prefix; loopback http only
}

// Session length limits.
const (
	DefaultSessionLength = 8 * time.Hour
	minSessionLength     = 5 * time.Minute
	maxSessionLength     = 7 * 24 * time.Hour
)

// OIDCConfigFromEnv reads the sign-in settings through getenv (empty counts
// as unset). It returns nil if none are set, and an error for a half-set or
// invalid configuration, so a mistake stops the server at start instead of
// silently leaving sign-in off.
func OIDCConfigFromEnv(getenv func(string) string) (*OIDCConfig, error) {
	val := func(k string) string { return strings.TrimSpace(getenv(k)) }
	required := []string{EnvOIDCIssuer, EnvOIDCClientID, EnvOIDCClientSecret, EnvExternalURL}
	var missing, set []string
	for _, k := range required {
		if val(k) == "" {
			missing = append(missing, k)
		} else {
			set = append(set, k)
		}
	}
	optional := val(EnvSessionLength) != "" || val(EnvCookieSecure) != ""
	if len(set) == 0 && !optional {
		return nil, nil
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("sign-in is half configured: %s must also be set (or unset everything starting NGCDB_OIDC_, %s, %s and %s)",
			strings.Join(missing, ", "), EnvExternalURL, EnvSessionLength, EnvCookieSecure)
	}
	c := &OIDCConfig{
		Issuer:        val(EnvOIDCIssuer), // kept as given: it must equal the ID token's iss exactly
		ClientID:      val(EnvOIDCClientID),
		ClientSecret:  getenv(EnvOIDCClientSecret),
		SessionLength: DefaultSessionLength,
	}
	if err := checkURL(EnvOIDCIssuer, c.Issuer, false); err != nil {
		return nil, err
	}
	ext := strings.TrimRight(val(EnvExternalURL), "/")
	if err := checkURL(EnvExternalURL, ext, true); err != nil {
		return nil, err
	}
	c.ExternalURL = ext
	switch v := val(EnvCookieSecure); v {
	case "", "true":
	case "false":
		c.InsecureCookie = true
	default:
		return nil, fmt.Errorf("%s must be true or false, got %q", EnvCookieSecure, v)
	}
	u, _ := url.Parse(ext)
	if u.Scheme == "http" && !c.InsecureCookie {
		return nil, fmt.Errorf("%s is http: browsers refuse Secure cookies there. Use https, or for a local trial on localhost set %s=false", EnvExternalURL, EnvCookieSecure)
	}
	if c.InsecureCookie && !isLoopback(u.Hostname()) {
		return nil, fmt.Errorf("%s=false is only for localhost, not %q", EnvCookieSecure, u.Hostname())
	}
	if v := val(EnvSessionLength); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < minSessionLength || d > maxSessionLength {
			return nil, fmt.Errorf("%s must be a duration from %s to %s (for example 8h), got %q", EnvSessionLength, minSessionLength, maxSessionLength, v)
		}
		c.SessionLength = d
	}
	return c, nil
}

// checkURL requires an absolute https URL (http only for a loopback host),
// with no query, fragment or credentials; an external URL has no path either.
func checkURL(name, v string, originOnly bool) error {
	u, err := url.Parse(v)
	if err != nil || u.Host == "" || u.Opaque != "" {
		return fmt.Errorf("%s must be an absolute URL, got %q", name, v)
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopback(u.Hostname())) {
		return fmt.Errorf("%s must be https (http only for localhost), got %q", name, v)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%s must have no credentials, query or fragment", name)
	}
	if originOnly && u.Path != "" {
		return fmt.Errorf("%s must be the origin only, with no path (got %q)", name, v)
	}
	return nil
}

func isLoopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1" || strings.HasSuffix(host, ".localhost")
}

// RedirectURL is the callback the provider sends people back to.
func (c *OIDCConfig) RedirectURL() string { return c.ExternalURL + "/auth/callback" }

// microsoftHosts are the hosts Entra ID issues tokens from: the public cloud
// and the US government and China ones.
var microsoftHosts = []string{"login.microsoftonline.com", "login.microsoftonline.us", "login.partner.microsoftonline.cn"}

// ProviderName is what people know the provider as, or "" for one that isn't
// recognised. It only labels the sign-in button.
func (c *OIDCConfig) ProviderName() string {
	if u, err := url.Parse(c.Issuer); err == nil && slices.Contains(microsoftHosts, strings.ToLower(u.Hostname())) {
		return "Microsoft"
	}
	return ""
}

// Secure reports whether cookies carry the Secure attribute (and the __Host-
// prefix).
func (c *OIDCConfig) Secure() bool { return !c.InsecureCookie }
