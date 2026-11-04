package engine

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func TestNativeDoHNeedsAWindowsBuildWithTheDoHClient(t *testing.T) {
	cases := []struct {
		build  uint32
		policy uint64
		want   bool
	}{
		{19045, 0, false},
		{19045, 3, false},
		{20348, 0, true},
		{22000, 0, true},
		{26200, 2, true},
		{26200, dohPolicyProhibit, false},
	}
	for _, c := range cases {
		if got := nativeDoHAllowed(c.build, c.policy); got != c.want {
			t.Fatalf("build %d policy %d: got %v, want %v", c.build, c.policy, got, c.want)
		}
	}
}

func TestWindows11KeepsTheBuiltInDoHPath(t *testing.T) {
	stub := &dnsStub{ifaces: []netInterface{{Index: 6, Alias: "Ethernet"}}, verifyOK: true}
	installDNSStub(t, stub)

	applyEncryptedDNS()

	if stub.proxy != nil {
		t.Fatal("a Windows build with its own DoH client must not start the local proxy")
	}
	if len(stub.targets) != 1 || stub.targets[0] != publicDNSTargets() {
		t.Fatalf("the built-in path must point the adapter at the public resolvers, got %+v", stub.targets)
	}
	if len(stub.templates) != 1 || !stub.templates[0] {
		t.Fatalf("the DoH templates must be registered, got %v", stub.templates)
	}
	if state, detail := dnsStepResult(); state != stepDone || detail != "doh" {
		t.Fatalf("expected doh, got %s %s", state, detail)
	}

	RestoreDNS()
	if len(stub.templates) != 2 || stub.templates[1] {
		t.Fatalf("the templates must be removed on restore, got %v", stub.templates)
	}
}

func TestWindows10RoutesDNSThroughTheLocalProxy(t *testing.T) {
	stub := &dnsStub{ifaces: []netInterface{{Index: 6, Alias: "Ethernet"}}, verifyOK: true, win10: true}
	installDNSStub(t, stub)

	applyEncryptedDNS()

	if stub.proxy == nil {
		t.Fatal("Windows 10 has no DoH client, the local proxy must start")
	}
	if len(stub.targets) != 1 || stub.targets[0] != loopbackDNSTargets {
		t.Fatalf("the adapter must point at the local proxy, got %+v", stub.targets)
	}
	if len(stub.templates) != 0 {
		t.Fatalf("netsh DoH templates do nothing on Windows 10 and must be skipped, got %v", stub.templates)
	}
	report := GetTuningReport()
	if len(report.Findings) != 1 || report.Findings[0].Status != tuningStatusFixed {
		t.Fatalf("encrypted DNS through the proxy is active, got %+v", report.Findings)
	}
	if state, detail := dnsStepResult(); state != stepDone || detail != "doh" {
		t.Fatalf("expected doh, got %s %s", state, detail)
	}

	proxy := stub.proxy
	RestoreDNS()
	if stub.restored != 1 || proxy.closed != 1 {
		t.Fatalf("restore must put the old DNS back and stop the proxy, restored %d closed %d", stub.restored, proxy.closed)
	}
	if len(stub.templates) != 0 {
		t.Fatalf("restore must not touch netsh templates on Windows 10, got %v", stub.templates)
	}
	backup, _ := loadDNSBackup()
	if backup.Applied {
		t.Fatal("the backup must be marked restored")
	}
}

func TestWindows10FallsBackToPlainDNSWhenTheProxyCannotStart(t *testing.T) {
	stub := &dnsStub{ifaces: []netInterface{{Index: 6}}, verifyOK: true, win10: true, proxyErr: errors.New("port 53 in use")}
	installDNSStub(t, stub)

	applyEncryptedDNS()

	if len(stub.targets) != 1 || stub.targets[0] != publicDNSTargets() {
		t.Fatalf("a failed proxy must fall back to the public resolvers, got %+v", stub.targets)
	}
	report := GetTuningReport()
	if len(report.Findings) != 1 || report.Findings[0].Status != tuningStatusLimited {
		t.Fatalf("plain DNS must not be reported as encrypted, got %+v", report.Findings)
	}
	if state, detail := dnsStepResult(); state != stepDone || detail != "plain" {
		t.Fatalf("expected plain, got %s %s", state, detail)
	}
}

