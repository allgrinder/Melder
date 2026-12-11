// Package config liest die Konfiguration aus Umgebungsvariablen.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// Config enthält alle Einstellungen des Servers.
type Config struct {
	Addr              string        // MELDER_ADDR
	DBPath            string        // MELDER_DB_PATH
	AdminUser         string        // MELDER_ADMIN_USER
	AdminPasswordHash string        // MELDER_ADMIN_PASSWORD_HASH oder _FILE
	SessionTTL        time.Duration // MELDER_SESSION_TTL
	MaxConnections    int           // MELDER_MAX_CONNECTIONS
	MaxMessageBytes   int           // MELDER_MAX_MESSAGE_BYTES
	QueueSize         int           // MELDER_QUEUE_SIZE
	Heartbeat         time.Duration // MELDER_HEARTBEAT
	WriteTimeout      time.Duration // MELDER_WRITE_TIMEOUT
	ReplayMax         int           // MELDER_REPLAY_MAX
	ReconnectBurst    int           // MELDER_RECONNECT_BURST
	ReconnectInterval time.Duration // MELDER_RECONNECT_INTERVAL
	AuthFailBurst     int           // MELDER_AUTHFAIL_BURST
	AuthFailInterval  time.Duration // MELDER_AUTHFAIL_INTERVAL
	ProxyHeader       string        // MELDER_TRUSTED_PROXY_HEADER
	LogLevel          string        // MELDER_LOG_LEVEL
}

// Default liefert die Standardwerte.
func Default() Config {
	return Config{
		Addr:              ":8080",
		DBPath:            "/data/melder.db",
		AdminUser:         "admin",
		SessionTTL:        12 * time.Hour,
		MaxConnections:    1000,
		MaxMessageBytes:   4096,
		QueueSize:         16,
		Heartbeat:         30 * time.Second,
		WriteTimeout:      10 * time.Second,
		ReplayMax:         200,
		ReconnectBurst:    5,
		ReconnectInterval: 10 * time.Second,
		AuthFailBurst:     10,
		AuthFailInterval:  30 * time.Second,
		LogLevel:          "info",
	}
}

// FromEnv liest die Konfiguration über getenv (meist os.Getenv).
func FromEnv(getenv func(string) string) (Config, error) {
	c := Default()
	var errs []error
	str := func(key string, dst *string) {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			*dst = v
		}
	}
	num := func(key string, dst *int, min int) {
		v := strings.TrimSpace(getenv(key))
		if v == "" {
			return
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < min {
			errs = append(errs, fmt.Errorf("%s: ganze Zahl >= %d erwartet, %q erhalten", key, min, v))
			return
		}
		*dst = n
	}
	dur := func(key string, dst *time.Duration) {
		v := strings.TrimSpace(getenv(key))
		if v == "" {
			return
		}
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			errs = append(errs, fmt.Errorf("%s: Dauer wie 30s oder 1h erwartet, %q erhalten", key, v))
			return
		}
		*dst = d
	}

	str("MELDER_ADDR", &c.Addr)
	str("MELDER_DB_PATH", &c.DBPath)
	str("MELDER_ADMIN_USER", &c.AdminUser)
	str("MELDER_ADMIN_PASSWORD_HASH", &c.AdminPasswordHash)
	if f := strings.TrimSpace(getenv("MELDER_ADMIN_PASSWORD_HASH_FILE")); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			errs = append(errs, fmt.Errorf("MELDER_ADMIN_PASSWORD_HASH_FILE: %w", err))
		}
		c.AdminPasswordHash = strings.TrimSpace(string(b))
	}
	dur("MELDER_SESSION_TTL", &c.SessionTTL)
	num("MELDER_MAX_CONNECTIONS", &c.MaxConnections, 1)
	num("MELDER_MAX_MESSAGE_BYTES", &c.MaxMessageBytes, 64)
	num("MELDER_QUEUE_SIZE", &c.QueueSize, 1)
	dur("MELDER_HEARTBEAT", &c.Heartbeat)
	dur("MELDER_WRITE_TIMEOUT", &c.WriteTimeout)
	num("MELDER_REPLAY_MAX", &c.ReplayMax, 1)
	num("MELDER_RECONNECT_BURST", &c.ReconnectBurst, 1)
	dur("MELDER_RECONNECT_INTERVAL", &c.ReconnectInterval)
	num("MELDER_AUTHFAIL_BURST", &c.AuthFailBurst, 1)
	dur("MELDER_AUTHFAIL_INTERVAL", &c.AuthFailInterval)
	str("MELDER_TRUSTED_PROXY_HEADER", &c.ProxyHeader)
	str("MELDER_LOG_LEVEL", &c.LogLevel)

	// Alternative für einfache Einrichtung (z. B. Unraid): Klartext-Passwort,
	// das beim Start gehasht wird. Ein gesetzter Hash hat Vorrang.
	if pw := getenv("MELDER_ADMIN_PASSWORD"); c.AdminPasswordHash == "" && pw != "" {
		if len(pw) < 8 {
			errs = append(errs, errors.New("MELDER_ADMIN_PASSWORD muss mindestens 8 Zeichen haben"))
		} else if h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost); err != nil {
			errs = append(errs, fmt.Errorf("MELDER_ADMIN_PASSWORD: %w", err))
		} else {
			c.AdminPasswordHash = string(h)
		}
	}
	if c.AdminPasswordHash == "" {
		errs = append(errs, errors.New("Admin-Passwort fehlt: MELDER_ADMIN_PASSWORD oder MELDER_ADMIN_PASSWORD_HASH (bzw. _FILE) setzen; Hash erzeugen mit: melder-server hash-password"))
	} else if !strings.HasPrefix(c.AdminPasswordHash, "$2") {
		errs = append(errs, errors.New("MELDER_ADMIN_PASSWORD_HASH ist kein bcrypt-Hash (beginnt nicht mit $2); in .env-Dateien in einfache Anführungszeichen setzen"))
	}
	return c, errors.Join(errs...)
}
