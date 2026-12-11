package sse

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/allgrinder/melder/server/internal/broker"
	"github.com/allgrinder/melder/server/internal/hub"
	"github.com/allgrinder/melder/server/internal/ratelimit"
	"github.com/allgrinder/melder/server/internal/store"
)

type env struct {
	t       *testing.T
	store   *store.Store
	hub     *hub.Hub
	broker  *broker.Broker
	handler *Handler
	srv     *httptest.Server
}

func newEnv(t *testing.T, opts ...func(*Handler)) *env {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	h := hub.New(100, 16)
	e := &env{t: t, store: st, hub: h, broker: &broker.Broker{Store: st, Hub: h, MaxMessageBytes: 4096}}
	e.handler = &Handler{
		Store:        st,
		Hub:          h,
		Reconnect:    ratelimit.New[int64](100, time.Second),
		AuthFail:     ratelimit.New[string](100, time.Second),
		Heartbeat:    time.Hour,
		WriteTimeout: time.Second,
		ReplayMax:    200,
		RetryMs:      5000,
		ClientIP:     func(r *http.Request) string { return "127.0.0.1" },
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	for _, o := range opts {
		o(e.handler)
	}
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(func() {
		h.Close()
		e.srv.Close()
		st.Close()
	})
	return e
}

func (e *env) token(name string) (store.Client, string) {
	c, tok, err := e.store.CreateClient(context.Background(), name)
	if err != nil {
		e.t.Fatal(err)
	}
	return c, tok
}

func (e *env) publish(title string) store.Message {
	r, err := e.broker.Publish(context.Background(), title, "", "normal")
	if err != nil {
		e.t.Fatal(err)
	}
	return r.Message
}

func (e *env) get(token, lastID string) *http.Response {
	req, _ := http.NewRequest("GET", e.srv.URL, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := e.srv.Client().Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	return resp
}

func (e *env) waitConns(n int) {
	e.t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for e.hub.Len() != n {
		if time.Now().After(deadline) {
			e.t.Fatalf("Hub hat %d Verbindungen, erwartet %d", e.hub.Len(), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// ---- minimaler SSE-Leser ----

type event struct {
	ID, Event, Data, Comment string
}

type stream struct {
	t    *testing.T
	resp *http.Response
	ch   chan event
}

func openStream(t *testing.T, resp *http.Response) *stream {
	t.Helper()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("Status %d: %s", resp.StatusCode, b)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type %q", ct)
	}
	s := &stream{t: t, resp: resp, ch: make(chan event, 100)}
	go func() {
		defer close(s.ch)
		sc := bufio.NewScanner(resp.Body)
		var ev event
		var has bool
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if has {
					s.ch <- ev
				}
				ev, has = event{}, false
			case strings.HasPrefix(line, ":"):
				s.ch <- event{Comment: strings.TrimSpace(line[1:])}
			default:
				k, v, _ := strings.Cut(line, ": ")
				switch k {
				case "id":
					ev.ID = v
				case "event":
					ev.Event = v
				case "data":
					ev.Data = v
				}
				has = k != "retry"
			}
		}
	}()
	t.Cleanup(func() { resp.Body.Close() })
	return s
}

func (s *stream) next() event {
	s.t.Helper()
	select {
	case ev, ok := <-s.ch:
		if !ok {
			s.t.Fatal("Stream unerwartet beendet")
		}
		return ev
	case <-time.After(3 * time.Second):
		s.t.Fatal("Zeitüberschreitung beim Lesen des Streams")
	}
	return event{}
}

func (s *stream) nextMessage() store.Message {
	s.t.Helper()
	ev := s.next()
	if ev.Event != "message" {
		s.t.Fatalf("erwartet message, erhalten %+v", ev)
	}
	var m store.Message
	if err := json.Unmarshal([]byte(ev.Data), &m); err != nil {
		s.t.Fatal(err)
	}
	if ev.ID != strconv.FormatInt(m.ID, 10) {
		s.t.Fatalf("Event-ID %q passt nicht zu Meldung %d", ev.ID, m.ID)
	}
	return m
}

func (s *stream) ready() ReadyEvent {
	s.t.Helper()
	ev := s.next()
	if ev.Event != "ready" {
		s.t.Fatalf("erwartet ready, erhalten %+v", ev)
	}
	var r ReadyEvent
	json.Unmarshal([]byte(ev.Data), &r)
	if ev.ID != strconv.FormatInt(r.LastID, 10) {
		s.t.Fatalf("ready: id %q != last_id %d", ev.ID, r.LastID)
	}
	return r
}

func (s *stream) expectClosed() {
	s.t.Helper()
	for {
		select {
		case ev, ok := <-s.ch:
			if !ok {
				return
			}
			if ev.Comment == "" {
				s.t.Fatalf("Ende erwartet, erhalten %+v", ev)
			}
		case <-time.After(3 * time.Second):
			s.t.Fatal("Stream wurde nicht geschlossen")
		}
	}
}

// ---- Tests ----

func TestUnauthorized(t *testing.T) {
	e := newEnv(t)
	c, tok := e.token("pc")
	e.broker.RevokeClient(context.Background(), c.ID)
	for name, token := range map[string]string{"ohne": "", "falsch": "mld_falsch", "gesperrt": tok} {
		resp := e.get(token, "")
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: Status %d, erwartet 401", name, resp.StatusCode)
		}
	}
	if e.hub.Len() != 0 {
		t.Fatal("abgelehnte Anfragen dürfen keine Verbindung belegen")
	}
}

func TestLiveBroadcastToAllClients(t *testing.T) {
	e := newEnv(t)
	_, tokA := e.token("a")
	_, tokB := e.token("b")
	a := openStream(t, e.get(tokA, ""))
	b := openStream(t, e.get(tokB, ""))
	a.ready()
	b.ready()

	sent := e.publish("Hallo")
	for _, s := range []*stream{a, b} {
		if m := s.nextMessage(); m.ID != sent.ID || m.Title != "Hallo" || m.Priority != "normal" {
			t.Fatalf("falsche Meldung: %+v", m)
		}
	}
}

func TestNewClientGetsNoHistoryButCurrentID(t *testing.T) {
	e := newEnv(t)
	_, tok := e.token("pc")
	e.publish("alt 1")
	last := e.publish("alt 2")

	s := openStream(t, e.get(tok, ""))
	r := s.ready()
	if r.LastID != last.ID || r.Replayed != 0 {
		t.Fatalf("ready = %+v, erwartet last_id %d ohne Nachlieferung", r, last.ID)
	}
	n := e.publish("neu")
	if m := s.nextMessage(); m.ID != n.ID {
		t.Fatalf("erwartet %d, erhalten %d", n.ID, m.ID)
	}
}

func TestLastEventIDReplaysMissedMessages(t *testing.T) {
	e := newEnv(t)
	_, tok := e.token("pc")
	var ids []int64
	for i := 1; i <= 5; i++ {
		ids = append(ids, e.publish(fmt.Sprintf("m%d", i)).ID)
	}

	s := openStream(t, e.get(tok, strconv.FormatInt(ids[1], 10)))
	for _, want := range ids[2:] {
		if m := s.nextMessage(); m.ID != want {
			t.Fatalf("Nachlieferung: erwartet %d, erhalten %d", want, m.ID)
		}
	}
	if r := s.ready(); r.LastID != ids[4] || r.Replayed != 3 {
		t.Fatalf("ready = %+v", r)
	}
	live := e.publish("live")
	if m := s.nextMessage(); m.ID != live.ID {
		t.Fatalf("live: erwartet %d, erhalten %d", live.ID, m.ID)
	}
}

func TestLastEventIDUpToDate(t *testing.T) {
	e := newEnv(t)
	_, tok := e.token("pc")
	m := e.publish("x")
	s := openStream(t, e.get(tok, strconv.FormatInt(m.ID, 10)))
	if r := s.ready(); r.Replayed != 0 || r.LastID != m.ID {
		t.Fatalf("ready = %+v", r)
	}
}

func TestLastEventIDBeyondKnownResets(t *testing.T) {
	e := newEnv(t)
	_, tok := e.token("pc")
	m := e.publish("x")
	s := openStream(t, e.get(tok, "9999"))
	if r := s.ready(); r.LastID != m.ID {
		t.Fatalf("bei unbekannt hoher ID muss auf %d zurückgesetzt werden, ready = %+v", m.ID, r)
	}
	n := e.publish("y")
	if got := s.nextMessage(); got.ID != n.ID {
		t.Fatalf("erwartet %d, erhalten %d", n.ID, got.ID)
	}
}

func TestInvalidLastEventID(t *testing.T) {
	e := newEnv(t)
	_, tok := e.token("pc")
	resp := e.get(tok, "abc")
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("Status %d, erwartet 400", resp.StatusCode)
	}
}

func TestReplayIsCapped(t *testing.T) {
	e := newEnv(t, func(h *Handler) { h.ReplayMax = 3 })
	_, tok := e.token("pc")
	var last int64
	for i := 0; i < 10; i++ {
		last = e.publish("m").ID
	}
	s := openStream(t, e.get(tok, "0"))
	for want := last - 2; want <= last; want++ {
		if m := s.nextMessage(); m.ID != want {
			t.Fatalf("erwartet die neuesten 3, bekam %d statt %d", m.ID, want)
		}
	}
	if r := s.ready(); r.Replayed != 3 {
		t.Fatalf("ready = %+v", r)
	}
}

// Meldungen, die zwischen Anmeldung am Hub und Lesen der DB veröffentlicht
// werden, landen in Nachlieferung UND Warteschlange. Sie dürfen genau einmal
// und in Reihenfolge ankommen.
func TestReplayLiveHandoverNoDuplicatesNoGaps(t *testing.T) {
	var e *env
	e = newEnv(t, func(h *Handler) {
		h.afterSubscribe = func() {
			e.publish("im Übergang 1")
			e.publish("im Übergang 2")
		}
	})
	_, tok := e.token("pc")
	first := e.publish("vorher")

	s := openStream(t, e.get(tok, "0"))
	var got []int64
	for i := 0; i < 3; i++ {
		got = append(got, s.nextMessage().ID)
	}
	if r := s.ready(); r.LastID != first.ID+2 {
		t.Fatalf("ready = %+v", r)
	}
	after := e.publish("danach")
	got = append(got, s.nextMessage().ID)

	want := []int64{first.ID, first.ID + 1, first.ID + 2, after.ID}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("erhalten %v, erwartet %v", got, want)
	}
	// Nichts Weiteres (insbesondere keine Duplikate) in der Leitung.
	select {
	case ev := <-s.ch:
		t.Fatalf("unerwartetes Event %+v", ev)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestHeartbeat(t *testing.T) {
	e := newEnv(t, func(h *Handler) { h.Heartbeat = 30 * time.Millisecond })
	_, tok := e.token("pc")
	s := openStream(t, e.get(tok, ""))
	s.ready()
	for i := 0; i < 2; i++ {
		if ev := s.next(); ev.Comment != "ping" {
			t.Fatalf("erwartet ': ping', erhalten %+v", ev)
		}
	}
}

func TestClientCloseRemovesConnection(t *testing.T) {
	e := newEnv(t, func(h *Handler) { h.Heartbeat = 20 * time.Millisecond })
	_, tok := e.token("pc")
	resp := e.get(tok, "")
	s := openStream(t, resp)
	s.ready()
	e.waitConns(1)
	resp.Body.Close()
	e.waitConns(0)
}

func TestRevokeDisconnectsLiveStream(t *testing.T) {
	e := newEnv(t)
	c, tok := e.token("pc")
	s := openStream(t, e.get(tok, ""))
	s.ready()
	if n, err := e.broker.RevokeClient(context.Background(), c.ID); err != nil || n != 1 {
		t.Fatalf("RevokeClient: n=%d err=%v", n, err)
	}
	s.expectClosed()
	e.waitConns(0)
	resp := e.get(tok, "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("gesperrtes Token: Status %d", resp.StatusCode)
	}
}

func TestSlowClientIsDisconnected(t *testing.T) {
	release := make(chan struct{})
	e := newEnv(t, func(h *Handler) { h.beforeLoop = func() { <-release } })
	_, tokSlow := e.token("langsam")
	slow := openStream(t, e.get(tokSlow, ""))
	slow.ready()
	e.waitConns(1)

	// Der Handler hängt vor seiner Schleife: die 17. Meldung passt nicht
	// mehr in die Warteschlange (16), der Client wird getrennt.
	pub := func() broker.Result {
		r, err := e.broker.Publish(context.Background(), "m", "", "normal")
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for i := 0; i < 16; i++ {
		if r := pub(); r.Dropped != 0 {
			t.Fatalf("zu früh getrennt bei %d", i+1)
		}
	}
	if r := pub(); r.Dropped != 1 {
		t.Fatal("volle Warteschlange muss zur Trennung führen")
	}
	e.waitConns(0)
	close(release)
	slow.expectClosed()

	// Beim Neuverbinden holt er alles per Last-Event-ID nach.
	again := openStream(t, e.get(tokSlow, "0"))
	for i := 0; i < 17; i++ {
		again.nextMessage()
	}
	if r := again.ready(); r.Replayed != 17 {
		t.Fatalf("ready = %+v", r)
	}
}

func TestReconnectRateLimitPerToken(t *testing.T) {
	e := newEnv(t, func(h *Handler) { h.Reconnect = ratelimit.New[int64](2, time.Minute) })
	_, tokA := e.token("a")
	_, tokB := e.token("b")
	for i := 0; i < 2; i++ {
		resp := e.get(tokA, "")
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("Versuch %d: Status %d", i+1, resp.StatusCode)
		}
	}
	resp := e.get(tokA, "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("3. Versuch: Status %d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	resp = e.get(tokB, "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("anderes Token betroffen: Status %d", resp.StatusCode)
	}
}

func TestAuthFailuresAreLimitedPerIP(t *testing.T) {
	e := newEnv(t, func(h *Handler) { h.AuthFail = ratelimit.New[string](2, time.Minute) })
	_, tok := e.token("pc")
	for i := 0; i < 2; i++ {
		resp := e.get("mld_falsch", "")
		resp.Body.Close()
	}
	resp := e.get(tok, "") // selbst ein gültiges Token wird nun gebremst
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("Status %d, erwartet 429", resp.StatusCode)
	}
}

func TestMaxConnections(t *testing.T) {
	e := newEnv(t)
	e.hub = hub.New(1, 16)
	e.handler.Hub = e.hub
	_, tok := e.token("pc")
	s := openStream(t, e.get(tok, ""))
	s.ready()
	resp := e.get(tok, "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("Status %d, erwartet 503", resp.StatusCode)
	}
	e.hub.Close()
}
