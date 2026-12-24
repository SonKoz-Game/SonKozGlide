//go:build linux

package glide

import (
	"bytes"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/SonKoz-Game/SonKozGlide/android/core/internal/relay"
	"golang.org/x/sys/unix"
)

const (
	defaultHopLimit  = 64
	pageProbeTimeout = time.Second

	// decoyLeaves is how long the network hardware gets to read the decoy
	// before the real data replaces it. The kernel retransmits a lone segment
	// after 200 ms at the earliest.
	decoyLeaves = 10 * time.Millisecond
)

func writeDesynced(remote net.Conn, first []byte, s strategy) error {
	pos := splitPoint(first, s)
	if s.Mode == modeFakeWhole {
		pos = len(first) - 1
	}
	if pos <= 0 || pos >= len(first) {
		pos = 1
		if len(first) < 2 {
			_, err := remote.Write(first)
			return err
		}
	}
	switch s.Mode {
	case modeSplit:
		return writeSplit(remote, first, pos)
	case modeFakeSplit, modeFakeWhole:
		return writeExpiring(remote, first, pos, s.TTL, relay.Decoy(pos))
	case modeDisorder:
		return writeExpiring(remote, first, pos, s.TTL, nil)
	default:
		_, err := remote.Write(first)
		return err
	}
}

func writeSplit(remote net.Conn, first []byte, pos int) error {
	if _, err := remote.Write(first[:pos]); err != nil {
		return err
	}
	_, err := remote.Write(first[pos:])
	return err
}

// writeExpiring sends the head so that it expires on the way, then the rest.
// With a decoy the filter reads that instead of the head; the kernel later
// retransmits the head itself.
func writeExpiring(remote net.Conn, first []byte, pos int, ttl int, decoy []byte) error {
	tcp, ok := remote.(*net.TCPConn)
	if !ok {
		return errors.New("tcp degil")
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		return err
	}
	isV6 := remoteIsV6(tcp)
	return relay.AfterDoomed(tcp, first, pos, func(head []byte) (int, error) {
		sent := 0
		var sendErr error
		if err := raw.Control(func(fd uintptr) {
			if sendErr = setHopLimit(int(fd), isV6, ttl); sendErr != nil {
				return
			}
			sent, sendErr = splicePage(int(fd), head, decoy)
			setHopLimit(int(fd), isV6, defaultHopLimit)
		}); err != nil {
			return 0, err
		}
		return sent, sendErr
	})
}

// splicePage queues data from a page of its own. The kernel reads that page
// again when it retransmits, so it must not be Go memory that gets reused;
// unmapping it leaves the kernel's reference intact. With a decoy of the same
// length, the page holds that while the first copy goes out and data after.
func splicePage(sock int, data []byte, decoy []byte) (int, error) {
	page, err := unix.Mmap(-1, 0, len(data), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED|unix.MAP_ANONYMOUS)
	if err != nil {
		return 0, err
	}
	defer unix.Munmap(page)
	copy(page, data)
	if decoy != nil {
		copy(page, decoy)
		defer func() {
			time.Sleep(decoyLeaves)
			copy(page, data)
		}()
	}

	fds := make([]int, 2)
	if err := unix.Pipe2(fds, unix.O_CLOEXEC); err != nil {
		return 0, err
	}
	defer unix.Close(fds[0])
	defer unix.Close(fds[1])

	iov := unix.Iovec{Base: &page[0]}
	iov.SetLen(len(page))
	queued, err := unix.Vmsplice(fds[1], []unix.Iovec{iov}, unix.SPLICE_F_GIFT)
	if err != nil {
		return 0, err
	}
	sent := 0
	for sent < queued {
		moved, err := unix.Splice(fds[0], nil, sock, nil, queued-sent, unix.SPLICE_F_MOVE)
		if err != nil {
			return sent, err
		}
		if moved <= 0 {
			break
		}
		sent += int(moved)
	}
	return sent, nil
}

// decoysWork checks on a local connection that the kernel keeps using the page
// it was given. One that copies it would deliver the decoy to the server and
// break every connection.
var decoysWork = sync.OnceValue(func() bool {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return false
	}
	defer listener.Close()
	client, err := net.DialTimeout("tcp4", listener.Addr().String(), pageProbeTimeout)
	if err != nil {
		return false
	}
	defer client.Close()
	server, err := listener.Accept()
	if err != nil {
		return false
	}
	defer server.Close()

	raw, err := client.(*net.TCPConn).SyscallConn()
	if err != nil {
		return false
	}
	want := bytes.Repeat([]byte{'r'}, 600)
	sent := 0
	if raw.Control(func(fd uintptr) {
		sent, err = splicePage(int(fd), want, bytes.Repeat([]byte{'d'}, len(want)))
	}) != nil || err != nil || sent != len(want) {
		return false
	}
	got := make([]byte, len(want))
	server.SetReadDeadline(time.Now().Add(pageProbeTimeout))
	for have := 0; have < len(got); {
		n, err := server.Read(got[have:])
		if err != nil {
			return false
		}
		have += n
	}
	return bytes.Equal(got, want)
})

func setHopLimit(fd int, isV6 bool, ttl int) error {
	if ttl <= 0 {
		ttl = defaultHopLimit
	}
	if isV6 {
		return unix.SetsockoptInt(fd, unix.IPPROTO_IPV6, unix.IPV6_UNICAST_HOPS, ttl)
	}
	return unix.SetsockoptInt(fd, unix.IPPROTO_IP, unix.IP_TTL, ttl)
}

func remoteIsV6(tcp *net.TCPConn) bool {
	ra, ok := tcp.RemoteAddr().(*net.TCPAddr)
	if !ok {
		return false
	}
	return ra.IP.To4() == nil
}
