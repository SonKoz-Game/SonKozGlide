package engine

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/SonKoz-Game/SonKozGlide/internal/desync"
	"github.com/SonKoz-Game/SonKozGlide/internal/divert"
)

const captureDrainWait = time.Second

// captureHandle is the driver as the engine sees it.
type captureHandle interface {
	Receive(packets [][]byte, metas []desync.Meta) ([][]byte, []desync.Meta, error)
	Send(out []desync.Out) error
	Shutdown() error
	Close()
}

var openCapture = func(driver string) (captureHandle, error) { return divert.Open(driver) }

// session is one strategy in use. The capture behind it stays open when
// another session replaces it, so switching costs nothing.
type session struct {
	strategy Strategy
	started  time.Time
	done     chan struct{}
	once     sync.Once
}

func newSession(s Strategy) *session {
	return &session{strategy: s, started: time.Now(), done: make(chan struct{})}
}

func (s *session) alive() bool {
	if s == nil {
		return false
	}
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

func (s *session) finish() { s.once.Do(func() { close(s.done) }) }

// stop ends the session; its traffic passes unchanged from then on.
func (s *session) stop() {
	captureMu.Lock()
	if capture != nil && capture.current == s {
		capture.current = nil
		capture.processor.SetStrategy(nil)
	}
	captureMu.Unlock()
	s.finish()
}

// packetCapture is the open driver and the processor fed by it.
type packetCapture struct {
	handle    captureHandle
	processor *desync.Processor
	current   *session
	drained   chan struct{}
}

var (
	captureMu    sync.Mutex
	capture      *packetCapture
	captureHosts desync.Hosts
	// captureMemory lasts as long as the app, across captures.
	captureMemory = desync.NewMemory()
)

func setCaptureHosts(domains []string) {
	captureMu.Lock()
	captureHosts = desync.NewHosts(domains)
	captureMu.Unlock()
}

func launchSession(s Strategy) (*session, error) {
	captureMu.Lock()
	defer captureMu.Unlock()

	if capture == nil {
		if len(captureHosts) == 0 {
			return nil, errors.New("site listesi yuklenemedi")
		}
		started := time.Now()
		handle, err := openCapture(filepath.Join(getTargetDir(), driverFile()))
		if err != nil {
			return nil, fmt.Errorf("ag surucusu acilamadi: %w", err)
		}
		c := &packetCapture{handle: handle, drained: make(chan struct{})}
		c.processor = desync.NewProcessor(captureHosts, captureMemory, func(out []desync.Out) { _ = handle.Send(out) })
		capture = c
		go c.run()
		appendEngineLog(fmt.Sprintf("capture opened in %dms", time.Since(started).Milliseconds()))
	}

	next := newSession(s)
	if previous := capture.current; previous != nil {
		previous.finish()
	}
	capture.current = next
	capture.processor.SetStrategy(&next.strategy)
	appendEngineLog("starting strategy=" + s.ID)
	return next, nil
}

func (c *packetCapture) run() {
	err := c.pump()
	c.processor.Close()
	close(c.drained)

	captureMu.Lock()
	failed := capture == c
	var orphan *session
	if failed {
		capture = nil
		orphan = c.current
	}
	captureMu.Unlock()
	if !failed {
		return
	}

	// Closing the driver lets traffic pass until the capture is open again.
	c.handle.Close()
	appendEngineLog(fmt.Sprintf("capture stopped unexpectedly: %v", err))
	if orphan != nil {
		orphan.finish()
	}
}

func (c *packetCapture) pump() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	var packets [][]byte
	var metas []desync.Meta
	for {
		packets, metas, err = c.handle.Receive(packets, metas)
		if err != nil {
			return err
		}
		c.processor.Handle(packets, metas)
	}
}

// closeCapture lets the driver go. Packets already captured are still sent.
func closeCapture() {
	captureMu.Lock()
	c := capture
	capture = nil
	captureMu.Unlock()
	if c == nil {
		return
	}

	stats := c.processor.Stats()
	_ = c.handle.Shutdown()
	select {
	case <-c.drained:
	case <-time.After(captureDrainWait):
	}
	c.handle.Close()
	if c.current != nil {
		c.current.finish()
	}
	appendEngineLog(fmt.Sprintf("capture closed: %d packets, %d tcp, %d quic, %d voice, %d timed out, %d sites learned, %d spared",
		stats.Packets, stats.TCP, stats.QUIC, stats.Voice, stats.TimedOut, stats.Learned, stats.Spared))
}
