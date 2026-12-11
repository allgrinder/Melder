// Package hub verteilt neue Meldungen an alle verbundenen Clients.
//
// Jede Verbindung hat eine Warteschlange fester Größe. Publish wartet nie:
// ist die Warteschlange eines Clients voll, wird er sofort getrennt und holt
// die verpassten Meldungen beim Neuverbinden per Last-Event-ID nach.
package hub

import (
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/allgrinder/melder/server/internal/store"
)

var (
	// ErrTooManyConnections: die maximale Anzahl Verbindungen ist erreicht.
	ErrTooManyConnections = errors.New("hub: zu viele Verbindungen")
	// ErrClosed: der Hub wird gerade beendet.
	ErrClosed = errors.New("hub: beendet")
)

// Gründe für eine Trennung durch den Hub.
const (
	ReasonQueueFull = "queue_full"
	ReasonRevoked   = "revoked"
	ReasonShutdown  = "shutdown"
)

// Info beschreibt eine Verbindung für die Admin-Übersicht.
type Info struct {
	ConnID      uint64
	ClientID    int64
	Name        string
	RemoteAddr  string
	ConnectedAt time.Time
	Queued      int
}

// Subscriber ist eine einzelne Verbindung.
type Subscriber struct {
	info   Info
	ch     chan store.Message
	done   chan struct{}
	once   sync.Once
	reason string // gesetzt vor close(done), danach nur lesen
}

// Messages liefert neue Meldungen. Der Kanal wird nie geschlossen;
// das Ende signalisiert Done.
func (s *Subscriber) Messages() <-chan store.Message { return s.ch }

// Done wird geschlossen, wenn der Hub die Verbindung trennt.
func (s *Subscriber) Done() <-chan struct{} { return s.done }

// Reason liefert nach Done den Grund der Trennung.
func (s *Subscriber) Reason() string {
	select {
	case <-s.done:
		return s.reason
	default:
		return ""
	}
}

// ConnID ist die eindeutige Nummer der Verbindung.
func (s *Subscriber) ConnID() uint64 { return s.info.ConnID }

func (s *Subscriber) kick(reason string) {
	s.once.Do(func() {
		s.reason = reason
		close(s.done)
	})
}

// Hub verwaltet alle Verbindungen.
type Hub struct {
	mu        sync.Mutex
	subs      map[uint64]*Subscriber
	nextID    uint64
	closed    bool
	maxConns  int
	queueSize int

	// OnKick wird (außerhalb der Sperre) aufgerufen, wenn der Hub eine
	// Verbindung trennt. Optional, z. B. für Logging.
	OnKick func(Info, string)
}

// New erzeugt einen Hub mit maxConns Verbindungen (0 = unbegrenzt) und
// Warteschlangen der Größe queueSize.
func New(maxConns, queueSize int) *Hub {
	if queueSize < 1 {
		queueSize = 1
	}
	return &Hub{subs: make(map[uint64]*Subscriber), maxConns: maxConns, queueSize: queueSize}
}

// Subscribe meldet eine neue Verbindung an.
func (h *Hub) Subscribe(clientID int64, name, remoteAddr string) (*Subscriber, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, ErrClosed
	}
	if h.maxConns > 0 && len(h.subs) >= h.maxConns {
		return nil, ErrTooManyConnections
	}
	h.nextID++
	s := &Subscriber{
		info: Info{
			ConnID:      h.nextID,
			ClientID:    clientID,
			Name:        name,
			RemoteAddr:  remoteAddr,
			ConnectedAt: time.Now(),
		},
		ch:   make(chan store.Message, h.queueSize),
		done: make(chan struct{}),
	}
	h.subs[s.info.ConnID] = s
	return s, nil
}

// Unsubscribe entfernt eine Verbindung. Mehrfacher Aufruf ist erlaubt.
func (h *Hub) Unsubscribe(s *Subscriber) {
	h.mu.Lock()
	delete(h.subs, s.info.ConnID)
	h.mu.Unlock()
}

// Publish verteilt m an alle Verbindungen, ohne je zu warten. Verbindungen
// mit voller Warteschlange werden getrennt. Rückgabe: Anzahl zugestellter
// und getrennter Verbindungen.
func (h *Hub) Publish(m store.Message) (delivered, dropped int) {
	var kicked []*Subscriber
	h.mu.Lock()
	for id, s := range h.subs {
		select {
		case s.ch <- m:
			delivered++
		default:
			delete(h.subs, id)
			kicked = append(kicked, s)
		}
	}
	h.mu.Unlock()
	h.kickAll(kicked, ReasonQueueFull)
	return delivered, len(kicked)
}

// DisconnectClient trennt alle Verbindungen eines Clients (z. B. nach Sperrung).
func (h *Hub) DisconnectClient(clientID int64) int {
	var kicked []*Subscriber
	h.mu.Lock()
	for id, s := range h.subs {
		if s.info.ClientID == clientID {
			delete(h.subs, id)
			kicked = append(kicked, s)
		}
	}
	h.mu.Unlock()
	h.kickAll(kicked, ReasonRevoked)
	return len(kicked)
}

// Close trennt alle Verbindungen und nimmt keine neuen mehr an.
func (h *Hub) Close() {
	h.mu.Lock()
	h.closed = true
	kicked := make([]*Subscriber, 0, len(h.subs))
	for id, s := range h.subs {
		delete(h.subs, id)
		kicked = append(kicked, s)
	}
	h.mu.Unlock()
	h.kickAll(kicked, ReasonShutdown)
}

func (h *Hub) kickAll(subs []*Subscriber, reason string) {
	for _, s := range subs {
		s.kick(reason)
		if h.OnKick != nil {
			h.OnKick(s.info, reason)
		}
	}
}

// Len liefert die Anzahl aktiver Verbindungen.
func (h *Hub) Len() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

// Snapshot liefert alle aktiven Verbindungen, älteste zuerst.
func (h *Hub) Snapshot() []Info {
	h.mu.Lock()
	out := make([]Info, 0, len(h.subs))
	for _, s := range h.subs {
		i := s.info
		i.Queued = len(s.ch)
		out = append(out, i)
	}
	h.mu.Unlock()
	sort.Slice(out, func(a, b int) bool { return out[a].ConnID < out[b].ConnID })
	return out
}
