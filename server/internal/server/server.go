// Package server verdrahtet Speicher, Hub, SSE-Endpunkt und Admin-Webseite.
package server

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/allgrinder/melder/server/internal/admin"
	"github.com/allgrinder/melder/server/internal/broker"
	"github.com/allgrinder/melder/server/internal/config"
	"github.com/allgrinder/melder/server/internal/hub"
	"github.com/allgrinder/melder/server/internal/ratelimit"
	"github.com/allgrinder/melder/server/internal/sse"
	"github.com/allgrinder/melder/server/internal/store"
)

// Server ist der komplette Melder-Server.
type Server struct {
	Config config.Config
	Store  *store.Store
	Hub    *hub.Hub
	Broker *broker.Broker
	Log    *slog.Logger

	handler http.Handler
}

// New öffnet die Datenbank und baut alle Komponenten auf.
func New(cfg config.Config, log *slog.Logger) (*Server, error) {
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	h := hub.New(cfg.MaxConnections, cfg.QueueSize)
	h.OnKick = func(i hub.Info, reason string) {
		log.Info("Verbindung vom Server getrennt", "client", i.Name, "conn", i.ConnID, "reason", reason)
	}
	b := &broker.Broker{Store: st, Hub: h, MaxMessageBytes: cfg.MaxMessageBytes}
	clientIP := ClientIPFunc(cfg.ProxyHeader)
	authFail := ratelimit.New[string](cfg.AuthFailBurst, cfg.AuthFailInterval)

	mux := http.NewServeMux()
	mux.Handle("GET /events", &sse.Handler{
		Store:        st,
		Hub:          h,
		Reconnect:    ratelimit.New[int64](cfg.ReconnectBurst, cfg.ReconnectInterval),
		AuthFail:     authFail,
		Heartbeat:    cfg.Heartbeat,
		WriteTimeout: cfg.WriteTimeout,
		ReplayMax:    cfg.ReplayMax,
		RetryMs:      5000,
		ClientIP:     clientIP,
		Log:          log.With("component", "sse"),
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := st.Ping(ctx); err != nil {
			http.Error(w, "db: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok\n"))
	})
	a := &admin.Admin{
		Store:        st,
		Broker:       b,
		Hub:          h,
		User:         cfg.AdminUser,
		PasswordHash: cfg.AdminPasswordHash,
		SessionTTL:   cfg.SessionTTL,
		LoginLimit:   authFail,
		ClientIP:     clientIP,
		Log:          log.With("component", "admin"),
	}
	if err := a.Init(); err != nil {
		st.Close()
		return nil, err
	}
	a.Register(mux)

	return &Server{Config: cfg, Store: st, Hub: h, Broker: b, Log: log, handler: mux}, nil
}

// Handler liefert den HTTP-Handler aller Routen.
func (s *Server) Handler() http.Handler { return s.handler }

// HTTPServer baut den http.Server. WriteTimeout bleibt 0, weil SSE-Streams
// beliebig lange laufen; stattdessen setzt der SSE-Handler pro Schreibvorgang
// eine eigene Frist.
func (s *Server) HTTPServer() *http.Server {
	srv := &http.Server{
		Addr:              s.Config.Addr,
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(s.Log.Handler(), slog.LevelWarn),
	}
	// Shutdown wartet auf laufende Anfragen; offene Streams werden deshalb
	// aktiv getrennt.
	srv.RegisterOnShutdown(s.Hub.Close)
	return srv
}

// Run startet den Server und beendet ihn sauber, sobald ctx endet.
func (s *Server) Run(ctx context.Context) error {
	srv := s.HTTPServer()
	go s.housekeeping(ctx)

	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	s.Log.Info("Server gestartet", "addr", s.Config.Addr, "db", s.Config.DBPath)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	s.Log.Info("Server wird beendet")
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := srv.Shutdown(shutCtx)
	if e := <-errc; e != nil && !errors.Is(e, http.ErrServerClosed) {
		err = errors.Join(err, e)
	}
	return errors.Join(err, s.Store.Close())
}

func (s *Server) housekeeping(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.Store.PurgeExpiredSessions(ctx); err != nil && ctx.Err() == nil {
				s.Log.Warn("Sitzungen aufräumen", "err", err)
			}
		}
	}
}

// ClientIPFunc liefert die IP des Aufrufers. Ist header gesetzt (z. B.
// X-Real-IP oder X-Forwarded-For), wird er ausgewertet – nur sinnvoll, wenn
// der Server ausschließlich über den Reverse-Proxy erreichbar ist.
func ClientIPFunc(header string) func(*http.Request) string {
	return func(r *http.Request) string {
		if header != "" {
			if v := r.Header.Get(header); v != "" {
				// Bei X-Forwarded-For hängt der eigene Proxy die echte
				// Adresse hinten an; davor stehende Werte sind fälschbar.
				parts := strings.Split(v, ",")
				return strings.TrimSpace(parts[len(parts)-1])
			}
		}
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			return r.RemoteAddr
		}
		return host
	}
}
