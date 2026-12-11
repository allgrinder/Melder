// Package admin stellt die Admin-Webseite bereit: Login, Meldungen,
// verbundene Clients und Verwaltung der Client-Tokens.
package admin

import (
	"context"
	"crypto/subtle"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/allgrinder/melder/server/internal/broker"
	"github.com/allgrinder/melder/server/internal/hub"
	"github.com/allgrinder/melder/server/internal/ratelimit"
	"github.com/allgrinder/melder/server/internal/store"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

const (
	cookieName   = "melder_session"
	maxFormBytes = 64 << 10
	listLimit    = 100
)

// Admin enthält die Handler der Admin-Webseite.
type Admin struct {
	Store        *store.Store
	Broker       *broker.Broker
	Hub          *hub.Hub
	User         string
	PasswordHash string
	SessionTTL   time.Duration
	LoginLimit   *ratelimit.Limiter[string]
	ClientIP     func(*http.Request) string
	Log          *slog.Logger

	pages map[string]*template.Template
}

type ctxKey struct{}

type session struct {
	token string
	csrf  string
}

// page sind die Daten für jede Seite.
type page struct {
	Title    string
	LoggedIn bool
	CSRF     string
	Flash    string
	Error    string
	Data     any
}

var funcs = template.FuncMap{
	"time": func(t time.Time) string { return t.Local().Format("02.01.2006 15:04:05") },
	"timep": func(t *time.Time) string {
		if t == nil {
			return "–"
		}
		return t.Local().Format("02.01.2006 15:04:05")
	},
	"since": func(t time.Time) string { return time.Since(t).Round(time.Second).String() },
	"prio": func(p string) string {
		switch p {
		case store.PriorityLow:
			return "niedrig"
		case store.PriorityHigh:
			return "hoch"
		}
		return "normal"
	},
}

// Init lädt die Templates. Muss vor Register aufgerufen werden.
func (a *Admin) Init() error {
	a.pages = make(map[string]*template.Template)
	for _, name := range []string{"login", "messages", "clients", "client_created"} {
		t, err := template.New("").Funcs(funcs).ParseFS(templateFS, "templates/layout.html", "templates/"+name+".html")
		if err != nil {
			return fmt.Errorf("Template %s: %w", name, err)
		}
		a.pages[name] = t
	}
	return nil
}

// Register trägt alle Routen ein.
func (a *Admin) Register(mux *http.ServeMux) {
	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /admin/static/", secure(http.StripPrefix("/admin/static/", http.FileServerFS(static))))
	mux.Handle("GET /{$}", http.RedirectHandler("/admin/", http.StatusFound))
	mux.Handle("GET /admin/{$}", http.RedirectHandler("/admin/messages", http.StatusFound))

	mux.Handle("GET /admin/login", secure(http.HandlerFunc(a.loginForm)))
	mux.Handle("POST /admin/login", secure(http.HandlerFunc(a.login)))
	mux.Handle("POST /admin/logout", a.auth(a.logout))
	mux.Handle("GET /admin/messages", a.auth(a.messages))
	mux.Handle("POST /admin/messages", a.auth(a.publish))
	mux.Handle("GET /admin/clients", a.auth(a.clients))
	mux.Handle("POST /admin/clients", a.auth(a.createClient))
	mux.Handle("POST /admin/clients/{id}/revoke", a.auth(a.revokeClient))
}

// secure setzt Sicherheits-Header für HTML-Seiten.
func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// auth prüft die Sitzung und bei POST zusätzlich das CSRF-Token.
func (a *Admin) auth(next http.HandlerFunc) http.Handler {
	return secure(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(cookieName)
		if err != nil {
			http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
			return
		}
		sess, err := a.Store.SessionByToken(r.Context(), c.Value)
		if errors.Is(err, store.ErrNotFound) {
			http.SetCookie(w, a.cookie(r, "", -1))
			http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
			return
		}
		if err != nil {
			a.fail(w, err)
			return
		}
		if r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "ungültiges Formular", http.StatusBadRequest)
				return
			}
			if subtle.ConstantTimeCompare([]byte(r.PostFormValue("csrf")), []byte(sess.CSRF)) != 1 {
				http.Error(w, "ungültiges CSRF-Token – Seite neu laden", http.StatusForbidden)
				return
			}
		}
		ctx := context.WithValue(r.Context(), ctxKey{}, session{token: c.Value, csrf: sess.CSRF})
		next(w, r.WithContext(ctx))
	}))
}

