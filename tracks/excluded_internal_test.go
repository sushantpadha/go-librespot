//go:build test_unit

package tracks

import (
	"context"
	"errors"
	"io"
	"testing"

	librespot "github.com/devgianlu/go-librespot"
	connectpb "github.com/devgianlu/go-librespot/proto/spotify/connectstate"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// pageOf is the tracks first to first+n-1 as one page of a context.
func pageOf(first, n int) []*connectpb.ContextTrack {
	page := make([]*connectpb.ContextTrack, n)
	for i := range page {
		page[i] = &connectpb.ContextTrack{Uri: trackUri(first + i)}
	}
	return page
}

func excluding(from, to int) map[string]struct{} {
	set := map[string]struct{}{}
	for i := from; i < to; i++ {
		set[trackUri(i)] = struct{}{}
	}
	return set
}

// stationOf serves the given pages, then the end of the context.
func stationOf(t *testing.T, exclude map[string]struct{}, pages ...[]*connectpb.ContextTrack) (*List, *MockContextResolver) {
	t.Helper()

	resolver := NewMockContextResolver(t)
	resolver.EXPECT().Type().Return(librespot.SpotifyIdTypeTrack).Maybe()
	resolver.EXPECT().Uri().Return(stationUri).Maybe()
	for i, page := range pages {
		resolver.EXPECT().Page(mock.Anything, i).Return(page, nil).Maybe()
	}
	resolver.EXPECT().Page(mock.Anything, len(pages)).Return(nil, io.EOF).Maybe()

	return newTrackList(&librespot.NullLogger{}, resolver, WithExcluded(exclude)), resolver
}

func pageCalls(resolver *MockContextResolver) int {
	n := 0
	for _, call := range resolver.Calls {
		if call.Method == "Page" {
			n++
		}
	}
	return n
}

func playOrder(t *testing.T, list *List) []string {
	t.Helper()

	require.True(t, list.GoStart(context.Background()))
	order := []string{list.CurrentTrack().Uri}
	for list.GoNext(context.Background()) {
		order = append(order, list.CurrentTrack().Uri)
	}
	return order
}

func TestExcludedTracksAreLeftOut(t *testing.T) {
	list, _ := stationOf(t, map[string]struct{}{trackUri(1): {}, trackUri(3): {}}, pageOf(0, 5))

	require.Equal(t, []string{trackUri(0), trackUri(2), trackUri(4)}, playOrder(t, list))

	// Tracks keep their place in the context, which is what Connect clients
	// resolve an index against.
	require.True(t, list.GoStart(context.Background()))
	require.True(t, list.GoNext(context.Background()))
	require.Equal(t, &connectpb.ContextIndex{Page: 0, Track: 2}, list.Index())
}

func TestExcludedTracksAreLeftOutOfEveryView(t *testing.T) {
	list, _ := stationOf(t, excluding(2, 4), pageOf(0, 5))
	ctx := context.Background()
	require.True(t, list.GoStart(ctx))

	require.Equal(t, []string{trackUri(1), trackUri(4)}, uris(list.NextTracks(ctx, nil)))
	require.Equal(t, trackUri(1), list.PeekNext(ctx).Uri)

	require.NoError(t, list.SkipToUpcoming(ctx, 0, trackUri(1)))
	require.Equal(t, []string{trackUri(0)}, uris(list.PrevTracks()))
	require.Equal(t, []string{trackUri(4)}, uris(list.NextTracks(ctx, nil)))

	// An index counted in the filtered list, and a uri the filter dropped.
	require.ErrorIs(t, list.SkipToUpcoming(ctx, 1, trackUri(4)), ErrNoUpcoming)
	require.NoError(t, list.SkipToUpcoming(ctx, 0, trackUri(4)))
	require.False(t, list.GoNext(ctx))
}

func TestExcludedTracksAreLeftOutOfAShuffle(t *testing.T) {
	list, _ := stationOf(t, excluding(0, 6), pageOf(0, 4), pageOf(4, 4))
	ctx := context.Background()
	require.True(t, list.GoStart(ctx))

	require.NoError(t, list.ToggleShuffle(ctx, true))
	order := playOrder(t, list)
	require.ElementsMatch(t, []string{trackUri(6), trackUri(7)}, order)

	require.NoError(t, list.ToggleShuffle(ctx, false))
	require.Equal(t, []string{trackUri(6), trackUri(7)}, playOrder(t, list))
}

func TestFirstPageFilteredOutEntirelyMovesOnToTheNext(t *testing.T) {
	list, resolver := stationOf(t, excluding(0, 3), pageOf(0, 3), pageOf(3, 2))

	require.Equal(t, []string{trackUri(3), trackUri(4)}, playOrder(t, list))
	resolver.AssertNotCalled(t, "Page", mock.Anything, 3)

	require.True(t, list.GoStart(context.Background()))
	require.Equal(t, &connectpb.ContextIndex{Page: 1, Track: 0}, list.Index())
}

func TestExcludedTrackOnALaterPageIsLeftOut(t *testing.T) {
	list, _ := stationOf(t, map[string]struct{}{trackUri(4): {}}, pageOf(0, 3), pageOf(3, 3), pageOf(6, 1))

	require.Equal(t, []string{trackUri(0), trackUri(1), trackUri(2), trackUri(3), trackUri(5), trackUri(6)}, playOrder(t, list))
}

func TestContextWhollyExcludedIsPlayedUnfiltered(t *testing.T) {
	list, _ := stationOf(t, excluding(0, 6), pageOf(0, 3), pageOf(3, 3))

	require.Equal(t, []string{trackUri(0), trackUri(1), trackUri(2), trackUri(3), trackUri(4), trackUri(5)}, playOrder(t, list))

	// It stays a list like any other: walking back and forth finds the same.
	require.True(t, list.GoStart(context.Background()))
	require.Equal(t, &connectpb.ContextIndex{Page: 0, Track: 0}, list.Index())
}

// An endless station that is entirely played must not be fetched for ever.
func TestEndlessContextWhollyExcludedFallsBackAtTheBound(t *testing.T) {
	resolver := NewMockContextResolver(t)
	resolver.EXPECT().Type().Return(librespot.SpotifyIdTypeTrack).Maybe()
	resolver.EXPECT().Uri().Return(stationUri).Maybe()
	resolver.EXPECT().Page(mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, idx int) ([]*connectpb.ContextTrack, error) {
			return pageOf(idx*5, 5), nil
		})
	list := newTrackList(&librespot.NullLogger{}, resolver, WithExcluded(excluding(0, 10_000)))

	require.True(t, list.GoStart(context.Background()))
	require.Equal(t, trackUri(0), list.CurrentTrack().Uri)
	resolver.AssertNumberOfCalls(t, "Page", maxFilteredPages)

	// What follows the held pages is served as it comes.
	for i := 1; i < maxFilteredPages*5+3; i++ {
		require.True(t, list.GoNext(context.Background()))
		require.Equal(t, trackUri(i), list.CurrentTrack().Uri)
	}
}

