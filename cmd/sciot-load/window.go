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
	waitMS   float64   // attese di un posto nella finestra dei frame in volo
	ansSum   float64   // somma degli answer_ms dei frame partiti da soli
	ansN     int
}

func newWindow(segments int) *window {
	return &window{segSum: make([]float64, segments), segCount: make([]int, segments)}
}

// add registra un frame: seg[i] è il tempo del segmento i, da 0. In LOCAL
// seg sono tutti i segmenti, in SPLIT il prefisso 0..k (come il client, che
// in SPLIT misura il prefisso); il tempo di calcolo è la loro somma.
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

// addSegments registra segmenti eseguiti fuori da un frame contato: il
// completamento in locale di un frame SPLIT (segmenti first..). Vanno in
// segment_ms, non in inference_count (record_segments del client Python).
func (w *window) addSegments(first int, seg []float64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i, ms := range seg {
		w.segSum[first+i] += ms
		w.segCount[first+i]++
	}
}

// addWait somma un'attesa di un posto nella finestra (telemetria wait_ms).
func (w *window) addWait(ms float64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.waitMS += ms
}

// addAnswer registra l'answer_ms di un frame partito da solo.
func (w *window) addAnswer(ms float64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ansSum += ms
	w.ansN++
}

// reset scarta la finestra (nuova sessione, nuova policy).
func (w *window) reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.resetLocked()
}

func (w *window) resetLocked() {
	w.count, w.totalSum, w.totalMax = 0, 0, 0
	w.waitMS, w.ansSum, w.ansN = 0, 0, 0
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
// (cpu_load, memoria) restano nil; RTTMS lo mette tick.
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
	// Assenti se non c'è nulla da dire: wait_ms = 0 è un client che non
	// aspetta; senza campioni di answer_ms il server tiene la stima che aveva.
	if w.waitMS > 0 {
		wait := w.waitMS
		t.WaitMS = &wait
	}
	if w.ansN > 0 {
		ans := w.ansSum / float64(w.ansN)
		t.AnswerMS = &ans
	}
	w.resetLocked()
	return t
}