func TestProxyThatSeesNoQueriesIsNotReportedAsEncrypted(t *testing.T) {
	stub := &dnsStub{ifaces: []netInterface{{Index: 6}}, verifyOK: true, win10: true, proxyBypass: true}
	installDNSStub(t, stub)

	applyEncryptedDNS()

	report := GetTuningReport()
	if len(report.Findings) != 1 || report.Findings[0].Status != tuningStatusLimited {
		t.Fatalf("resolution that skips the proxy is not encrypted, got %+v", report.Findings)
	}
}

func TestProxyIsStoppedWhenVerificationFails(t *testing.T) {
	stub := &dnsStub{ifaces: []netInterface{{Index: 6}}, verifyOK: false, win10: true}
	installDNSStub(t, stub)

	applyEncryptedDNS()

	if stub.proxy == nil || stub.proxy.closed != 1 || stub.restored != 1 {
		t.Fatalf("a proxy that does not resolve must be rolled back, got %+v", stub)
	}
	if dnsMode != "" || dnsActiveProxy != nil {
		t.Fatalf("the mode must reset after rollback, got %q", dnsMode)
	}
}

func TestRestoreRepairsAdaptersLeftOnADeadProxy(t *testing.T) {
	stub := &dnsStub{ifaces: []netInterface{
		{Index: 6, GUID: "{a}", DNSServers: []string{"127.0.0.1", "::1"}},
		{Index: 7, GUID: "{b}", DNSServers: []string{"192.168.1.1"}},
	}}
	installDNSStub(t, stub)

	RestoreDNS()

	if len(stub.restoredWith) != 1 || len(stub.restoredWith[0]) != 1 {
		t.Fatalf("only the adapter stuck on the dead proxy must be reset, got %+v", stub.restoredWith)
	}
	fixed := stub.restoredWith[0][0]
	if fixed.Index != 6 || fixed.Mode != "dhcp" || fixed.Mode6 != "dhcp" {
		t.Fatalf("the stuck adapter must go back to automatic DNS, got %+v", fixed)
	}
}

func TestRestoreLeavesAnotherLocalResolverAlone(t *testing.T) {
	stub := &dnsStub{ifaces: []netInterface{{Index: 6, DNSServers: []string{"127.0.0.1"}}}, portBusy: true}
	installDNSStub(t, stub)

	RestoreDNS()

	if stub.restored != 0 {
		t.Fatal("a resolver the user runs on 127.0.0.1 must not be replaced")
	}
}

func TestBackupDoesNotKeepADeadProxyAsTheOriginal(t *testing.T) {
	stub := &dnsStub{}
	installDNSStub(t, stub)

	if !leftoverProxyDNS("127.0.0.1", "::1") || !leftoverProxyDNS("127.0.0.1", "") {
		t.Fatal("loopback DNS with nothing listening is a leftover of the proxy")
	}
	if leftoverProxyDNS("127.0.0.1,1.1.1.1", "") || leftoverProxyDNS("", "") || leftoverProxyDNS("127.0.0.1", "fd00::1") {
		t.Fatal("a user's own DNS list must be kept")
	}
	stub.portBusy = true
	if leftoverProxyDNS("127.0.0.1", "::1") {
		t.Fatal("a live resolver on 127.0.0.1 belongs to the user")
	}
}

