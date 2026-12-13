// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	subscriptionsAPI = "2022-12-01"
	resourceGraphAPI = "2022-10-01"
	webAPI           = "2023-12-01"
	cosmosAPI        = "2024-11-15"
	apimVersion      = "2024-05-01"
	serviceBusAPI    = "2021-11-01"
	eventGridAPI     = "2022-06-15"
	// graphPage is Resource Graph's largest page; graphSubscriptions how many
	// subscriptions one query names.
	graphPage          = 1000
	graphSubscriptions = 1000
)

// tokenSource is what the ARM client needs from a credential.
type tokenSource interface {
	Token(ctx context.Context) (string, error)
}

// armClient calls Azure Resource Manager: the subscription list, Resource
// Graph and (opt-in) one site's app settings.
type armClient struct {
	BaseURL string // https://management.azure.com
	Creds   tokenSource
	HTTP    *http.Client
	Headers map[string]string // sent with every request (Microsoft Graph's ConsistencyLevel)
	// sleep waits before a retry; tests replace it.
	sleep func(ctx context.Context, d time.Duration) error
}

// statusError is an ARM call that answered with an error status.
type statusError struct {
	Status  int
	Code    string // ARM's error.code, if any
	Message string
}

func (e *statusError) Error() string {
	msg := fmt.Sprintf("HTTP %d", e.Status)
	if e.Code != "" {
		msg += ": " + e.Code
	}
	if e.Message != "" {
		msg += ": " + firstLine(e.Message)
	}
	return msg
}

// isForbidden reports whether err is a 401 or 403 from ARM.
func isForbidden(err error) bool {
	var se *statusError
	return errors.As(err, &se) && (se.Status == http.StatusForbidden || se.Status == http.StatusUnauthorized)
}

func defaultSleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// do sends one ARM request with a bearer token and decodes the JSON
// answer into out. It retries throttling (429) and 5xx answers up to four
// times, waiting as long as Retry-After (or Resource Graph's quota reset)
// says, else 2, 4, 8 s.
func (a *armClient) do(ctx context.Context, method, path string, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	sleep := a.sleep
	if sleep == nil {
		sleep = defaultSleep
	}
	const attempts = 5
	for attempt := 1; ; attempt++ {
		token, err := a.Creds.Token(ctx)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(a.BaseURL, "/")+path, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		for k, v := range a.Headers {
			req.Header.Set(k, v)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := a.HTTP.Do(req)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
		resp.Body.Close()
		if err != nil {
			return err
		}
		if resp.StatusCode == http.StatusOK {
			if out == nil {
				return nil
			}
			if err := json.Unmarshal(data, out); err != nil {
				return fmt.Errorf("decode %s: %w", method, err)
			}
			return nil
		}
		se := &statusError{Status: resp.StatusCode}
		var envelope struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &envelope) == nil {
			se.Code, se.Message = envelope.Error.Code, envelope.Error.Message
		}
		retry := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		if !retry || attempt == attempts {
			return se
		}
		if err := sleep(ctx, retryAfter(resp.Header, attempt)); err != nil {
			return err
		}
	}
}

// retryAfter reads Retry-After (seconds) or Resource Graph's
// x-ms-user-quota-resets-after (hh:mm:ss), else backs off exponentially;
// at most a minute.
func retryAfter(h http.Header, attempt int) time.Duration {
	d := time.Duration(1<<attempt) * time.Second
	if s, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After"))); err == nil && s >= 0 {
		d = time.Duration(s) * time.Second
	} else if v := h.Get("x-ms-user-quota-resets-after"); v != "" {
		if t, err := time.Parse("15:04:05", v); err == nil {
			d = time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute + time.Duration(t.Second())*time.Second
		}
	}
	return min(max(d, time.Second), time.Minute)
}

// subscription is one subscription the principal can see.
type subscription struct {
	ID    string `json:"subscriptionId"`
	Name  string `json:"displayName"`
	State string `json:"state"`
}

