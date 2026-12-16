//go:build test_unit

package daemon

import (
	"context"
	"errors"
	"testing"

	librespot "github.com/devgianlu/go-librespot"
	connectpb "github.com/devgianlu/go-librespot/proto/spotify/connectstate"
	extmetadatapb "github.com/devgianlu/go-librespot/proto/spotify/extendedmetadata"
	"github.com/devgianlu/go-librespot/tracks"
	"github.com/stretchr/testify/require"
)

// apiCall runs a request through the handler and waits for its answer,
// whether given at once or deferred.
func apiCall(t *testing.T, p *AppPlayer, typ ApiRequestType, data any, settle func()) (any, error) {
	t.Helper()

	req, wait := NewApiRequest(typ, data)
	out, err := p.handleApiRequest(req)
	if !errors.Is(err, errReplyDeferred) {
		return out, err
	}

	if settle != nil {
		settle()
	}
	return wait(t.Context())
}

func queued(uri string) *connectpb.ProvidedTrack {
	return &connectpb.ProvidedTrack{Uri: uri, Provider: "queue"}
}

func fromContext(uri string) *connectpb.ProvidedTrack {
	return &connectpb.ProvidedTrack{Uri: uri, Provider: "context"}
}

func queueUris(q *ApiQueue) (uris []string, providers []QueueTrackProvider) {
	for _, t := range q.Tracks {
		uris = append(uris, t.Uri)
		providers = append(providers, t.Provider)
	}
	return uris, providers
}

func TestQueueListsQueuedThenLimitedContext(t *testing.T) {
	p := newMetaTestPlayer(t, echoMetadata, nil)
	p.state.player.NextTracks = []*connectpb.ProvidedTrack{
		queued(trackUri(0x01)), queued(trackUri(0x02)),
		fromContext(trackUri(0x03)), fromContext(trackUri(0x04)), fromContext(trackUri(0x05)),
	}

	out, err := apiCall(t, p, ApiRequestTypeQueue, 2, nil)
	require.NoError(t, err)

	uris, providers := queueUris(out.(*ApiQueue))
	require.Equal(t, []string{trackUri(0x01), trackUri(0x02), trackUri(0x03), trackUri(0x04)}, uris)
	require.Equal(t, []QueueTrackProvider{
		QueueTrackProviderQueue, QueueTrackProviderQueue, QueueTrackProviderContext, QueueTrackProviderContext,
	}, providers)

	// Missing names were fetched before answering.
	for _, track := range out.(*ApiQueue).Tracks {
		require.Equal(t, track.Uri, track.Name)
		require.Equal(t, []string{"Artist"}, track.Artists)
	}

	// The queue is listed whole even when no context track is asked for.
	out, err = apiCall(t, p, ApiRequestTypeQueue, 0, nil)
	require.NoError(t, err)
	uris, _ = queueUris(out.(*ApiQueue))
	require.Equal(t, []string{trackUri(0x01), trackUri(0x02)}, uris)
}

func TestQueueListsUnnamedTracksWhenMetadataFails(t *testing.T) {
	failing := func(context.Context, *extmetadatapb.BatchedEntityRequest) (*extmetadatapb.BatchedExtensionResponse, error) {
		return nil, errors.New("offline")
	}
	p := newMetaTestPlayer(t, failing, nil)
	p.app.metaCache.put(trackUri(0x02), librespot.NewMediaFromTrack(metaTrack(gid(0x02), "cached")))
	p.state.player.NextTracks = []*connectpb.ProvidedTrack{queued(trackUri(0x01)), fromContext(trackUri(0x02))}

	out, err := apiCall(t, p, ApiRequestTypeQueue, 20, nil)
	require.NoError(t, err)

	q := out.(*ApiQueue)
	require.Len(t, q.Tracks, 2)
	require.Equal(t, ApiQueueTrack{Uri: trackUri(0x01), Artists: []string{}, Provider: QueueTrackProviderQueue}, q.Tracks[0])
	require.Equal(t, "cached", q.Tracks[1].Name)
}

// metadata.enabled is off by default, and lazyspotify leaves it off: the
// listing must still name its tracks, from a cache of its own.
func TestQueueNamesTracksWithMetadataDisabled(t *testing.T) {
	p := newTestAppPlayer(t)
	p.ctx = t.Context()
	require.Nil(t, p.app.metaCache)
	require.Nil(t, p.meta)
	p.queueMeta = &metaFetcher{log: p.app.log, cache: newTrackMetaCache(queueMetaCacheSize), fetch: echoMetadata}
	p.state.player.NextTracks = []*connectpb.ProvidedTrack{queued(trackUri(0x01)), fromContext(trackUri(0x02))}

	out, err := apiCall(t, p, ApiRequestTypeQueue, 20, nil)
	require.NoError(t, err)

	require.Len(t, out.(*ApiQueue).Tracks, 2)
	for _, track := range out.(*ApiQueue).Tracks {
		require.Equal(t, track.Uri, track.Name)
		require.Equal(t, []string{"Artist"}, track.Artists)
	}
}

