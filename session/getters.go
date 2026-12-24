package session

import (
	"github.com/devgianlu/go-librespot/ap"
	"github.com/devgianlu/go-librespot/audio"
	"github.com/devgianlu/go-librespot/dealer"
	"github.com/devgianlu/go-librespot/events/impl"
	"github.com/devgianlu/go-librespot/mercury"
	"github.com/devgianlu/go-librespot/player"
	"github.com/devgianlu/go-librespot/spclient"
)

func (s *Session) Username() string {
	return s.ap.Username()
}

func (s *Session) StoredCredentials() []byte {
	return s.ap.StoredCredentials()
}

// Spclient returns the session's spclient. A nil session, as a player that
// never logged in (in tests) has, gets none: a context whose pages are all
// inline resolves without one.
func (s *Session) Spclient() *spclient.Spclient {
	if s == nil {
		return nil
	}
	return s.sp
}

// noEvents reports nowhere, for a session that does not exist.
var noEvents, _ = impl.Impl{}.NewEventManager(nil, nil, nil, nil, "")

// Events returns the session's event manager. A nil session, as a player that
// never logged in (in tests) has, gets one that reports nothing.
func (s *Session) Events() player.EventManager {
	if s == nil {
		return noEvents
	}
	return s.events
}

func (s *Session) AudioKey() *audio.KeyProvider {
	return s.audioKey
}

func (s *Session) Dealer() *dealer.Dealer {
	return s.dealer
}

func (s *Session) Accesspoint() *ap.Accesspoint {
	return s.ap
}

func (s *Session) Mercury() *mercury.Client {
	return s.hg
}
