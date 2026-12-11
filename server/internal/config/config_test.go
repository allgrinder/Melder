package config

import (
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestFromEnvDefaults(t *testing.T) {
	c, err := FromEnv(env(map[string]string{"MELDER_ADMIN_PASSWORD_HASH": "$2a$10$abc"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.QueueSize != 16 || c.Heartbeat != 30*time.Second || c.WriteTimeout != 10*time.Second {
		t.Fatalf("unerwartete Standardwerte: %+v", c)
	}
}

func TestFromEnvErrors(t *testing.T) {
	_, err := FromEnv(env(map[string]string{
		"MELDER_ADMIN_PASSWORD_HASH": "klartext",
		"MELDER_QUEUE_SIZE":          "0",
		"MELDER_HEARTBEAT":           "bald",
	}))
	if err == nil {
		t.Fatal("Fehler erwartet")
	}
}

func TestFromEnvOverrides(t *testing.T) {
	c, err := FromEnv(env(map[string]string{
		"MELDER_ADMIN_PASSWORD_HASH": "$2a$10$abc",
		"MELDER_MAX_CONNECTIONS":     "7",
		"MELDER_RECONNECT_INTERVAL":  "1m",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxConnections != 7 || c.ReconnectInterval != time.Minute {
		t.Fatalf("Überschreibungen nicht übernommen: %+v", c)
	}
}

func TestPlainPassword(t *testing.T) {
	c, err := FromEnv(env(map[string]string{"MELDER_ADMIN_PASSWORD": "geheim123"}))
	if err != nil {
		t.Fatal(err)
	}
	if bcrypt.CompareHashAndPassword([]byte(c.AdminPasswordHash), []byte("geheim123")) != nil {
		t.Fatal("Hash passt nicht zum Passwort")
	}
	if _, err := FromEnv(env(map[string]string{"MELDER_ADMIN_PASSWORD": "kurz"})); err == nil {
		t.Fatal("zu kurzes Passwort muss abgelehnt werden")
	}
	c, _ = FromEnv(env(map[string]string{"MELDER_ADMIN_PASSWORD": "geheim123", "MELDER_ADMIN_PASSWORD_HASH": "$2a$10$x"}))
	if c.AdminPasswordHash != "$2a$10$x" {
		t.Fatal("Hash muss Vorrang haben")
	}
}
