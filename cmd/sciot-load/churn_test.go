package main

import (
	"context"
	"math/rand/v2"
	"sync"
	"testing"
	"time"
)

// startSlots fa girare n posti con il ricambio ch fino alla fine del test.
func (b *testBench) startSlots(t *testing.T, ch churn, n int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { slot(ctx, b.sh, ch, i, "t", 1) })
	}
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})
}

func lifeEvents(lines []map[string]any, ev string) []map[string]any {
	var out []map[string]any
	for _, l := range lines {
		if l["kind"] == "life" && l["event"] == ev {
			out = append(out, l)
		}
	}
	return out
}

// Stesso id: il device rientra, si registra di nuovo, e lo store del server
// resta di un device.
func TestChurnSameID(t *testing.T) {
	b := newTestBench(t, nil)
	b.startSlots(t, churn{life: 300 * time.Millisecond, off: 50 * time.Millisecond}, 1)

	waitFor(t, "3 joins, each with its register", func() bool {
		lines := b.lines(t)
		return len(lifeEvents(lines, "join")) >= 3 && count(lines, "register", "t-load-000", status(200)) >= 3
	})
	lines := b.lines(t)
	joins, leaves := lifeEvents(lines, "join"), lifeEvents(lines, "leave")
	if len(leaves) < 2 || len(leaves) > len(joins) {
		t.Errorf("%d joins, %d leaves: want a leave between two joins", len(joins), len(leaves))
	}
	for _, j := range joins {
		if j["device"] != "t-load-000" || j["slot"] != 0.0 {
			t.Errorf("join %v: want device t-load-000, slot 0", j)
		}
		if ms := j["life_ms"].(float64); ms < 150 || ms > 450 {
			t.Errorf("life_ms %v: want 0.5-1.5 × 300", ms)
		}
	}
	if n := b.devices.Len(); n != 1 {
		t.Errorf("%d devices in the server's store, want 1", n)
	}
}

// Id nuovi: ogni rientro è un device in più nello store del server (che non
// cancella mai un device: è ciò che il run di ricambio misura).
func TestChurnNewIDs(t *testing.T) {
	b := newTestBench(t, nil)
	b.startSlots(t, churn{life: 300 * time.Millisecond, off: 50 * time.Millisecond, newIDs: true}, 1)

	waitFor(t, "3 joins", func() bool { return len(lifeEvents(b.lines(t), "join")) >= 3 })
	seen := map[any]bool{}
	for _, j := range lifeEvents(b.lines(t), "join") {
		if seen[j["device"]] {
			t.Errorf("device %v joined twice with -churn-new-ids", j["device"])
		}
		seen[j["device"]] = true
	}
	waitFor(t, "3 devices in the server's store", func() bool { return b.devices.Len() >= 3 })
}

// Senza ricambio un posto è un device per tutto il run, senza eventi life.
func TestNoChurn(t *testing.T) {
	b := newTestBench(t, nil)
	b.startSlots(t, churn{}, 2)
	waitFor(t, "2 devices registered", func() bool {
		lines := b.lines(t)
		return count(lines, "register", "t-load-000", status(200)) == 1 &&
			count(lines, "register", "t-load-001", status(200)) == 1
	})
	time.Sleep(300 * time.Millisecond)
	if n := len(lifeEvents(b.lines(t), "join")); n != 0 {
		t.Errorf("%d join events without churn", n)
	}
}

func TestLifetime(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 1))
	lo, hi := time.Hour, time.Duration(0)
	for range 1000 {
		l := lifetime(rng, 10*time.Second)
		lo, hi = min(lo, l), max(hi, l)
	}
	if lo < 5*time.Second || hi > 15*time.Second || hi-lo < 9*time.Second {
		t.Errorf("1000 lifetimes in [%v, %v]: want spread over [5s, 15s]", lo, hi)
	}
}

func TestSlotID(t *testing.T) {
	for _, c := range []struct {
		k      int
		newIDs bool
		want   string
	}{
		{0, false, "p-load-007"},
		{3, false, "p-load-007"},
		{0, true, "p-load-007"},
		{3, true, "p-load-007-r3"},
	} {
		if got := slotID("p", 7, c.k, c.newIDs); got != c.want {
			t.Errorf("slotID(k %d, newIDs %v) = %q, want %q", c.k, c.newIDs, got, c.want)
		}
	}
}
