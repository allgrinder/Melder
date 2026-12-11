// Package sse stellt den Endpunkt GET /events bereit.
package sse

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/allgrinder/melder/server/internal/hub"
	"github.com/allgrinder/melder/server/internal/ratelimit"
	"github.com/allgrinder/melder/server/internal/store"
)

// Handler bedient GET /events.
type Handler struct {
	Store *store.Store
	Hub   *hub.Hub

	// Reconnect begrenzt Neuverbindungen pro Client-Token.
	Reconnect *ratelimit.Limiter[int64]
	// AuthFail begrenzt fehlgeschlagene Anmeldungen pro IP.
	AuthFail *ratelimit.Limiter[string]

	Heartbeat    time.Duration // Abstand der ": ping"-Kommentare
	WriteTimeout time.Duration // Frist pro Schreibvorgang
	ReplayMax    int           // höchstens so viele verpasste Meldungen nachliefern
	RetryMs      int           // an Clients gemeldete Wartezeit (retry:)

	ClientIP func(*http.Request) string
	Log      *slog.Logger

	// Test-Haken: zwischen Anmeldung am Hub und Nachlieferung bzw. vor der
	// Hauptschleife.
	afterSubscribe func()
	beforeLoop     func()
}

// ReadyEvent ist der Inhalt des "ready"-Events nach der Nachlieferung.
type ReadyEvent struct {
	LastID   int64 `json:"last_id"`
	Replayed int   `json:"replayed"`
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ip := h.ClientIP(r)

	if blocked, wait := h.AuthFail.Exhausted(ip); blocked {
		tooMany(w, wait)
		return
	}
	token, ok := bearer(r)
	if !ok {
		h.AuthFail.Allow(ip)
		unauthorized(w)
		return
	}
	client, err := h.Store.ClientByToken(ctx, token)
	if errors.Is(err, store.ErrNotFound) || (err == nil && client.Revoked()) {
		h.AuthFail.Allow(ip)
		h.Log.Info("SSE-Anmeldung abgelehnt", "ip", ip, "revoked", err == nil)
		unauthorized(w)
		return
	}
	if err != nil {
		h.Log.Error("Token-Prüfung", "err", err)
		http.Error(w, "interner Fehler", http.StatusInternalServerError)
		return
	}

	if ok, wait := h.Reconnect.Allow(client.ID); !ok {
		h.Log.Info("zu viele Neuverbindungen", "client", client.Name, "ip", ip)
		tooMany(w, wait)
		return
	}

	lastID, hasLastID, err := lastEventID(r)
	if err != nil {
		http.Error(w, "ungültige Last-Event-ID", http.StatusBadRequest)
		return
	}

	sub, err := h.Hub.Subscribe(client.ID, client.Name, ip)
	if err != nil {
		w.Header().Set("Retry-After", "30")
		http.Error(w, "Server ausgelastet", http.StatusServiceUnavailable)
		return
	}
	defer h.Hub.Unsubscribe(sub)

	log := h.Log.With("client", client.Name, "conn", sub.ConnID(), "ip", ip)
	log.Info("verbunden", "last_event_id", lastID)
	h.touch(client.ID)
	defer func() {
		log.Info("getrennt", "reason", sub.Reason())
		h.touch(client.ID)
	}()

	if h.afterSubscribe != nil {
		h.afterSubscribe()
	}

	// Erst NACH der Anmeldung am Hub die Datenbank lesen: Alles, was danach
	// gespeichert wird, kommt garantiert über die Warteschlange. Was doppelt
	// ankommt (id <= cursor), wird unten verworfen.
	var backlog []store.Message
	cursor, err := h.Store.MaxMessageID(ctx)
	if err == nil && hasLastID && lastID <= cursor {
		cursor = lastID
		backlog, err = h.Store.MessagesAfter(ctx, lastID, h.ReplayMax)
		if len(backlog) > 0 {
			cursor = backlog[len(backlog)-1].ID
		}
	}
	// Ohne Last-Event-ID (neuer Client) oder mit einer ID jenseits des
	// Bekannten (z. B. nach Zurücksetzen der DB) gibt es keine Historie;
	// der Client erfährt über "ready" den aktuellen Stand.
	if err != nil {
		log.Error("Nachlieferung lesen", "err", err)
		http.Error(w, "interner Fehler", http.StatusInternalServerError)
		return
	}

	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream; charset=utf-8")
	hdr.Set("Cache-Control", "no-cache, no-store")
	hdr.Set("X-Accel-Buffering", "no") // Nginx: nicht puffern
	w.WriteHeader(http.StatusOK)

	sw := &streamWriter{w: w, rc: http.NewResponseController(w), timeout: h.WriteTimeout}

	var buf bytes.Buffer
	if h.RetryMs > 0 {
		fmt.Fprintf(&buf, "retry: %d\n\n", h.RetryMs)
	}
	for _, m := range backlog {
		writeMessage(&buf, m)
	}
	ready, _ := json.Marshal(ReadyEvent{LastID: cursor, Replayed: len(backlog)})
	fmt.Fprintf(&buf, "id: %d\nevent: ready\ndata: %s\n\n", cursor, ready)
	if err := sw.send(buf.Bytes()); err != nil {
		log.Info("Schreiben fehlgeschlagen", "err", err)
		return
	}

	if h.beforeLoop != nil {
		h.beforeLoop()
	}
	ticker := time.NewTicker(h.Heartbeat)
	defer ticker.Stop()
	ping := []byte(": ping\n\n")
	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.Done():
			return
		case m := <-sub.Messages():
			select {
			case <-sub.Done():
				return // getrennt: nichts mehr schreiben, Client holt per Last-Event-ID nach
			default:
			}
			if m.ID <= cursor {
				continue // schon nachgeliefert
			}
			buf.Reset()
			writeMessage(&buf, m)
			if err := sw.send(buf.Bytes()); err != nil {
				log.Info("Schreiben fehlgeschlagen", "err", err)
				return
			}
			cursor = m.ID
		case <-ticker.C:
			if err := sw.send(ping); err != nil {
				log.Info("Heartbeat fehlgeschlagen", "err", err)
				return
			}
		}
	}
}