func TestQueueIsEmptyWithoutContext(t *testing.T) {
	p := newTestAppPlayer(t)

	out, err := apiCall(t, p, ApiRequestTypeQueue, 20, nil)
	require.NoError(t, err)
	require.NotNil(t, out.(*ApiQueue).Tracks, "an empty list, not null")
	require.Empty(t, out.(*ApiQueue).Tracks)
}

var (
	ctxTrack0 = trackUri(0xc0)
	ctxTrack1 = trackUri(0xc1)
	ctxTrack2 = trackUri(0xc2)
	queuedA   = trackUri(0xaa)
	queuedB   = trackUri(0xbb)
)

// queuePlayer plays the first of three context tracks with two tracks queued
// behind it, so /player/queue lists A, B, 1, 2.
func queuePlayer(t *testing.T) *AppPlayer {
	t.Helper()

	p := queuePlayerWith(t, queuedA, queuedB)
	require.Equal(t, []string{queuedA, queuedB, ctxTrack1, ctxTrack2}, trackUris(p.state.player.NextTracks))
	return p
}

// queuePlayerWith plays the first of three context tracks with uris added
// through /player/add_to_queue.
func queuePlayerWith(t *testing.T, uris ...string) *AppPlayer {
	t.Helper()

	p := newTestAppPlayer(t)
	p.app.cfg = &Config{}
	list, err := tracks.NewTrackListFromContext(t.Context(), &librespot.NullLogger{}, nil, &connectpb.Context{
		Uri: "spotify:playlist:37i9dQZF1DX8vwRmUsEIMT",
		Pages: []*connectpb.ContextPage{{Tracks: []*connectpb.ContextTrack{
			{Uri: ctxTrack0, Uid: "u0"}, {Uri: ctxTrack1, Uid: "u1"}, {Uri: ctxTrack2, Uid: "u2"},
		}}},
	})
	require.NoError(t, err)
	require.True(t, list.GoStart(t.Context()))
	p.state.tracks = list

	for _, uri := range uris {
		_, err := apiCall(t, p, ApiRequestTypeAddToQueue, uri, nil)
		require.NoError(t, err)
		runQueuedJob(t, p)
	}

	return p
}

// The live report behind this: a playlist playing, a track further down it and
// another one queued. The first queued one played next, and since it is also
// in the playlist that looked like the context advancing and the queue being
// ignored; the listing then showed one queued entry and the context from the
// old position. That is all correct: the queued copy plays, and the context
// carries on from where it was once the queue runs out.
func TestQueuedContextTrackPlaysFromTheQueue(t *testing.T) {
	p := queuePlayerWith(t, ctxTrack2, queuedB)
	require.Equal(t, []string{ctxTrack2, queuedB, ctxTrack1, ctxTrack2}, trackUris(p.state.player.NextTracks))

	// The prefetch picks the first queued track.
	p.prefetchNext()
	runQueuedJob(t, p)
	require.Len(t, p.loader.queue, 1)
	require.Equal(t, "prefetch "+ctxTrack2, p.loader.queue[0].name)
	p.loader.queue = nil

	// The track ends, and the queued copy is what plays.
	p.advanceNext(false, false, 0, func(bool, error) {})
	runQueuedJob(t, p)
	requireLoading(t, p, ctxTrack2)
	require.Equal(t, &connectpb.ContextIndex{}, p.state.player.Index, "playing from the queue, not the context")

	out, err := apiCall(t, p, ApiRequestTypeQueue, 20, nil)
	require.NoError(t, err)
	uris, providers := queueUris(out.(*ApiQueue))
	require.Equal(t, []string{queuedB, ctxTrack1, ctxTrack2}, uris)
	require.Equal(t, []QueueTrackProvider{QueueTrackProviderQueue, QueueTrackProviderContext, QueueTrackProviderContext}, providers)

	// Then the other queued track, then the context from where it was.
	p.loader.queue = nil
	p.advanceNext(false, false, 0, func(bool, error) {})
	runQueuedJob(t, p)
	requireLoading(t, p, queuedB)

	p.loader.queue = nil
	p.advanceNext(false, false, 0, func(bool, error) {})
	runQueuedJob(t, p)
	requireLoading(t, p, ctxTrack1)
}

