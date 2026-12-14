//go:build linux

package glide

import (
	"errors"
	"net"

	"github.com/SonKoz-Game/SonKozGlide/android/core/internal/relay"
	"golang.org/x/sys/unix"
)

const defaultHopLimit = 64

func writeDesynced(remote net.Conn, first []byte, s strategy) error {
	pos := splitPoint(first, s)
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
	case modeFakeTTL, modeFakeSplit:
		return writeExpiring(remote, first, pos, s)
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

func writeExpiring(remote net.Conn, first []byte, pos int, s strategy) error {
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
			if sendErr = setHopLimit(int(fd), isV6, s.TTL); sendErr != nil {
				return
			}
			sent, sendErr = splicePage(int(fd), head)
			setHopLimit(int(fd), isV6, defaultHopLimit)
		}); err != nil {
			return 0, err
		}
		return sent, sendErr
	})
}

// splicePage queues data from a page of its own. The kernel reads that page
// again when it retransmits, so it must not be Go memory that gets reused;
// unmapping it leaves the kernel's reference intact.
func splicePage(sock int, data []byte) (int, error) {
	page, err := unix.Mmap(-1, 0, len(data), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANONYMOUS)
	if err != nil {
		return 0, err
	}
	defer unix.Munmap(page)
	copy(page, data)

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
