package app

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/allgrinder/melder/client/internal/config"
	"github.com/allgrinder/melder/client/internal/sseclient"
)

type fakeUI struct {
	mu    sync.Mutex
	shown []config.Message
	state int
}

func (f *fakeUI) StatusChanged() { f.mu.Lock(); f.state++; f.mu.Unlock() }
func (f *fakeUI) ShowMessages(m []config.Message, replay bool) {
	f.mu.Lock()
	f.shown = append(f.shown, m...)
	f.mu.Unlock()
}
func (f *fakeUI) ShowInfo(string, string) {}

func TestUnconfiguredStart(t *testing.T) {
	ui := &fakeUI{}
	a := &App{Store: &config.Store{Path: filepath.Join(t.TempDir(), "config.json")}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), UI: ui}
	a.Start()
	if a.Status().ConfigErr == nil || a.Status().Text() != "nicht eingerichtet" {
		t.Fatalf("Status %+v", a.Status())
	}
	a.Stop()
}

func TestMessagesUpdateRecentAndState(t *testing.T) {
	ui := &fakeUI{}
	st := &config.Store{Path: filepath.Join(t.TempDir(), "config.json")}
	a := &App{Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), UI: ui}
	h := (*handler)(a)
	h.OnMessages([]config.Message{{ID: 1, Title: "a"}, {ID: 2, Title: "b"}}, true)
	h.OnLastEventID(2)
	h.OnStatus(sseclient.Status{State: sseclient.Connected})

	if r := a.Recent(); len(r) != 2 || r[0].ID != 2 {
		t.Fatalf("Recent %+v", r)
	}
	cfg, _ := st.Load()
	if cfg.LastEventID == nil || *cfg.LastEventID != 2 || len(cfg.Recent) != 2 {
		t.Fatalf("gespeichert: %+v", cfg)
	}
	if len(ui.shown) != 2 || ui.state != 1 || a.Status().Text() != "verbunden" {
		t.Fatalf("UI: %+v", ui)
	}
}

func TestWatchSleepDetectsJump(t *testing.T) {
	var mu sync.Mutex
	clock := time.Now()
	now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	woke := make(chan time.Duration, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go watchSleep(ctx, 10*time.Millisecond, time.Minute, now, func(g time.Duration) { woke <- g })

	time.Sleep(50 * time.Millisecond) // normale Ticks: kein Alarm
	select {
	case <-woke:
		t.Fatal("Fehlalarm")
	default:
	}
	mu.Lock()
	clock = clock.Add(2 * time.Hour) // Rechner hat geschlafen
	mu.Unlock()
	select {
	case g := <-woke:
		if g < time.Hour {
			t.Fatalf("Lücke %v", g)
		}
	case <-time.After(time.Second):
		t.Fatal("Zeitsprung nicht erkannt")
	}
}
