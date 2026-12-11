//go:build windows

package main

import (
	"log/slog"
	"os"

	"golang.org/x/sys/windows"

	"github.com/allgrinder/melder/client/internal/app"
	"github.com/allgrinder/melder/client/internal/winui"
)

func runUI(a *app.App, configPath, logPath string, log *slog.Logger) error {
	winui.EnableDPIAwareness()
	t := &winui.Tray{App: a, Log: log, ConfigPath: configPath, LogPath: logPath}
	a.UI = t
	a.Start()
	if st := a.Status(); st.ConfigErr != nil {
		t.ShowInfo("Melder ist noch nicht eingerichtet",
			"Bitte server_url und token eintragen, speichern und im Tray-Menü „Neu verbinden“ wählen.")
		winui.OpenInNotepad(configPath)
	}
	return t.Run()
}

func setAutostart(on bool) error { return winui.SetAutostart(on) }

func singleInstance() (func(), bool, error) { return winui.SingleInstance() }

// attachConsole hängt sich an das cmd-Fenster des Aufrufers, damit
// --install & Co. etwas ausgeben können (GUI-Programme haben keine Konsole).
func attachConsole() {
	if !winui.AttachParentConsole() {
		return
	}
	for _, f := range []struct {
		std uint32
		dst **os.File
	}{{windows.STD_OUTPUT_HANDLE, &os.Stdout}, {windows.STD_ERROR_HANDLE, &os.Stderr}} {
		if h, err := windows.GetStdHandle(f.std); err == nil && h != 0 && h != windows.InvalidHandle {
			if _, err := windows.GetFileType(h); err == nil {
				continue // bereits umgeleitet (Datei/Pipe) – so lassen
			}
		}
		if out, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
			*f.dst = out
		}
	}
	os.Stdout.WriteString("\r\n")
}

func fatal(what string, err error) {
	winui.MessageBox("Melder", what+":\n"+err.Error(), 0x10)
}
