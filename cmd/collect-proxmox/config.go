// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// clusterNamePattern keeps cluster names usable as a scope value and in an
// environment variable name.
var clusterNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)

// clusterConfig is one Proxmox VE cluster to collect from.
type clusterConfig struct {
	Name     string // scope value sent to ngcdb, for example "pve-a"
	URL      string // https://pve-a.example.local:8006
	TokenID  string // user@realm!tokenname
	Secret   string // the token's UUID secret
	Insecure bool   // skip TLS verification
	CAFile   string // extra CA bundle (for example the cluster's pve-root-ca.pem)
	Domain   string // DNS domain appended to node names to form their FQDN
}

// parseCluster parses a -cluster spec: comma-separated key=value pairs.
//
//	name=pve-a,url=https://pve-a.example.local:8006,token-id=ngcdb@pve!collector,domain=example.local
//
// The secret never goes on the command line: it comes from secret-file=PATH
// or from the environment variable PVE_TOKEN_SECRET_<NAME> (the cluster name
// upper-cased, with every other character than A-Z and 0-9 replaced by _).
func parseCluster(spec string, getenv func(string) string) (clusterConfig, error) {
	var c clusterConfig
	secretFile := ""
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, hasValue := strings.Cut(part, "=")
		switch k {
		case "name":
			c.Name = v
		case "url":
			c.URL = strings.TrimRight(v, "/")
		case "token-id":
			c.TokenID = v
		case "secret-file":
			secretFile = v
		case "ca-file":
			c.CAFile = v
		case "domain":
			c.Domain = strings.Trim(v, ".")
		case "insecure":
			if !hasValue {
				c.Insecure = true
				continue
			}
			b, err := strconv.ParseBool(v)
			if err != nil {
				return c, fmt.Errorf("cluster %q: insecure must be true or false", spec)
			}
			c.Insecure = b
		case "secret":
			return c, fmt.Errorf("cluster spec must not contain the secret; use secret-file= or %s", secretEnv("<name>"))
		default:
			return c, fmt.Errorf("cluster spec: unknown key %q (want name, url, token-id, secret-file, ca-file, domain, insecure)", k)
		}
	}
	if !clusterNamePattern.MatchString(c.Name) {
		return c, fmt.Errorf("cluster spec %q: name must match %s", spec, clusterNamePattern)
	}
	u, err := url.Parse(c.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return c, fmt.Errorf("cluster %s: url must be http(s)://host[:port]", c.Name)
	}
	if !strings.Contains(c.TokenID, "!") {
		return c, fmt.Errorf("cluster %s: token-id must look like user@realm!tokenname", c.Name)
	}
	if secretFile != "" {
		b, err := os.ReadFile(secretFile)
		if err != nil {
			return c, fmt.Errorf("cluster %s: %w", c.Name, err)
		}
		c.Secret = strings.TrimSpace(string(b))
	} else {
		c.Secret = strings.TrimSpace(getenv(secretEnv(c.Name)))
	}
	if c.Secret == "" {
		return c, fmt.Errorf("cluster %s: no token secret (set %s or secret-file=)", c.Name, secretEnv(c.Name))
	}
	return c, nil
}

// secretEnv is the environment variable holding a cluster's token secret.
func secretEnv(name string) string {
	b := []byte(strings.ToUpper(name))
	for i, ch := range b {
		if (ch < 'A' || ch > 'Z') && (ch < '0' || ch > '9') {
			b[i] = '_'
		}
	}
	return "PVE_TOKEN_SECRET_" + string(b)
}

// splitClusterSpecs splits PVE_CLUSTERS: specs separated by ';' or newlines.
func splitClusterSpecs(s string) []string {
	var out []string
	for _, line := range strings.FieldsFunc(s, func(r rune) bool { return r == ';' || r == '\n' }) {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// httpClient returns an HTTP client for the cluster's TLS settings.
func (c clusterConfig) httpClient(timeout time.Duration) (*http.Client, error) {
	tlsConf := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: c.Insecure} //nolint:gosec // opt-in per cluster
	if c.CAFile != "" {
		pem, err := os.ReadFile(c.CAFile)
		if err != nil {
			return nil, fmt.Errorf("cluster %s: %w", c.Name, err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("cluster %s: no certificates in %s", c.Name, c.CAFile)
		}
		tlsConf.RootCAs = pool
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tlsConf
	return &http.Client{Transport: tr, Timeout: timeout}, nil
}
