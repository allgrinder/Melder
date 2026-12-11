package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadCreatesTemplate(t *testing.T) {
	s := &Store{Path: filepath.Join(t.TempDir(), "sub", "config.json")}
	if _, err := s.Load(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("erwartet ErrNotExist, erhalten %v", err)
	}
	c, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Validate() == nil {
		t.Fatal("leere Vorlage darf nicht gültig sein")
	}
}

func TestSaveStateKeepsUserEdits(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	s := &Store{Path: p}
	s.Update(func(c *Config) { c.ServerURL = "https://alt"; c.Token = "a" })
	// Benutzer ändert die Datei von Hand (mit BOM, wie Notepad).
	os.WriteFile(p, append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{"server_url":"https://neu.example","token":"mld_x"}`)...), 0o600)
	if err := s.SaveState(42, []Message{{ID: 42, Title: "t"}}); err != nil {
		t.Fatal(err)
	}
	c, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.ServerURL != "https://neu.example" || c.Token != "mld_x" || c.LastEventID == nil || *c.LastEventID != 42 || len(c.Recent) != 1 {
		t.Fatalf("unerwartet: %+v", c)
	}
	if c.Validate() != nil || c.EventsURL() != "https://neu.example/events" {
		t.Fatalf("Validate/EventsURL: %v %s", c.Validate(), c.EventsURL())
	}
}

func TestAddRecent(t *testing.T) {
	var l []Message
	for i := int64(1); i <= 15; i++ {
		l = AddRecent(l, Message{ID: i})
	}
	l = AddRecent(l, Message{ID: 15})
	if len(l) != MaxRecent || l[0].ID != 15 || l[1].ID != 14 {
		t.Fatalf("Liste: %+v", l)
	}
}

func TestValidate(t *testing.T) {
	for _, c := range []Config{{ServerURL: "ftp://x", Token: "t"}, {ServerURL: "https://", Token: "t"}, {ServerURL: "https://x"}} {
		if c.Validate() == nil {
			t.Errorf("%+v sollte ungültig sein", c)
		}
	}
}

func TestConcurrentSaves(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.json")
	a, b := &Store{Path: p}, &Store{Path: p} // wie zwei Prozesse
	done := make(chan error, 2)
	for _, s := range []*Store{a, b} {
		go func(s *Store) {
			var err error
			for i := int64(0); i < 50 && err == nil; i++ {
				err = s.SaveState(i, nil)
			}
			done <- err
		}(s)
	}
	for i := 0; i < 2; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(left) != 0 {
		t.Fatalf("Temp-Dateien übrig: %v", left)
	}
}