func TestQueueRemove(t *testing.T) {
	p := queuePlayer(t)

	_, err := apiCall(t, p, ApiRequestTypeQueueRemove, ApiQueueItem{Index: 1, Uri: queuedB}, func() { runQueuedJob(t, p) })
	require.NoError(t, err)
	require.Equal(t, []string{queuedA, ctxTrack1, ctxTrack2}, trackUris(p.state.player.NextTracks))
	require.Equal(t, ctxTrack0, p.state.tracks.CurrentTrack().Uri)
}

func TestQueueRemoveRefusesBadEntries(t *testing.T) {
	p := queuePlayer(t)

	for name, tt := range map[string]struct {
		item ApiQueueItem
		want error
	}{
		"context track": {ApiQueueItem{Index: 2, Uri: ctxTrack1}, tracks.ErrNoUpcoming},
		"out of range":  {ApiQueueItem{Index: 4, Uri: queuedA}, tracks.ErrNoUpcoming},
		"uri mismatch":  {ApiQueueItem{Index: 0, Uri: queuedB}, tracks.ErrUpcomingChanged},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := apiCall(t, p, ApiRequestTypeQueueRemove, tt.item, nil)
			require.ErrorIs(t, err, tt.want)
			require.Empty(t, p.loader.queue, "refused before any work is queued")
		})
	}

	require.Equal(t, []string{queuedA, queuedB, ctxTrack1, ctxTrack2}, trackUris(p.state.player.NextTracks))
}

// The list is checked again when the job runs: it may have moved since the
// published state was read.
func TestQueueRemoveRecheckedOnTheList(t *testing.T) {
	p := queuePlayer(t)

	req, wait := NewApiRequest(ApiRequestTypeQueueRemove, ApiQueueItem{Index: 0, Uri: queuedA})
	_, err := p.handleApiRequest(req)
	require.ErrorIs(t, err, errReplyDeferred)

	// Something else consumed A before the removal ran.
	require.True(t, p.state.tracks.GoNext(t.Context()))
	runQueuedJob(t, p)

	_, err = wait(t.Context())
	require.ErrorIs(t, err, tracks.ErrUpcomingChanged)
}

func TestSkipToRefusesBadEntries(t *testing.T) {
	p := queuePlayer(t)
	gen := p.loadGen

	for name, tt := range map[string]struct {
		item ApiQueueItem
		want error
	}{
		"out of range": {ApiQueueItem{Index: 4, Uri: ctxTrack2}, tracks.ErrNoUpcoming},
		"uri mismatch": {ApiQueueItem{Index: 2, Uri: ctxTrack2}, tracks.ErrUpcomingChanged},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := apiCall(t, p, ApiRequestTypeSkipTo, tt.item, nil)
			require.ErrorIs(t, err, tt.want)
			require.Empty(t, p.loader.queue)
		})
	}

	require.Equal(t, gen, p.loadGen, "a refused jump supersedes nothing in flight")
}

func TestSkipToWithoutContext(t *testing.T) {
	p := newTestAppPlayer(t)

	_, err := apiCall(t, p, ApiRequestTypeSkipTo, ApiQueueItem{Index: 0, Uri: queuedA}, nil)
	require.ErrorIs(t, err, tracks.ErrNoUpcoming)
}

// takeJob removes the only queued job, for a test that runs it at a moment of
// its choosing.
func takeJob(t *testing.T, p *AppPlayer) loaderJob {
	t.Helper()

	require.Len(t, p.loader.queue, 1)
	job := p.loader.queue[0]
	p.loader.queue = nil
	return job
}

// requireLoading checks that the published current track is uri, and that a
// load of it is what the loader is left with.
func requireLoading(t *testing.T, p *AppPlayer, uri string) {
	t.Helper()

	require.Equal(t, uri, p.state.tracks.CurrentTrack().Uri)
	require.Equal(t, uri, p.state.player.Track.GetUri())
	require.True(t, p.loadInFlight)
	require.Len(t, p.loader.queue, 1)
	require.Equal(t, "load "+uri, p.loader.queue[0].name)
}

func TestSkipTo(t *testing.T) {
	for name, tt := range map[string]struct {
		item ApiQueueItem
		next []string
	}{
		"queued track":  {ApiQueueItem{Index: 1, Uri: queuedB}, []string{ctxTrack1, ctxTrack2}},
		"context track": {ApiQueueItem{Index: 3, Uri: ctxTrack2}, []string{queuedA, queuedB}},
	} {
		t.Run(name, func(t *testing.T) {
			p := queuePlayer(t)

			_, err := apiCall(t, p, ApiRequestTypeSkipTo, tt.item, func() { runQueuedJob(t, p) })
			require.NoError(t, err)
			requireLoading(t, p, tt.item.Uri)
			require.Equal(t, tt.next, trackUris(p.state.player.NextTracks))
		})
	}
}

