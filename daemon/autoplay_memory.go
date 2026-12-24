package daemon

import (
	"slices"

	librespot "github.com/devgianlu/go-librespot"
)

// maxAutoplayMemory bounds how many played songs autoplay remembers. A station
// is about 100 songs, so this covers some ten stations in a row; past it the
// oldest songs are forgotten and may come round again. Each song is a few short
// strings, so the memory stays well under a megabyte.
const maxAutoplayMemory = 1000

// autoplayMemory is what has been played since autoplay began, so that the next
// station does not repeat it. Autoplay begins when the first station starts
// after something the user chose, and the memory lasts over any number of
// stations in a row. Anything else the user starts clears it.
//
// It belongs to the player loop, like the rest of State. A station's list never
// reads it: it is handed a copy when the station loads.
type autoplayMemory struct {
	active bool

	// songs is every song started, oldest first. A song is all the uris it is
	// known by, requested one first, because the same song can have several
	// (relinking) and a station may name any of them.
	songs [][]string

	// counts is how many songs in songs carry each uri.
	counts map[string]int
}

// begin marks autoplay as running. Songs are remembered from here on.
func (m *autoplayMemory) begin() {
	m.active = true
}

// clear forgets everything, and stops remembering until the next begin.
func (m *autoplayMemory) clear() {
	*m = autoplayMemory{}
}

// note remembers a song that has started. It does nothing while autoplay is
// not running. A song already remembered, under any of its uris, moves to the
// newest position with the uris of both instead of being added again, so that
// a song repeated or reloaded does not push the history out.
func (m *autoplayMemory) note(uris []string) {
	if !m.active || len(uris) == 0 || uris[0] == "" {
		return
	}

	if m.counts == nil {
		m.counts = map[string]int{}
	}

	// counts says at once whether the song is there at all; only then is the
	// list searched, newest first, which is where a repeat is.
	if m.counts[uris[0]] > 0 {
		for i := len(m.songs) - 1; i >= 0; i-- {
			if !slices.Contains(m.songs[i], uris[0]) {
				continue
			}

			old := m.songs[i]
			m.forget(old)
			m.songs = slices.Delete(m.songs, i, i+1)
			uris = slices.Clone(uris)
			for _, uri := range old {
				if !slices.Contains(uris, uri) {
					uris = append(uris, uri)
				}
			}
			break
		}
	}

	m.songs = append(m.songs, uris)
	for _, uri := range uris {
		m.counts[uri]++
	}

	if len(m.songs) > maxAutoplayMemory {
		m.forget(m.songs[0])
		m.songs[0] = nil
		m.songs = m.songs[1:]
	}
}

// forget takes the uris of one song out of counts.
func (m *autoplayMemory) forget(uris []string) {
	for _, uri := range uris {
		if m.counts[uri]--; m.counts[uri] <= 0 {
			delete(m.counts, uri)
		}
	}
}

// played copies the uris of every remembered song, for a station's list to
// leave out. A copy, because the list reads it from the loader lane.
func (m *autoplayMemory) played() map[string]struct{} {
	set := make(map[string]struct{}, len(m.counts))
	for uri := range m.counts {
		set[uri] = struct{}{}
	}
	return set
}

// recent returns the uris of the last n songs started, oldest first.
func (m *autoplayMemory) recent(n int) []string {
	songs := m.songs
	if len(songs) > n {
		songs = songs[len(songs)-n:]
	}

	uris := make([]string, 0, len(songs))
	for _, song := range songs {
		uris = append(uris, song[0])
	}
	return uris
}

// songUris lists the uris a song that has started is known by: the one asked
// for, the one it was relinked to if that differs, and the alternatives its
// metadata names. All of it is at hand once the track has loaded, so it costs
// no request.
func songUris(requested string, media *librespot.Media) []string {
	uris := []string{requested}
	add := func(uri string) {
		for _, have := range uris {
			if have == uri {
				return
			}
		}
		uris = append(uris, uri)
	}

	if media == nil {
		return uris
	}

	add(media.Id().Uri())
	if media.IsTrack() {
		for _, alt := range media.Track().GetAlternative() {
			if gid := alt.GetGid(); len(gid) > 0 {
				add(librespot.SpotifyIdFromGid(librespot.SpotifyIdTypeTrack, gid).Uri())
			}
		}
	}

	return uris
}
