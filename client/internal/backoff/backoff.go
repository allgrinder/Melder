// Package backoff berechnet wachsende Wartezeiten mit Zufallsanteil.
package backoff

import (
	"math/rand/v2"
	"time"
)

// Policy: Wartezeit verdoppelt sich ab Min bis Max; davon wird zufällig ein
// Wert zwischen 50 % und 100 % gewählt, damit nicht alle Clients nach einem
// Serverneustart im selben Moment neu verbinden.
type Policy struct {
	Min, Max time.Duration
	// Rand liefert eine Zufallszahl in [0,1); nil = math/rand.
	Rand func() float64
}

// Default: 1 s, 2 s, 4 s … bis höchstens 5 min.
func Default() Policy { return Policy{Min: time.Second, Max: 5 * time.Minute} }

// Delay liefert die Wartezeit vor Versuch Nummer attempt (0 = erster Fehlversuch).
func (p Policy) Delay(attempt int) time.Duration {
	d := p.Min
	for i := 0; i < attempt && d < p.Max; i++ {
		d *= 2
	}
	if d > p.Max {
		d = p.Max
	}
	r := p.Rand
	if r == nil {
		r = rand.Float64
	}
	return d/2 + time.Duration(r()*float64(d/2))
}
