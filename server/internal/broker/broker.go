// Package broker verbindet Speicher und Hub: Meldungen werden erst
// gespeichert und dann verteilt.
package broker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/allgrinder/melder/server/internal/hub"
	"github.com/allgrinder/melder/server/internal/store"
)

// MaxTitleRunes begrenzt die Länge des Titels.
const MaxTitleRunes = 200

// Validierungsfehler.
var (
	ErrEmptyTitle      = errors.New("Titel darf nicht leer sein")
	ErrTitleTooLong    = fmt.Errorf("Titel darf höchstens %d Zeichen lang sein", MaxTitleRunes)
	ErrTooLarge        = errors.New("Meldung ist zu groß")
	ErrInvalidPriority = errors.New("ungültige Priorität")
	ErrInvalidUTF8     = errors.New("ungültige Zeichenkodierung")
)

// Broker veröffentlicht Meldungen und sperrt Clients.
type Broker struct {
	Store           *store.Store
	Hub             *hub.Hub
	MaxMessageBytes int

	// mu serialisiert "speichern + verteilen". Dadurch kommen Meldungen bei
	// jedem Client in aufsteigender ID-Reihenfolge an, was der SSE-Handler
	// für die lückenlose Übergabe von Nachlieferung zu Live-Betrieb braucht.
	mu sync.Mutex
}

// Result beschreibt das Ergebnis einer Veröffentlichung.
type Result struct {
	Message   store.Message
	Delivered int
	Dropped   int
}

// Validate prüft und normalisiert Titel, Text und Priorität.
func (b *Broker) Validate(title, body, priority string) (string, string, string, error) {
	title = strings.TrimSpace(title)
	body = strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n"))
	if priority == "" {
		priority = store.PriorityNormal
	}
	switch {
	case !utf8.ValidString(title) || !utf8.ValidString(body):
		return "", "", "", ErrInvalidUTF8
	case title == "":
		return "", "", "", ErrEmptyTitle
	case utf8.RuneCountInString(title) > MaxTitleRunes:
		return "", "", "", ErrTitleTooLong
	case b.MaxMessageBytes > 0 && len(title)+len(body) > b.MaxMessageBytes:
		return "", "", "", fmt.Errorf("%w (max. %d Bytes)", ErrTooLarge, b.MaxMessageBytes)
	case !store.ValidPriority(priority):
		return "", "", "", ErrInvalidPriority
	}
	return title, body, priority, nil
}

// Publish prüft, speichert und verteilt eine Meldung.
func (b *Broker) Publish(ctx context.Context, title, body, priority string) (Result, error) {
	title, body, priority, err := b.Validate(title, body, priority)
	if err != nil {
		return Result{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	m, err := b.Store.InsertMessage(ctx, title, body, priority)
	if err != nil {
		return Result{}, err
	}
	d, x := b.Hub.Publish(m)
	return Result{Message: m, Delivered: d, Dropped: x}, nil
}

// RevokeClient sperrt das Token eines Clients und trennt seine Verbindungen.
func (b *Broker) RevokeClient(ctx context.Context, id int64) (int, error) {
	if err := b.Store.RevokeClient(ctx, id); err != nil {
		return 0, err
	}
	return b.Hub.DisconnectClient(id), nil
}
