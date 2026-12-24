package glide

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/SonKoz-Game/SonKozGlide/android/core/internal/relay"
)

type Logger interface {
	Log(line string)
}

type Options struct {
	DohServers    string
	Domains       string
	Strategy      string
	Mtu           int
	DnsV4         string
	DnsV6         string
	VerifyOnStart bool
}

type Tunnel struct {
	stack    *tunStack
	resolver *resolver
	rules    *ruleSet
	logger   Logger
	dnsV4    netip.Addr
	dnsV6    netip.Addr
	strategy atomic.Value
	served   atomic.Uint64
	stopped  atomic.Bool
	mu       sync.Mutex

	conns       relay.Conns
	quicBlocked relay.AddrSet
	blocked     relay.Sites

	life         context.Context
	end          context.CancelFunc
	verifyMu     sync.Mutex
	verifyCancel context.CancelFunc
}

func defaultOptions() *Options {
	return &Options{
		DohServers:    "https://1.1.1.1/dns-query,https://8.8.8.8/dns-query",
		Strategy:      "",
		Mtu:           1500,
		DnsV4:         "10.111.0.53",
		DnsV6:         "fd00:5100:6b6f::53",
		VerifyOnStart: true,
	}
}

func SetLocalZone(name string, offsetSeconds int) {
	if name == "" {
		name = "local"
	}
	time.Local = time.FixedZone(name, offsetSeconds)
}

func Start(fd int, opts *Options, logger Logger) (*Tunnel, error) {
	if fd <= 0 {
		return nil, errors.New("gecersiz tun")
	}
	t, err := start(fd, opts, logger)
	if err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return t, nil
}

func start(fd int, opts *Options, logger Logger) (*Tunnel, error) {
	base := defaultOptions()
	if opts != nil {
		mergeOptions(base, opts)
	}
	rules, err := parseRules(base.Domains)
	if err != nil {
		return nil, err
	}
	dnsV4, err := netip.ParseAddr(base.DnsV4)
	if err != nil {
		return nil, errors.New("gecersiz dns v4")
	}
	dnsV6, err := netip.ParseAddr(base.DnsV6)
	if err != nil {
		return nil, errors.New("gecersiz dns v6")
	}
	res := newResolver(splitList(base.DohServers), logger)
	t := &Tunnel{
		resolver: res,
		rules:    rules,
		logger:   logger,
		dnsV4:    dnsV4,
		dnsV6:    dnsV6,
	}
	t.life, t.end = context.WithCancel(context.Background())
	t.setStrategyID(normalizeStrategy(base.Strategy, decoysWork()))
	st, err := startTunStack(fd, base, t)
	if err != nil {
		t.end()
		return nil, err
	}
	t.stack = st
	t.logf("tunel acildi, kural %d alan adi", rules.count())
	if base.VerifyOnStart {
		go t.verify()
	}
	return t, nil
}

func (t *Tunnel) Stop() {
	if t.stopped.Swap(true) {
		return
	}
	t.end()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stack != nil {
		t.stack.close()
	}
	t.conns.Reset()
	t.resolver.close()
	t.logf("tunel kapandi")
}

// NetworkChanged drops every connection made over the previous network, so
// apps reconnect at once instead of waiting on a dead one, and checks the
// strategy again because the new network may filter differently.
func (t *Tunnel) NetworkChanged() {
	if t.stopped.Load() {
		return
	}
	dropped := t.conns.Reset()
	t.resolver.reset()
	t.logf("ag degisti, %d baglanti yenilendi", dropped)
	go t.verify()
}

func (t *Tunnel) Status() string {
	if t.stopped.Load() {
		return "kapali"
	}
	return fmt.Sprintf("acik strateji=%s akis=%d", t.strategyID(), t.served.Load())
}

func (t *Tunnel) ActiveStrategy() string {
	return t.strategyID()
}

func (t *Tunnel) strategyID() string {
	if v, ok := t.strategy.Load().(string); ok {
		return v
	}
	return defaultStrategyID
}

func (t *Tunnel) setStrategyID(id string) {
	t.strategy.Store(id)
}

func (t *Tunnel) logf(format string, args ...any) {
	if t.logger == nil {
		return
	}
	t.logger.Log(time.Now().Format("15:04:05 ") + fmt.Sprintf(format, args...))
}

func mergeOptions(dst *Options, src *Options) {
	if src.DohServers != "" {
		dst.DohServers = src.DohServers
	}
	if src.Domains != "" {
		dst.Domains = src.Domains
	}
	if src.Strategy != "" {
		dst.Strategy = src.Strategy
	}
	if src.Mtu > 0 {
		dst.Mtu = src.Mtu
	}
	if src.DnsV4 != "" {
		dst.DnsV4 = src.DnsV4
	}
	if src.DnsV6 != "" {
		dst.DnsV6 = src.DnsV6
	}
	dst.VerifyOnStart = src.VerifyOnStart
}
