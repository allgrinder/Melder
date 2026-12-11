package config

import (
	"testing"
	"time"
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
