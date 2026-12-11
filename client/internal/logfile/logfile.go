// Package logfile schreibt eine Logdatei mit Größenbegrenzung: wird sie zu
// groß, wird sie nach <name>.1 verschoben (die alte .1 entfällt).
package logfile

import (
	"os"
	"sync"
)

// File ist ein io.Writer mit Rotation. Sicher für gleichzeitige Nutzung.
type File struct {
	mu      sync.Mutex
	path    string
	maxSize int64
	f       *os.File
	size    int64
}

// Open öffnet (oder erzeugt) die Logdatei. maxSize ist die Größe, ab der rotiert wird.
func Open(path string, maxSize int64) (*File, error) {
	l := &File{path: path, maxSize: maxSize}
	if err := l.open(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *File) open() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	l.f, l.size = f, st.Size()
	return nil
}

func (l *File) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return 0, os.ErrClosed
	}
	if l.size > 0 && l.size+int64(len(p)) > l.maxSize {
		l.rotate()
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err
}

func (l *File) rotate() {
	l.f.Close()
	backup := l.path + ".1"
	os.Remove(backup) // Windows: Rename überschreibt nicht immer
	os.Rename(l.path, backup)
	if err := l.open(); err != nil {
		// Notfalls an die alte Datei weiterschreiben, statt Logs zu verlieren.
		l.f, _ = os.OpenFile(backup, os.O_WRONLY|os.O_APPEND, 0o644)
	}
}

// Close schließt die Datei.
func (l *File) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}
