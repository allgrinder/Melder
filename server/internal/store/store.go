// Package store kapselt die SQLite-Datenbank. Sie ist der eigentliche
// Speicher aller Meldungen; der SSE-Stream ist nur die Benachrichtigung.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"time"

	_ "modernc.org/sqlite"
)

// ErrNotFound wird zurückgegeben, wenn ein Datensatz nicht existiert.
var ErrNotFound = errors.New("store: nicht gefunden")

// Prioritäten einer Meldung.
const (
	PriorityLow    = "low"
	PriorityNormal = "normal"
	PriorityHigh   = "high"
)

// ValidPriority meldet, ob p eine bekannte Priorität ist.
func ValidPriority(p string) bool {
	return p == PriorityLow || p == PriorityNormal || p == PriorityHigh
}

// Message ist eine veröffentlichte Meldung. Die ID ist zugleich die SSE-Event-ID.
type Message struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Priority  string    `json:"priority"`
	CreatedAt time.Time `json:"created_at"`
}

// Client ist ein registrierter Client mit eigenem Bearer-Token.
type Client struct {
	ID         int64
	Name       string
	CreatedAt  time.Time
	RevokedAt  *time.Time
	LastSeenAt *time.Time
}

// Revoked meldet, ob das Token des Clients gesperrt ist.
func (c Client) Revoked() bool { return c.RevokedAt != nil }

// Session ist eine Admin-Sitzung.
type Session struct {
	CSRF      string
	ExpiresAt time.Time
}

// Store ist der Zugriff auf die Datenbank.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// Open öffnet (und migriert) die Datenbank unter path.
func Open(path string) (*Store, error) {
	q := url.Values{}
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_txlock", "immediate")
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetConnMaxIdleTime(5 * time.Minute)
	s := &Store{db: db, now: time.Now}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, fmt.Errorf("migration: %w", err)
	}
	return s, nil
}

// Close schließt die Datenbank.
func (s *Store) Close() error { return s.db.Close() }

// Ping prüft die Erreichbarkeit der Datenbank.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

var migrations = []string{
	`CREATE TABLE messages (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		title      TEXT    NOT NULL,
		body       TEXT    NOT NULL,
		priority   TEXT    NOT NULL,
		created_at INTEGER NOT NULL
	);
	CREATE TABLE clients (
		id           INTEGER PRIMARY KEY AUTOINCREMENT,
		name         TEXT    NOT NULL,
		token_hash   BLOB    NOT NULL UNIQUE,
		created_at   INTEGER NOT NULL,
		revoked_at   INTEGER,
		last_seen_at INTEGER
	);
	CREATE TABLE sessions (
		token_hash BLOB    PRIMARY KEY,
		csrf       TEXT    NOT NULL,
		expires_at INTEGER NOT NULL
	);`,
}

func (s *Store) migrate(ctx context.Context) error {
	var version int
	if err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	for i := version; i < len(migrations); i++ {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			tx.Rollback()
			return err
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// ---- Meldungen ----

// InsertMessage speichert eine neue Meldung und gibt sie mit ID zurück.
func (s *Store) InsertMessage(ctx context.Context, title, body, priority string) (Message, error) {
	m := Message{Title: title, Body: body, Priority: priority, CreatedAt: s.now().UTC().Truncate(time.Second)}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO messages (title, body, priority, created_at) VALUES (?, ?, ?, ?)`,
		m.Title, m.Body, m.Priority, m.CreatedAt.Unix())
	if err != nil {
		return Message{}, err
	}
	m.ID, err = res.LastInsertId()
	return m, err
}

// MessagesAfter liefert höchstens limit Meldungen mit ID > afterID, aufsteigend
// sortiert. Fehlen mehr als limit Meldungen, werden die neuesten geliefert.
func (s *Store) MessagesAfter(ctx context.Context, afterID int64, limit int) ([]Message, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, title, body, priority, created_at FROM
		   (SELECT * FROM messages WHERE id > ? ORDER BY id DESC LIMIT ?)
		 ORDER BY id ASC`, afterID, limit)
	if err != nil {
		return nil, err
	}
	return scanMessages(rows)
}

// LatestMessages liefert die neuesten limit Meldungen, neueste zuerst.
func (s *Store) LatestMessages(ctx context.Context, limit int) ([]Message, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, title, body, priority, created_at FROM messages ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	return scanMessages(rows)
}

// MaxMessageID liefert die höchste vergebene Meldungs-ID (0, wenn keine).
func (s *Store) MaxMessageID(ctx context.Context) (int64, error) {
	var id sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(id) FROM messages`).Scan(&id)
	return id.Int64, err
}

func scanMessages(rows *sql.Rows) ([]Message, error) {
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		var created int64
		if err := rows.Scan(&m.ID, &m.Title, &m.Body, &m.Priority, &created); err != nil {
			return nil, err
		}
		m.CreatedAt = time.Unix(created, 0).UTC()
		out = append(out, m)
	}
	return out, rows.Err()
}

// ---- Clients ----

// HashToken bildet den gespeicherten Hash eines Tokens.
func HashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// NewToken erzeugt ein zufälliges Token mit Präfix.
func NewToken(prefix string) string {
	b := make([]byte, 32)
	rand.Read(b) // liefert laut Doku nie einen Fehler
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

// CreateClient legt einen Client an und gibt das Klartext-Token einmalig zurück.
func (s *Store) CreateClient(ctx context.Context, name string) (Client, string, error) {
	token := NewToken("mld_")
	c := Client{Name: name, CreatedAt: s.now().UTC().Truncate(time.Second)}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO clients (name, token_hash, created_at) VALUES (?, ?, ?)`,
		name, HashToken(token), c.CreatedAt.Unix())
	if err != nil {
		return Client{}, "", err
	}
	c.ID, err = res.LastInsertId()
	return c, token, err
}

