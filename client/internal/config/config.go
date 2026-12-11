// Package config liest und schreibt %APPDATA%\Meldungen\config.json.
//
// Die Datei enthält die vom Benutzer gepflegten Einstellungen (Server-URL,
// Token) und den vom Client gepflegten Zustand (letzte Event-ID, letzte
// Meldungen). Beim Speichern des Zustands wird die Datei frisch gelesen, damit
// zwischenzeitliche Änderungen des Benutzers nicht überschrieben werden.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// MaxRecent ist die Anzahl gemerkter Meldungen für das Tray-Menü.
const MaxRecent = 10

// Message ist eine empfangene Meldung.
type Message struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Priority  string    `json:"priority"`
	CreatedAt time.Time `json:"created_at"`
}

// Config ist der Inhalt von config.json.
type Config struct {
	ServerURL string `json:"server_url"`
	Token     string `json:"token"`
	// Proxy ist optional, z. B. "http://proxy.firma.local:8080".
	Proxy string `json:"proxy,omitempty"`
	// LastEventID fehlt, solange der Client nie verbunden war. 0 ist ein
	// gültiger Stand (Server hatte noch keine Meldungen).
	LastEventID *int64    `json:"last_event_id,omitempty"`
	Recent      []Message `json:"recent,omitempty"`
}

// DefaultPort ist der Port des Servers, wenn in server_url keiner steht.
const DefaultPort = "8080"

// NormalizeServerURL macht aus Kurzformen eine vollständige Adresse:
//
//	192.168.1.50          -> http://192.168.1.50:8080
//	192.168.1.50:9000     -> http://192.168.1.50:9000
//	melder.firma.local    -> http://melder.firma.local:8080
//	https://melder.de     -> https://melder.de (unverändert)
//
// Ohne Schema wird http:// und – falls kein Port angegeben ist – der
// Standardport 8080 ergänzt. Mit Schema bleibt die Adresse, wie sie ist.
func NormalizeServerURL(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || strings.Contains(s, "://") {
		return strings.TrimRight(s, "/") // "https://" bleibt ungültig (kein Host)
	}
	s = strings.TrimRight(s, "/")
	host := s
	path := ""
	if i := strings.Index(s, "/"); i >= 0 {
		host, path = s[:i], s[i:]
	}
	if _, _, err := net.SplitHostPort(host); err != nil {
		host = net.JoinHostPort(strings.Trim(host, "[]"), DefaultPort)
	}
	return "http://" + host + path
}

// Validate prüft die Einstellungen.
func (c Config) Validate() error {
	if strings.TrimSpace(c.ServerURL) == "" || strings.TrimSpace(c.Token) == "" {
		return errors.New("server_url und token müssen in der config.json eingetragen sein")
	}
	u, err := url.Parse(NormalizeServerURL(c.ServerURL))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("server_url %q ist keine gültige http(s)-Adresse", c.ServerURL)
	}
	if c.Proxy != "" {
		if p, err := url.Parse(c.Proxy); err != nil || p.Host == "" {
			return fmt.Errorf("proxy %q ist keine gültige Adresse", c.Proxy)
		}
	}
	return nil
}

// EventsURL liefert die URL des Stream-Endpunkts.
func (c Config) EventsURL() string {
	return NormalizeServerURL(c.ServerURL) + "/events"
}

// Dir liefert %APPDATA%\Meldungen (bzw. das Pendant auf anderen Systemen).
func Dir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "Meldungen"), nil
}

// Store greift auf eine config.json zu.
type Store struct {
	Path string
	mu   sync.Mutex
}

// Load liest die Datei. Fehlt sie, wird eine leere Vorlage angelegt und
// os.ErrNotExist zurückgegeben.
func (s *Store) Load() (Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.read()
	if errors.Is(err, os.ErrNotExist) {
		if werr := s.write(Config{ServerURL: "", Token: ""}); werr != nil {
			return Config{}, werr
		}
	}
	return c, err
}

func (s *Store) read() (Config, error) {
	var c Config
	b, err := os.ReadFile(s.Path)
	if err != nil {
		return c, err
	}
	b = trimBOM(b) // Notepad speichert ggf. mit BOM
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("%s: %w", s.Path, err)
	}
	return c, nil
}

// Update liest die Datei frisch, wendet fn an und schreibt sie atomar zurück.
func (s *Store) Update(fn func(*Config)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.read()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	fn(&c)
	return s.write(c)
}

// SaveState speichert letzte Event-ID und (falls nicht nil) letzte Meldungen.
func (s *Store) SaveState(lastID int64, recent []Message) error {
	return s.Update(func(c *Config) {
		c.LastEventID = &lastID
		if recent != nil {
			c.Recent = recent
		}
	})
}

func (s *Store) write(c Config) error {
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	// Eindeutige Temp-Datei im selben Verzeichnis, dann atomar ersetzen
	// (unter Windows per MoveFileEx mit REPLACE_EXISTING).
	f, err := os.CreateTemp(filepath.Dir(s.Path), "config-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(append(b, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, s.Path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

func trimBOM(b []byte) []byte {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return b[3:]
	}
	return b
}

// AddRecent stellt m an den Anfang der Liste und kürzt sie auf MaxRecent.
func AddRecent(list []Message, m Message) []Message {
	out := make([]Message, 0, MaxRecent)
	out = append(out, m)
	for _, o := range list {
		if len(out) == MaxRecent {
			break
		}
		if o.ID != m.ID {
			out = append(out, o)
		}
	}
	return out
}