func TestExchangeHedgedFailsOverToTheSecondResolver(t *testing.T) {
	dnsProxyPreferred.Store(0)
	t.Cleanup(func() { dnsProxyPreferred.Store(0) })

	post := func(ctx context.Context, endpoint string, query []byte) ([]byte, error) {
		if endpoint == "a" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return []byte("reply from b"), nil
	}
	start := time.Now()
	reply, err := exchangeHedged(context.Background(), []byte("q"), []string{"a", "b"}, post)
	if err != nil || string(reply) != "reply from b" {
		t.Fatalf("expected the second resolver to answer, got %q %v", reply, err)
	}
	if took := time.Since(start); took > dnsProxyHedgeDelay+time.Second {
		t.Fatalf("a hung resolver must not block the answer, took %v", took)
	}
	if dnsProxyPreferred.Load() != 1 {
		t.Fatal("the resolver that answered must be tried first next time")
	}

	var calls atomic.Int32
	failing := func(ctx context.Context, endpoint string, query []byte) ([]byte, error) {
		calls.Add(1)
		return nil, errors.New("down")
	}
	if _, err := exchangeHedged(context.Background(), []byte("q"), []string{"a", "b"}, failing); err == nil {
		t.Fatal("expected an error when every resolver fails")
	}
	if calls.Load() != 2 {
		t.Fatalf("a failure must move on to the next resolver at once, got %d calls", calls.Load())
	}
}

func TestPostDoHSendsWireFormat(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/dns-message" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/dns-message")
		_, _ = w.Write(dnsReplyFor(t, body, 1))
	}))
	defer server.Close()

	oldClient := dnsProxyClient
	dnsProxyClient = server.Client()
	t.Cleanup(func() { dnsProxyClient = oldClient })

	query := dnsQuery(t, 0x1234, "discord.com.", false)
	reply, err := postDoH(context.Background(), server.URL+"/dns-query", query)
	if err != nil {
		t.Fatal(err)
	}
	if answers := dnsAnswerCount(t, reply); answers != 1 {
		t.Fatalf("expected one answer, got %d", answers)
	}
}

func TestLocalProxyAnswersOverUDPAndTCP(t *testing.T) {
	var exchanges atomic.Int32
	exchange := func(ctx context.Context, query []byte) ([]byte, error) {
		exchanges.Add(1)
		reply := dnsReplyFor(t, query, 1)
		reply[0], reply[1] = 0, 0
		return reply, nil
	}
	address := freeLoopbackPort(t)
	proxy, err := startDNSProxy(address, "", exchange)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	reply := udpExchange(t, address, dnsQuery(t, 0xBEEF, "discord.com.", false))
	if binary.BigEndian.Uint16(reply) != 0xBEEF || dnsAnswerCount(t, reply) != 1 {
		t.Fatalf("UDP reply must carry the query ID and the answer")
	}

	reply = tcpExchange(t, address, dnsQuery(t, 0xCAFE, "roblox.com.", false))
	if binary.BigEndian.Uint16(reply) != 0xCAFE || dnsAnswerCount(t, reply) != 1 {
		t.Fatalf("TCP reply must carry the query ID and the answer")
	}
	if proxy.Served() != 2 || exchanges.Load() != 2 {
		t.Fatalf("expected two served queries, got %d", proxy.Served())
	}
}

func TestLocalProxyTruncatesOversizedUDPReplies(t *testing.T) {
	exchange := func(ctx context.Context, query []byte) ([]byte, error) {
		return dnsReplyFor(t, query, 60), nil
	}
	address := freeLoopbackPort(t)
	proxy, err := startDNSProxy(address, "", exchange)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	reply := udpExchange(t, address, dnsQuery(t, 1, "big.example.", false))
	header := dnsHeader(t, reply)
	if !header.Truncated || dnsAnswerCount(t, reply) != 0 || len(reply) > dnsUDPMinPayload {
		t.Fatalf("a reply over 512 bytes must be truncated so Windows retries over TCP, got %d bytes", len(reply))
	}

	reply = udpExchange(t, address, dnsQuery(t, 2, "big.example.", true))
	if dnsHeader(t, reply).Truncated || dnsAnswerCount(t, reply) != 60 {
		t.Fatal("a client that advertises a larger EDNS buffer must get the full reply")
	}

	reply = tcpExchange(t, address, dnsQuery(t, 3, "big.example.", false))
	if dnsHeader(t, reply).Truncated || dnsAnswerCount(t, reply) != 60 {
		t.Fatal("TCP must carry the full reply")
	}
}

