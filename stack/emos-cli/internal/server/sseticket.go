package server

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"
)

// An authenticated POST mints a short-lived single-use ticket;
// the SSE URL carries the ticket instead of the long-lived token.
// Tickets live in memory only and are consumed the first time they're presented;
// replay attempts fail.
type sseTicketStore struct {
	mu      sync.Mutex
	live    map[string]sseTicket
	ttl     time.Duration
	maxLive int
}

// sseTicket is a live ticket: the token it was minted with, and its expiry.
type sseTicket struct {
	token string
	exp   time.Time
}

func newSSETicketStore() *sseTicketStore {
	return &sseTicketStore{
		live:    make(map[string]sseTicket),
		ttl:     30 * time.Second,
		maxLive: 1024,
	}
}

// Issue returns a new opaque ticket for the holder of token, and the expiry
// instant.
func (s *sseTicketStore) Issue(token string) (string, time.Time, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", time.Time{}, err
	}
	ticket := hex.EncodeToString(b[:])
	exp := time.Now().Add(s.ttl)

	s.mu.Lock()
	defer s.mu.Unlock()
	// Cheap GC of any expired tickets so the map can't grow unbounded if
	// a tab opens many SSE streams without consuming them.
	s.gcLocked()
	if len(s.live) >= s.maxLive {
		// Refuse rather than evict. Silent eviction would race with a
		// legitimate SSE open and produce confusing 401s.
		return "", time.Time{}, errors.New("too many in-flight tickets")
	}
	s.live[ticket] = sseTicket{token, exp}
	return ticket, exp, nil
}

// Consume returns the ticket's token and true exactly once per ticket: on the
// first call after Issue, before expiry. Subsequent calls (or calls after
// expiry) return false. Idempotent for the second-call case.
func (s *sseTicketStore) Consume(ticket string) (string, bool) {
	if ticket == "" {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.live[ticket]
	if !ok {
		return "", false
	}
	delete(s.live, ticket)
	if time.Now().After(t.exp) {
		return "", false
	}
	return t.token, true
}

// gcLocked drops expired tickets. Caller holds s.mu.
func (s *sseTicketStore) gcLocked() {
	now := time.Now()
	for k, t := range s.live {
		if now.After(t.exp) {
			delete(s.live, k)
		}
	}
}
