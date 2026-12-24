//go:build test_unit

package daemon

import (
	"context"
	"errors"
	extmetadatapb "github.com/devgianlu/go-librespot/proto/spotify/extendedmetadata"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	librespot "github.com/devgianlu/go-librespot"
	playlist4pb "github.com/devgianlu/go-librespot/proto/spotify/playlist4"
	"github.com/devgianlu/go-librespot/spclient"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

const (
	testPlaylistUri  = "spotify:playlist:37i9dQZF1DXcBWIGoYBM5M"
	testPlaylistPath = "/playlist/v2/playlist/37i9dQZF1DXcBWIGoYBM5M"
	testRootlistPath = "/playlist/v2/user/me/rootlist"
)

// fakePlaylistService stands in for the playlist service: it serves one
// playlist's contents and the rootlist revision, records every change posted,
// and answers the first conflicts changes with 409.
type fakePlaylistService struct {
	mu        sync.Mutex
	items     []string
	conflicts int
	changes   []fakeChange
	created   []*playlist4pb.ListUpdateRequest
	reads     int
}

type fakeChange struct {
	path string
	list *playlist4pb.ListChanges
}

func (f *fakePlaylistService) op(i int) *playlist4pb.Op {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.changes[i].list.GetDeltas()[0].GetOps()[0]
}

func (f *fakePlaylistService) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()

	reply := func(m proto.Message) {
		out, _ := proto.Marshal(m)
		_, _ = w.Write(out)
	}

	switch {
	case r.Method == "POST" && r.URL.Path == "/playlist/v2/playlist":
		var req playlist4pb.ListUpdateRequest
		_ = proto.Unmarshal(body, &req)
		f.created = append(f.created, &req)
		reply(&playlist4pb.CreateListReply{Uri: proto.String(testPlaylistUri)})
	case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/changes"):
		var changes playlist4pb.ListChanges
		_ = proto.Unmarshal(body, &changes)
		f.changes = append(f.changes, fakeChange{path: r.URL.Path, list: &changes})
		if f.conflicts > 0 {
			f.conflicts--
			w.WriteHeader(http.StatusConflict)
		}
	case r.Method == "GET":
		f.reads++
		content := &playlist4pb.SelectedListContent{Revision: []byte{byte(f.reads)}}
		if r.URL.Path == testPlaylistPath {
			list := &playlist4pb.ListItems{Pos: proto.Int32(0), Truncated: proto.Bool(false)}
			for _, uri := range f.items {
				list.Items = append(list.Items, &playlist4pb.Item{Uri: proto.String(uri)})
			}
			content.Contents = list
		}
		reply(content)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func newFakePlaylistService(t *testing.T, items ...string) (*fakePlaylistService, *spclient.Spclient) {
	t.Helper()

	fake := &fakePlaylistService{items: items}
	server := httptest.NewTLSServer(http.HandlerFunc(fake.handle))
	t.Cleanup(server.Close)

	client := server.Client()
	client.Timeout = 5 * time.Second
	host := strings.TrimPrefix(server.URL, "https://")
	spc, err := spclient.NewSpclient(t.Context(), &librespot.NullLogger{}, client,
		func(context.Context) string { return host },
		func(context.Context, bool) (string, error) { return "token", nil },
		"device-id", "client-token")
	require.NoError(t, err)
	return fake, spc
}

func TestRenamePlaylist(t *testing.T) {
	fake, spc := newFakePlaylistService(t)

	require.NoError(t, renamePlaylist(t.Context(), spc, "me", testPlaylistUri, "Road trip"))

	require.Len(t, fake.changes, 1)
	require.Equal(t, testPlaylistPath+"/changes", fake.changes[0].path)
	require.Equal(t, []byte{1}, fake.changes[0].list.GetBaseRevision())
	op := fake.op(0)
	require.Equal(t, playlist4pb.Op_UPDATE_LIST_ATTRIBUTES, op.GetKind())
	require.Equal(t, "Road trip", op.GetUpdateListAttributes().GetNewAttributes().GetValues().GetName())
}

func TestRenamePlaylistRetriesOnceOnConflict(t *testing.T) {
	fake, spc := newFakePlaylistService(t)
	fake.conflicts = 1

	require.NoError(t, renamePlaylist(t.Context(), spc, "me", testPlaylistUri, "x"))
	require.Len(t, fake.changes, 2)
	require.NotEqual(t, fake.changes[0].list.GetBaseRevision(), fake.changes[1].list.GetBaseRevision(), "the retry rereads the revision")

	fake, spc = newFakePlaylistService(t)
	fake.conflicts = 2
	require.ErrorIs(t, renamePlaylist(t.Context(), spc, "me", testPlaylistUri, "x"), spclient.ErrPlaylistConflict)
	require.Len(t, fake.changes, 2, "no third try")
}

func TestMovePlaylistTrack(t *testing.T) {
	fake, spc := newFakePlaylistService(t, "spotify:track:a", "spotify:track:b", "spotify:track:c")

	require.NoError(t, movePlaylistTrack(t.Context(), spc, "me", testPlaylistUri, "spotify:track:c", 2, 0))

	require.Len(t, fake.changes, 1)
	op := fake.op(0)
	require.Equal(t, playlist4pb.Op_MOV, op.GetKind())
	require.Equal(t, int32(2), op.GetMov().GetFromIndex())
	require.Equal(t, int32(1), op.GetMov().GetLength())
	require.Equal(t, int32(0), op.GetMov().GetToIndex())
}

func TestMovePlaylistTrackRefusesAStaleListing(t *testing.T) {
	fake, spc := newFakePlaylistService(t, "spotify:track:a", "spotify:track:b")

	err := movePlaylistTrack(t.Context(), spc, "me", testPlaylistUri, "spotify:track:a", 1, 0)
	require.ErrorIs(t, err, spclient.ErrPlaylistConflict, "the API maps this to 409")
	require.ErrorIs(t, movePlaylistTrack(t.Context(), spc, "me", testPlaylistUri, "spotify:track:b", 5, 0), spclient.ErrPlaylistConflict)
	require.ErrorIs(t, movePlaylistTrack(t.Context(), spc, "me", testPlaylistUri, "spotify:track:a", 0, 2), spclient.ErrPlaylistConflict, "to past the end")
	require.Empty(t, fake.changes, "nothing is sent for a mismatch")
}

func TestMovePlaylistTrackRetriesOnceOnConflict(t *testing.T) {
	fake, spc := newFakePlaylistService(t, "spotify:track:a", "spotify:track:b")
	fake.conflicts = 1

	require.NoError(t, movePlaylistTrack(t.Context(), spc, "me", testPlaylistUri, "spotify:track:a", 0, 1))
	require.Len(t, fake.changes, 2)
}

func TestCreatePlaylistInsertsAtTopOfRootlist(t *testing.T) {
	fake, spc := newFakePlaylistService(t)

	uri, err := createPlaylist(t.Context(), spc, "me", "Mix")
	require.NoError(t, err)
	require.Equal(t, testPlaylistUri, uri)

	require.Len(t, fake.created, 1)
	require.Equal(t, "Mix", fake.created[0].GetAttributes().GetName())
	// Spotify ignores the name on create, so a rename sets it, ahead of the
	// rootlist add.
	require.Len(t, fake.changes, 2)
	require.Equal(t, testPlaylistPath+"/changes", fake.changes[0].path)
	require.Equal(t, "Mix", fake.op(0).GetUpdateListAttributes().GetNewAttributes().GetValues().GetName())
	require.Equal(t, testRootlistPath+"/changes", fake.changes[1].path)
	op := fake.op(1)
	require.Equal(t, playlist4pb.Op_ADD, op.GetKind())
	require.True(t, op.GetAdd().GetAddFirst())
	require.Equal(t, testPlaylistUri, op.GetAdd().GetItems()[0].GetUri())
}

func TestCreatePlaylistRetriesTheRootlistChangeOnce(t *testing.T) {
	fake, spc := newFakePlaylistService(t)
	fake.conflicts = 1

	_, err := createPlaylist(t.Context(), spc, "me", "Mix")
	require.NoError(t, err)
	require.Len(t, fake.created, 1, "the playlist itself is made once")
	require.Len(t, fake.changes, 3)
}

func TestCreatePlaylistStopsWhenTheRenameFails(t *testing.T) {
	fake, spc := newFakePlaylistService(t)
	fake.conflicts = 2

	_, err := createPlaylist(t.Context(), spc, "me", "Mix")
	require.ErrorIs(t, err, spclient.ErrPlaylistConflict)
	require.Len(t, fake.created, 1, "the create is not repeated")
	for _, c := range fake.changes {
		require.Equal(t, testPlaylistPath+"/changes", c.path, "nothing reaches the rootlist")
	}
}

func TestRemovePlaylistFromLibrary(t *testing.T) {
	fake, spc := newFakePlaylistService(t)

	require.NoError(t, removePlaylistFromLibrary(t.Context(), spc, "me", testPlaylistUri))

	require.Len(t, fake.changes, 1)
	require.Equal(t, testRootlistPath+"/changes", fake.changes[0].path)
	op := fake.op(0)
	require.Equal(t, playlist4pb.Op_REM, op.GetKind())
	require.True(t, op.GetRem().GetItemsAsKey())
	require.Equal(t, testPlaylistUri, op.GetRem().GetItems()[0].GetUri())
}

func TestRemovePlaylistFromLibraryRetriesOnceOnConflict(t *testing.T) {
	fake, spc := newFakePlaylistService(t)
	fake.conflicts = 1

	require.NoError(t, removePlaylistFromLibrary(t.Context(), spc, "me", testPlaylistUri))
	require.Len(t, fake.changes, 2)
}

// An empty playlist has nothing to list, which is an answer and not an error.
func TestResolveTracksOfAnEmptyPlaylist(t *testing.T) {
	_, spc := newFakePlaylistService(t)
	b := sessionBrowser{sp: spc, log: &librespot.NullLogger{}}

	got, err := b.resolveTracks(t.Context(), ApiRequestDataResolveTracks{Uri: testPlaylistUri, Limit: 50})
	require.NoError(t, err)
	require.Empty(t, got.Tracks)
	require.Zero(t, got.Total)
	require.False(t, got.HasNext)
}

// A page is enriched in batched requests, in order, and a failed batch leaves
// its tracks as they were.
func TestEnrichResolvedTracksBatches(t *testing.T) {
	var page []ApiResponseResolvedTrack
	for i := range 250 {
		uri := librespot.SpotifyIdFromGid(librespot.SpotifyIdTypeTrack, gid(byte(i))).Uri()
		page = append(page, ApiResponseResolvedTrack{Uri: uri})
	}
	page[3].Name, page[3].Artists, page[3].Img = "kept", []string{"a"}, "img"

	fetch, requests := recordingFetch(echoMetadata)
	enrichResolvedTracks(t.Context(), sessionBrowser{}, fetch, page)

	var sizes []int
	for _, r := range requests() {
		sizes = append(sizes, len(r))
	}
	require.Equal(t, []int{100, 100, 49}, sizes, "one request per 100 tracks, none for a complete one")
	require.Equal(t, "kept", page[3].Name)
	for i, tr := range page {
		if i != 3 {
			require.Equal(t, tr.Uri, tr.Name, "echoMetadata names a track by its uri")
		}
	}

	failing := []ApiResponseResolvedTrack{{Uri: page[0].Uri, Name: "x"}}
	enrichResolvedTracks(t.Context(), sessionBrowser{}, func(context.Context, *extmetadatapb.BatchedEntityRequest) (*extmetadatapb.BatchedExtensionResponse, error) {
		return nil, errors.New("boom")
	}, failing)
	require.Equal(t, "x", failing[0].Name)
	require.Empty(t, failing[0].Artists)
}