func (h *Handler) touch(id int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.Store.TouchClient(ctx, id); err != nil {
		h.Log.Warn("last_seen aktualisieren", "err", err)
	}
}

// writeMessage schreibt eine Meldung im SSE-Format. JSON enthält keine
// Zeilenumbrüche, passt also in eine data:-Zeile.
func writeMessage(buf *bytes.Buffer, m store.Message) {
	data, _ := json.Marshal(m)
	fmt.Fprintf(buf, "id: %d\nevent: message\ndata: %s\n\n", m.ID, data)
}

// streamWriter schreibt mit Frist und leert danach sofort den Puffer.
type streamWriter struct {
	w       http.ResponseWriter
	rc      *http.ResponseController
	timeout time.Duration
}

func (s *streamWriter) send(b []byte) error {
	if s.timeout > 0 {
		if err := s.rc.SetWriteDeadline(time.Now().Add(s.timeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
	}
	if _, err := s.w.Write(b); err != nil {
		return err
	}
	return s.rc.Flush()
}

func bearer(r *http.Request) (string, bool) {
	a := r.Header.Get("Authorization")
	const p = "Bearer "
	if len(a) <= len(p) || !strings.EqualFold(a[:len(p)], p) {
		return "", false
	}
	t := strings.TrimSpace(a[len(p):])
	return t, t != ""
}

// lastEventID liest die Last-Event-ID aus dem Header (oder ?lastEventId=).
func lastEventID(r *http.Request) (int64, bool, error) {
	v := r.Header.Get("Last-Event-ID")
	if v == "" {
		v = r.URL.Query().Get("lastEventId")
	}
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false, nil
	}
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil || id < 0 {
		return 0, false, errors.New("ungültig")
	}
	return id, true, nil
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="melder"`)
	http.Error(w, "nicht autorisiert", http.StatusUnauthorized)
}

func tooMany(w http.ResponseWriter, wait time.Duration) {
	secs := int(math.Ceil(wait.Seconds()))
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	http.Error(w, "zu viele Anfragen", http.StatusTooManyRequests)
}
