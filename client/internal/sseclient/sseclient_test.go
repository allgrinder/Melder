package sseclient

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allgrinder/melder/client/internal/backoff"
)

// recorder sammelt alle Handler-Aufrufe.
type recorder struct {
	mu       sync.Mutex
	statuses []Status
	batches  [][]Message
	replays  []bool
	ids      []int64
	changed  chan struct{}
}

func newRecorder() *recorder { return &recorder{changed: make(chan struct{}, 1000)} }

func (r *recorder) note() { r.changed <- struct{}{} }
func (r *recorder) OnStatus(s Status) {
	r.mu.Lock()
	r.statuses = append(r.statuses, s)
	r.mu.Unlock()
	r.note()
}
func (r *recorder) OnMessages(m []Message, replay bool) {
	r.mu.Lock()
	r.batches = append(r.batches, m)
	r.replays = append(r.replays, replay)
	r.mu.Unlock()
	r.note()
}
func (r *recorder) OnLastEventID(id int64) {
	r.mu.Lock()
	r.ids = append(r.ids, id)
	r.mu.Unlock()
	r.note()
}

// waitFor wartet, bis cond (unter Sperre geprüft) erfüllt ist.
func (r *recorder) waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		r.mu.Lock()
		ok := cond()
		r.mu.Unlock()
		if ok {
			return
		}
		select {
		case <-r.changed:
		case <-deadline:
			t.Fatalf("Zeitüberschreitung: %s", what)
		}
	}
}

func (r *recorder) countState(s State) int {
	n := 0
	for _, st := range r.statuses {
		if st.State == s {
			n++
		}
	}
	return n
}

// fakeServer ruft für jede Verbindung handle(nr, request, writer) auf.
type fakeServer struct {
	mu      sync.Mutex
	headers []http.Header
	handle  func(n int, w http.ResponseWriter, r *http.Request)
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.headers = append(f.headers, r.Header.Clone())
	n := len(f.headers)
	f.mu.Unlock()
	f.handle(n, w, r)
}

func (f *fakeServer) header(i int) http.Header {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.headers[i]
}

func (f *fakeServer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.headers)
}

func stream(w http.ResponseWriter, chunks ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, c := range chunks {
		io.WriteString(w, c)
		w.(http.Flusher).Flush()
	}
}

func msgEvent(id int64, title string) string {
	return fmt.Sprintf("id: %d\nevent: message\ndata: {\"id\":%d,\"title\":%q,\"priority\":\"normal\"}\n\n", id, id, title)
}

func readyEvent(id int64) string {
	return fmt.Sprintf("id: %d\nevent: ready\ndata: {\"last_id\":%d,\"replayed\":0}\n\n", id, id)
}

func start(t *testing.T, f *fakeServer, mod func(*Client)) (*Client, *recorder) {
	t.Helper()
	srv := httptest.NewServer(f)
	rec := newRecorder()
	c := New(srv.URL+"/events", "mld_test", rec, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.Backoff = backoff.Policy{Min: 10 * time.Millisecond, Max: 50 * time.Millisecond}
	if mod != nil {
		mod(c)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		srv.CloseClientConnections()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("Run endet nicht nach Abbruch")
		}
		srv.Close()
	})
	return c, rec
}

func block(r *http.Request) { <-r.Context().Done() }

