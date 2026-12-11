// Package app ist die plattformunabhängige Logik des Clients: Konfiguration,
// Verbindung, letzte Meldungen und Zustand für die Oberfläche.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/allgrinder/melder/client/internal/config"
	"github.com/allgrinder/melder/client/internal/sseclient"
)

// UI ist die Oberfläche (Tray unter Windows, Konsole sonst). Die Methoden
// werden aus beliebigen Goroutinen aufgerufen.
type UI interface {
	StatusChanged()
	ShowMessages(msgs []config.Message, replay bool)
	ShowInfo(title, text string)
}

// Status ist der Zustand für die Anzeige.
type Status struct {
	sseclient.Status
	ConfigErr error // gesetzt, wenn die Konfiguration unvollständig ist
}

// Text liefert eine kurze Beschreibung, z. B. für Tooltip und Menü.
func (s Status) Text() string {
	if s.ConfigErr != nil {
		return "nicht eingerichtet"
	}
	return s.State.String()
}

// Detail liefert eine zusätzliche Zeile (Fehler, nächster Versuch) oder "".
func (s Status) Detail() string {
	switch {
	case s.ConfigErr != nil:
		return s.ConfigErr.Error()
	case s.State == sseclient.Disconnected && s.Err != nil:
		return fmt.Sprintf("%v – neuer Versuch in %s", s.Err, s.RetryIn.Round(time.Second))
	case s.State == sseclient.Unauthorized:
		return fmt.Sprintf("Token prüfen – neuer Versuch in %s", s.RetryIn.Round(time.Second))
	}
	return ""
}

// App verbindet Konfiguration, SSE-Client und Oberfläche.
type App struct {
	Store   *config.Store
	Log     *slog.Logger
	Version string
	UI      UI

	mu      sync.Mutex
	status  Status
	recent  []config.Message
	client  *sseclient.Client
	cancel  context.CancelFunc
	done    chan struct{}
	stopped bool
}

// Start lädt die Konfiguration und baut die Verbindung auf. Fehlt die
// Konfiguration, bleibt der Client im Zustand "nicht eingerichtet".
func (a *App) Start() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopped {
		return
	}
	a.stopClientLocked()

	cfg, err := a.Store.Load()
	if errors.Is(err, os.ErrNotExist) {
		err = fmt.Errorf("Bitte server_url und token in %s eintragen", a.Store.Path)
	} else if err == nil {
		err = cfg.Validate()
	}
	a.recent = cfg.Recent
	if err != nil {
		a.status = Status{ConfigErr: err}
		a.Log.Warn("Konfiguration unvollständig", "err", err)
		go a.UI.StatusChanged()
		return
	}

	c := sseclient.New(cfg.EventsURL(), cfg.Token, (*handler)(a), a.Log.With("component", "sse"))
	c.UserAgent = "Melder-Client/" + a.Version
	if cfg.Proxy != "" {
		p, _ := url.Parse(cfg.Proxy) // in Validate geprüft
		c.HTTP.Transport = sseclient.NewTransport(p)
	}
	if cfg.LastEventID != nil {
		c.LastEventID, c.HasLastEventID = *cfg.LastEventID, true
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	a.client, a.cancel, a.done = c, cancel, done
	a.status = Status{}
	a.Log.Info("starte Verbindung", "url", cfg.EventsURL(), "last_event_id", cfg.LastEventID)
	go func() {
		defer close(done)
		c.Run(ctx)
	}()
	go func() {
		watchSleep(ctx, 15*time.Second, 45*time.Second, time.Now, func(gap time.Duration) {
			a.Log.Info("Ruhezustand erkannt (Zeitsprung)", "gap", gap.Round(time.Second))
			c.Reconnect()
		})
	}()
}

// Reconnect verbindet sofort neu (z. B. nach dem Aufwachen).
func (a *App) Reconnect() {
	a.mu.Lock()
	c := a.client
	a.mu.Unlock()
	if c != nil {
		c.Reconnect()
	}
}

// Stop beendet die Verbindung.
func (a *App) Stop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopped = true
	a.stopClientLocked()
}

func (a *App) stopClientLocked() {
	if a.cancel == nil {
		return
	}
	a.cancel()
	done := a.done
	a.mu.Unlock()
	select { // ohne Sperre warten, Handler brauchen sie
	case <-done:
	case <-time.After(5 * time.Second):
		a.Log.Warn("Verbindung beendet sich nicht rechtzeitig")
	}
	a.mu.Lock()
	a.client, a.cancel, a.done = nil, nil, nil
}

// Status liefert den aktuellen Zustand.
func (a *App) Status() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.status
}

// Recent liefert die letzten Meldungen, neueste zuerst.
func (a *App) Recent() []config.Message {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]config.Message(nil), a.recent...)
}

// handler implementiert sseclient.Handler.
type handler App

func (h *handler) OnStatus(s sseclient.Status) {
	a := (*App)(h)
	a.mu.Lock()
	a.status = Status{Status: s}
	a.mu.Unlock()
	a.UI.StatusChanged()
}

func (h *handler) OnMessages(msgs []config.Message, replay bool) {
	a := (*App)(h)
	a.mu.Lock()
	for _, m := range msgs {
		a.recent = config.AddRecent(a.recent, m)
	}
	a.mu.Unlock()
	for _, m := range msgs {
		a.Log.Info("Meldung empfangen", "id", m.ID, "priority", m.Priority, "title", m.Title, "replay", replay)
	}
	a.UI.ShowMessages(msgs, replay)
}

func (h *handler) OnLastEventID(id int64) {
	a := (*App)(h)
	if err := a.Store.SaveState(id, a.Recent()); err != nil {
		a.Log.Error("Zustand speichern", "err", err)
	}
}

// watchSleep erkennt einen Ruhezustand daran, dass zwischen zwei Ticks
// deutlich mehr Zeit vergangen ist als erwartet (Wanduhr, nicht monoton).
func watchSleep(ctx context.Context, interval, threshold time.Duration, now func() time.Time, onWake func(gap time.Duration)) {
	t := time.NewTicker(interval)
	defer t.Stop()
	last := now().Round(0)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			cur := now().Round(0)
			if gap := cur.Sub(last); gap > threshold {
				onWake(gap)
			}
			last = cur
		}
	}
}
