package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSSETicketIssueConsumeOnce(t *testing.T) {
	st := newSSETicketStore()
	tkt, exp, err := st.Issue("tok")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if tkt == "" {
		t.Fatalf("ticket empty")
	}
	if !exp.After(time.Now()) {
		t.Fatalf("expiry not in the future: %v", exp)
	}
	if tok, ok := st.Consume(tkt); !ok || tok != "tok" {
		t.Fatalf("first Consume = %q, %v, want the token it was issued for", tok, ok)
	}
	// Second Consume must fail — single use is the whole point.
	if _, ok := st.Consume(tkt); ok {
		t.Fatalf("second Consume should fail")
	}
}

func TestSSETicketEmptyOrUnknownRejected(t *testing.T) {
	st := newSSETicketStore()
	if _, ok := st.Consume(""); ok {
		t.Fatalf("empty ticket should not consume")
	}
	if _, ok := st.Consume("not-a-real-ticket"); ok {
		t.Fatalf("unknown ticket should not consume")
	}
}

func TestSSETicketExpired(t *testing.T) {
	st := newSSETicketStore()
	st.ttl = 1 * time.Millisecond
	tkt, _, _ := st.Issue("tok")
	time.Sleep(10 * time.Millisecond)
	if _, ok := st.Consume(tkt); ok {
		t.Fatalf("expired ticket must not consume")
	}
}

func TestSSETicketMiddlewareGatesSSE(t *testing.T) {
	// Real-mode server (no bypass): SSE endpoint must reject without a
	// ticket, accept with a freshly-minted one, then reject again on
	// reuse of the same ticket.
	s := newTestServer(t, false)
	tok, _, err := s.auth.Pair(s.auth.FreshPairingCode(), "")
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}

	// Plant a finished job so SSE returns immediately.
	j := s.jobs.New("done", "recipe_pull", "demo")
	j.Update(JobStatusFinished, 1.0, "installed")

	srv := httptest.NewServer(s.router)
	defer srv.Close()

	// 1. No ticket → 401.
	resp, err := http.Get(srv.URL + "/api/v1/jobs/done/logs")
	if err != nil {
		t.Fatalf("GET unticketed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unticketed status = %d, want 401", resp.StatusCode)
	}

	// 2. Mint a ticket via the bearer-protected endpoint.
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/auth/sse-ticket", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST ticket: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("ticket-issue status = %d, want 200", resp.StatusCode)
	}
	var tr sseTicketResponse
	jsonReadAll(t, resp, &tr)
	if tr.Ticket == "" {
		t.Fatalf("issued ticket empty")
	}

	// 3. First use of that ticket → 200.
	resp, err = http.Get(srv.URL + "/api/v1/jobs/done/logs?ticket=" + tr.Ticket)
	if err != nil {
		t.Fatalf("GET with ticket: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("ticketed status = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()

	// 4. Replay attempt → 401.
	resp, err = http.Get(srv.URL + "/api/v1/jobs/done/logs?ticket=" + tr.Ticket)
	if err != nil {
		t.Fatalf("GET replay: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("replay status = %d, want 401", resp.StatusCode)
	}
}

func TestARevokedDeviceLosesItsStreams(t *testing.T) {
	interval := streamAuthInterval
	streamAuthInterval = 10 * time.Millisecond
	t.Cleanup(func() { streamAuthInterval = interval })

	s := newTestServer(t, false)
	s.jobs.New("busy", "recipe_pull", "demo") // never ends, so its stream does not either
	srv := httptest.NewServer(s.router)
	defer srv.Close()

	closed := map[string]chan struct{}{}
	for _, label := range []string{"phone", "laptop"} {
		tok, _, err := s.auth.Pair(s.auth.FreshPairingCode(), label)
		if err != nil {
			t.Fatal(err)
		}
		ticket, _, err := s.sseTickets.Issue(tok)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.Get(srv.URL + "/api/v1/jobs/busy/logs?ticket=" + ticket)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		done := make(chan struct{})
		closed[label] = done
		go func() {
			_, _ = io.Copy(io.Discard, resp.Body)
			close(done)
		}()
	}

	if _, err := s.auth.RevokeMatching("phone"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-closed["phone"]:
	case <-time.After(2 * time.Second):
		t.Error("the revoked device's stream stayed open")
	}
	select {
	case <-closed["laptop"]:
		t.Error("a paired device lost its stream")
	case <-time.After(100 * time.Millisecond):
	}
}

// jsonReadAll is a tiny helper for httptest.NewServer responses, since
// jsonBody works against the in-memory recorder, not a live response.
func jsonReadAll(t *testing.T, resp *http.Response, v any) {
	t.Helper()
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatalf("decode: %v", err)
	}
}
