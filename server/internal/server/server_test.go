package server

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/allgrinder/melder/server/internal/config"
)

func newServer(t *testing.T, mod func(*config.Config)) (*Server, string) {
	t.Helper()
	hash, _ := bcrypt.GenerateFromPassword([]byte("geheim123"), bcrypt.MinCost)
	cfg := config.Default()
	cfg.DBPath = filepath.Join(t.TempDir(), "melder.db")
	cfg.AdminPasswordHash = string(hash)
	if mod != nil {
		mod(&cfg)
	}
	s, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := s.HTTPServer()
	go srv.Serve(ln)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown hängt (offene Streams?): %v", err)
		}
		s.Store.Close()
	})
	return s, "http://" + ln.Addr().String()
}

var (
	csrfRe  = regexp.MustCompile(`name="csrf" value="([^"]+)"`)
	tokenRe = regexp.MustCompile(`<pre class="token">(mld_[A-Za-z0-9_-]+)</pre>`)
)

func body(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func TestEndToEndAdminAndStream(t *testing.T) {
	_, base := newServer(t, nil)
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: 5 * time.Second}

	// Ohne Login → Weiterleitung zur Anmeldung.
	resp, _ := c.Get(base + "/admin/messages")
	if !strings.HasSuffix(resp.Request.URL.Path, "/admin/login") {
		t.Fatalf("ohne Login landet man auf %s", resp.Request.URL)
	}
	body(t, resp)

	// Falsches Passwort.
	resp, _ = c.PostForm(base+"/admin/login", url.Values{"user": {"admin"}, "password": {"falsch"}})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("falsches Passwort: %d", resp.StatusCode)
	}
	body(t, resp)

	// Login.
	resp, _ = c.PostForm(base+"/admin/login", url.Values{"user": {"admin"}, "password": {"geheim123"}})
	page := body(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(page, "Neue Meldung") {
		t.Fatalf("Login fehlgeschlagen: %d", resp.StatusCode)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); csp == "" {
		t.Fatal("CSP-Header fehlt")
	}
	csrf := csrfRe.FindStringSubmatch(page)[1]

	// POST ohne CSRF wird abgelehnt.
	resp, _ = c.PostForm(base+"/admin/clients", url.Values{"name": {"pc"}})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("ohne CSRF: %d", resp.StatusCode)
	}
	body(t, resp)

	// Client-Token anlegen.
	resp, _ = c.PostForm(base+"/admin/clients", url.Values{"csrf": {csrf}, "name": {"PC-Empfang"}})
	m := tokenRe.FindStringSubmatch(body(t, resp))
	if m == nil {
		t.Fatal("Token wird nicht angezeigt")
	}
	token := m[1]

	// Stream öffnen.
	req, _ := http.NewRequest("GET", base+"/events", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	stream, err := http.DefaultClient.Do(req)
	if err != nil || stream.StatusCode != 200 {
		t.Fatalf("Stream: %v %v", err, stream.Status)
	}
	defer stream.Body.Close()
	lines := make(chan string, 100)
	go func() {
		sc := bufio.NewScanner(stream.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	waitFor := func(prefix string) string {
		t.Helper()
		timeout := time.After(3 * time.Second)
		for {
			select {
			case l, ok := <-lines:
				if !ok {
					t.Fatalf("Stream beendet, %q nicht gesehen", prefix)
				}
				if strings.HasPrefix(l, prefix) {
					return l
				}
			case <-timeout:
				t.Fatalf("%q nicht gesehen", prefix)
			}
		}
	}
	waitFor("event: ready")

	// Verbundene Clients sichtbar.
	resp, _ = c.Get(base + "/admin/clients")
	if p := body(t, resp); !strings.Contains(p, "Verbundene Clients <span class=\"muted\">(1)</span>") {
		t.Fatal("Verbindung nicht in der Übersicht")
	}

	// Ungültige Meldung (leerer Titel) → 422.
	resp, _ = c.PostForm(base+"/admin/messages", url.Values{"csrf": {csrf}, "title": {"  "}, "priority": {"high"}})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("leerer Titel: %d", resp.StatusCode)
	}
	body(t, resp)

	// Zu große Meldung → 422.
	resp, _ = c.PostForm(base+"/admin/messages", url.Values{"csrf": {csrf}, "title": {"x"}, "body": {strings.Repeat("a", 5000)}})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("zu große Meldung: %d", resp.StatusCode)
	}
	body(t, resp)

	// Meldung veröffentlichen → kommt im Stream an.
	resp, _ = c.PostForm(base+"/admin/messages", url.Values{"csrf": {csrf}, "title": {"Serverwartung <heute>"}, "body": {"ab 18 Uhr"}, "priority": {"high"}})
	p := body(t, resp)
	if !strings.Contains(p, "zugestellt an 1 verbundene") {
		t.Fatal("Bestätigung fehlt")
	}
	if !strings.Contains(p, "Serverwartung &lt;heute&gt;") {
		t.Fatal("Meldung nicht (korrekt escaped) in der Liste")
	}
	waitFor("event: message")
	var got struct{ Title, Body, Priority string }
	if err := json.Unmarshal([]byte(strings.TrimPrefix(waitFor("data: "), "data: ")), &got); err != nil {
		t.Fatal(err)
	}
	if got.Title != "Serverwartung <heute>" || got.Body != "ab 18 Uhr" || got.Priority != "high" {
		t.Fatalf("falsche Daten: %+v", got)
	}

	// Sperren trennt den Stream.
	resp, _ = c.Get(base + "/admin/clients")
	p = body(t, resp)
	revoke := regexp.MustCompile(`action="(/admin/clients/\d+/revoke)"`).FindStringSubmatch(p)[1]
	resp, _ = c.PostForm(base+revoke, url.Values{"csrf": {csrf}})
	if !strings.Contains(body(t, resp), "Token gesperrt") {
		t.Fatal("Sperren nicht bestätigt")
	}
	select {
	case _, ok := <-lines:
		for ok {
			_, ok = <-lines
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Stream nach Sperren nicht getrennt")
	}

	// Abmelden.
	resp, _ = c.PostForm(base+"/admin/logout", url.Values{"csrf": {csrf}})
	body(t, resp)
	resp, _ = c.Get(base + "/admin/messages")
	if !strings.HasSuffix(resp.Request.URL.Path, "/admin/login") {
		t.Fatal("nach Abmelden noch eingeloggt")
	}
	body(t, resp)
}

// ReadTimeout des http.Server darf lang laufende Streams nicht beenden, und
// Shutdown darf nicht an offenen Streams hängen (siehe Cleanup).
func TestStreamOutlivesReadTimeout(t *testing.T) {
	s, _ := newServer(t, func(c *config.Config) { c.Heartbeat = 100 * time.Millisecond })
	_, token, _ := s.Store.CreateClient(context.Background(), "pc")

	srv := s.HTTPServer()
	srv.ReadTimeout = 200 * time.Millisecond
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	go srv.Serve(ln)
	defer srv.Close()

	req, _ := http.NewRequest("GET", "http://"+ln.Addr().String()+"/events", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	pings := 0
	deadline := time.Now().Add(800 * time.Millisecond)
	for time.Now().Before(deadline) && sc.Scan() {
		if sc.Text() == ": ping" {
			pings++
		}
	}
	if pings < 5 {
		t.Fatalf("nur %d Pings in 800 ms – Stream durch ReadTimeout beendet?", pings)
	}
}

func TestHealthz(t *testing.T) {
	_, base := newServer(t, nil)
	resp, err := http.Get(base + "/healthz")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("healthz: %v %v", err, resp)
	}
	resp.Body.Close()
}

func TestClientIPFunc(t *testing.T) {
	r, _ := http.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.0.1:1234"
	r.Header.Set("X-Forwarded-For", "1.1.1.1, 2.2.2.2")
	if ip := ClientIPFunc("")(r); ip != "10.0.0.1" {
		t.Fatalf("ohne Proxy-Header: %s", ip)
	}
	if ip := ClientIPFunc("X-Forwarded-For")(r); ip != "2.2.2.2" {
		t.Fatalf("mit X-Forwarded-For: %s", ip)
	}
}
