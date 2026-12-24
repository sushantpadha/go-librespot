//go:build test_unit

package daemon

import (
	"fmt"
	"testing"

	librespot "github.com/devgianlu/go-librespot"
	connectpb "github.com/devgianlu/go-librespot/proto/spotify/connectstate"
	metadatapb "github.com/devgianlu/go-librespot/proto/spotify/metadata"
	"github.com/devgianlu/go-librespot/tracks"
	"github.com/stretchr/testify/require"
)

const stationUri = "spotify:station:playlist:37i9dQZF1DX8vwRmUsEIMT"

// songs are the tracks first to last, inclusive, by number.
func songs(first, last byte) []string {
	var uris []string
	for b := first; b <= last; b++ {
		uris = append(uris, trackUri(b))
	}
	return uris
}

func stationOf(uri string, pages ...[]string) *connectpb.Context {
	spotCtx := &connectpb.Context{Uri: uri}
	for _, page := range pages {
		var tracks []*connectpb.ContextTrack
		for _, uri := range page {
			tracks = append(tracks, &connectpb.ContextTrack{Uri: uri, Metadata: map[string]string{}})
		}
		spotCtx.Pages = append(spotCtx.Pages, &connectpb.ContextPage{Tracks: tracks})
	}
	return spotCtx
}

// startStation starts a station the way startAutoplay does, once the station
// has resolved, and lets the loader finish resolving it.
func startStation(t *testing.T, p *AppPlayer, spotCtx *connectpb.Context) {
	t.Helper()

	p.loadContextAs(spotCtx, func(*connectpb.ContextTrack) bool { return true }, false, false, true, func(err error) {
		require.NoError(t, err)
	})
	runQueuedJob(t, p)

	// The track it landed on is loaded next, which needs a network.
	require.Len(t, p.loader.queue, 1)
	require.Equal(t, "load "+p.state.player.Track.GetUri(), p.loader.queue[0].name)
	p.loader.queue = nil
}

// playing is what a station plays from where it stands: the current track and
// what is to come, as the connect state says it.
func playing(p *AppPlayer) []string {
	return append([]string{p.state.player.Track.GetUri()}, trackUris(p.state.player.NextTracks)...)
}

// play marks a station's songs as started, as loading each one would.
func play(p *AppPlayer, uris ...string) {
	for _, uri := range uris {
		p.state.autoplay.note([]string{uri})
	}
}

func newStationPlayer(t *testing.T) *AppPlayer {
	t.Helper()

	p := newTestAppPlayer(t)
	p.app.cfg = &Config{}
	return p
}

func TestFirstStationIsNotFiltered(t *testing.T) {
	p := newStationPlayer(t)

	startStation(t, p, stationOf(stationUri, songs(1, 5)))

	require.Equal(t, songs(1, 5), playing(p))
	require.True(t, p.state.autoplay.active)
}

func TestSecondStationLeavesOutWhatTheFirstPlayed(t *testing.T) {
	p := newStationPlayer(t)
	startStation(t, p, stationOf(stationUri, songs(1, 5)))
	play(p, songs(1, 5)...)

	startStation(t, p, stationOf(stationUri, songs(4, 9)))

	require.Equal(t, songs(6, 9), playing(p))
	require.Equal(t, songs(6, 9), append([]string{p.state.tracks.CurrentTrack().Uri}, trackUris(p.state.tracks.NextTracks(t.Context(), nil))...))
}

func TestThreeStationsInARowRememberAllOfThem(t *testing.T) {
	p := newStationPlayer(t)

	startStation(t, p, stationOf(stationUri, songs(1, 5)))
	play(p, songs(1, 5)...)

	startStation(t, p, stationOf(stationUri, songs(4, 9)))
	require.Equal(t, songs(6, 9), playing(p))
	play(p, songs(6, 9)...)

	// 2 is from the first station, 7 from the second.
	startStation(t, p, stationOf(stationUri, []string{trackUri(2), trackUri(7), trackUri(10), trackUri(11)}))
	require.Equal(t, songs(10, 11), playing(p))
}

func TestStationSongsThatWereOnlyListedAreNotRemembered(t *testing.T) {
	p := newStationPlayer(t)
	startStation(t, p, stationOf(stationUri, songs(1, 5)))
	play(p, songs(1, 2)...)

	startStation(t, p, stationOf(stationUri, songs(1, 5)))

	require.Equal(t, songs(3, 5), playing(p))
}