func sessionFrom(r *http.Request) session {
	s, _ := r.Context().Value(ctxKey{}).(session)
	return s
}

func (a *Admin) cookie(r *http.Request, value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     cookieName,
		Value:    value,
		Path:     "/admin",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
		SameSite: http.SameSiteStrictMode,
	}
}

func (a *Admin) render(w http.ResponseWriter, r *http.Request, status int, name string, p page) {
	if s := sessionFrom(r); s.token != "" {
		p.LoggedIn = true
		p.CSRF = s.csrf
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := a.pages[name].ExecuteTemplate(w, "layout", p); err != nil {
		a.Log.Error("Template", "name", name, "err", err)
	}
}

func (a *Admin) fail(w http.ResponseWriter, err error) {
	a.Log.Error("Admin", "err", err)
	http.Error(w, "interner Fehler", http.StatusInternalServerError)
}

// ---- Login ----

func (a *Admin) loginForm(w http.ResponseWriter, r *http.Request) {
	a.render(w, r, http.StatusOK, "login", page{Title: "Anmelden"})
}

// dummyHash gleicht die Laufzeit bei unbekanntem Benutzernamen an.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("dummy"), bcrypt.DefaultCost)

func (a *Admin) login(w http.ResponseWriter, r *http.Request) {
	ip := a.ClientIP(r)
	if blocked, wait := a.LoginLimit.Exhausted(ip); blocked {
		a.render(w, r, http.StatusTooManyRequests, "login", page{Title: "Anmelden",
			Error: fmt.Sprintf("Zu viele Fehlversuche. Bitte in %s erneut versuchen.", wait.Round(time.Second))})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "ungültiges Formular", http.StatusBadRequest)
		return
	}
	user, pass := r.PostFormValue("user"), r.PostFormValue("password")
	userOK := subtle.ConstantTimeCompare([]byte(user), []byte(a.User)) == 1
	hash := []byte(a.PasswordHash)
	if !userOK {
		hash = dummyHash
	}
	passOK := bcrypt.CompareHashAndPassword(hash, []byte(pass)) == nil
	if !userOK || !passOK {
		a.LoginLimit.Allow(ip)
		a.Log.Warn("Admin-Login fehlgeschlagen", "ip", ip)
		a.render(w, r, http.StatusUnauthorized, "login", page{Title: "Anmelden", Error: "Benutzername oder Passwort falsch."})
		return
	}
	token, _, err := a.Store.CreateSession(r.Context(), a.SessionTTL)
	if err != nil {
		a.fail(w, err)
		return
	}
	a.Log.Info("Admin angemeldet", "ip", ip)
	http.SetCookie(w, a.cookie(r, token, int(a.SessionTTL.Seconds())))
	http.Redirect(w, r, "/admin/messages", http.StatusSeeOther)
}

func (a *Admin) logout(w http.ResponseWriter, r *http.Request) {
	if err := a.Store.DeleteSession(r.Context(), sessionFrom(r).token); err != nil {
		a.fail(w, err)
		return
	}
	http.SetCookie(w, a.cookie(r, "", -1))
	http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
}

// ---- Meldungen ----

type messagesData struct {
	Messages []store.Message
	MaxBytes int
	Form     struct{ Title, Body, Priority string }
}

