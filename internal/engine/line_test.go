//go:build line

package engine

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SonKoz-Game/SonKozGlide/internal/desync"
	"github.com/SonKoz-Game/SonKozGlide/internal/router"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"
)

// referenceArgs are the winws arguments of release 1.6.3.
var referenceArgs = map[string][]string{
	"md5-disorder":    {"--dpi-desync=fake,multidisorder", "--dpi-desync-split-pos=1,midsld", "--dpi-desync-fooling=md5sig"},
	"md5-fake":        {"--dpi-desync=fake", "--dpi-desync-fooling=md5sig"},
	"ttl-fake":        {"--dpi-desync=fake", "--dpi-desync-ttl=5"},
	"ttl-hostfake":    {"--dpi-desync=hostfakesplit", "--dpi-desync-ttl=5"},
	"md5-split":       {"--dpi-desync=fake,split", "--dpi-desync-split-pos=1", "--dpi-desync-fooling=md5sig", "--dpi-desync-ttl=4", "--hostcase"},
	"md5-disorder2":   {"--dpi-desync=fake,disorder2", "--dpi-desync-split-pos=1", "--dpi-desync-fooling=md5sig", "--dpi-desync-ttl=5", "--hostcase"},
	"badseq-disorder": {"--dpi-desync=fake,disorder2", "--dpi-desync-split-pos=1", "--dpi-desync-fooling=md5sig,badseq", "--dpi-desync-ttl=6", "--hostcase"},
	"badseq-split":    {"--dpi-desync=fake,split2", "--dpi-desync-split-pos=1", "--dpi-desync-fooling=md5sig,badseq", "--dpi-desync-ttl=5", "--hostcase"},
	"seqovl-split":    {"--dpi-desync=multisplit", "--dpi-desync-split-pos=1", "--dpi-desync-split-seqovl=681"},
	"plain-disorder":  {"--dpi-desync=multidisorder", "--dpi-desync-split-pos=1,midsld"},
}

// unloadOwnDriver stops a driver that Glide left loaded, so that the test has
// to load it. One that belongs to another program is left alone.
func unloadOwnDriver(t *testing.T) {
	m, err := mgr.Connect()
	if err != nil {
		t.Fatal(err)
	}
	defer m.Disconnect()
	s, err := m.OpenService(driverServiceName)
	if err != nil {
		t.Log("driver: not loaded, cold start")
		return
	}
	defer s.Close()
	cfg, err := s.Config()
	if err != nil || !driverImageInDirs(cfg.BinaryPathName, installDirs()) {
		t.Logf("driver: loaded from elsewhere (%s, %v), warm start", cfg.BinaryPathName, err)
		return
	}
	t.Logf("driver: own one stopped=%v", stopService(s, 5*time.Second))
}

// requireFreeLine stops a test that cannot measure anything: it needs an
// elevated prompt, and no Glide or winws running.
func requireFreeLine(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Fatal("run elevated")
	}
	tasks, _ := exec.Command("tasklist", "/FO", "CSV", "/NH").Output()
	for _, name := range []string{"winws.exe", "sonkozglide"} {
		if strings.Contains(strings.ToLower(string(tasks)), name) {
			t.Fatalf("%s is running; quit Glide from the tray first", name)
		}
	}
}

// TestUnlistedSites opens blocked sites that are in no list. GLIDE_BLOCKED and
// GLIDE_OPEN name blocked and ordinary sites, separated by commas; the names
// are not printed.
func TestUnlistedSites(t *testing.T) {
	requireFreeLine(t)
	const rounds = 8
	type target struct {
		label, host string
		address     string
		blocked     bool
	}
	var targets []target
	for _, group := range []string{"GLIDE_BLOCKED", "GLIDE_OPEN"} {
		for i, host := range strings.Split(os.Getenv(group), ",") {
			ips, _ := resolveProbeIPs(context.Background(), host)
			if len(ips) == 0 {
				t.Fatalf("%s %d does not resolve", group, i+1)
			}
			label := fmt.Sprintf("%s %d", strings.ToLower(strings.TrimPrefix(group, "GLIDE_")), i+1)
			targets = append(targets, target{label, host, net.JoinHostPort(ips[0].String(), "443"), group == "GLIDE_BLOCKED"})
		}
	}
	setCaptureHosts([]string{"discord.com"})

	open := func(tg target) (bool, time.Duration) {
		started := time.Now()
		dialer := &net.Dialer{Timeout: 8 * time.Second}
		conn, err := tls.DialWithDialer(dialer, "tcp", tg.address, probeTLSConfig(tg.host))
		if err != nil {
			return false, 0
		}
		conn.Close()
		return true, time.Since(started)
	}
	run := func(name string, bypass bool) {
		first, second := make([]int, len(targets)), make([]int, len(targets))
		slowest := make([]time.Duration, len(targets))
		covered := make([]int, len(targets))
		var learned, spared uint64
		for range rounds {
			captureMemory = desync.NewMemory()
			var p *session
			if bypass {
				var err error
				if p, err = launchSession(strategyCatalog[0]); err != nil {
					t.Fatal(err)
				}
			}
			for _, count := range [][]int{first, second} {
				var wg sync.WaitGroup
				for i, tg := range targets {
					wg.Go(func() {
						if ok, took := open(tg); ok {
							count[i]++
							slowest[i] = max(slowest[i], took)
						}
					})
				}
				wg.Wait()
			}
			for i, tg := range targets {
				if captureMemory.Covers(tg.host, false) {
					covered[i]++
				}
			}
			if bypass {
				captureMu.Lock()
				stats := capture.processor.Stats()
				captureMu.Unlock()
				learned += stats.Learned
				spared += stats.Spared
				p.stop()
				closeCapture()
			}
		}
		t.Logf("%s: learned %d, spared %d", name, learned, spared)
		for i, tg := range targets {
			t.Logf("  %-10s first %d/%d second %d/%d known %d slowest %dms", tg.label,
				first[i], rounds, second[i], rounds, covered[i], slowest[i].Milliseconds())
			if bypass && tg.blocked && first[i]+second[i] < 2*rounds {
				t.Errorf("%s stays blocked", tg.label)
			}
			if bypass && !tg.blocked && first[i]+second[i] < 2*rounds {
				t.Errorf("%s suffers", tg.label)
			}
		}
	}
	run("no bypass", false)
	run("glide", true)
}

