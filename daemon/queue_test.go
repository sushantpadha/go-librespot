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

	for _, uri := range []string{queuedA, queuedB} {
		require.NoError(t, p.addToQueue(&connectpb.ContextTrack{Uri: uri}))
		runQueuedJob(t, p)
	}
	require.Equal(t, []string{queuedA, queuedB, ctxTrack1, ctxTrack2}, trackUris(p.state.player.NextTracks))

	return p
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
		"context track": {ApiQueueItem{Index: 3, Uri: ctxTrack2}, []string{}},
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