func TestStationOfSongsAllPlayedIsPlayedAnyway(t *testing.T) {
	p := newStationPlayer(t)
	startStation(t, p, stationOf(stationUri, songs(1, 5)))
	play(p, songs(1, 5)...)

	startStation(t, p, stationOf(stationUri, songs(1, 3), songs(4, 5)))

	require.Equal(t, songs(1, 5), playing(p))
}

func TestStationWithAnEmptyFirstPageStartsOnALaterOne(t *testing.T) {
	p := newStationPlayer(t)
	startStation(t, p, stationOf(stationUri, songs(1, 3)))
	play(p, songs(1, 3)...)

	startStation(t, p, stationOf(stationUri, songs(1, 3), songs(4, 6)))

	require.Equal(t, songs(4, 6), playing(p))
	require.Equal(t, &connectpb.ContextIndex{Page: 1}, p.state.player.Index, "an index in the context, not in the filtered list")
}

func TestStationRepeatOnALaterPageIsLeftOut(t *testing.T) {
	p := newStationPlayer(t)
	startStation(t, p, stationOf(stationUri, songs(1, 3)))
	play(p, songs(2, 3)...)

	startStation(t, p, stationOf(stationUri, songs(4, 6), []string{trackUri(2), trackUri(7)}, []string{trackUri(3), trackUri(8)}))

	require.Equal(t, []string{trackUri(4), trackUri(5), trackUri(6), trackUri(7), trackUri(8)}, playing(p))
}

func TestUserStartedContextEndsTheMemory(t *testing.T) {
	p := newStationPlayer(t)
	startStation(t, p, stationOf(stationUri, songs(1, 5)))
	play(p, songs(1, 5)...)

	p.loadContext(stationOf("spotify:playlist:37i9dQZF1DX8vwRmUsEIMT", songs(1, 5)), nil, false, false, func(error) {})
	require.True(t, p.state.autoplay.active, "until the context has resolved, the old one still plays")
	runQueuedJob(t, p)
	require.False(t, p.state.autoplay.active)
	require.Empty(t, p.state.autoplay.played())
	p.loader.queue = nil

	// What plays after it is a first station again.
	startStation(t, p, stationOf(stationUri, songs(1, 5)))
	require.Equal(t, songs(1, 5), playing(p))
}

func TestStationStartedByHandIsNotFiltered(t *testing.T) {
	p := newStationPlayer(t)
	startStation(t, p, stationOf(stationUri, songs(1, 5)))
	play(p, songs(1, 5)...)

	p.loadContext(stationOf("spotify:station:artist:abc", songs(3, 7)), nil, false, false, func(error) {})
	runQueuedJob(t, p)
	p.loader.queue = nil

	require.Equal(t, songs(3, 7), playing(p))
	require.False(t, p.state.autoplay.active, "playing a station is the user's choice, not autoplay")
}

func TestTransferEndsTheMemoryUnlessItContinuesPlayback(t *testing.T) {
	transfer := func() *connectpb.TransferState {
		return &connectpb.TransferState{
			CurrentSession: &connectpb.Session{Context: stationOf(stationUri, songs(1, 5))},
			Playback:       &connectpb.Playback{CurrentTrack: &connectpb.ContextTrack{Uri: trackUri(1)}},
			Queue:          &connectpb.Queue{},
			Options:        &connectpb.ContextPlayerOptions{},
		}
	}

	for name, continuation := range map[string]bool{"transfer": false, "continuation": true} {
		t.Run(name, func(t *testing.T) {
			p := newStationPlayer(t)
			p.state.autoplay.begin()
			play(p, songs(1, 5)...)

			p.transferContext(transfer(), "other", false, continuation)
			runQueuedJob(t, p)

			require.Equal(t, continuation, p.state.autoplay.active)
		})
	}
}

func TestStoppingPlaybackEndsTheMemory(t *testing.T) {
	p := newStationPlayer(t)
	p.state.autoplay.begin()
	play(p, songs(1, 5)...)

	p.state.reset()

	require.False(t, p.state.autoplay.active)
	require.Empty(t, p.state.autoplay.played())
}