// With something already kept, a long run of played pages ends the station
// rather than being walked, and asking again does not walk another run.
func TestEndlessContextExcludedAfterSomethingKeptEndsAtTheBound(t *testing.T) {
	resolver := NewMockContextResolver(t)
	resolver.EXPECT().Type().Return(librespot.SpotifyIdTypeTrack).Maybe()
	resolver.EXPECT().Uri().Return(stationUri).Maybe()
	resolver.EXPECT().Page(mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, idx int) ([]*connectpb.ContextTrack, error) {
			return pageOf(idx*5, 5), nil
		})
	list := newTrackList(&librespot.NullLogger{}, resolver, WithExcluded(excluding(1, 10_000)))
	ctx := context.Background()

	require.True(t, list.GoStart(ctx))
	require.Equal(t, trackUri(0), list.CurrentTrack().Uri)
	calls := pageCalls(resolver)
	require.Equal(t, 1, calls)

	require.False(t, list.GoNext(ctx))
	require.Equal(t, calls+maxFilteredPages, pageCalls(resolver))
	require.False(t, list.GoNext(ctx))
	require.Equal(t, calls+maxFilteredPages, pageCalls(resolver), "no second run of pages")
}

// flakyStation serves pages of three tracks, except that the second request
// for page failAt fails.
func flakyStation(t *testing.T, failAt, pages int, exclude map[string]struct{}) *List {
	t.Helper()

	resolver := NewMockContextResolver(t)
	resolver.EXPECT().Type().Return(librespot.SpotifyIdTypeTrack).Maybe()
	resolver.EXPECT().Uri().Return(stationUri).Maybe()
	seen := map[int]int{}
	resolver.EXPECT().Page(mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, idx int) ([]*connectpb.ContextTrack, error) {
			seen[idx]++
			if idx == failAt && seen[idx] == 2 {
				return nil, errors.New("network down")
			}
			if idx >= pages {
				return nil, io.EOF
			}
			return pageOf(idx*3, 3), nil
		}).Maybe()
	return newTrackList(&librespot.NullLogger{}, resolver, WithExcluded(exclude))
}

