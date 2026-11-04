package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	dnsProxyQueryTimeout = 4 * time.Second
	dnsProxyHedgeDelay   = 300 * time.Millisecond
	dnsProxyMaxInflight  = 256
	dnsProxyTCPIdle      = 10 * time.Second
	dnsMessageMax        = 65535
	dnsUDPMinPayload     = 512
	nativeDoHMinBuild    = 20348
	dohPolicyProhibit    = 1
)

var (
	dnsProxyListenV4 = "127.0.0.1:53"
	dnsProxyListenV6 = "[::1]:53"

	dnsProxyUpstreams = []string{
		"https://1.1.1.1/dns-query",
		"https://8.8.8.8/dns-query",
	}

	dnsProxyClient = &http.Client{
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         (&net.Dialer{Timeout: dohDialTimeout, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout: dohDialTimeout,
			ForceAttemptHTTP2:   true,
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     90 * time.Second,
			HTTP2: &http.HTTP2Config{
				SendPingTimeout: 15 * time.Second,
				PingTimeout:     3 * time.Second,
			},
		},
	}

	dnsProxyPreferred atomic.Int32
)

type localDNSProxy interface {
	Close()
	Served() uint64
}

type dnsProxy struct {
	exchange func(context.Context, []byte) ([]byte, error)
	udp      []net.PacketConn
	tcp      []net.Listener
	inflight chan struct{}
	served   atomic.Uint64
	closed   atomic.Bool
	wg       sync.WaitGroup
}

func nativeDoHSupported() bool {
	build := windows.RtlGetVersion().BuildNumber
	if build < nativeDoHMinBuild {
		return false
	}
	return nativeDoHAllowed(build, dohPolicy())
}

func nativeDoHAllowed(build uint32, policy uint64) bool {
	return build >= nativeDoHMinBuild && policy != dohPolicyProhibit
}

func dohPolicy() uint64 {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Policies\Microsoft\Windows NT\DNSClient`, registry.QUERY_VALUE)
	if err != nil {
		return 0
	}
	defer key.Close()
	value, _, err := key.GetIntegerValue("DoHPolicy")
	if err != nil {
		return 0
	}
	return value
}

func startLocalDNSProxy() (localDNSProxy, error) {
	return startDNSProxy(dnsProxyListenV4, dnsProxyListenV6, exchangeDoH)
}

func dnsLoopbackPortFree() bool {
	conn, err := net.ListenPacket("udp4", dnsProxyListenV4)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

func startDNSProxy(primary string, secondary string, exchange func(context.Context, []byte) ([]byte, error)) (*dnsProxy, error) {
	p := &dnsProxy{exchange: exchange, inflight: make(chan struct{}, dnsProxyMaxInflight)}
	if err := p.listen(primary); err != nil {
		p.Close()
		return nil, err
	}
	if secondary != "" {
		if err := p.listen(secondary); err != nil {
			appendEngineLog("dns: local proxy has no IPv6 listener: " + err.Error())
		}
	}
	for _, conn := range p.udp {
		p.wg.Add(1)
		go p.serveUDP(conn)
	}
	for _, ln := range p.tcp {
		p.wg.Add(1)
		go p.serveTCP(ln)
	}
	return p, nil
}

func (p *dnsProxy) listen(address string) error {
	conn, err := net.ListenPacket("udp", address)
	if err != nil {
		return fmt.Errorf("udp %s: %w", address, err)
	}
	ln, err := net.Listen("tcp", address)
	if err != nil {
		conn.Close()
		return fmt.Errorf("tcp %s: %w", address, err)
	}
	p.udp = append(p.udp, conn)
	p.tcp = append(p.tcp, ln)
	return nil
}

func (p *dnsProxy) Close() {
	if p.closed.Swap(true) {
		return
	}
	for _, conn := range p.udp {
		conn.Close()
	}
	for _, ln := range p.tcp {
		ln.Close()
	}
	p.wg.Wait()
}

func (p *dnsProxy) Served() uint64 {
	return p.served.Load()
}

func (p *dnsProxy) serveUDP(conn net.PacketConn) {
	defer p.wg.Done()
	buf := make([]byte, dnsMessageMax)
	for {
		n, addr, err := conn.ReadFrom(buf)
		if err != nil {
			if p.closed.Load() || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		if n < 12 {
			continue
		}
		select {
		case p.inflight <- struct{}{}:
		default:
			continue
		}
		query := append([]byte(nil), buf[:n]...)
		go func() {
			defer func() { <-p.inflight }()
			reply := fitUDPReply(query, p.answer(query))
			if reply != nil {
				_, _ = conn.WriteTo(reply, addr)
			}
		}()
	}
}

func (p *dnsProxy) serveTCP(ln net.Listener) {
	defer p.wg.Done()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if p.closed.Load() || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		go p.handleTCP(conn)
	}
}

func (p *dnsProxy) handleTCP(conn net.Conn) {
	defer conn.Close()
	for !p.closed.Load() {
		_ = conn.SetDeadline(time.Now().Add(dnsProxyTCPIdle))
		var size [2]byte
		if _, err := io.ReadFull(conn, size[:]); err != nil {
			return
		}
		query := make([]byte, binary.BigEndian.Uint16(size[:]))
		if len(query) < 12 {
			return
		}
		if _, err := io.ReadFull(conn, query); err != nil {
			return
		}
		reply := p.answer(query)
		if reply == nil || len(reply) > dnsMessageMax {
			return
		}
		out := make([]byte, 2+len(reply))
		binary.BigEndian.PutUint16(out, uint16(len(reply)))
		copy(out[2:], reply)
		if _, err := conn.Write(out); err != nil {
			return
		}
	}
}

func (p *dnsProxy) answer(query []byte) []byte {
	ctx, cancel := context.WithTimeout(context.Background(), dnsProxyQueryTimeout)
	defer cancel()

	reply, err := p.exchange(ctx, query)
	if err != nil || len(reply) < 12 {
		return serverFailure(query)
	}
	reply[0], reply[1] = query[0], query[1]
	p.served.Add(1)
	return reply
}

func exchangeDoH(ctx context.Context, query []byte) ([]byte, error) {
	return exchangeHedged(ctx, query, dnsProxyUpstreams, postDoH)
}

type dohReply struct {
	index int
	reply []byte
	err   error
}

func exchangeHedged(ctx context.Context, query []byte, upstreams []string, post func(context.Context, string, []byte) ([]byte, error)) ([]byte, error) {
	if len(upstreams) == 0 {
		return nil, errors.New("no DoH upstream")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	first := int(dnsProxyPreferred.Load()) % len(upstreams)
	results := make(chan dohReply, len(upstreams))
	launched, pending := 0, 0
	launch := func() {
		index := (first + launched) % len(upstreams)
		launched++
		pending++
		go func() {
			reply, err := post(ctx, upstreams[index], query)
			results <- dohReply{index: index, reply: reply, err: err}
		}()
	}

	launch()
	hedge := time.NewTimer(dnsProxyHedgeDelay)
	defer hedge.Stop()

	var lastErr error
	for pending > 0 {
		select {
		case result := <-results:
			pending--
			if result.err == nil {
				dnsProxyPreferred.Store(int32(result.index))
				return result.reply, nil
			}
			lastErr = result.err
			if launched < len(upstreams) {
				launch()
			}
		case <-hedge.C:
			if launched < len(upstreams) {
				launch()
				hedge.Reset(dnsProxyHedgeDelay)
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return nil, lastErr
}

func postDoH(ctx context.Context, endpoint string, query []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(query))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/dns-message")
	req.Header.Set("Accept", "application/dns-message")

	resp, err := dnsProxyClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: http %d", endpoint, resp.StatusCode)
	}
	reply, err := io.ReadAll(io.LimitReader(resp.Body, dnsMessageMax+1))
	if err != nil {
		return nil, err
	}
	if len(reply) < 12 || len(reply) > dnsMessageMax {
		return nil, fmt.Errorf("%s: bad reply size %d", endpoint, len(reply))
	}
	return reply, nil
}

func serverFailure(query []byte) []byte {
	var parser dnsmessage.Parser
	header, err := parser.Start(query)
	if err != nil {
		return nil
	}
	questions, err := parser.AllQuestions()
	if err != nil {
		questions = nil
	}
	return replyWithoutRecords(dnsmessage.Header{
		ID:                 header.ID,
		Response:           true,
		OpCode:             header.OpCode,
		RecursionDesired:   header.RecursionDesired,
		RecursionAvailable: true,
		RCode:              dnsmessage.RCodeServerFailure,
	}, questions)
}

func fitUDPReply(query []byte, reply []byte) []byte {
	if reply == nil || len(reply) <= udpPayloadLimit(query) {
		return reply
	}
	var parser dnsmessage.Parser
	header, err := parser.Start(reply)
	if err != nil {
		return nil
	}
	questions, err := parser.AllQuestions()
	if err != nil {
		questions = nil
	}
	header.Truncated = true
	return replyWithoutRecords(header, questions)
}

func udpPayloadLimit(query []byte) int {
	var parser dnsmessage.Parser
	if _, err := parser.Start(query); err != nil {
		return dnsUDPMinPayload
	}
	if parser.SkipAllQuestions() != nil || parser.SkipAllAnswers() != nil || parser.SkipAllAuthorities() != nil {
		return dnsUDPMinPayload
	}
	for {
		header, err := parser.AdditionalHeader()
		if err != nil {
			return dnsUDPMinPayload
		}
		if header.Type == dnsmessage.TypeOPT {
			if size := int(header.Class); size > dnsUDPMinPayload {
				return size
			}
			return dnsUDPMinPayload
		}
		if parser.SkipAdditional() != nil {
			return dnsUDPMinPayload
		}
	}
}

func replyWithoutRecords(header dnsmessage.Header, questions []dnsmessage.Question) []byte {
	builder := dnsmessage.NewBuilder(make([]byte, 0, 512), header)
	if err := builder.StartQuestions(); err != nil {
		return nil
	}
	for _, question := range questions {
		if err := builder.Question(question); err != nil {
			return nil
		}
	}
	out, err := builder.Finish()
	if err != nil {
		return nil
	}
	return out
}