// What the listing, a jump and the prefetch see is what plays, because they all
// read the one list the filter was applied to.
func TestQueueListingSkipToAndPrefetchAgreeWithTheFilteredStation(t *testing.T) {
	p := newStationPlayer(t)
	p.ctx = t.Context()
	p.queueMeta = &metaFetcher{log: p.app.log, cache: newTrackMetaCache(queueMetaCacheSize), fetch: echoMetadata}
	startStation(t, p, stationOf(stationUri, songs(1, 5)))
	play(p, trackUri(2), trackUri(4))

	startStation(t, p, stationOf(stationUri, songs(1, 6)))
	require.Equal(t, []string{trackUri(1), trackUri(3), trackUri(5), trackUri(6)}, playing(p))

	out, err := apiCall(t, p, ApiRequestTypeQueue, 20, nil)
	require.NoError(t, err)
	listed, _ := queueUris(out.(*ApiQueue))
	require.Equal(t, []string{trackUri(3), trackUri(5), trackUri(6)}, listed)

	// The listing's index is the one skip_to takes, and a song that was
	// filtered out is not there to jump to.
	_, err = apiCall(t, p, ApiRequestTypeSkipTo, ApiQueueItem{Index: 1, Uri: trackUri(4)}, nil)
	require.ErrorIs(t, err, tracks.ErrUpcomingChanged)
	_, err = apiCall(t, p, ApiRequestTypeSkipTo, ApiQueueItem{Index: 1, Uri: trackUri(5)}, func() { runQueuedJob(t, p) })
	require.NoError(t, err)
	require.Equal(t, trackUri(5), p.state.player.Track.GetUri())
	require.Equal(t, []string{trackUri(6)}, trackUris(p.state.player.NextTracks))
	require.Equal(t, []string{trackUri(1), trackUri(3)}, trackUris(p.state.player.PrevTracks))

	p.loader.queue = nil
	p.state.tracks.GoPrev()
	require.Equal(t, trackUri(3), p.state.tracks.CurrentTrack().Uri)

	p.prefetchNext()
	require.Len(t, p.loader.queue, 1)
	runQueuedJob(t, p)
	// The job that peeks hands the uri on as a prefetch of its own.
	require.Len(t, p.loader.queue, 1)
	require.Equal(t, "prefetch "+trackUri(5), p.loader.queue[0].name)
}

func TestRememberedSongsAreBoundedAndForgottenOldestFirst(t *testing.T) {
	var m autoplayMemory
	m.begin()

	for i := range maxAutoplayMemory + 5 {
		m.note([]string{fmt.Sprintf("spotify:track:%d", i)})
	}

	played := m.played()
	require.Len(t, played, maxAutoplayMemory)
	require.NotContains(t, played, "spotify:track:4")
	require.Contains(t, played, "spotify:track:5")
	require.Contains(t, played, fmt.Sprintf("spotify:track:%d", maxAutoplayMemory+4))
}

func TestMemoryKeepsASongPlayedTwiceUntilBothAreForgotten(t *testing.T) {
	var m autoplayMemory
	m.begin()
	m.note([]string{"a"})
	m.note([]string{"b"})
	m.note([]string{"a"})
	for i := range maxAutoplayMemory - 1 {
		m.note([]string{fmt.Sprintf("x%d", i)})
	}

	// The first "a" and "b" are gone, the second "a" is still remembered.
	require.NotContains(t, m.played(), "b")
	require.Contains(t, m.played(), "a")
}

func TestMemoryIsEmptyUntilAutoplayBegins(t *testing.T) {
	var m autoplayMemory
	m.note([]string{"a"})
	require.Empty(t, m.played())

	m.begin()
	m.note([]string{"a"})
	require.Contains(t, m.played(), "a")

	m.clear()
	m.note([]string{"b"})
	require.Empty(t, m.played())
}

func TestRecentSongsAreTheNewestOnesOldestFirst(t *testing.T) {
	var m autoplayMemory
	m.begin()
	for _, uri := range []string{"a", "b", "c", "d"} {
		m.note([]string{uri, uri + "-relinked"})
	}

	require.Equal(t, []string{"c", "d"}, m.recent(2))
	require.Equal(t, []string{"a", "b", "c", "d"}, m.recent(10))
}

