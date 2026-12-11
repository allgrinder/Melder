package ratelimit

import (
	"testing"
	"time"
)

func TestBurstThenRefill(t *testing.T) {
	now := time.Unix(1000, 0)
	l := New[string](3, 10*time.Second)
	l.SetClock(func() time.Time { return now })

	for i := 0; i < 3; i++ {
		if ok, _ := l.Allow("a"); !ok {
			t.Fatalf("Versuch %d im Burst abgelehnt", i+1)
		}
	}
	ok, wait := l.Allow("a")
	if ok || wait != 10*time.Second {
		t.Fatalf("4. Versuch: ok=%v wait=%v; erwartet abgelehnt, 10s", ok, wait)
	}
	if ok, _ := l.Allow("b"); !ok {
		t.Fatal("anderer Schlüssel darf nicht betroffen sein")
	}
	now = now.Add(10 * time.Second)
	if ok, _ := l.Allow("a"); !ok {
		t.Fatal("nach 10s muss wieder ein Versuch frei sein")
	}
	if ok, _ := l.Allow("a"); ok {
		t.Fatal("nur ein Token nachgefüllt")
	}
}

func TestExhaustedDoesNotConsume(t *testing.T) {
	now := time.Unix(1000, 0)
	l := New[string](1, time.Minute)
	l.SetClock(func() time.Time { return now })
	if ex, _ := l.Exhausted("x"); ex {
		t.Fatal("unbekannter Schlüssel ist nicht erschöpft")
	}
	if ex, _ := l.Exhausted("x"); ex {
		t.Fatal("Exhausted darf nichts verbrauchen")
	}
	l.Allow("x")
	if ex, wait := l.Exhausted("x"); !ex || wait != time.Minute {
		t.Fatalf("erschöpft erwartet, ex=%v wait=%v", ex, wait)
	}
}

func TestSweepRemovesIdleKeys(t *testing.T) {
	now := time.Unix(1000, 0)
	l := New[int](2, time.Second)
	l.SetClock(func() time.Time { return now })
	for i := 0; i < 100; i++ {
		l.Allow(i)
	}
	now = now.Add(2 * time.Minute)
	l.Allow(-1)
	if n := l.Len(); n != 1 {
		t.Fatalf("nach Aufräumen %d Schlüssel, erwartet 1", n)
	}
}
