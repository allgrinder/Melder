// Package sseclient hält die SSE-Verbindung zum Melder-Server: Neuverbinden
// mit wachsender Wartezeit plus Zufallsanteil, Watchdog und Last-Event-ID.
package sseclient

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/allgrinder/melder/client/internal/backoff"
	"github.com/allgrinder/melder/client/internal/config"
)

// Message ist eine Meldung vom Server.
type Message = config.Message

// State ist der Verbindungszustand.
type State int

const (
	Connecting   State = iota // Verbindungsaufbau läuft
	Connected                 // Stream offen, Nachlieferung abgeschlossen
	Disconnected              // getrennt, nächster Versuch nach RetryIn
	Unauthorized              // Token ungültig oder gesperrt
)

func (s State) String() string {
	switch s {
	case Connecting:
		return "verbinde …"
	case Connected:
		return "verbunden"
	case Unauthorized:
		return "Token ungültig oder gesperrt"
	}
	return "getrennt"
}

// Status beschreibt den Zustand für die Anzeige.
type Status struct {
	State   State
	Err     error
	RetryIn time.Duration
}

// Handler empfängt Ereignisse. Die Methoden werden aus der Goroutine von Run
// aufgerufen und sollten nicht lange blockieren.
type Handler interface {
	OnStatus(Status)
	// OnMessages liefert neue Meldungen: einzeln im Live-Betrieb, gesammelt
	// (replay = true) nach dem Neuverbinden.
	OnMessages(msgs []Message, replay bool)
	// OnLastEventID meldet den neuen Stand, der gespeichert werden soll.
	OnLastEventID(id int64)
}

// Client verbindet sich mit GET /events.
type Client struct {
	URL       string
	Token     string
	UserAgent string
	HTTP      *http.Client

	// Stand für Last-Event-ID; HasLastEventID = false bei Erstverbindung.
	LastEventID    int64
	HasLastEventID bool

	Watchdog         time.Duration // ohne Daten (auch Heartbeat) gilt die Verbindung als tot
	Backoff          backoff.Policy
	UnauthorizedWait time.Duration // Wartezeit bei 401/403

	Handler Handler
	Log     *slog.Logger

	reconnect chan struct{}
}

// New erzeugt einen Client mit Standardwerten.
func New(eventsURL, token string, h Handler, log *slog.Logger) *Client {
	return &Client{
		URL:              eventsURL,
		Token:            token,
		UserAgent:        "Melder-Client",
		HTTP:             &http.Client{Transport: NewTransport(nil)},
		Watchdog:         90 * time.Second,
		Backoff:          backoff.Default(),
		UnauthorizedWait: 10 * time.Minute,
		Handler:          h,
		Log:              log,
		reconnect:        make(chan struct{}, 1),
	}
}

// NewTransport liefert einen sparsamen Transport. proxy = nil heißt
// Proxy aus den Umgebungsvariablen.
func NewTransport(proxy *url.URL) *http.Transport {
	p := http.ProxyFromEnvironment
	if proxy != nil {
		p = http.ProxyURL(proxy)
	}
	return &http.Transport{
		Proxy:                 p,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          1,
		IdleConnTimeout:       30 * time.Second,
	}
}

// Reconnect trennt die aktuelle Verbindung (falls vorhanden) und verbindet
// sofort neu, ohne Wartezeit – z. B. nach dem Aufwachen aus dem Standby.
func (c *Client) Reconnect() {
	select {
	case c.reconnect <- struct{}{}:
	default:
	}
}

// Run hält die Verbindung, bis ctx endet.
func (c *Client) Run(ctx context.Context) {
	if c.reconnect == nil {
		c.reconnect = make(chan struct{}, 1)
	}
	attempt := 0
	for ctx.Err() == nil {
		c.Handler.OnStatus(Status{State: Connecting})

		connCtx, cancel := context.WithCancel(ctx)
		var forced atomic.Bool
		stop, exited := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(exited)
			select {
			case <-c.reconnect:
				forced.Store(true)
				cancel()
			case <-stop:
			}
		}()
		res := c.connect(connCtx)
		close(stop)
		<-exited
		cancel()

		if ctx.Err() != nil {
			return
		}
		if forced.Load() {
			c.Log.Info("Neuverbindung angefordert")
			attempt = 0
			continue
		}
		if res.ready {
			attempt = 0 // Verbindung stand – zügig neu versuchen
		}
		wait := c.Backoff.Delay(attempt)
		attempt++
		st := Status{State: Disconnected, Err: res.err}
		if res.retryAfter > wait {
			wait = res.retryAfter
		}
		if res.unauthorized {
			st.State = Unauthorized
			wait = c.UnauthorizedWait
		}
		st.RetryIn = wait
		c.Log.Info("Verbindung beendet", "err", res.err, "retry_in", wait.Round(time.Millisecond))
		c.Handler.OnStatus(st)

		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-c.reconnect:
			t.Stop()
			c.Log.Info("Neuverbindung angefordert")
			attempt = 0
		case <-t.C:
		}
	}
}

