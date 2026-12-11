package backoff

import (
	"testing"
	"time"
)

func TestDelayGrowsAndCaps(t *testing.T) {
	max := Policy{Min: time.Second, Max: 30 * time.Second, Rand: func() float64 { return 0.999999 }}
	min := max
	min.Rand = func() float64 { return 0 }
	want := []time.Duration{1, 2, 4, 8, 16, 30, 30, 30}
	for i, w := range want {
		w *= time.Second
		if got := max.Delay(i); got < w-time.Millisecond || got > w {
			t.Errorf("Delay(%d) obere Grenze = %v, erwartet ~%v", i, got, w)
		}
		if got := min.Delay(i); got != w/2 {
			t.Errorf("Delay(%d) untere Grenze = %v, erwartet %v", i, got, w/2)
		}
	}
	if d := max.Delay(1000); d > 30*time.Second {
		t.Fatalf("Überlauf: %v", d)
	}
}

func TestDelayHasJitter(t *testing.T) {
	p := Default()
	seen := map[time.Duration]bool{}
	for i := 0; i < 20; i++ {
		seen[p.Delay(3)] = true
	}
	if len(seen) < 5 {
		t.Fatalf("zu wenig Streuung: %v", seen)
	}
}
