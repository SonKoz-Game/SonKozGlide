//go:build line

package engine

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// TestStrategiesPerSite covers every site in GLIDE_BLOCKED and GLIDE_OPEN from
// the start, and shows how each strategy does with each of them.
func TestStrategiesPerSite(t *testing.T) {
	requireFreeLine(t)
	const rounds = 6 // even ones with a small ClientHello, odd ones with a large one
	var labels, hosts, addresses []string
	for _, group := range []string{"GLIDE_BLOCKED", "GLIDE_OPEN"} {
		for i, host := range strings.Split(os.Getenv(group), ",") {
			ips, _ := resolveProbeIPs(context.Background(), host)
			if len(ips) == 0 {
				t.Logf("%s %d does not resolve", group, i+1)
				continue
			}
			labels = append(labels, fmt.Sprintf("%s %d", strings.ToLower(strings.TrimPrefix(group, "GLIDE_")), i+1))
			hosts = append(hosts, host)
			addresses = append(addresses, net.JoinHostPort(ips[0].String(), "443"))
		}
	}
	setCaptureHosts(hosts)

	kind := func(err error) string {
		var alert tls.AlertError
		var cert *tls.CertificateVerificationError
		var netErr net.Error
		switch {
		case errors.Is(err, windows.WSAECONNRESET):
			return "reset"
		case errors.As(err, &alert), strings.Contains(err.Error(), "remote error"):
			return "alert"
		case errors.As(err, &cert):
			return "cert"
		case errors.As(err, &netErr) && netErr.Timeout():
			return "timeout"
		}
		return "other"
	}
	measure := func(name string) {
		results := make([]map[string]int, len(hosts))
		for i := range results {
			results[i] = map[string]int{}
		}
		for round := range rounds {
			var wg sync.WaitGroup
			for i := range hosts {
				wg.Go(func() {
					cfg, size := probeTLSConfig(hosts[i]), "small"
					if round%2 == 1 {
						cfg, size = &tls.Config{ServerName: hosts[i]}, "large"
					}
					conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", addresses[i], cfg)
					if err != nil {
						results[i][size+" "+kind(err)]++
						return
					}
					conn.Close()
					results[i]["ok"]++
				})
			}
			wg.Wait()
		}
		t.Log(name)
		for i, r := range results {
			if r["ok"] < rounds {
				t.Logf("    %-10s %v", labels[i], r)
			}
		}
	}
	measure("no bypass")
	for _, s := range strategyCatalog {
		p, err := launchSession(s)
		if err != nil {
			t.Fatal(err)
		}
		measure(s.ID)
		p.stop()
		closeCapture()
	}
}