func TestParserFormats(t *testing.T) {
	rec := newRecorder()
	c := &Client{Handler: rec, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	p := &parser{c: c, ready: true}
	lines := strings.Split(": ping\r\nid: 7\r\nevent: message\r\nfoo: ignoriert\r\ndata: {\"id\":7,\r\ndata:\"title\":\"a\"}\r\n\r\n", "\n")
	for _, l := range lines {
		if err := p.line(l); err != nil {
			t.Fatal(err)
		}
	}
	if len(rec.batches) != 1 || rec.batches[0][0].Title != "a" || rec.ids[0] != 7 {
		t.Fatalf("mehrzeiliges data/CRLF nicht korrekt: %+v %v", rec.batches, rec.ids)
	}
}

func TestLiveMessages(t *testing.T) {
	f := &fakeServer{handle: func(n int, w http.ResponseWriter, r *http.Request) {
		stream(w, "retry: 5000\n\n", readyEvent(3), msgEvent(4, "eins"), msgEvent(5, "zwei"))
		block(r)
	}}
	c, rec := start(t, f, nil)
	rec.waitFor(t, "zwei Meldungen", func() bool { return len(rec.batches) == 2 })
	if rec.replays[0] || rec.batches[1][0].Title != "zwei" {
		t.Fatalf("falsch: %+v", rec.batches)
	}
	if got := fmt.Sprint(rec.ids); got != "[3 4 5]" {
		t.Fatalf("gespeicherte IDs %s", got)
	}
	if h := f.header(0); h.Get("Authorization") != "Bearer mld_test" || h.Get("Last-Event-ID") != "" {
		t.Fatalf("Header der Erstverbindung: %v", h)
	}
	_ = c
}

func TestReconnectSendsLastEventIDAndBatchesReplay(t *testing.T) {
	f := &fakeServer{}
	f.handle = func(n int, w http.ResponseWriter, r *http.Request) {
		switch n {
		case 1:
			stream(w, readyEvent(0)) // leerer Server; dann Verbindung weg
		case 2:
			stream(w, msgEvent(1, "a"), msgEvent(2, "b"), readyEvent(2))
			block(r)
		}
	}
	_, rec := start(t, f, nil)
	rec.waitFor(t, "Nachlieferung", func() bool { return len(rec.batches) == 1 })
	if f.header(1).Get("Last-Event-ID") != "0" {
		t.Fatalf("nach ready mit ID 0 muss Last-Event-ID: 0 gesendet werden, war %q", f.header(1).Get("Last-Event-ID"))
	}
	if !rec.replays[0] || len(rec.batches[0]) != 2 {
		t.Fatalf("Nachlieferung muss gesammelt kommen: %+v", rec.batches)
	}
	if got := fmt.Sprint(rec.ids); got != "[0 2]" {
		t.Fatalf("IDs %s", got)
	}
}

func TestInterruptedReplayDoesNotAdvanceID(t *testing.T) {
	f := &fakeServer{}
	f.handle = func(n int, w http.ResponseWriter, r *http.Request) {
		switch n {
		case 1:
			stream(w, readyEvent(5))
		case 2:
			stream(w, msgEvent(6, "x")) // Abbruch vor ready
		default:
			stream(w, msgEvent(6, "x"), readyEvent(6))
			block(r)
		}
	}
	_, rec := start(t, f, nil)
	rec.waitFor(t, "dritte Verbindung", func() bool { return len(rec.batches) == 1 })
	if f.header(2).Get("Last-Event-ID") != "5" {
		t.Fatalf("abgebrochene Nachlieferung darf die ID nicht erhöhen: %q", f.header(2).Get("Last-Event-ID"))
	}
	if rec.batches[0][0].ID != 6 {
		t.Fatalf("%+v", rec.batches)
	}
}

func TestWatchdogReconnects(t *testing.T) {
	f := &fakeServer{handle: func(n int, w http.ResponseWriter, r *http.Request) {
		stream(w, readyEvent(1)) // danach Funkstille
		block(r)
	}}
	start(t, f, func(c *Client) { c.Watchdog = 150 * time.Millisecond })
	deadline := time.Now().Add(3 * time.Second)
	for f.count() < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if f.count() < 3 {
		t.Fatalf("Watchdog hat nicht neu verbunden (%d Verbindungen)", f.count())
	}
}

func TestHeartbeatKeepsConnectionAlive(t *testing.T) {
	f := &fakeServer{handle: func(n int, w http.ResponseWriter, r *http.Request) {
		stream(w, readyEvent(1))
		for {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(50 * time.Millisecond):
				stream(w, ": ping\n\n")
			}
		}
	}}
	start(t, f, func(c *Client) { c.Watchdog = 150 * time.Millisecond })
	time.Sleep(600 * time.Millisecond)
	if f.count() != 1 {
		t.Fatalf("Heartbeat muss den Watchdog zurücksetzen; %d Verbindungen", f.count())
	}
}