type result struct {
	err          error
	ready        bool
	unauthorized bool
	retryAfter   time.Duration
}

// ErrWatchdog: zu lange keine Daten (auch kein Heartbeat) empfangen.
var ErrWatchdog = errors.New("keine Daten vom Server (Watchdog)")

func (c *Client) connect(parent context.Context) (res result) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL, nil)
	if err != nil {
		return result{err: err}
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("User-Agent", c.UserAgent)
	if c.HasLastEventID {
		req.Header.Set("Last-Event-ID", strconv.FormatInt(c.LastEventID, 10))
	}

	// Der Watchdog läuft schon während des Verbindungsaufbaus.
	var fired atomic.Bool
	watchdog := time.AfterFunc(c.Watchdog, func() { fired.Store(true); cancel() })
	defer watchdog.Stop()

	resp, err := c.HTTP.Do(req)
	if err != nil {
		if fired.Load() {
			err = ErrWatchdog
		}
		return result{err: err}
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return result{err: fmt.Errorf("Server: %s", resp.Status), unauthorized: true}
	case resp.StatusCode != http.StatusOK:
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return result{err: fmt.Errorf("Server: %s", resp.Status), retryAfter: retryAfter(resp.Header.Get("Retry-After"))}
	case !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream"):
		return result{err: fmt.Errorf("unerwarteter Content-Type %q (Proxy dazwischen?)", resp.Header.Get("Content-Type"))}
	}

	c.Log.Debug("Stream geöffnet", "last_event_id", c.LastEventID, "has_last_event_id", c.HasLastEventID)
	p := &parser{c: c}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	for sc.Scan() {
		watchdog.Reset(c.Watchdog)
		if err := p.line(sc.Text()); err != nil {
			return result{err: err, ready: p.ready}
		}
	}
	err = sc.Err()
	switch {
	case fired.Load():
		err = ErrWatchdog
	case err == nil:
		err = io.ErrUnexpectedEOF // Server hat den Stream beendet
	}
	return result{err: err, ready: p.ready}
}

// parser setzt Zeilen zu Events zusammen (SSE-Format nach WHATWG).
type parser struct {
	c       *Client
	id      string
	hasID   bool
	typ     string
	data    strings.Builder
	hasData bool
	ready   bool
	backlog []Message
}

func (p *parser) line(l string) error {
	l = strings.TrimSuffix(l, "\r")
	if l == "" {
		return p.dispatch()
	}
	if l[0] == ':' {
		return nil // Kommentar, z. B. ": ping"
	}
	field, value, _ := strings.Cut(l, ":")
	value = strings.TrimPrefix(value, " ")
	switch field {
	case "id":
		if !strings.ContainsRune(value, 0) {
			p.id, p.hasID = value, true
		}
	case "event":
		p.typ = value
	case "data":
		if p.hasData {
			p.data.WriteByte('\n')
		}
		p.data.WriteString(value)
		p.hasData = true
	}
	return nil
}

func (p *parser) dispatch() error {
	defer func() {
		p.typ, p.hasID, p.hasData = "", false, false
		p.data.Reset()
	}()
	if !p.hasData {
		return nil
	}
	c := p.c
	switch p.typ {
	case "message":
		var m Message
		if err := json.Unmarshal([]byte(p.data.String()), &m); err != nil {
			return fmt.Errorf("ungültige Meldung: %w", err)
		}
		if c.HasLastEventID && m.ID <= c.LastEventID {
			return nil // schon bekannt
		}
		if !p.ready {
			p.backlog = append(p.backlog, m)
			return nil
		}
		c.Handler.OnMessages([]Message{m}, false)
		c.setLastID(m.ID)
	case "ready":
		var r struct {
			LastID int64 `json:"last_id"`
		}
		if err := json.Unmarshal([]byte(p.data.String()), &r); err != nil {
			return fmt.Errorf("ungültiges ready-Event: %w", err)
		}
		p.ready = true
		if len(p.backlog) > 0 {
			c.Handler.OnMessages(p.backlog, true)
			p.backlog = nil
		}
		c.setLastID(r.LastID)
		c.Handler.OnStatus(Status{State: Connected})
		c.Log.Info("verbunden", "last_event_id", r.LastID)
	}
	return nil
}

func (c *Client) setLastID(id int64) {
	if c.HasLastEventID && id == c.LastEventID {
		return
	}
	c.LastEventID, c.HasLastEventID = id, true
	c.Handler.OnLastEventID(id)
}

func retryAfter(v string) time.Duration {
	if v == "" {
		return 0
	}
	if s, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && s > 0 {
		return time.Duration(s) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return time.Until(t)
	}
	return 0
}
