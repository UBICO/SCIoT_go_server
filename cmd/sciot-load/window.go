package main

import (
	"slices"
	"sync"

	"github.com/UBICO/SCIoT_go_server/internal/api"
)

// window accumula i frame calcolati tra due heartbeat: la telemetria di un
// heartbeat è la finestra dal precedente (docs/PROTOCOL.md, heartbeat). La
// scrive la goroutine del calcolo (add), la legge e azzera quella degli
// heartbeat (snapshot): per questo il mutex.
type window struct {
	mu       sync.Mutex
	count    int       // frame completati
	totalSum float64   // somma dei tempi di calcolo dei frame (ms)
	totalMax float64   // il frame più lento
	segSum   []float64 // per segmento: somma dei tempi
	segCount []int     // per segmento: quante volte ha girato
}

func newWindow(segments int) *window {
	return &window{segSum: make([]float64, segments), segCount: make([]int, segments)}
}

// add registra un frame LOCAL: seg[i] è il tempo del segmento i. In LOCAL un
// frame esegue tutti i segmenti, e il suo tempo di calcolo è la loro somma.
func (w *window) add(seg []float64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var total float64
	for i, ms := range seg {
		w.segSum[i] += ms
		w.segCount[i]++
		total += ms
	}
	w.count++
	w.totalSum += total
	w.totalMax = max(w.totalMax, total)
}

// reset scarta la finestra (nuova sessione, nuova policy).
func (w *window) reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.resetLocked()
}

func (w *window) resetLocked() {
	w.count, w.totalSum, w.totalMax = 0, 0, 0
	clear(w.segSum)
	clear(w.segCount)
}

// snapshot restituisce la telemetria della finestra e la azzera, in un solo
// passo sotto il lock: un frame che finisce in mezzo va o in questa finestra o
// nella prossima, mai in nessuna o in due.
//
// Le regole sono quelle della tabella "Telemetry" di docs/PROTOCOL.md (il
// server le controlla in api.Telemetry.Validate): con count 0 media e massimo
// restano nil ("assente", non 0); SegmentMS e SegmentCount ci sono sempre,
// uno per segmento. I campi opzionali che questi device non misurano
// (cpu_load, memoria, wait_ms, answer_ms) restano nil; RTTMS lo mette tick.
func (w *window) snapshot() api.Telemetry {
	w.mu.Lock()
	defer w.mu.Unlock()
	t := api.Telemetry{
		InferenceCount: w.count,
		SegmentMS:      make([]*float64, len(w.segSum)),
		SegmentCount:   slices.Clone(w.segCount), // resetLocked azzera l'originale
	}
	if w.count > 0 {
		mean, maxMS := w.totalSum/float64(w.count), w.totalMax
		t.InferenceTimeMS, t.InferenceTimeMaxMS = &mean, &maxMS
	}
	for i, n := range w.segCount {
		if n > 0 {
			v := w.segSum[i] / float64(n)
			t.SegmentMS[i] = &v
		}
	}
	w.resetLocked()
	return t
}
