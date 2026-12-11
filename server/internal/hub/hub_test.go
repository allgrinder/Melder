package hub

import (
	"sync"
	"testing"
	"time"

	"github.com/allgrinder/melder/server/internal/store"
)

func msg(id int64) store.Message { return store.Message{ID: id, Title: "t"} }

func recv(t *testing.T, s *Subscriber) store.Message {
	t.Helper()
	select {
	case m := <-s.Messages():
		return m
	case <-time.After(time.Second):
		t.Fatal("keine Meldung erhalten")
		return store.Message{}
	}
}

func isDone(s *Subscriber) bool {
	select {
	case <-s.Done():
		return true
	default:
		return false
	}
}

func TestBroadcastReachesAllInOrder(t *testing.T) {
	h := New(0, 16)
	var subs []*Subscriber
	for i := 0; i < 3; i++ {
		s, err := h.Subscribe(int64(i), "c", "ip")
		if err != nil {
			t.Fatal(err)
		}
		subs = append(subs, s)
	}
	for id := int64(1); id <= 5; id++ {
		if d, x := h.Publish(msg(id)); d != 3 || x != 0 {
			t.Fatalf("Publish(%d) = %d zugestellt, %d getrennt; erwartet 3/0", id, d, x)
		}
	}
	for _, s := range subs {
		for id := int64(1); id <= 5; id++ {
			if got := recv(t, s).ID; got != id {
				t.Fatalf("Reihenfolge: erwartet %d, erhalten %d", id, got)
			}
		}
	}
}

func TestFullQueueDisconnectsOnlySlowClient(t *testing.T) {
	h := New(0, 16)
	slow, _ := h.Subscribe(1, "langsam", "")
	fast, _ := h.Subscribe(2, "schnell", "")

	var got []int64
	for id := int64(1); id <= 20; id++ {
		h.Publish(msg(id))
		got = append(got, recv(t, fast).ID) // schneller Client liest sofort
		if id <= 16 && isDone(slow) {
			t.Fatalf("langsamer Client zu früh getrennt (nach %d)", id)
		}
	}

	if !isDone(slow) {
		t.Fatal("langsamer Client mit voller Warteschlange wurde nicht getrennt")
	}
	if slow.Reason() != ReasonQueueFull {
		t.Fatalf("Grund = %q, erwartet %q", slow.Reason(), ReasonQueueFull)
	}
	if isDone(fast) {
		t.Fatal("schneller Client darf nicht getrennt werden")
	}
	if len(got) != 20 {
		t.Fatalf("schneller Client erhielt %d von 20 Meldungen", len(got))
	}
	if h.Len() != 1 {
		t.Fatalf("Hub hat %d Verbindungen, erwartet 1", h.Len())
	}
	// Die 16 gepufferten Meldungen bleiben lesbar, mehr nicht.
	if n := len(slow.Messages()); n != 16 {
		t.Fatalf("Warteschlange des langsamen Clients: %d, erwartet 16", n)
	}
}

func TestPublishNeverBlocks(t *testing.T) {
	h := New(0, 1)
	for i := 0; i < 100; i++ {
		h.Subscribe(int64(i), "", "") // niemand liest
	}
	done := make(chan struct{})
	go func() {
		for id := int64(1); id <= 1000; id++ {
			h.Publish(msg(id))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Publish blockiert")
	}
	if h.Len() != 0 {
		t.Fatalf("alle 100 nicht lesenden Clients hätten getrennt werden müssen, übrig: %d", h.Len())
	}
}

func TestMaxConnections(t *testing.T) {
	h := New(2, 16)
	a, _ := h.Subscribe(1, "", "")
	if _, err := h.Subscribe(1, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Subscribe(1, "", ""); err != ErrTooManyConnections {
		t.Fatalf("erwartet ErrTooManyConnections, erhalten %v", err)
	}
	h.Unsubscribe(a)
	h.Unsubscribe(a) // idempotent
	if _, err := h.Subscribe(1, "", ""); err != nil {
		t.Fatalf("nach Abmelden muss wieder Platz sein: %v", err)
	}
}

func TestDisconnectClient(t *testing.T) {
	h := New(0, 16)
	a1, _ := h.Subscribe(1, "a", "")
	a2, _ := h.Subscribe(1, "a", "")
	b, _ := h.Subscribe(2, "b", "")
	var kicked []string
	h.OnKick = func(i Info, reason string) { kicked = append(kicked, reason) }

	if n := h.DisconnectClient(1); n != 2 {
		t.Fatalf("%d Verbindungen getrennt, erwartet 2", n)
	}
	if !isDone(a1) || !isDone(a2) || isDone(b) {
		t.Fatal("falsche Verbindungen getrennt")
	}
	if a1.Reason() != ReasonRevoked || len(kicked) != 2 {
		t.Fatalf("Grund %q, OnKick %v", a1.Reason(), kicked)
	}
	if d, _ := h.Publish(msg(1)); d != 1 {
		t.Fatalf("nach Sperrung zugestellt an %d, erwartet 1", d)
	}
}

func TestCloseRejectsNewSubscribers(t *testing.T) {
	h := New(0, 16)
	a, _ := h.Subscribe(1, "", "")
	h.Close()
	if !isDone(a) || a.Reason() != ReasonShutdown {
		t.Fatal("Close muss alle Verbindungen trennen")
	}
	if _, err := h.Subscribe(1, "", ""); err != ErrClosed {
		t.Fatalf("erwartet ErrClosed, erhalten %v", err)
	}
}

func TestConcurrentUse(t *testing.T) {
	h := New(0, 16)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s, err := h.Subscribe(int64(i%3), "", "")
			if err != nil {
				return
			}
			for j := 0; j < 50; j++ {
				select {
				case <-s.Messages():
				case <-s.Done():
					return
				case <-time.After(time.Millisecond):
				}
			}
			h.Unsubscribe(s)
		}(i)
	}
	for id := int64(1); id <= 200; id++ {
		h.Publish(msg(id))
		if id%50 == 0 {
			h.DisconnectClient(id % 3)
			h.Snapshot()
		}
	}
	wg.Wait()
}