// A failed un-shuffle by refetching rolls back everything the list pages with,
// not only the items and the position: the pages already in the list must not
// be fetched again, and the filter must go on.
func TestFailedUnshuffleRefetchRestoresThePagedList(t *testing.T) {
	list := flakyStation(t, 1, 3, map[string]struct{}{trackUri(1): {}})
	ctx := context.Background()
	require.True(t, list.GoStart(ctx))
	for i := 0; i < 3; i++ {
		require.True(t, list.GoNext(ctx))
	}
	require.Equal(t, trackUri(4), list.CurrentTrack().Uri)

	list.shuffled = true
	require.Error(t, list.ToggleShuffle(ctx, false))
	require.True(t, list.shuffled)
	require.Equal(t, trackUri(4), list.CurrentTrack().Uri)

	var rest []string
	for list.GoNext(ctx) {
		rest = append(rest, list.CurrentTrack().Uri)
	}
	require.Equal(t, []string{trackUri(5), trackUri(6), trackUri(7), trackUri(8)}, rest)
}

// A deliberate refetch of a list that had fallen back to unfiltered does not
// filter midway.
func TestRefetchOfAnUnfilteredFallbackStaysUnfiltered(t *testing.T) {
	list, _ := stationOf(t, excluding(0, 6), pageOf(0, 3), pageOf(3, 3))
	ctx := context.Background()
	want := playOrder(t, list)
	require.Len(t, want, 6)

	list.shuffled = true
	require.NoError(t, list.ToggleShuffle(ctx, false))
	require.Equal(t, want, playOrder(t, list))
}

// Page 0 is entirely filtered out and the next page fails: what was held is
// all there is to play.
func TestHeldItemsAreReleasedWhenTheNextPageFails(t *testing.T) {
	resolver := NewMockContextResolver(t)
	resolver.EXPECT().Type().Return(librespot.SpotifyIdTypeTrack).Maybe()
	resolver.EXPECT().Uri().Return(stationUri).Maybe()
	resolver.EXPECT().Page(mock.Anything, 0).Return(pageOf(0, 3), nil)
	resolver.EXPECT().Page(mock.Anything, 1).Return(nil, errors.New("timeout")).Once()
	resolver.EXPECT().Page(mock.Anything, 1).Return(pageOf(3, 3), nil)
	resolver.EXPECT().Page(mock.Anything, 2).Return(nil, io.EOF)
	list := newTrackList(&librespot.NullLogger{}, resolver, WithExcluded(excluding(0, 3)))
	ctx := context.Background()

	require.True(t, list.GoStart(ctx))
	require.Equal(t, trackUri(0), list.CurrentTrack().Uri)

	// Page 1 is asked for again once the list has run to its end.
	var rest []string
	for list.GoNext(ctx) {
		rest = append(rest, list.CurrentTrack().Uri)
	}
	require.Equal(t, []string{trackUri(1), trackUri(2), trackUri(3), trackUri(4), trackUri(5)}, rest)
}

func TestHeldItemsAreReleasedWhenTheNextPageIsEmpty(t *testing.T) {
	resolver := NewMockContextResolver(t)
	resolver.EXPECT().Type().Return(librespot.SpotifyIdTypeTrack).Maybe()
	resolver.EXPECT().Uri().Return(stationUri).Maybe()
	resolver.EXPECT().Page(mock.Anything, 0).Return(pageOf(0, 3), nil)
	resolver.EXPECT().Page(mock.Anything, 1).Return(nil, nil)
	list := newTrackList(&librespot.NullLogger{}, resolver, WithExcluded(excluding(0, 3)))

	require.True(t, list.GoStart(context.Background()))
	require.Equal(t, trackUri(0), list.CurrentTrack().Uri)
}

// A cancelled context says nothing about the station, so nothing is released.
func TestHeldItemsAreKeptWhenTheContextIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	resolver := NewMockContextResolver(t)
	resolver.EXPECT().Type().Return(librespot.SpotifyIdTypeTrack).Maybe()
	resolver.EXPECT().Uri().Return(stationUri).Maybe()
	resolver.EXPECT().Page(mock.Anything, 0).Return(pageOf(0, 3), nil)
	resolver.EXPECT().Page(mock.Anything, 1).RunAndReturn(func(context.Context, int) ([]*connectpb.ContextTrack, error) {
		cancel()
		return nil, context.Canceled
	})
	list := newTrackList(&librespot.NullLogger{}, resolver, WithExcluded(excluding(0, 3)))

	require.False(t, list.GoStart(ctx))
	require.Equal(t, 0, list.tracks.len())
	require.Len(t, list.tracks.held, 3)
	require.NotNil(t, list.tracks.keep)
}
