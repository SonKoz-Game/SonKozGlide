package engine

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/SonKoz-Game/SonKozGlide/internal/desync"
)

type fakeCapture struct {
	fail   chan error
	once   sync.Once
	closed chan struct{}
}

func (f *fakeCapture) Receive([][]byte, []desync.Meta) ([][]byte, []desync.Meta, error) {
	return nil, nil, <-f.fail
}
func (f *fakeCapture) Send([]desync.Out) error { return nil }
func (f *fakeCapture) Shutdown() error         { f.fail <- errors.New("no more data"); return nil }
func (f *fakeCapture) Close()                  { f.once.Do(func() { close(f.closed) }) }

func installFakeCapture(t *testing.T) *[]*fakeCapture {
	t.Helper()
	useTempTargetDir(t)
	var opened []*fakeCapture
	old := openCapture
	openCapture = func(string) (captureHandle, error) {
		f := &fakeCapture{fail: make(chan error, 4), closed: make(chan struct{})}
		opened = append(opened, f)
		return f, nil
	}
	setCaptureHosts([]string{"discord.com"})
	t.Cleanup(func() {
		closeCapture()
		openCapture = old
		setCaptureHosts(nil)
	})
	return &opened
}

func waitClosed(t *testing.T, what string, ch chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s did not end", what)
	}
}

func TestSwitchingStrategiesKeepsTheCaptureOpen(t *testing.T) {
	opened := installFakeCapture(t)
	first, err := launchSession(strategyCatalog[0])
	if err != nil {
		t.Fatal(err)
	}
	first.stop()
	second, err := launchSession(strategyCatalog[1])
	if err != nil {
		t.Fatal(err)
	}
	if first.alive() || !second.alive() || len(*opened) != 1 {
		t.Fatalf("first=%v second=%v opened=%d", first.alive(), second.alive(), len(*opened))
	}

	first.stop()
	if captureMu.Lock(); capture.current != second {
		t.Error("stopping an old session must not stop the current one")
	}
	captureMu.Unlock()

	closeCapture()
	waitClosed(t, "capture", (*opened)[0].closed)
	if second.alive() {
		t.Fatal("the session must end with the capture")
	}
}

func TestALostDriverEndsTheSessionAndCanBeReopened(t *testing.T) {
	opened := installFakeCapture(t)
	s, err := launchSession(strategyCatalog[0])
	if err != nil {
		t.Fatal(err)
	}
	(*opened)[0].fail <- errors.New("device removed")
	waitClosed(t, "session", s.done)
	waitClosed(t, "handle", (*opened)[0].closed)

	if s, err = launchSession(strategyCatalog[0]); err != nil || !s.alive() || len(*opened) != 2 {
		t.Fatalf("reopen: %v, opened %d", err, len(*opened))
	}
}

func TestShutdownAfterALongHealthyRunIsNotHeldAgainstTheStrategy(t *testing.T) {
	useTempTargetDir(t)
	useAdaptiveStateFile(t)
	s := newSession(strategyCatalog[0])
	s.started = time.Now().Add(-43 * time.Hour)
	s.finish()

	mu.Lock()
	activeSession, connectionHealthy, autoRestart, isIntentionalStop = s, true, true, false
	generation := serviceGeneration
	mu.Unlock()
	go func() {
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		autoRestart, isIntentionalStop = false, true
		mu.Unlock()
	}()
	monitorService(s, generation)
	setPhase(PhaseIdle, "")

	if stats := readAdaptiveStateForTest().ProfileStats[s.strategy.ID]; stats.Failures != 0 {
		t.Fatalf("recorded as a failure: %+v", stats)
	}
}