func TestUnauthorizedWaitsLong(t *testing.T) {
	f := &fakeServer{handle: func(n int, w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nein", http.StatusUnauthorized)
	}}
	_, rec := start(t, f, func(c *Client) { c.UnauthorizedWait = time.Hour })
	rec.waitFor(t, "Unauthorized", func() bool { return rec.countState(Unauthorized) == 1 })
	time.Sleep(100 * time.Millisecond)
	if f.count() != 1 {
		t.Fatalf("bei 401 nicht sofort erneut versuchen (%d Versuche)", f.count())
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if last := rec.statuses[len(rec.statuses)-1]; last.RetryIn != time.Hour {
		t.Fatalf("RetryIn %v", last.RetryIn)
	}
}

func TestRetryAfterHonoured(t *testing.T) {
	f := &fakeServer{handle: func(n int, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7")
		http.Error(w, "langsam", http.StatusTooManyRequests)
	}}
	_, rec := start(t, f, nil)
	rec.waitFor(t, "getrennt", func() bool { return rec.countState(Disconnected) == 1 })
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if last := rec.statuses[len(rec.statuses)-1]; last.RetryIn != 7*time.Second {
		t.Fatalf("Retry-After ignoriert: %v", last.RetryIn)
	}
}

func TestBackoffGrows(t *testing.T) {
	f := &fakeServer{handle: func(n int, w http.ResponseWriter, r *http.Request) {
		http.Error(w, "kaputt", http.StatusInternalServerError)
	}}
	_, rec := start(t, f, func(c *Client) {
		c.Backoff = backoff.Policy{Min: 10 * time.Millisecond, Max: time.Second, Rand: func() float64 { return 0.99 }}
	})
	rec.waitFor(t, "4 Fehlversuche", func() bool { return rec.countState(Disconnected) >= 4 })
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var waits []time.Duration
	for _, s := range rec.statuses {
		if s.State == Disconnected {
			waits = append(waits, s.RetryIn)
		}
	}
	for i := 1; i < 4; i++ {
		if waits[i] <= waits[i-1] {
			t.Fatalf("Wartezeit wächst nicht: %v", waits)
		}
	}
}

func TestReconnectSkipsWait(t *testing.T) {
	f := &fakeServer{handle: func(n int, w http.ResponseWriter, r *http.Request) {
		if n == 1 {
			http.Error(w, "kaputt", http.StatusInternalServerError)
			return
		}
		stream(w, readyEvent(1))
		block(r)
	}}
	c, rec := start(t, f, func(c *Client) { c.Backoff = backoff.Policy{Min: time.Hour, Max: time.Hour} })
	rec.waitFor(t, "getrennt", func() bool { return rec.countState(Disconnected) == 1 })
	c.Reconnect() // z. B. nach dem Aufwachen
	rec.waitFor(t, "verbunden", func() bool { return rec.countState(Connected) == 1 })

	c.Reconnect() // bestehende Verbindung kappen und sofort neu
	deadline := time.Now().Add(3 * time.Second)
	for f.count() < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if f.count() != 3 {
		t.Fatalf("%d Verbindungen, erwartet 3", f.count())
	}
}

func TestWrongContentType(t *testing.T) {
	f := &fakeServer{handle: func(n int, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html>Login-Seite eines Proxys</html>")
	}}
	_, rec := start(t, f, nil)
	rec.waitFor(t, "Fehler", func() bool { return rec.countState(Disconnected) >= 1 })
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, s := range rec.statuses {
		if s.State == Disconnected && !strings.Contains(s.Err.Error(), "Content-Type") {
			t.Fatalf("Fehler %v", s.Err)
		}
	}
}
