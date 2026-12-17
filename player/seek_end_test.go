//go:build test_unit

package player

import (
	"fmt"
	"testing"
	"time"

	librespot "github.com/devgianlu/go-librespot"
	"github.com/devgianlu/go-librespot/output"
)

// startLikeOutput models the PulseAudio driver's Resume. Its Start asks the
// reader for data and then waits for the server's "started" message, which
// only follows written samples. A source at EOF yields none, so Resume never
// returns.
type startLikeOutput struct {
	recordingOutput
	stuck chan struct{}
}

func (o *startLikeOutput) Resume() error {
	o.record("Resume")
	n, _ := o.source.Read(make([]float32, 64))
	if n == 0 {
		<-o.stuck
	}
	return nil
}

// A seek at or past the end, alone or at the end of a burst, must leave the
// player answering commands and end the track.
func TestSeekPastEndKeepsPlayerResponsive(t *testing.T) {
	const durationMs = 20_000
	bursts := map[string][]int64{
		"single":            {durationMs + 50_000},
		"exactly the end":   {durationMs},
		"burst ending past": {1000, 5000, 5000, 8000, 3000, 4000, durationMs + 20_000},
	}
	for _, crossfade := range []int{0, 4410 * Channels} {
		for name, seeks := range bursts {
			t.Run(fmt.Sprintf("crossfade=%d/%s", crossfade, name), func(t *testing.T) {
				out := &startLikeOutput{stuck: make(chan struct{})}
				p := &Player{
					log:              &librespot.NullLogger{},
					cmd:              make(chan playerCmd),
					ev:               make(chan Event, 128),
					closed:           make(chan struct{}),
					crossfadeSamples: crossfade,
					outputTimeout:    50 * time.Millisecond,
					newOutput: func(r librespot.Float32Reader, _ float32, _ string) (output.Output, error) {
						out.source = r.(*SwitchingAudioSource)
						return out, nil
					},
				}
				go p.manageLoop()
				t.Cleanup(p.Close)
				t.Cleanup(func() { close(out.stuck) }) // runs first, frees a wedged loop

				src := rampSource(SampleRate*Channels*durationMs/1000, 0, 0)
				within(t, "SetPrimaryStream", func() {
					if err := p.SetPrimaryStream(src, false, false); err != nil {
						t.Error(err)
					}
				})

				for _, pos := range seeks {
					within(t, fmt.Sprint("SeekMs ", pos), func() { _ = p.SeekMs(pos) })
				}
				within(t, "PositionMs", func() { p.PositionMs() })
				within(t, "Pause", func() { _ = p.Pause() })

				deadline := time.After(time.Second)
				for {
					select {
					case ev := <-p.ev:
						if ev.Type == EventTypeNotPlaying {
							return
						}
					case <-deadline:
						t.Fatal("track did not end after seeking past its end")
					}
				}
			})
		}
	}
}
