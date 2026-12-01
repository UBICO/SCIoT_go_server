package main

import (
	"bufio"
	"encoding/json"
	"io"
	"sync"
	"time"
)

// out scrive gli eventi del generatore, uno per riga (JSON Lines), come la
// registrazione del server. Tutti i device scrivono nello stesso file: un
// mutex tiene intere le righe. Con 50 device sono poche centinaia di righe al
// secondo, il mutex non conta; la registrazione del server ha un buffer e
// una goroutine perché non deve mai rallentare una richiesta, qui non serve.
type out struct {
	mu    sync.Mutex
	w     *bufio.Writer
	enc   *json.Encoder
	start time.Time
	err   error // il primo errore di scrittura; dopo, si scarta tutto
}

func newOut(w io.Writer) *out {
	bw := bufio.NewWriter(w)
	return &out{w: bw, enc: json.NewEncoder(bw), start: time.Now()}
}

// event è l'intestazione di ogni riga, incorporata in ogni evento (come
// record.Header nel server): kind, ora e ms dall'avvio sull'orologio monotono.
type event struct {
	Kind   string    `json:"kind"`
	TS     time.Time `json:"ts"`
	TMS    float64   `json:"t_ms"`
	Device string    `json:"device,omitempty"`
}

func (e *event) header() *event { return e }

// stamped è un evento con l'intestazione incorporata.
type stamped interface{ header() *event }

// write imposta l'intestazione di e e lo scrive come una riga.
func (o *out) write(kind, device string, e stamped) {
	now := time.Now()
	*e.header() = event{kind, now.UTC(), float64(now.Sub(o.start).Microseconds()) / 1000, device}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err == nil {
		o.err = o.enc.Encode(e)
	}
}

// flush svuota il buffer: periodicamente (main) e alla fine.
func (o *out) flush() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err == nil {
		o.err = o.w.Flush()
	}
	return o.err
}

// Eventi. I campi sono ciò che il device ha visto: durata, esito, codice.

type registerEvent struct {
	event
	MS        float64 `json:"ms"`
	Status    int     `json:"status,omitempty"` // 0 = nessuna risposta
	Code      string  `json:"code,omitempty"`   // codice di errore del protocollo
	Error     string  `json:"error,omitempty"`  // errore di rete
	SessionID string  `json:"session_id,omitempty"`
}

type heartbeatEvent struct {
	event
	MS            float64 `json:"ms"`
	Status        int     `json:"status,omitempty"`
	Code          string  `json:"code,omitempty"`
	Error         string  `json:"error,omitempty"`
	AppliedMode   string  `json:"applied_mode"`
	AppliedPolicy uint64  `json:"applied_policy_version"`
	ServerMode    string  `json:"server_mode,omitempty"`
	ServerPolicy  uint64  `json:"server_policy_version,omitempty"`
	Inferences    int     `json:"inference_count"`
}

type streamEvent struct {
	event
	Event     string `json:"event"` // "open", "closed", "dial_failed", "stopped"
	CloseCode int    `json:"close_code,omitempty"`
	Error     string `json:"error,omitempty"`
}

type probeEvent struct {
	event
	ProbeID uint64  `json:"probe_id"`
	Bytes   int     `json:"bytes"`
	MS      float64 `json:"ms"` // tempo per scriverlo sullo stream
	Error   string  `json:"error,omitempty"`
}

// frameEvent è un frame in SPLIT finito: dal server (result) o dal device
// (ogni altro esito). I frame LOCAL non hanno un evento: li conta
// inference_count degli heartbeat.
type frameEvent struct {
	event
	Seq           uint64  `json:"seq"`
	SplitPoint    int     `json:"split_point"`
	PolicyVersion uint64  `json:"policy_version"`
	Outcome       string  `json:"outcome"` // result, un codice d'errore del server, stream_closed, window_local
	DeadlineMS    float64 `json:"deadline_ms"`
	PrefixMS      float64 `json:"prefix_ms"`
	WaitMS        float64 `json:"wait_ms"` // attesa di un posto dopo il prefisso
	Alone         bool    `json:"alone"`
	// Solo per result: tempi visti dal device e dal server.
	RTTMS       *float64 `json:"rtt_ms,omitempty"`
	ServerMS    *float64 `json:"server_ms,omitempty"`
	ReceiveMS   *float64 `json:"receive_ms,omitempty"`
	QueueWaitMS *float64 `json:"queue_wait_ms,omitempty"`
	// Solo se finito sul device: i segmenti split+1..last.
	LocalMS *float64 `json:"local_ms,omitempty"`
	E2EMS   float64  `json:"e2e_ms"` // dall'inizio del prefisso al risultato
}

type policyEvent struct {
	event
	Source  string `json:"source"` // "heartbeat", "stream", "register"
	Mode    string `json:"mode"`
	Version uint64 `json:"policy_version"`
}
