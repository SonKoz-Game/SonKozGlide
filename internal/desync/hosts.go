package desync

import "strings"

// Hosts is a set of domains; a domain covers all names below it.
type Hosts map[string]struct{}

func NewHosts(domains []string) Hosts {
	set := make(Hosts, len(domains))
	for _, domain := range domains {
		domain = strings.Trim(strings.ToLower(strings.TrimSpace(domain)), ".")
		if domain != "" {
			set[domain] = struct{}{}
		}
	}
	return set
}

func (h Hosts) Match(name string) bool {
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	for name != "" {
		if _, ok := h[name]; ok {
			return true
		}
		_, rest, found := strings.Cut(name, ".")
		if !found {
			return false
		}
		name = rest
	}
	return false
}
