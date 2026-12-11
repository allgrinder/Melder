// Melder-Client: empfängt Meldungen per Server-Sent Events und zeigt sie als
// Windows-Benachrichtigung an. Läuft im Hintergrund mit Tray-Icon.
//
//	melder.exe                                Client starten
//	melder.exe --install                      Autostart einrichten (HKCU\...\Run)
//	melder.exe --uninstall                    Autostart entfernen
//	melder.exe --server URL --token TOKEN     Konfiguration eintragen
//	melder.exe --version
package main

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"

	"github.com/allgrinder/melder/client/internal/app"
	"github.com/allgrinder/melder/client/internal/config"
	"github.com/allgrinder/melder/client/internal/logfile"
)

var version = "dev"

const maxLogSize = 1 << 20 // 1 MiB, plus eine ältere Datei melder.log.1

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) > 0 {
		attachConsole() // Ausgaben im aufrufenden cmd-Fenster sichtbar machen
	}
	fs := flag.NewFlagSet("melder", flag.ContinueOnError)
	install := fs.Bool("install", false, "Autostart für den aktuellen Benutzer einrichten")
	uninstall := fs.Bool("uninstall", false, "Autostart entfernen")
	server := fs.String("server", "", "Server-Adresse eintragen, z. B. 192.168.1.50 (wird zu http://192.168.1.50:8080) oder https://melder.example.org")
	token := fs.String("token", "", "Client-Token in die config.json eintragen")
	showVersion := fs.Bool("version", false, "Version anzeigen")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	dir, err := config.Dir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Konfigurationsverzeichnis:", err)
		return 1
	}
	store := &config.Store{Path: filepath.Join(dir, "config.json")}

	if len(args) == 0 {
		return runApp(dir, store)
	}
	if *showVersion {
		fmt.Println("Melder-Client", version)
	}
	if *server != "" || *token != "" {
		err := store.Update(func(c *config.Config) {
			if *server != "" {
				c.ServerURL = config.NormalizeServerURL(*server)
			}
			if *token != "" {
				c.Token = *token
			}
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, "Konfiguration speichern:", err)
			return 1
		}
		cfg, _ := store.Load()
		if err := cfg.Validate(); err != nil {
			fmt.Fprintln(os.Stderr, "Hinweis:", err)
		}
		fmt.Println("Konfiguration gespeichert:", store.Path)
		fmt.Println("Server:", cfg.EventsURL())
	}
	if *install && *uninstall {
		fmt.Fprintln(os.Stderr, "--install und --uninstall schließen sich aus")
		return 2
	}
	if *install || *uninstall {
		if err := setAutostart(*install); err != nil {
			fmt.Fprintln(os.Stderr, "Autostart:", err)
			return 1
		}
		if *install {
			fmt.Println("Autostart eingerichtet.")
		} else {
			fmt.Println("Autostart entfernt.")
		}
	}
	return 0
}

func runApp(dir string, store *config.Store) (code int) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fatal("Verzeichnis anlegen", err)
		return 1
	}
	logPath := filepath.Join(dir, "melder.log")
	lf, err := logfile.Open(logPath, maxLogSize)
	if err != nil {
		fatal("Logdatei öffnen", err)
		return 1
	}
	defer lf.Close()
	log := slog.New(slog.NewTextHandler(lf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	defer func() {
		if r := recover(); r != nil {
			log.Error("Absturz", "panic", r, "stack", string(debug.Stack()))
			code = 3
		}
	}()

	release, ok, err := singleInstance()
	if err != nil {
		log.Error("Einzelinstanz-Prüfung", "err", err)
	} else if !ok {
		log.Info("Client läuft bereits – zweite Instanz beendet sich")
		return 0
	} else {
		defer release()
	}

	log.Info("Melder-Client startet", "version", version, "config", store.Path)
	a := &app.App{Store: store, Log: log, Version: version}
	err = runUI(a, store.Path, logPath, log)
	a.Stop()
	if err != nil && !errors.Is(err, errQuit) {
		log.Error("Oberfläche", "err", err)
		fatal("Oberfläche", err)
		return 1
	}
	log.Info("Melder-Client beendet")
	return 0
}

var errQuit = errors.New("beendet")