func TestAutoplaySeedPrefersWhatAutoplayPlayed(t *testing.T) {
	list, err := tracks.NewTrackListFromContext(t.Context(), &librespot.NullLogger{}, nil, stationOf(stationUri, songs(1, 5)))
	require.NoError(t, err)
	for ok := list.GoStart(t.Context()); ok; ok = list.GoNext(t.Context()) {
	}

	require.Equal(t, append(songs(1, 5), "a"), autoplaySeed([]string{"a"}, list), "short of a seed, the list tops it up")

	var recent []string
	for i := range maxAutoplaySeedTracks {
		recent = append(recent, fmt.Sprintf("spotify:track:r%d", i))
	}
	require.Equal(t, recent, autoplaySeed(recent, list))
}

// A song is known by every uri at hand once it has loaded: the one asked for,
// the one it was relinked to and the alternatives its metadata names.
func TestSongUrisCoverRelinkingWithoutARequest(t *testing.T) {
	relinked, alt := gid(2), gid(3)
	media := librespot.NewMediaFromTrack(&metadatapb.Track{
		Gid:         relinked,
		Alternative: []*metadatapb.Track{{Gid: alt}},
	})

	require.Equal(t, []string{trackUri(1), trackUri(2), trackUri(3)}, songUris(trackUri(1), media))
	require.Equal(t, []string{trackUri(1)}, songUris(trackUri(1), nil))
}

func TestStartedTracksAreRememberedWithTheirRelinkedUris(t *testing.T) {
	p := newStationPlayer(t)
	startStation(t, p, stationOf(stationUri, songs(1, 5)))

	p.prodInfo = &ProductInfo{}
	stream := playingTrack(t, p, trackUri(1), "")
	stream.Media = librespot.NewMediaFromTrack(metaTrack(gid(9), "relinked"))
	p.commitLoad(stream, trackUri(1), false, 0, false)

	require.Contains(t, p.state.autoplay.played(), trackUri(1))
	require.Contains(t, p.state.autoplay.played(), trackUri(9))
	require.Equal(t, []string{trackUri(1)}, p.state.autoplay.recent(5))

	// A station naming it by the other uri leaves it out.
	startStation(t, p, stationOf(stationUri, []string{trackUri(9), trackUri(20)}))
	require.Equal(t, []string{trackUri(20)}, playing(p))
}

// A continuation transfer (a Jam participant adding a song) rebuilds the list
// with what the station was loaded with: neither without the exclusions, nor
// with the memory as it is now, which holds the station's own songs.
func TestContinuationKeepsTheExclusionsOfTheStation(t *testing.T) {
	p := newStationPlayer(t)
	startStation(t, p, stationOf(stationUri, songs(1, 5)))
	play(p, songs(1, 5)...)
	startStation(t, p, stationOf(stationUri, songs(4, 9)))
	play(p, songs(6, 7)...)

	p.transferContext(continuationOf(stationOf(stationUri, songs(4, 9)), 7), "other", false, true)
	runQueuedJob(t, p)

	require.Equal(t, []string{trackUri(6)}, trackUris(p.state.player.PrevTracks))
	require.Equal(t, songs(8, 9), trackUris(p.state.player.NextTracks))
	require.Equal(t, trackUri(7), p.state.player.Track.GetUri())
}

func TestContinuationOfAStationThatFellBackStaysUnfiltered(t *testing.T) {
	p := newStationPlayer(t)
	startStation(t, p, stationOf(stationUri, songs(1, 5)))
	play(p, songs(1, 5)...)
	startStation(t, p, stationOf(stationUri, songs(1, 5)))
	require.Equal(t, songs(1, 5), playing(p))

	p.transferContext(continuationOf(stationOf(stationUri, songs(1, 5)), 3), "other", false, true)
	runQueuedJob(t, p)

	require.Equal(t, songs(1, 2), trackUris(p.state.player.PrevTracks))
	require.Equal(t, songs(4, 5), trackUris(p.state.player.NextTracks))
}

func continuationOf(spotCtx *connectpb.Context, current byte) *connectpb.TransferState {
	return &connectpb.TransferState{
		CurrentSession: &connectpb.Session{Context: spotCtx},
		Playback:       &connectpb.Playback{CurrentTrack: &connectpb.ContextTrack{Uri: trackUri(current)}},
		Queue:          &connectpb.Queue{},
		Options:        &connectpb.ContextPlayerOptions{},
	}
}

