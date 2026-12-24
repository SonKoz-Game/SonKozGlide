package desync

import (
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"
)

const (
	maxSites     = 1024
	maxStrikes   = 3
	siteCooldown = time.Hour
)

// Memory holds what was found out about sites that are in no list. It lives in
// memory alone: which sites somebody opens must not end up in a file or a log.
type Memory struct {
	mu    sync.Mutex
	sites map[string]*site
}

type site struct {
	// blocked is set once an unchanged connection failed.
	blocked bool
	strikes int
	// until is set while the site is left alone because changing its traffic
	// did not help or did harm.
	until time.Time
}

func NewMemory() *Memory { return &Memory{sites: make(map[string]*site)} }

// siteOf returns the registrable domain, as blocks cover all names below it.
func siteOf(host string) string {
	host = strings.Trim(strings.ToLower(host), ".")
	if _, err := netip.ParseAddr(host); err == nil || host == "" {
		return ""
	}
	domain, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return ""
	}
	return domain
}

// Covers reports whether connections to host need changing. Unknown sites get
// the answer in unknown.
func (m *Memory) Covers(host string, unknown bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sites[siteOf(host)]
	switch {
	case s == nil:
		return unknown
	case time.Now().Before(s.until):
		return false
	default:
		return s.blocked || unknown
	}
}

// Learn records that host failed without changes, and reports whether it is
// changed from now on.
func (m *Memory) Learn(host string) bool {
	name := siteOf(host)
	if name == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.sites[name]; s != nil && s.blocked && time.Now().Before(s.until) {
		return false // changing it was tried often enough
	}
	m.put(name, &site{blocked: true})
	return true
}

// Failed records that a changed connection failed, and reports whether the
// site is left alone from now on. cut means it was reset. Silence can have
// other reasons, so it says nothing about a site known to be blocked. For any
// other site one reset or two silent connections are enough: if it is blocked
// after all, the next connection shows it.
func (m *Memory) Failed(host string, cut bool) bool {
	name := siteOf(host)
	if name == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sites[name]
	if s == nil {
		s = &site{}
		m.put(name, s)
	}
	if time.Now().Before(s.until) || s.blocked && !cut {
		return false
	}
	limit := maxStrikes
	if !s.blocked {
		limit = 2
		if cut {
			limit = 1
		}
	}
	if s.strikes++; s.strikes < limit {
		return false
	}
	s.until = time.Now().Add(siteCooldown)
	return true
}

func (m *Memory) put(name string, s *site) {
	if len(m.sites) >= maxSites {
		clear(m.sites)
	}
	m.sites[name] = s
}

// Worked clears earlier failures of host.
func (m *Memory) Worked(host string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.sites[siteOf(host)]; s != nil {
		s.strikes = 0
	}
}

// Forgive gives every site a new chance, as another strategy is in use.
func (m *Memory) Forgive() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for name, s := range m.sites {
		if s.until.IsZero() && s.blocked {
			s.strikes = 0
		} else {
			delete(m.sites, name)
		}
	}
}

// Len returns how many sites something is known about.
func (m *Memory) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sites)
}