func TestLocalProxyAnswersServerFailureWhenUpstreamIsDown(t *testing.T) {
	exchange := func(ctx context.Context, query []byte) ([]byte, error) {
		return nil, errors.New("offline")
	}
	address := freeLoopbackPort(t)
	proxy, err := startDNSProxy(address, "", exchange)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	reply := udpExchange(t, address, dnsQuery(t, 7, "discord.com.", false))
	header := dnsHeader(t, reply)
	if header.ID != 7 || header.RCode != dnsmessage.RCodeServerFailure {
		t.Fatalf("an unreachable upstream must answer SERVFAIL fast, got %+v", header)
	}
	if proxy.Served() != 0 {
		t.Fatal("a failure must not count as a served query")
	}
}

func TestLocalProxyRefusesABusyPort(t *testing.T) {
	address := freeLoopbackPort(t)
	busy, err := net.ListenPacket("udp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()

	if _, err := startDNSProxy(address, "", nil); err == nil {
		t.Fatal("a port that is already taken must be reported so the caller can fall back")
	}
}

func freeLoopbackPort(t *testing.T) string {
	t.Helper()
	for attempt := 0; attempt < 20; attempt++ {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		address := ln.Addr().String()
		ln.Close()
		if conn, err := net.ListenPacket("udp", address); err == nil {
			conn.Close()
			return address
		}
	}
	t.Fatal("no free loopback port")
	return ""
}

func dnsQuery(t *testing.T, id uint16, name string, edns bool) []byte {
	t.Helper()
	builder := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: id, RecursionDesired: true})
	builder.EnableCompression()
	_ = builder.StartQuestions()
	_ = builder.Question(dnsmessage.Question{Name: dnsmessage.MustNewName(name), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET})
	if edns {
		_ = builder.StartAdditionals()
		var opt dnsmessage.ResourceHeader
		if err := opt.SetEDNS0(4096, dnsmessage.RCodeSuccess, false); err != nil {
			t.Fatal(err)
		}
		_ = builder.OPTResource(opt, dnsmessage.OPTResource{})
	}
	msg, err := builder.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

func dnsReplyFor(t *testing.T, query []byte, answers int) []byte {
	t.Helper()
	var parser dnsmessage.Parser
	header, err := parser.Start(query)
	if err != nil {
		t.Fatal(err)
	}
	question, err := parser.Question()
	if err != nil {
		t.Fatal(err)
	}
	builder := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: header.ID, Response: true, RecursionDesired: true, RecursionAvailable: true})
	_ = builder.StartQuestions()
	_ = builder.Question(question)
	_ = builder.StartAnswers()
	for i := 0; i < answers; i++ {
		_ = builder.AResource(
			dnsmessage.ResourceHeader{Name: question.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 60},
			dnsmessage.AResource{A: [4]byte{162, 159, byte(i), 1}},
		)
	}
	msg, err := builder.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

func dnsHeader(t *testing.T, msg []byte) dnsmessage.Header {
	t.Helper()
	var parser dnsmessage.Parser
	header, err := parser.Start(msg)
	if err != nil {
		t.Fatal(err)
	}
	return header
}

func dnsAnswerCount(t *testing.T, msg []byte) int {
	t.Helper()
	var parser dnsmessage.Parser
	if _, err := parser.Start(msg); err != nil {
		t.Fatal(err)
	}
	if err := parser.SkipAllQuestions(); err != nil {
		t.Fatal(err)
	}
	answers, err := parser.AllAnswers()
	if err != nil {
		t.Fatal(err)
	}
	return len(answers)
}

func udpExchange(t *testing.T, address string, query []byte) []byte {
	t.Helper()
	conn, err := net.Dial("udp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write(query); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, dnsMessageMax)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	return buf[:n]
}

func tcpExchange(t *testing.T, address string, query []byte) []byte {
	t.Helper()
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	out := make([]byte, 2+len(query))
	binary.BigEndian.PutUint16(out, uint16(len(query)))
	copy(out[2:], query)
	if _, err := conn.Write(out); err != nil {
		t.Fatal(err)
	}
	var size [2]byte
	if _, err := io.ReadFull(conn, size[:]); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, binary.BigEndian.Uint16(size[:]))
	if _, err := io.ReadFull(conn, reply); err != nil {
		t.Fatal(err)
	}
	return reply
}
