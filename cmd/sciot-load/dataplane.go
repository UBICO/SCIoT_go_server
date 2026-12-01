package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/UBICO/SCIoT_go_server/internal/api"
	"github.com/coder/websocket"
)

// streamClosed è l'esito dei frame in volo quando lo stream si chiude (come
// STREAM_CLOSED del client Python): il device li finisce in locale.
const streamClosed = "stream_closed"

// conn è il data plane di uno stream aperto, dall'hello alla chiusura: i
// frame in volo e la finestra. Lo usano due goroutine: quella del calcolo
// manda (send, waitSlot), quella dello stream riceve (take, close). Come
// DataPlaneClient del client Python (data_plane_client.py).
type conn struct {
	ws    *websocket.Conn
	hello api.Hello
	input map[int]int // split point → byte dell'activation (dall'hello)

	mu       sync.Mutex
	closed   bool
	inflight map[uint64]*pending
	// freed riceve un segnale quando un posto si libera o lo stream si
	// chiude: waitSlot si sveglia. Capacità 1: un segnale basta, waitSlot
	// ricontrolla lo stato.
	freed chan struct{}
}

// pending è un frame in SPLIT, dall'inizio del prefisso alla risposta.
type pending struct {
	seq        uint64
	split      int
	version    uint64
	deadlineMS float64   // X: il tempo per finirlo in locale, anche la deadline del frame
	started    time.Time // inizio del prefisso (la "cattura")
	prefixMS   float64   // tempo dei segmenti 0..split
	waitMS     float64   // attesa di un posto dopo il prefisso (regola 2)
	sentAt     time.Time
	// alone: nessun altro frame in volo per tutto il suo viaggio (answer_ms,
	// docs/PROTOCOL.md, telemetria). send lo mette e lo toglie.
	alone bool
}

// answer è una risposta a un frame: result (Result non nil) o errore
// (Code), anche streamClosed. La mette in coda la goroutine dello stream, la
// gestisce quella del calcolo all'inizio del ciclo (drain), come il client.
type answer struct {
	p      *pending
	result *api.InferenceResult
	code   string
	at     time.Time // quando è arrivata (per rtt e tempo end-to-end)
	rttMS  float64   // da sentAt ad at; 0 per streamClosed
}

func newConn(ws *websocket.Conn, h api.Hello) *conn {
	c := &conn{
		ws: ws, hello: h, input: make(map[int]int, len(h.Segments)),
		inflight: make(map[uint64]*pending), freed: make(chan struct{}, 1),
	}
	for _, s := range h.Segments {
		c.input[s.SplitPoint] = s.InputBytes
	}
	return c
}

// limit è la finestra: quella della policy, al massimo quella dell'hello.
func (c *conn) limit(window *int) int {
	if window == nil {
		return c.hello.MaxInflight
	}
	return min(*window, c.hello.MaxInflight)
}

func (c *conn) signal() {
	select {
	case c.freed <- struct{}{}:
	default:
	}
}

// send manda il frame p senza aspettare la risposta. false, senza mandarlo,
// se la finestra è piena o lo stream è chiuso: il chiamante lo finisce in
// locale (o aspetta un posto).
func (c *conn) send(ctx context.Context, p *pending, window *int) (bool, error) {
	n, ok := c.input[p.split]
	if !ok {
		return false, fmt.Errorf("split point %d not in the hello", p.split)
	}
	c.mu.Lock()
	if c.closed || len(c.inflight) >= c.limit(window) {
		c.mu.Unlock()
		return false, nil
	}
	// Nella finestra PRIMA di mandarlo: la risposta può arrivare prima che
	// Write ritorni, e la goroutine dello stream deve trovarlo.
	p.sentAt = time.Now()
	p.alone = len(c.inflight) == 0
	for _, o := range c.inflight {
		o.alone = false
	}
	c.inflight[p.seq] = p
	c.mu.Unlock()

	deadline := p.deadlineMS
	hdr, err := json.Marshal(api.FrameHeader{
		Type: api.MsgFrame, SequenceID: p.seq, PolicyVersion: p.version,
		SplitPoint: p.split, Encoding: "float32", CapturedAt: p.started.UTC(),
		DeadlineMS: &deadline,
	})
	if err != nil {
		return false, err
	}
	if err := c.ws.Write(ctx, websocket.MessageBinary, api.EncodeBinary(hdr, zeros(n))); err != nil {
		// Mai partito: lo si riprende qui. Gli altri li riporta close.
		if c.take(p.seq) == nil {
			return true, nil // close l'ha già riportato come streamClosed
		}
		return false, nil
	}
	return true, nil
}

func (c *conn) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// slotETA è fra quanti ms si libera un posto: il frame più vecchio in volo
// riceve la risposta rttMS dopo l'invio. ok = false se la finestra non è
// piena o lo stream è chiuso; un valore <= 0 è un posto in ritardo.
func (c *conn) slotETA(window *int, rttMS float64) (ms float64, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || len(c.inflight) < c.limit(window) {
		return 0, false
	}
	var oldest time.Time
	for _, p := range c.inflight {
		if oldest.IsZero() || p.sentAt.Before(oldest) {
			oldest = p.sentAt
		}
	}
	return durationMS(time.Until(oldest)) + rttMS, true
}

// waitSlot aspetta, al massimo timeout, che ci sia un posto nella finestra.
// free: c'è un posto (send può comunque trovare lo stream chiuso); waited:
// quanto ha aspettato, in ms.
func (c *conn) waitSlot(ctx context.Context, window *int, timeout time.Duration) (free bool, waited float64) {
	start := time.Now()
	t := time.NewTimer(timeout)
	defer t.Stop()
	for {
		c.mu.Lock()
		closed, full := c.closed, len(c.inflight) >= c.limit(window)
		c.mu.Unlock()
		if closed || !full {
			return !closed, durationMS(time.Since(start))
		}
		select {
		case <-c.freed:
		case <-t.C:
			return false, durationMS(time.Since(start))
		case <-ctx.Done():
			return false, durationMS(time.Since(start))
		}
	}
}

// take toglie il frame seq dalla finestra (è arrivata la sua risposta); nil
// se non c'è (risposta a un frame sconosciuto, o già riportato da close).
func (c *conn) take(seq uint64) *pending {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.inflight[seq]
	delete(c.inflight, seq)
	c.signal()
	return p
}

// close segna lo stream chiuso e restituisce i frame ancora in volo: il
// device li finisce in locale.
func (c *conn) close() []*pending {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	ps := make([]*pending, 0, len(c.inflight))
	for _, p := range c.inflight {
		ps = append(ps, p)
	}
	clear(c.inflight)
	c.signal()
	return ps
}

// zeros restituisce n byte a zero: il contenuto dell'activation non conta
// per il server (lo esegue il worker, o il FakeExecutor nei test), solo la
// dimensione. Un solo buffer per tutti i device, mai scritto: EncodeBinary
// lo copia nel messaggio.
func zeros(n int) []byte {
	zeroMu.Lock()
	defer zeroMu.Unlock()
	if len(zeroBuf) < n {
		zeroBuf = make([]byte, n)
	}
	return zeroBuf[:n]
}

var (
	zeroMu  sync.Mutex
	zeroBuf []byte
)
