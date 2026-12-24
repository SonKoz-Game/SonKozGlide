package glide

import (
	"context"
	"crypto/tls"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const (
	probeTimeout      = 4 * time.Second
	verifyRounds      = 2
	verifyMaxFailures = 1
	verifyMinTargets  = 4
	resolveTimeout    = 4 * time.Second
	resolveAttempts   = 5
	resolveRetryGap   = 250 * time.Millisecond
	verifyRetryGap    = 45 * time.Second
	verifyRetries     = 3
)

// verifyHosts are looked up and contacted together. One name alone cannot tell
// a strategy that works from one that gets lucky.
var verifyHosts = []string{
	"discord.com",
	"gateway.discord.gg",
	"discordapp.com",
	"cdn.discordapp.com",
	"media.discordapp.net",
	"roblox.com",
	"apis.roblox.com",
	"tr.rbxcdn.com",
}

type verifyTarget struct {
	host string
	ips  []net.IP
}

type desyncConn struct {
	net.Conn
	strategy strategy
	first    atomic.Bool
}

func (c *desyncConn) Write(b []byte) (int, error) {
	if c.first.CompareAndSwap(false, true) {
		if err := writeDesynced(c.Conn, b, c.strategy); err != nil {
			if _, werr := c.Conn.Write(b); werr != nil {
				return 0, werr
			}
		}
		return len(b), nil
	}
	return c.Conn.Write(b)
}

// verify looks for a strategy that works on this network. A request made while
// one is running starts it over, as the network has changed since.
func (t *Tunnel) verify() {
	t.verifyMu.Lock()
	if t.verifyCancel != nil {
		t.verifyCancel()
	}
	ctx, cancel := context.WithCancel(t.life)
	t.verifyCancel = cancel
	t.verifyMu.Unlock()
	defer cancel()

	for round := range verifyRetries {
		if round > 0 {
			t.logf("dogrulama tekrar denenecek")
			if !sleepContext(ctx, verifyRetryGap) {
				return
			}
		}
		if t.runVerify(ctx) || ctx.Err() != nil {
			return
		}
	}
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (t *Tunnel) runVerify(ctx context.Context) bool {
	targets := t.resolveTargets(ctx)
	if len(targets) == 0 {
		if ctx.Err() == nil {
			t.logf("dogrulama: dns yaniti yok")
		}
		return false
	}

	var best strategy
	bestShare := 0.0
	decoys := decoysWork()
	if !decoys {
		t.logf("sahte paket bu cihazda kullanilamiyor")
	}
	for _, s := range strategyOrder(t.strategyID(), decoys) {
		ok, total := t.measure(ctx, targets, s)
		if ctx.Err() != nil {
			return false
		}
		if total-ok <= verifyMaxFailures {
			t.setStrategyID(s.ID)
			t.logf("strateji secildi: %s (%d/%d)", s.ID, ok, total)
			return true
		}
		t.logf("%s elendi (%d/%d)", s.ID, ok, total)
		if share := float64(ok) / float64(total); share > bestShare {
			best, bestShare = s, share
		}
	}

	if bestShare >= 0.5 {
		t.setStrategyID(best.ID)
		t.logf("en iyi strateji: %s (%%%.0f)", best.ID, bestShare*100)
	} else {
		t.logf("dogrulama: uygun strateji bulunamadi")
	}
	return false
}

func (t *Tunnel) resolveTargets(ctx context.Context) []verifyTarget {
	gap := resolveRetryGap
	for attempt := range resolveAttempts {
		if attempt > 0 {
			if !sleepContext(ctx, gap) {
				return nil
			}
			gap *= 2
		}
		found := make([]verifyTarget, len(verifyHosts))
		var wg sync.WaitGroup
		for i, host := range verifyHosts {
			wg.Go(func() {
				lookup, cancel := context.WithTimeout(ctx, resolveTimeout)
				defer cancel()
				if ips, err := t.resolver.resolveA(lookup, host); err == nil {
					found[i] = verifyTarget{host, ips}
				}
			})
		}
		wg.Wait()
		targets := found[:0]
		for _, target := range found {
			if len(target.ips) > 0 {
				targets = append(targets, target)
			}
		}
		if len(targets) >= verifyMinTargets {
			return targets
		}
	}
	return nil
}

// measure contacts every target at once. A single miss may be chance, so the
// round is repeated; more than that rules the strategy out.
func (t *Tunnel) measure(ctx context.Context, targets []verifyTarget, s strategy) (ok, total int) {
	for range verifyRounds {
		var good atomic.Int32
		var wg sync.WaitGroup
		for _, target := range targets {
			wg.Go(func() {
				if t.probe(ctx, target, s) {
					good.Add(1)
				}
			})
		}
		wg.Wait()
		ok += int(good.Load())
		total += len(targets)
		if failures := total - ok; failures == 0 || failures > verifyMaxFailures {
			break
		}
	}
	return ok, total
}

func (t *Tunnel) probe(ctx context.Context, target verifyTarget, s strategy) bool {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	raw := t.dial(ctx, target.ips, 443)
	if raw == nil {
		return false
	}
	defer raw.Close()
	conn := tls.Client(&desyncConn{Conn: raw, strategy: s}, &tls.Config{ServerName: target.host})
	return conn.HandshakeContext(ctx) == nil
}