// TestLine measures every strategy on the real connection. If GLIDE_REFERENCE
// names a folder with winws.exe of release 1.6.3 or older, it is compared.
func TestLine(t *testing.T) {
	requireFreeLine(t)
	rules, err := os.ReadFile(os.Getenv("GLIDE_RULES"))
	if err != nil {
		t.Fatal(err)
	}
	rs, err := router.Compile(rules)
	if err != nil {
		t.Fatal(err)
	}
	hosts := rs.HostlistProjection()
	setCaptureHosts(hosts)
	list := filepath.Join(t.TempDir(), "list.txt")
	if err := os.WriteFile(list, []byte(strings.Join(hosts, "\n")), 0644); err != nil {
		t.Fatal(err)
	}
	warmProbeDNS()
	t.Logf("resolved %d/%d", resolvedProbeTargets(), len(healthTargets))

	unloadOwnDriver(t)

	reference := func(s Strategy) func() {
		if os.Getenv("GLIDE_REFERENCE") == "" {
			return nil
		}
		args := append([]string{"--wf-tcp=443", "--filter-tcp=443", "--hostlist=" + list}, referenceArgs[s.ID]...)
		cmd := hideWindow(exec.Command(filepath.Join(os.Getenv("GLIDE_REFERENCE"), "winws.exe"), args...))
		cmd.Dir = os.Getenv("GLIDE_REFERENCE")
		if err := cmd.Start(); err != nil {
			t.Errorf("winws %s: %v", s.ID, err)
			return nil
		}
		time.Sleep(700 * time.Millisecond)
		return func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }
	}
	ours := func(s Strategy) func() {
		started := time.Now()
		p, err := launchSession(s)
		if err != nil {
			t.Errorf("glide %s: %v", s.ID, err)
			return nil
		}
		opened := time.Since(started)
		return func() {
			captureMu.Lock()
			if capture != nil {
				t.Logf("    opened in %dms, %+v", opened.Milliseconds(), capture.processor.Stats())
			} else {
				t.Errorf("glide %s: the capture ended by itself", s.ID)
			}
			captureMu.Unlock()
			p.stop()
			closeCapture()
		}
	}

	measure := func(name string, rounds int) int {
		ok, total := 0, 0
		var latency []int64
		failed := map[string]int{}
		for i := 0; i < rounds; i++ {
			targets := append(append([]string{}, healthTargets...), healthTargets...)
			for _, m := range probeTargets(context.Background(), targets, 3*time.Second, false) {
				total++
				if isProbeOK(m.Status) {
					ok++
					latency = append(latency, m.Latency)
				} else {
					failed[m.Target+"="+m.Status]++
				}
			}
		}
		sort.Slice(latency, func(i, j int) bool { return latency[i] < latency[j] })
		median := int64(0)
		if len(latency) > 0 {
			median = latency[len(latency)/2]
		}
		t.Logf("%-26s %3d/%-3d median %4dms %s", name, ok, total, median, fmt.Sprint(failed))
		return ok
	}

	measure("no bypass", 1)
	best, bestOK := strategyCatalog[0], -1
	for _, s := range strategyCatalog {
		// Ours goes first: it has to load the driver on its own.
		if stop := ours(s); stop != nil {
			if ok := measure("glide "+s.ID, 1); ok > bestOK {
				best, bestOK = s, ok
			}
			stop()
		}
		if stop := reference(s); stop != nil {
			measure("winws "+s.ID, 1)
			stop()
		}
	}
	for i := 0; i < 2; i++ {
		if stop := reference(best); stop != nil {
			measure("soak winws "+best.ID, 12)
			stop()
		}
		if stop := ours(best); stop != nil {
			measure("soak glide "+best.ID, 12)
			stop()
		}
	}
}