// subscriptions lists every subscription the principal has a role on.
func (a *armClient) subscriptions(ctx context.Context) ([]subscription, error) {
	var all []subscription
	path := "/subscriptions?api-version=" + subscriptionsAPI
	for path != "" {
		var page struct {
			Value    []subscription `json:"value"`
			NextLink string         `json:"nextLink"`
		}
		if err := a.do(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, fmt.Errorf("list subscriptions: %w", err)
		}
		all = append(all, page.Value...)
		path = ""
		if page.NextLink != "" {
			// nextLink is absolute; keep the path so the base URL (and the
			// token's audience) stays ours.
			_, rest, ok := strings.Cut(page.NextLink, "/subscriptions")
			if !ok {
				return nil, fmt.Errorf("list subscriptions: unexpected nextLink")
			}
			path = "/subscriptions" + rest
		}
	}
	for i := range all {
		all[i].ID = strings.ToLower(all[i].ID)
	}
	return all, nil
}

// query runs a Resource Graph query over the subscriptions, every page,
// and decodes each row into a T.
func query[T any](ctx context.Context, a *armClient, kql string, subs []string) ([]T, error) {
	var rows []T
	for start := 0; start < len(subs); start += graphSubscriptions {
		chunk := subs[start:min(start+graphSubscriptions, len(subs))]
		skip := ""
		for {
			options := map[string]any{"resultFormat": "objectArray", "$top": graphPage}
			if skip != "" {
				options["$skipToken"] = skip
			}
			body := map[string]any{"subscriptions": chunk, "query": kql, "options": options}
			var page struct {
				Data      []T    `json:"data"`
				SkipToken string `json:"$skipToken"`
				Truncated string `json:"resultTruncated"`
			}
			if err := a.do(ctx, http.MethodPost, "/providers/Microsoft.ResourceGraph/resources?api-version="+resourceGraphAPI, body, &page); err != nil {
				return nil, fmt.Errorf("resource graph: %w", err)
			}
			rows = append(rows, page.Data...)
			if page.SkipToken == "" {
				if strings.EqualFold(page.Truncated, "true") {
					// Without a skip token the rest can't be fetched: a
					// snapshot of part of it would mark the rest stale.
					return nil, errors.New("resource graph: result truncated without a skip token")
				}
				break
			}
			skip = page.SkipToken
		}
	}
	return rows, nil
}

// appSettings lists a site's application settings. This needs
// Microsoft.Web/sites/config/list/action, which Reader doesn't have, and
// the answer holds secrets: the caller keeps only what it needs.
func (a *armClient) appSettings(ctx context.Context, siteID string) (map[string]string, error) {
	var out struct {
		Properties map[string]string `json:"properties"`
	}
	if err := a.do(ctx, http.MethodPost, siteID+"/config/appsettings/list?api-version="+webAPI, nil, &out); err != nil {
		return nil, err
	}
	return out.Properties, nil
}

// cosmosDatabases lists the databases of a Cosmos DB account through the
// endpoint of its API (sqlDatabases, mongodbDatabases, …), every page.
// Resource Graph doesn't hold them; Reader may list them.
func (a *armClient) cosmosDatabases(ctx context.Context, accountID, collection string) ([]resource, error) {
	return a.list(ctx, accountID+"/"+collection+"?api-version="+cosmosAPI)
}

// apimAPIs lists the APIs of an API Management instance, every revision
// (the caller keeps the current ones). Resource Graph doesn't hold them;
// Reader may list them.
func (a *armClient) apimAPIs(ctx context.Context, serviceID string) ([]resource, error) {
	return a.list(ctx, serviceID+"/apis?api-version="+apimVersion)
}

// list GETs an ARM collection, every page.
func (a *armClient) list(ctx context.Context, path string) ([]resource, error) {
	var all []resource
	for path != "" {
		var page struct {
			Value    []resource `json:"value"`
			NextLink string     `json:"nextLink"`
		}
		if err := a.do(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Value...)
		path = ""
		if page.NextLink != "" {
			// Keep only the path, so the base URL (and the token's
			// audience) stays ours.
			u, err := url.Parse(page.NextLink)
			if err != nil {
				return nil, fmt.Errorf("unexpected nextLink: %w", err)
			}
			path = u.RequestURI()
		}
	}
	return all, nil
}