const clientCols = `id, name, created_at, revoked_at, last_seen_at`

func scanClient(row interface{ Scan(...any) error }) (Client, error) {
	var c Client
	var created int64
	var revoked, seen sql.NullInt64
	if err := row.Scan(&c.ID, &c.Name, &created, &revoked, &seen); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Client{}, ErrNotFound
		}
		return Client{}, err
	}
	c.CreatedAt = time.Unix(created, 0).UTC()
	if revoked.Valid {
		t := time.Unix(revoked.Int64, 0).UTC()
		c.RevokedAt = &t
	}
	if seen.Valid {
		t := time.Unix(seen.Int64, 0).UTC()
		c.LastSeenAt = &t
	}
	return c, nil
}

// ClientByToken sucht den Client zu einem Klartext-Token.
func (s *Store) ClientByToken(ctx context.Context, token string) (Client, error) {
	return scanClient(s.db.QueryRowContext(ctx,
		`SELECT `+clientCols+` FROM clients WHERE token_hash = ?`, HashToken(token)))
}

// ClientByID sucht einen Client anhand seiner ID.
func (s *Store) ClientByID(ctx context.Context, id int64) (Client, error) {
	return scanClient(s.db.QueryRowContext(ctx,
		`SELECT `+clientCols+` FROM clients WHERE id = ?`, id))
}

// ListClients liefert alle Clients, neueste zuerst.
func (s *Store) ListClients(ctx context.Context) ([]Client, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+clientCols+` FROM clients ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Client
	for rows.Next() {
		c, err := scanClient(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// RevokeClient sperrt das Token eines Clients.
func (s *Store) RevokeClient(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE clients SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, s.now().Unix(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, err := s.ClientByID(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// TouchClient aktualisiert den Zeitpunkt des letzten Kontakts.
func (s *Store) TouchClient(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE clients SET last_seen_at = ? WHERE id = ?`, s.now().Unix(), id)
	return err
}

// ---- Admin-Sitzungen ----

// CreateSession legt eine Sitzung an und liefert Sitzungs-Token und CSRF-Token.
func (s *Store) CreateSession(ctx context.Context, ttl time.Duration) (token, csrf string, err error) {
	token = NewToken("")
	csrf = NewToken("")
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO sessions (token_hash, csrf, expires_at) VALUES (?, ?, ?)`,
		HashToken(token), csrf, s.now().Add(ttl).Unix())
	return token, csrf, err
}

// SessionByToken liefert eine gültige (nicht abgelaufene) Sitzung.
func (s *Store) SessionByToken(ctx context.Context, token string) (Session, error) {
	var sess Session
	var exp int64
	err := s.db.QueryRowContext(ctx,
		`SELECT csrf, expires_at FROM sessions WHERE token_hash = ? AND expires_at > ?`,
		HashToken(token), s.now().Unix()).Scan(&sess.CSRF, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	sess.ExpiresAt = time.Unix(exp, 0)
	return sess, err
}

// DeleteSession beendet eine Sitzung.
func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, HashToken(token))
	return err
}

// PurgeExpiredSessions entfernt abgelaufene Sitzungen.
func (s *Store) PurgeExpiredSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, s.now().Unix())
	return err
}
