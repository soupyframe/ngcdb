// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// KeywordClientVersion, set on a string property to a product name
// ("ngcdb-agent"), has ingest fill the property's observed value from the
// sender's User-Agent: an item sent by that product (User-Agent
// "ngcdb-agent/v0.1.53") gets the version ("0.1.53") unless it sends the
// key itself. It holds for every sender of that product, old ones too, as
// they all name their version, so the hosts still running an old agent are
// a filter (observed.agent_version:lt:0.1.53) or a policy. Senders of
// other products leave it alone.
const KeywordClientVersion = "x-ngcdb-client-version"

var productPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ClientVersionKeys returns, for each property of a type's attribute
// schema that sets x-ngcdb-client-version, the product it names.
func ClientVersionKeys(attributeSchema json.RawMessage) map[string]string {
	var top struct {
		Properties map[string]map[string]json.RawMessage `json:"properties"`
	}
	_ = json.Unmarshal(attributeSchema, &top)
	var out map[string]string
	for key, p := range top.Properties {
		var product string
		if json.Unmarshal(p[KeywordClientVersion], &product) == nil && product != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[key] = product
		}
	}
	return out
}

// ClientVersion is the version a User-Agent gives for product: the token
// after "product/" without a leading "v", or "" if it names none.
func ClientVersion(userAgent, product string) string {
	for _, tok := range strings.Fields(userAgent) {
		name, ver, ok := strings.Cut(tok, "/")
		if !ok || !strings.EqualFold(name, product) {
			continue
		}
		ver = strings.TrimPrefix(strings.TrimPrefix(ver, "v"), "V")
		if ver == "" || len(ver) > 64 {
			return ""
		}
		return ver
	}
	return ""
}

// checkClientVersion checks x-ngcdb-client-version on a property: a
// product name, on a string property that may be observed.
func checkClientVersion(id string, p *Property, pm map[string]any) []string {
	v, ok := pm[KeywordClientVersion]
	if !ok {
		return nil
	}
	var errs []string
	if s, _ := v.(string); !productPattern.MatchString(s) {
		errs = append(errs, fmt.Sprintf("%s: property %q: %s must be a product name (letters, digits, . _ -)", id, p.Key, KeywordClientVersion))
	}
	if t, ok := pm["type"]; !ok || t != "string" {
		errs = append(errs, fmt.Sprintf("%s: property %q: %s needs a string property", id, p.Key, KeywordClientVersion))
	}
	if !p.AllowsKind(Observed) {
		errs = append(errs, fmt.Sprintf("%s: property %q: %s needs a property that may be observed", id, p.Key, KeywordClientVersion))
	}
	return errs
}
