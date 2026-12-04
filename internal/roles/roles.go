// Package roles parses role lists from configuration and matches them against
// the roles found in an access token.
//
// A list entry without ':' is a realm role. An entry "<client-id>:<role>" is a
// client role (split at the first ':'). Any single match suffices.
package roles

import (
	"fmt"
	"strings"
)

// Entry is one configured role.
type Entry struct {
	// Client is empty for a realm role.
	Client string
	Role   string
}

func (e Entry) String() string {
	if e.Client == "" {
		return e.Role
	}
	return e.Client + ":" + e.Role
}

// List is a set of configured roles.
type List []Entry

// Held is the set of roles carried by a token: the union of
// realm_access.roles and resource_access.<client>.roles.
type Held struct {
	Realm  []string
	Client map[string][]string
}

// Parse parses a comma separated role list. Whitespace around entries is
// trimmed and empty entries are ignored.
func Parse(s string) (List, error) {
	var out List
	for _, raw := range strings.Split(s, ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		client, role, hasClient := strings.Cut(raw, ":")
		if !hasClient {
			out = append(out, Entry{Role: raw})
			continue
		}
		client, role = strings.TrimSpace(client), strings.TrimSpace(role)
		if client == "" || role == "" {
			return nil, fmt.Errorf("invalid role entry %q: expected <role> or <client-id>:<role>", raw)
		}
		out = append(out, Entry{Client: client, Role: role})
	}
	return out, nil
}

// Matches reports whether held contains at least one entry of l.
// An empty list matches nobody.
func (l List) Matches(held Held) bool {
	for _, e := range l {
		if e.Client == "" {
			if contains(held.Realm, e.Role) {
				return true
			}
			continue
		}
		if contains(held.Client[e.Client], e.Role) {
			return true
		}
	}
	return false
}

// String renders the list as it would be written in configuration.
func (l List) String() string {
	parts := make([]string, len(l))
	for i, e := range l {
		parts[i] = e.String()
	}
	return strings.Join(parts, ",")
}

func contains(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}
