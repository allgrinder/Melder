package logfile

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRotation(t *testing.T) {
	p := filepath.Join(t.TempDir(), "melder.log")
	l, err := Open(p, 100)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 7; i++ {
		l.Write([]byte(fmt.Sprintf("%d%s\n", i, strings.Repeat("x", 38)))) // 40 Bytes
	}
	l.Close()
	cur, _ := os.ReadFile(p)
	old, _ := os.ReadFile(p + ".1")
	if len(cur) > 100 || len(old) > 100 {
		t.Fatalf("Größen: aktuell %d, alt %d", len(cur), len(old))
	}
	// Die jüngsten Zeilen (4, 5, 6) müssen erhalten sein.
	all := string(old) + string(cur)
	if !strings.HasPrefix(string(cur), "6") || !strings.Contains(all, "\n5") || !strings.HasPrefix(string(old), "4") {
		t.Fatalf("jüngste Zeilen fehlen: alt=%q aktuell=%q", old, cur)
	}
}

func TestAppendsToExisting(t *testing.T) {
	p := filepath.Join(t.TempDir(), "melder.log")
	os.WriteFile(p, []byte("alt\n"), 0o644)
	l, _ := Open(p, 1000)
	l.Write([]byte("neu\n"))
	l.Close()
	if b, _ := os.ReadFile(p); string(b) != "alt\nneu\n" {
		t.Fatalf("Inhalt %q", b)
	}
}