func TestMemoryMovesARepeatedSongToTheNewestPosition(t *testing.T) {
	var m autoplayMemory
	m.begin()
	for _, uri := range []string{"a", "b", "c", "b", "b", "b"} {
		m.note([]string{uri})
	}

	require.Equal(t, []string{"a", "c", "b"}, m.recent(10))
	require.Len(t, m.songs, 3)
}

func TestRepeatingOneSongDoesNotPushOutTheHistory(t *testing.T) {
	var m autoplayMemory
	m.begin()
	for i := range maxAutoplayMemory {
		m.note([]string{fmt.Sprintf("spotify:track:%d", i)})
	}
	for range 50 {
		m.note([]string{"spotify:track:500", "spotify:track:500-relinked"})
	}

	played := m.played()
	require.Contains(t, played, "spotify:track:0")
	require.Contains(t, played, "spotify:track:500-relinked")
	require.Len(t, m.songs, maxAutoplayMemory)
	require.Equal(t, "spotify:track:500", m.recent(1)[0])
}

func BenchmarkNoteAtCapacity(b *testing.B) {
	var m autoplayMemory
	m.begin()
	for i := range maxAutoplayMemory {
		m.note([]string{fmt.Sprintf("spotify:track:%d", i)})
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.note([]string{fmt.Sprintf("spotify:track:%d", maxAutoplayMemory+i)})
	}
}

// A load that fails leaves the memory, and the station that plays on, as they
// were; so does one that a newer load has replaced.
func TestFailedLoadLeavesTheMemoryAlone(t *testing.T) {
	for name, load := range map[string]func(p *AppPlayer){
		"station": func(p *AppPlayer) {
			p.loadContextAs(stationOf("spotify:bogus:x"), func(*connectpb.ContextTrack) bool { return true }, false, false, true, func(error) {})
		},
		"user": func(p *AppPlayer) {
			p.loadContext(stationOf("spotify:bogus:x"), nil, false, false, func(error) {})
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newStationPlayer(t)
			startStation(t, p, stationOf(stationUri, songs(1, 5)))
			play(p, songs(1, 3)...)

			load(p)
			runQueuedJob(t, p)

			require.True(t, p.state.autoplay.active)
			require.Equal(t, map[string]struct{}{trackUri(1): {}, trackUri(2): {}, trackUri(3): {}}, p.state.autoplay.played())
		})
	}
}

func TestSupersededLoadLeavesTheMemoryAlone(t *testing.T) {
	p := newStationPlayer(t)
	startStation(t, p, stationOf(stationUri, songs(1, 5)))
	play(p, songs(1, 3)...)

	p.loadContext(stationOf("spotify:playlist:37i9dQZF1DX8vwRmUsEIMT", songs(1, 5)), nil, false, false, func(error) {})
	p.loadGen++
	runQueuedJob(t, p)

	require.True(t, p.state.autoplay.active)
	require.Len(t, p.state.autoplay.played(), 3)
}

func TestAutoplaySeedTopsUpAFilteredListFromTheMemory(t *testing.T) {
	list, err := tracks.NewTrackListFromContext(t.Context(), &librespot.NullLogger{}, nil, stationOf(stationUri, songs(5, 6)))
	require.NoError(t, err)
	for ok := list.GoStart(t.Context()); ok; ok = list.GoNext(t.Context()) {
	}

	recent := []string{trackUri(1), trackUri(5), trackUri(2)}
	require.Equal(t, []string{trackUri(6), trackUri(1), trackUri(5), trackUri(2)}, autoplaySeed(recent, list), "distinct, newest last")

	var many []string
	for i := range maxAutoplaySeedTracks - 1 {
		many = append(many, fmt.Sprintf("spotify:track:r%d", i))
	}
	seed := autoplaySeed(many, list)
	require.Len(t, seed, maxAutoplaySeedTracks)
	require.Equal(t, many, seed[1:], "the newest 50: the memory, then what the list adds")
}

// A station that fails to load does not start the memory under a context the
// user chose, which goes on playing.
func TestFailedStationDoesNotBeginTheMemory(t *testing.T) {
	p := newStationPlayer(t)

	p.loadContextAs(stationOf("spotify:bogus:x"), func(*connectpb.ContextTrack) bool { return true }, false, false, true, func(error) {})
	require.False(t, p.state.autoplay.active)
	runQueuedJob(t, p)

	require.False(t, p.state.autoplay.active)
}
