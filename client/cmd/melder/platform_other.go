//go:build !windows

package main

// Ohne Windows läuft der Client als Konsolenprogramm (für Entwicklung und
// Tests): Meldungen und Statuswechsel werden auf stdout ausgegeben.

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/allgrinder/melder/client/internal/app"
	"github.com/allgrinder/melder/client/internal/config"
)

type consoleUI struct{ a *app.App }

func (c consoleUI) StatusChanged() {
	st := c.a.Status()
	fmt.Printf("[Status] %s %s\n", st.Text(), st.Detail())
}

func (c consoleUI) ShowMessages(msgs []config.Message, replay bool) {
	for _, m := range msgs {
		tag := ""
		if replay {
			tag = " (nachgeliefert)"
		}
		fmt.Printf("[Meldung %d, %s]%s %s: %s\n", m.ID, m.Priority, tag, m.Title, m.Body)
	}
}

func (c consoleUI) ShowInfo(title, text string) { fmt.Printf("[Info] %s: %s\n", title, text) }

func runUI(a *app.App, configPath, logPath string, log *slog.Logger) error {
	a.UI = consoleUI{a}
	a.Start()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	for s := range sig {
		if s == syscall.SIGHUP { // wie "Neu verbinden" im Tray-Menü
			a.Start()
			continue
		}
		return errQuit
	}
	return nil
}

func setAutostart(bool) error { return errors.New("Autostart gibt es nur unter Windows") }

func singleInstance() (func(), bool, error) { return func() {}, true, nil }

func attachConsole() {}

func fatal(what string, err error) { fmt.Fprintln(os.Stderr, what+":", err) }
