package daemon

import (
	"context"
	"fmt"
	"slices"
	"time"

	librespot "github.com/devgianlu/go-librespot"
	connectpb "github.com/devgianlu/go-librespot/proto/spotify/connectstate"
	"github.com/devgianlu/go-librespot/tracks"
)

// queueMetaTimeout bounds the metadata fetch a /player/queue listing waits on
// for tracks the cache does not name yet.
const queueMetaTimeout = 5 * time.Second

// queueMetaCacheSize sizes the cache queueMeta keeps when metadata.enabled is
// off: twice the longest listing.
const queueMetaCacheSize = 2 * (tracks.MaxQueueListing + tracks.MaxTracksInContext)

// queueMetaBatch bounds the tracks one metadata request names.
const queueMetaBatch = 128

// upcoming is what /player/queue lists and indexes: the published NextTracks
// window, or, when the queue alone overflows that window, the longer list of
// queued tracks (which then leaves no room for context tracks either way).
func (p *AppPlayer) upcoming() []*connectpb.ProvidedTrack {
	next := p.state.player.NextTracks
	if len(next) == tracks.MaxTracksInContext && len(p.state.queued) > len(next) {
		return p.state.queued
	}
	return next
}

// apiQueue lists what plays after the current track: every queued track (up to
// tracks.MaxQueueListing), then up to limit context tracks, as upcoming has them. Tracks
// whose metadata is not cached are fetched first; whatever still fails is
// listed with an empty name. Runs on the Run goroutine.
func (p *AppPlayer) apiQueue(req ApiRequest, limit int) (any, error) {
	next := p.upcoming()
	items := make([]ApiQueueTrack, 0, len(next))
	uris := make([]string, 0, len(next))
	contextItems := 0
	for _, t := range next {
		provider := QueueTrackProviderQueue
		if t.Provider != "queue" {
			// Queued tracks always come first, so the context ones are the tail.
			if contextItems == limit {
				break
			}
			contextItems++
			provider = QueueTrackProviderContext
		}

		items = append(items, ApiQueueTrack{Uri: t.Uri, Artists: []string{}, Provider: provider})
		uris = append(uris, t.Uri)
	}

	meta := p.queueMeta
	var cache *trackMetaCache // nil-safe: a player that never logged in names nothing
	if meta != nil {
		cache = meta.cache
	}
	named := func() *ApiQueue {
		for i := range items {
			if media := cache.get(items[i].Uri); media != nil {
				items[i].Name, items[i].Artists = mediaNames(media)
			}
		}
		return &ApiQueue{Tracks: items}
	}

	missing := cache.missing(uris)
	if meta == nil || len(missing) == 0 {
		return named(), nil
	}

	reply, log := apiReply(req), p.app.log
	p.goDetached(queueMetaTimeout, func(ctx context.Context) {
		for batch := range slices.Chunk(missing, queueMetaBatch) {
			if _, err := meta.fetchBatch(ctx, batch); err != nil {
				log.WithError(err).Warnf("failed fetching metadata for %d queue tracks", len(batch))
				break
			}
		}
		reply.done(named(), nil)
	})

	return nil, errReplyDeferred
}

// mediaNames returns the name and artist names of a track, or the name and
// show of an episode.
func mediaNames(media *librespot.Media) (string, []string) {
	if media.IsTrack() {
		track := media.Track()
		artists := make([]string, 0, len(track.Artist))
		for _, a := range track.Artist {
			artists = append(artists, a.GetName())
		}
		return track.GetName(), artists
	}

	episode := media.Episode()
	return episode.GetName(), []string{episode.GetShow().GetName()}
}

// checkUpcoming refuses an entry of the /player/queue listing that the
// published state already shows to be wrong, before any work is queued for it:
// a jump supersedes the load in flight, and must not do that only to fail. The
// track list checks again when the job runs, as it may have moved meanwhile.
func (p *AppPlayer) checkUpcoming(index int, uri string, queuedOnly bool) error {
	next := p.upcoming()
	if p.state.tracks == nil || index < 0 || index >= len(next) {
		return tracks.ErrNoUpcoming
	}
	if queuedOnly && next[index].Provider != "queue" {
		return tracks.ErrNoUpcoming
	}
	if next[index].Uri != uri {
		return tracks.ErrUpcomingChanged
	}
	return nil
}

// removeFromQueue removes the queued track at index of the /player/queue
// listing, answering reply once it is gone.
func (p *AppPlayer) removeFromQueue(index int, uri string, reply replyTo) {
	if err := p.checkUpcoming(index, uri, true); err != nil {
		reply.done(nil, err)
		return
	}

	p.listJobReply("remove from queue", classMutate, nil, reply,
		func(_ context.Context, list *tracks.List) error {
			return list.RemoveFromQueue(index, uri)
		},
		func(p *AppPlayer, snap *tracks.Snapshot, err error) {
			if err != nil {
				reply.done(nil, err)
				return
			}

			p.publishUpcoming(snap)

			// The removed track may have been the next one: a stream
			// prefetched for it must not be switched or faded into.
			p.invalidateUpcoming()
			p.schedulePrefetchNext()
			p.updateState()
		})
}

// skipToUpcoming jumps to the track at index of the upcoming tracks, as
// /player/queue lists them, answering reply once the list has moved.
func (p *AppPlayer) skipToUpcoming(index int, uri string, reply replyTo) {
	if err := p.checkUpcoming(index, uri, false); err != nil {
		reply.done(nil, err)
		return
	}

	p.sess.Events().OnPlayerSkipForward(p.primaryStream, p.player.PositionMs(), true)
	p.jumpTo(fmt.Sprintf("skip to upcoming %d", index), p.noteSkip(), reply, func(ctx context.Context, list *tracks.List) error {
		return list.SkipToUpcoming(ctx, index, uri)
	})
}
