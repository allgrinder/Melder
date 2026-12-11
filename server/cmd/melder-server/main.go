// Befehl melder-server: Meldungs-Server mit SSE-Push und Admin-Webseite.
//
//	melder-server                 Server starten (Konfiguration per Umgebungsvariablen)
//	melder-server hash-password   bcrypt-Hash für MELDER_ADMIN_PASSWORD_HASH erzeugen (Passwort über stdin)
//	melder-server healthcheck     /healthz abfragen (für den Docker-HEALTHCHECK)
//	melder-server version
package main

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // Zeitzonen auch im scratch/distroless-Image (TZ=Europe/Berlin)

	"golang.org/x/crypto/bcrypt"

	"github.com/allgrinder/melder/server/internal/config"
	"github.com/allgrinder/melder/server/internal/server"
)

var version = "dev"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "hash-password":
			os.Exit(hashPassword())
		case "healthcheck":
			os.Exit(healthcheck())
		case "version", "--version":
			fmt.Println(version)
			return
		default:
			fmt.Fprintf(os.Stderr, "unbekannter Befehl %q (erlaubt: hash-password, healthcheck, version)\n", os.Args[1])
			os.Exit(2)
		}
	}

	cfg, err := config.FromEnv(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Konfigurationsfehler:\n"+err.Error())
		os.Exit(2)
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.LogLevel)); err != nil {
		level = slog.LevelInfo
	}
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level}))

	ids, err := dropPrivileges(filepath.Dir(cfg.DBPath))
	if err != nil {
		log.Error("Rechte abgeben fehlgeschlagen", "err", err)
		os.Exit(1)
	}
	if ids != "" {
		log.Info("läuft als Benutzer", "uid:gid", ids)
	}

	srv, err := server.New(cfg, log)
	if err != nil {
		log.Error("Start fehlgeschlagen", "err", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := srv.Run(ctx); err != nil {
		log.Error("Server beendet mit Fehler", "err", err)
		os.Exit(1)
	}
}

func hashPassword() int {
	fmt.Fprint(os.Stderr, "Passwort: ")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		fmt.Fprintln(os.Stderr, "\nkein Passwort gelesen")
		return 1
	}
	pw := strings.TrimRight(line, "\r\n")
	if len(pw) < 8 {
		fmt.Fprintln(os.Stderr, "\nPasswort muss mindestens 8 Zeichen haben")
		return 1
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pw), 12)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Fprintln(os.Stderr)
	fmt.Println(string(h))
	return 0
}

func healthcheck() int {
	addr := os.Getenv("MELDER_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	c := http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, resp.Status)
		return 1
	}
	return 0
}
