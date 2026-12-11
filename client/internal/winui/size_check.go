//go:build windows && (amd64 || arm64)

package winui

import "unsafe"

// Kompilierzeit-Prüfung: sizeof(NOTIFYICONDATAW) ist auf 64 Bit 976 Bytes.
var (
	_ [976 - unsafe.Sizeof(notifyIconData{})]byte
	_ [unsafe.Sizeof(notifyIconData{}) - 976]byte
)
