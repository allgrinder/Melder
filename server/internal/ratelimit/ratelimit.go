// Package ratelimit implementiert einen einfachen Token-Bucket pro Schlüssel.
package ratelimit

import (
	"sync"
	"time"
)

// Limiter begrenzt Ereignisse pro Schlüssel: burst sofort, danach eines je interval.
type Limiter[K comparable] struct {
	mu        sync.Mutex
	interval  time.Duration
	burst     float64
	buckets   map[K]*bucket
	lastSweep time.Time
	now       func() time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

// New erzeugt einen Limiter. burst < 1 wird als 1 behandelt.
func New[K comparable](burst int, interval time.Duration) *Limiter[K] {
	if burst < 1 {
		burst = 1
	}
	return &Limiter[K]{interval: interval, burst: float64(burst), buckets: make(map[K]*bucket), now: time.Now}
}

// SetClock ersetzt die Uhr (für Tests).
func (l *Limiter[K]) SetClock(now func() time.Time) { l.now = now }

func (l *Limiter[K]) refill(k K, now time.Time) *bucket {
	b, ok := l.buckets[k]
	if !ok {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[k] = b
		return b
	}
	if l.interval > 0 {
		b.tokens += float64(now.Sub(b.last)) / float64(l.interval)
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
	} else {
		b.tokens = l.burst
	}
	b.last = now
	return b
}

// Allow verbraucht ein Token für k. Ist keines frei, liefert es false und die
// Wartezeit bis zum nächsten freien Token.
func (l *Limiter[K]) Allow(k K) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.sweep(now)
	b := l.refill(k, now)
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	return false, time.Duration((1 - b.tokens) * float64(l.interval))
}

// Exhausted meldet, ob für k aktuell kein Token frei ist, ohne eines zu verbrauchen.
func (l *Limiter[K]) Exhausted(k K) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[k]
	if !ok {
		return false, 0
	}
	b = l.refill(k, l.now())
	if b.tokens >= 1 {
		return false, 0
	}
	return true, time.Duration((1 - b.tokens) * float64(l.interval))
}

// sweep entfernt höchstens einmal pro Minute volle (also unbenutzte) Buckets.
func (l *Limiter[K]) sweep(now time.Time) {
	if now.Sub(l.lastSweep) < time.Minute {
		return
	}
	l.lastSweep = now
	for k, b := range l.buckets {
		full := l.interval <= 0 || b.tokens+float64(now.Sub(b.last))/float64(l.interval) >= l.burst
		if full {
			delete(l.buckets, k)
		}
	}
}

// Len liefert die Anzahl gemerkter Schlüssel (für Tests).
func (l *Limiter[K]) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}