// Two clients skip to the same entry. The second passes the check against the
// published state, which the first has not updated yet, and supersedes it after
// its walk already moved the list. The second's walk then fails, and the player
// must still end up playing where the list is.
func TestSkipToFailingAfterSupersedingLoadsWhereTheListIs(t *testing.T) {
	p := queuePlayer(t)
	item := ApiQueueItem{Index: 0, Uri: queuedA}

	req1, wait1 := NewApiRequest(ApiRequestTypeSkipTo, item)
	_, err := p.handleApiRequest(req1)
	require.ErrorIs(t, err, errReplyDeferred)
	first := p.loader.execute(takeJob(t, p), t.Context())

	req2, wait2 := NewApiRequest(ApiRequestTypeSkipTo, item)
	_, err = p.handleApiRequest(req2)
	require.ErrorIs(t, err, errReplyDeferred)

	p.applyLoaderResult(first)
	_, err = wait1(t.Context())
	require.ErrorIs(t, err, ErrSuperseded)

	runQueuedJob(t, p)
	_, err = wait2(t.Context())
	require.ErrorIs(t, err, tracks.ErrUpcomingChanged)

	requireLoading(t, p, queuedA)
	require.Equal(t, []string{queuedB, ctxTrack1, ctxTrack2}, trackUris(p.state.player.NextTracks))

	// The listing is right again, so skipping by it works.
	p.loader.queue = nil
	_, err = apiCall(t, p, ApiRequestTypeSkipTo, ApiQueueItem{Index: 0, Uri: queuedB}, func() { runQueuedJob(t, p) })
	require.NoError(t, err)
	requireLoading(t, p, queuedB)
}

// A failed jump that superseded nothing leaves everything as it was.
func TestSkipToFailingAloneChangesNothing(t *testing.T) {
	p := queuePlayer(t)
	p.publishSnapshot(p.state.tracks.Snapshot(t.Context(), nil))

	req, wait := NewApiRequest(ApiRequestTypeSkipTo, ApiQueueItem{Index: 0, Uri: queuedA})
	_, err := p.handleApiRequest(req)
	require.ErrorIs(t, err, errReplyDeferred)

	// A removal not yet published took A away before the jump ran.
	require.NoError(t, p.state.tracks.RemoveFromQueue(0, queuedA))
	runQueuedJob(t, p)
	_, err = wait(t.Context())
	require.ErrorIs(t, err, tracks.ErrUpcomingChanged)

	require.False(t, p.loadInFlight)
	require.Empty(t, p.loader.queue)
	require.Equal(t, ctxTrack0, p.state.player.Track.GetUri())
}

// A failed jump that dropped the load of the current track loads it again.
func TestSkipToFailingAfterDroppingALoadLoadsAgain(t *testing.T) {
	p := queuePlayer(t)
	p.publishSnapshot(p.state.tracks.Snapshot(t.Context(), nil))
	p.loadCurrentTrack(false, true, false, 0, func(error) {})
	takeJob(t, p) // dropped by the jump

	req, wait := NewApiRequest(ApiRequestTypeSkipTo, ApiQueueItem{Index: 0, Uri: queuedA})
	_, err := p.handleApiRequest(req)
	require.ErrorIs(t, err, errReplyDeferred)

	require.NoError(t, p.state.tracks.RemoveFromQueue(0, queuedA))
	runQueuedJob(t, p)
	_, err = wait(t.Context())
	require.ErrorIs(t, err, tracks.ErrUpcomingChanged)

	requireLoading(t, p, ctxTrack0)
}

func TestAddToQueueWithoutContext(t *testing.T) {
	p := newTestAppPlayer(t)

	_, err := apiCall(t, p, ApiRequestTypeAddToQueue, queuedA, nil)
	require.ErrorIs(t, err, ErrNoContext)
	require.Empty(t, p.loader.queue)
}

// The connect-state window holds 32 upcoming tracks; the listing goes past it
// to every queued track, and entries past the window can be removed.
func TestQueueListsPastTheStateWindow(t *testing.T) {
	var uris []string
	for i := range 100 {
		uris = append(uris, trackUri(byte(0x10+i)))
	}
	p := queuePlayerWith(t, uris...)
	require.Len(t, p.state.player.NextTracks, tracks.MaxTracksInContext)

	out, err := apiCall(t, p, ApiRequestTypeQueue, 20, nil)
	require.NoError(t, err)
	listed, _ := queueUris(out.(*ApiQueue))
	require.Equal(t, uris, listed, "the whole queue, and no context tracks behind it")

	_, err = apiCall(t, p, ApiRequestTypeQueueRemove, ApiQueueItem{Index: 50, Uri: uris[50]}, func() { runQueuedJob(t, p) })
	require.NoError(t, err)
	require.Len(t, p.upcoming(), 99)
	require.NotContains(t, trackUris(p.upcoming()), uris[50])
}
