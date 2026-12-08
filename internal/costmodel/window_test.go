package costmodel

import (
	"math"
	"testing"
)

func TestWindowMax(t *testing.T) {
	// inputs(): latenza 2 ms, 1e6 B/s, A = 2, nessun answer_ms (ritorno =
	// latenza). U = 2 + byte/1000.
	noCycle := inputs()
	noCycle.CycleMS = nil
	tests := []struct {
		name         string
		in           Inputs
		split, limit int
		want         int
		wantOK       bool
	}{
		// U = 52, S = 12, ritorno 2: 66 / max(0 + 2, 50) → 2. Senza il
		// termine del link sarebbe ⌈66 / 2⌉ = 33.
		{"split -1, link più lento del device", inputs(), -1, 8, 2, true},
		// U = 22, S = 8: 32 / max(10 + 2, 20) → 2.
		{"split 0", inputs(), 0, 8, 2, true},
		// U = 12, S = 4: 18 / max(30 + 2, 10) → 1.
		{"split 1, device più lento del frame in volo", inputs(), 1, 8, 1, true},
		// Rete non limitante: U = 0, ritorno al minimo 1: 13 / 2 → 7.
		{"localhost", localhost(inputs()), -1, 8, 7, true},
		{"localhost, limitata", localhost(inputs()), -1, 3, 3, true},
		{"ingresso mancante", noCycle, 0, 8, 1, false},
		{"split LOCAL", inputs(), 2, 8, 1, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, ok := WindowMax(tt.in, tt.split, 2, tt.limit)
			if w != tt.want || ok != tt.wantOK {
				t.Errorf("WindowMax = %d, %v; attesi %d, %v", w, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestWindowMaxHugeRatio(t *testing.T) {
	// Ciclo al minimo (simMinCycleMS) e S enorme: il rapporto supera di molto
	// un int32; il risultato deve restare limit, mai un overflow.
	in := localhost(inputs())
	zero := 0.0
	in.CycleMS = &zero
	in.ServiceMS[-1] = 1e12
	if w, ok := WindowMax(in, -1, 2, 8); w != 8 || !ok {
		t.Errorf("WindowMax = %d, %v; attesi 8, true", w, ok)
	}
}

func TestWindowMaxNaN(t *testing.T) {
	// Un ingresso NaN non deve arrivare alla conversione in int.
	in := inputs()
	in.ServiceMS[-1] = math.NaN()
	if w, ok := WindowMax(in, -1, 2, 8); w != 8 || !ok {
		t.Errorf("WindowMax = %d, %v; attesi 8, true", w, ok)
	}
}
