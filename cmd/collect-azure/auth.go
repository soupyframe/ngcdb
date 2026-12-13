// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1" //nolint:gosec // x5t is defined as the SHA-1 thumbprint; x5t#S256 is sent too
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// credential gets ARM access tokens for a service principal with the
// OAuth 2.0 client credentials grant (Microsoft Entra ID, v2.0 endpoint),
// with a client secret or a certificate. Plain HTTP, no SDK: two calls
// (this one and Resource Graph) don't need one.
type credential struct {
	LoginURL string // https://login.microsoftonline.com
	Tenant   string
	ClientID string
	Secret   string            // client secret, or
	Cert     *x509.Certificate // a certificate with
	Key      *rsa.PrivateKey   // its private key
	Scope    string            // https://management.azure.com/.default
	HTTP     *http.Client
	now      func() time.Time

	mu      sync.Mutex
	token   string
	expires time.Time
}

// tokenEndpoint is the tenant's v2.0 token URL; it is also a client
// assertion's audience.
func (c *credential) tokenEndpoint() string {
	return strings.TrimRight(c.LoginURL, "/") + "/" + url.PathEscape(c.Tenant) + "/oauth2/v2.0/token"
}

func (c *credential) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// Token returns a valid access token, fetching a new one when the cached
// one has less than five minutes left.
func (c *credential) Token(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && c.clock().Add(5*time.Minute).Before(c.expires) {
		return c.token, nil
	}
	form := url.Values{
		"grant_type": {"client_credentials"},
		"client_id":  {c.ClientID},
		"scope":      {c.Scope},
	}
	if c.Cert != nil {
		assertion, err := c.assertion()
		if err != nil {
			return "", err
		}
		form.Set("client_assertion_type", "urn:ietf:params:oauth:client-assertion-type:jwt-bearer")
		form.Set("client_assertion", assertion)
	} else {
		form.Set("client_secret", c.Secret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenEndpoint(), strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("token request: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("token request: %w", err)
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &out)
	if resp.StatusCode != http.StatusOK || out.AccessToken == "" {
		if out.Error != "" {
			// The description (AADSTS…) says what is wrong; it never holds the secret.
			return "", fmt.Errorf("token request: %s: %s: %s", resp.Status, out.Error, firstLine(out.Description))
		}
		return "", fmt.Errorf("token request: %s", resp.Status)
	}
	c.token = out.AccessToken
	c.expires = c.clock().Add(time.Duration(out.ExpiresIn) * time.Second)
	return c.token, nil
}

// assertion is a signed JWT proving the certificate's key (RS256, with the
// certificate's SHA-1 and SHA-256 thumbprints, which Entra ID looks up).
func (c *credential) assertion() (string, error) {
	sha1Sum := sha1.Sum(c.Cert.Raw) //nolint:gosec // see import
	sha256Sum := sha256.Sum256(c.Cert.Raw)
	header := map[string]string{
		"alg":      "RS256",
		"typ":      "JWT",
		"x5t":      base64.RawURLEncoding.EncodeToString(sha1Sum[:]),
		"x5t#S256": base64.RawURLEncoding.EncodeToString(sha256Sum[:]),
	}
	var jti [16]byte
	if _, err := rand.Read(jti[:]); err != nil {
		return "", err
	}
	now := c.clock().Unix()
	claims := map[string]any{
		"aud": c.tokenEndpoint(),
		"iss": c.ClientID,
		"sub": c.ClientID,
		"jti": hex.EncodeToString(jti[:]),
		"iat": now,
		"nbf": now,
		"exp": now + 600,
	}
	h, _ := json.Marshal(header)
	cl, _ := json.Marshal(claims)
	signing := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(cl)
	digest := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.Key, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("sign client assertion: %w", err)
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// loadCertificate reads a PEM file holding the certificate and its RSA
// private key (unencrypted PKCS #8 or PKCS #1), in either order, the form
// `az ad sp create-for-rbac --create-cert` writes.
func loadCertificate(path string) (*x509.Certificate, *rsa.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var cert *x509.Certificate
	var key *rsa.PrivateKey
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			break
		}
		switch block.Type {
		case "CERTIFICATE":
			if cert == nil {
				if cert, err = x509.ParseCertificate(block.Bytes); err != nil {
					return nil, nil, fmt.Errorf("%s: %w", path, err)
				}
			}
		case "PRIVATE KEY":
			k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", path, err)
			}
			rk, ok := k.(*rsa.PrivateKey)
			if !ok {
				return nil, nil, fmt.Errorf("%s: the private key is not RSA (Entra ID certificates must be RSA)", path)
			}
			key = rk
		case "RSA PRIVATE KEY":
			if key, err = x509.ParsePKCS1PrivateKey(block.Bytes); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", path, err)
			}
		case "ENCRYPTED PRIVATE KEY":
			return nil, nil, fmt.Errorf("%s: the private key is encrypted; store it unencrypted with file permissions instead", path)
		}
	}
	if cert == nil || key == nil {
		return nil, nil, fmt.Errorf("%s: want a CERTIFICATE and its PRIVATE KEY in PEM", path)
	}
	pub, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok || !pub.Equal(&key.PublicKey) {
		return nil, nil, errors.New(path + ": the private key does not belong to the certificate")
	}
	return cert, key, nil
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(s)
}
