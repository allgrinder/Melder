//go:build linux

package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// dropPrivileges: Startet der Prozess als root (z. B. unter Unraid), wird das
// Datenverzeichnis an PUID/PGID übergeben und der Prozess wechselt dauerhaft
// zu diesem Benutzer – noch bevor die Datenbank geöffnet wird. Ohne root
// passiert nichts. Standard ist 65532:65532 (nonroot im distroless-Image),
// unter Unraid üblich 99:100.
func dropPrivileges(dataDir string) (string, error) {
	if os.Getuid() != 0 {
		return "", nil
	}
	uid, err := envID("PUID", 65532)
	if err != nil {
		return "", err
	}
	gid, err := envID("PGID", 65532)
	if err != nil {
		return "", err
	}
	if uid == 0 {
		return "", fmt.Errorf("PUID=0 ist nicht erlaubt – der Server läuft nie als root")
	}
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return "", fmt.Errorf("Datenverzeichnis %s: %w", dataDir, err)
	}
	err = filepath.WalkDir(dataDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) == uid && int(st.Gid) == gid {
			return nil
		}
		return os.Lchown(p, uid, gid)
	})
	if err != nil {
		return "", fmt.Errorf("Rechte für %s setzen: %w", dataDir, err)
	}
	// Reihenfolge wichtig: erst Gruppen, dann GID, zuletzt UID.
	if err := syscall.Setgroups([]int{gid}); err != nil {
		return "", fmt.Errorf("setgroups: %w", err)
	}
	if err := syscall.Setgid(gid); err != nil {
		return "", fmt.Errorf("setgid: %w", err)
	}
	if err := syscall.Setuid(uid); err != nil {
		return "", fmt.Errorf("setuid: %w", err)
	}
	if os.Getuid() == 0 || os.Geteuid() == 0 {
		return "", fmt.Errorf("Rechte konnten nicht abgegeben werden")
	}
	return fmt.Sprintf("%d:%d", uid, gid), nil
}

func envID(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s: ganze Zahl >= 0 erwartet, %q erhalten", key, v)
	}
	return n, nil
}
