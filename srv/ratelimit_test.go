package srv

import (
	"testing"
	"time"
)

func TestAttemptLimiter(t *testing.T) {
	now := time.Unix(0, 0)
	l := newAttemptLimiter(3, 10*time.Second)
	l.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		if ok, _ := l.allow("a"); !ok {
			t.Fatalf("attempt %d refused within the burst", i)
		}
		l.fail("a")
	}
	ok, wait := l.allow("a")
	if ok || wait != 10*time.Second {
		t.Fatalf("after the burst: ok=%v wait=%s", ok, wait)
	}
	if ok, _ := l.allow("b"); !ok {
		t.Fatal("another client must not be throttled")
	}
	now = now.Add(10 * time.Second)
	if ok, _ := l.allow("a"); !ok {
		t.Fatal("one token is back after one interval")
	}
}
