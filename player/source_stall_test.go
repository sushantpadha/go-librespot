//go:build test_unit

package player

import (
	"errors"

	"fmt"
	librespot "github.com/devgianlu/go-librespot"
	"os"
	"runtime/pprof"
	"sync"
	"testing"
	"time"
)

// stallSource blocks in Read while holding its own lock, as the vorbis decoder
// does while it waits for a chunk download. SetPositionMs needs that lock too.
type stallSource struct {
	fakeSource
	dec     sync.Mutex
	entered chan struct{}
	release chan struct{}
	seeks   []int64
}

func (s *stallSource) Read(p []float32) (int, error) {
	s.dec.Lock()
	defer s.dec.Unlock()
	select {
	case s.entered <- struct{}{}:
	default:
	}
	<-s.release
	return s.fakeSource.Read(p)
}

func (s *stallSource) SetPositionMs(pos int64) error {
	s.dec.Lock()
	defer s.dec.Unlock()
	s.seeks = append(s.seeks, pos)
	return s.fakeSource.SetPositionMs(pos)
}

func within(t *testing.T, name string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		if os.Getenv("STALL_DUMP") != "" {
			_ = pprof.Lookup("goroutine").WriteTo(os.Stderr, 1)
		}
		t.Fatalf("%s still blocked on a stalled read", name)
	}
}

// A source stalled in Read must not block the calls manageLoop makes. A seek
// issued during the stall applies once, after the read returns, and a later
// seek replaces an earlier one.
func TestStalledReadDoesNotBlockPositionCalls(t *testing.T) {
	for _, crossfade := range []int{0, 4410 * Channels} {
		t.Run(fmt.Sprint("crossfade=", crossfade), func(t *testing.T) {
			src := &stallSource{
				fakeSource: *rampSource(SampleRate*Channels*20, 0, 0),
				entered:    make(chan struct{}, 1),
				release:    make(chan struct{}),
			}
			s := NewSwitchingAudioSource(crossfade)
			s.SetPrimary(src)

			readDone := make(chan struct{})
			go func() {
				_, _ = s.Read(make([]float32, 64))
				close(readDone)
			}()
			<-src.entered

			within(t, "PositionMs", func() { s.PositionMs() })
			within(t, "SetPositionMs", func() {
				if err := s.SetPositionMs(3000); err != nil {
					t.Error(err)
				}
				if err := s.SetPositionMs(7000); err != nil {
					t.Error(err)
				}
			})
			var pos int64
			within(t, "PositionMs after seek", func() { pos = s.PositionMs() })
			if pos != 7000 {
				t.Fatalf("position during stall = %d, want the pending seek 7000", pos)
			}

			close(src.release)
			<-readDone
			// The next read applies the pending seek.
			if _, err := s.Read(make([]float32, 64)); err != nil {
				t.Fatal(err)
			}
			if len(src.seeks) != 1 || src.seeks[0] != 7000 {
				t.Fatalf("seeks applied = %v, want [7000]", src.seeks)
			}
		})
	}
}

// A source change issued during a stalled read returns ErrPlayerBusy within the
// bound, while position and seek keep answering. The abandoned change must not
// apply after the read returns.
func TestStalledReadBoundsSourceChange(t *testing.T) {
	src := &stallSource{
		fakeSource: *rampSource(SampleRate*Channels*20, 0, 0),
		entered:    make(chan struct{}, 1),
		release:    make(chan struct{}),
	}
	out := &recordingOutput{}
	p := newTestPlayer(t, out)
	p.setTimeout = 50 * time.Millisecond
	if err := p.SetPrimaryStream(src, false, false); err != nil {
		t.Fatal(err)
	}

	readDone := make(chan struct{})
	go func() {
		_, _ = out.source.Read(make([]float32, 64))
		close(readDone)
	}()
	<-src.entered

	next := rampSource(100, 0, 0)
	for name, f := range map[string]func() error{
		"SetPrimaryStream":   func() error { return p.SetPrimaryStream(next, false, false) },
		"SetSecondaryStream": func() error { return p.SetSecondaryStream(next) },
	} {
		var err error
		within(t, name, func() { err = f() })
		if !errors.Is(err, ErrPlayerBusy) {
			t.Fatalf("%s = %v, want ErrPlayerBusy", name, err)
		}
	}
	within(t, "PositionMs", func() { p.PositionMs() })
	// recordingOutput.Drop takes the source lock, so seek is checked on the source.
	within(t, "SetPositionMs", func() { _ = out.source.SetPositionMs(5000) })

	close(src.release)
	<-readDone
	// A following call proves manageLoop is not wedged and has seen the
	// abandoned changes.
	within(t, "PositionMs after release", func() { p.PositionMs() })
	out.source.mu.Lock()
	cur, sec := out.source.source[out.source.which], out.source.source[!out.source.which]
	out.source.mu.Unlock()
	if cur != librespot.AudioSource(src) || sec != nil {
		t.Fatalf("abandoned change applied: primary=%v secondary=%v", cur, sec)
	}
}