func (a *Admin) messagesPage(w http.ResponseWriter, r *http.Request, status int, p page, d messagesData) {
	msgs, err := a.Store.LatestMessages(r.Context(), listLimit)
	if err != nil {
		a.fail(w, err)
		return
	}
	d.Messages = msgs
	d.MaxBytes = a.Broker.MaxMessageBytes
	if d.Form.Priority == "" {
		d.Form.Priority = store.PriorityNormal
	}
	p.Title = "Meldungen"
	p.Data = d
	a.render(w, r, status, "messages", p)
}

func (a *Admin) messages(w http.ResponseWriter, r *http.Request) {
	var p page
	if r.URL.Query().Get("ok") == "sent" {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		p.Flash = fmt.Sprintf("Meldung veröffentlicht – sofort zugestellt an %d verbundene(n) Client(s).", n)
	}
	a.messagesPage(w, r, http.StatusOK, p, messagesData{})
}

func (a *Admin) publish(w http.ResponseWriter, r *http.Request) {
	title, body, prio := r.PostFormValue("title"), r.PostFormValue("body"), r.PostFormValue("priority")
	res, err := a.Broker.Publish(r.Context(), title, body, prio)
	if err != nil {
		var d messagesData
		d.Form.Title, d.Form.Body, d.Form.Priority = title, body, prio
		if isValidation(err) {
			a.messagesPage(w, r, http.StatusUnprocessableEntity, page{Error: err.Error()}, d)
			return
		}
		a.fail(w, err)
		return
	}
	a.Log.Info("Meldung veröffentlicht", "id", res.Message.ID, "delivered", res.Delivered, "dropped", res.Dropped)
	q := url.Values{"ok": {"sent"}, "n": {strconv.Itoa(res.Delivered)}}
	http.Redirect(w, r, "/admin/messages?"+q.Encode(), http.StatusSeeOther)
}

func isValidation(err error) bool {
	for _, e := range []error{broker.ErrEmptyTitle, broker.ErrTitleTooLong, broker.ErrTooLarge, broker.ErrInvalidPriority, broker.ErrInvalidUTF8} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// ---- Clients ----

type clientRow struct {
	store.Client
	Connections int
}

type clientsData struct {
	Connected []hub.Info
	Clients   []clientRow
	Name      string
}

func (a *Admin) clientsPage(w http.ResponseWriter, r *http.Request, status int, p page, d clientsData) {
	list, err := a.Store.ListClients(r.Context())
	if err != nil {
		a.fail(w, err)
		return
	}
	d.Connected = a.Hub.Snapshot()
	perClient := make(map[int64]int)
	for _, c := range d.Connected {
		perClient[c.ClientID]++
	}
	for _, c := range list {
		d.Clients = append(d.Clients, clientRow{Client: c, Connections: perClient[c.ID]})
	}
	p.Title = "Clients"
	p.Data = d
	a.render(w, r, status, "clients", p)
}

func (a *Admin) clients(w http.ResponseWriter, r *http.Request) {
	var p page
	switch r.URL.Query().Get("ok") {
	case "revoked":
		p.Flash = "Token gesperrt, aktive Verbindungen wurden getrennt."
	}
	a.clientsPage(w, r, http.StatusOK, p, clientsData{})
}

func (a *Admin) createClient(w http.ResponseWriter, r *http.Request) {
	name := r.PostFormValue("name")
	if len(name) == 0 || len(name) > 100 {
		a.clientsPage(w, r, http.StatusUnprocessableEntity, page{Error: "Name muss 1 bis 100 Zeichen lang sein."}, clientsData{Name: name})
		return
	}
	c, token, err := a.Store.CreateClient(r.Context(), name)
	if err != nil {
		a.fail(w, err)
		return
	}
	a.Log.Info("Client-Token angelegt", "client", c.Name, "id", c.ID)
	a.render(w, r, http.StatusOK, "client_created", page{Title: "Token angelegt", Data: struct {
		Client store.Client
		Token  string
	}{c, token}})
}

func (a *Admin) revokeClient(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	n, err := a.Broker.RevokeClient(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	a.Log.Info("Client-Token gesperrt", "id", id, "disconnected", n)
	http.Redirect(w, r, "/admin/clients?ok=revoked", http.StatusSeeOther)
}
