package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/UBICO/SCIoT_go_server/internal/api"
	"github.com/coder/websocket"
)

// retryInterval è l'attesa tra due register falliti: prima del primo register
// il server non ha ancora detto il suo intervallo (come il client Python,
// DEFAULT_RETRY_INTERVAL_S in heartbeat_loop.py).
const retryInterval = 3 * time.Second

// Attese tra due tentativi di aprire lo stream: 1, 2, 4… fino a 30 s
// (docs/CLIENT.md, tabella "Situation").
const (
	streamRetryMin = time.Second
	streamRetryMax = 30 * time.Second
)

// shared è ciò che tutti i device di un processo hanno in comune.
type shared struct {
	server    string // es. http://192.168.1.10:23456, senza "/" finale
	modelHash string
	profile   profile
	cv        float64
	// maxInflight è la capability max_inflight dichiarata; 0 = nessuna.
	maxInflight int
	http        *http.Client
	out         *out
}

// session è ciò che il register ha dato al device.
type session struct {
	id        string
	model     api.ModelInfo
	interval  time.Duration
	dataPlane bool
}

// device è un device finto: calcola in LOCAL con i tempi del profilo, manda
// gli heartbeat, tiene aperto lo stream. Tre goroutine (run): calcolo,
// heartbeat, stream; lo stato condiviso tra loro sta sotto mu.
type device struct {
	id      string
	sh      *shared
	sampler *sampler // solo la goroutine del calcolo: rand.Rand non è thread-safe
	win     *window

	mu           sync.Mutex
	sess         *session    // nil = da registrare
	serverPolicy *api.Policy // l'ultima policy accettata dal server
	fallback     bool        // server irraggiungibile: si applica LOCAL
	localOnly    bool        // il server non conosce il modello: niente più register
	conn         *conn       // lo stream aperto, dopo l'hello; nil = niente data plane

	// Le risposte ai frame SPLIT: le mette la goroutine dello stream, le
	// gestisce quella del calcolo (drain). Ogni frame in volo ha una sola
	// risposta e i frame in volo sono al massimo max_inflight dell'hello per
	// stream: 64 basta perché la goroutine dello stream non si blocchi.
	answers chan answer

	// Solo la goroutine degli heartbeat: niente lock.
	lastRTT *float64 // durata dell'heartbeat precedente; nil dopo un fallimento

	// Solo la goroutine del calcolo: niente lock.
	rttMS *float64 // media mobile del round trip dei result (regola della finestra)
	seq   uint64   // sequence_id dell'ultimo frame
}

func newDevice(id string, sh *shared, seed uint64) *device {
	return &device{
		id: id, sh: sh,
		sampler:  newSampler(sh.cv, seed),
		win:      newWindow(len(sh.profile.SegmentMS)),
		fallback: true, // LOCAL finché il primo register non riesce
		answers:  make(chan answer, 64),
	}
}

// run fa girare il device finché ctx non viene cancellato.
func (d *device) run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { d.computeLoop(ctx) })
	wg.Go(func() { d.heartbeatLoop(ctx) })
	wg.Go(func() { d.streamLoop(ctx) })
	wg.Wait()
}

// --- calcolo ------------------------------------------------------------

// computeLoop "esegue" frame uno dopo l'altro, come il ciclo di inferenza
// del client (run_loop): prima gestisce le risposte arrivate (drain: un
// frame rifiutato si finisce qui, la CPU del device è una), poi legge la
// policy UNA volta e fa un frame LOCAL o SPLIT. Ogni segmento dura il tempo
// estratto dal profilo. Il calcolo gira sempre, registrato o no (il client
// vero non si ferma se il server non risponde).
func (d *device) computeLoop(ctx context.Context) {
	seg := make([]float64, len(d.sh.profile.SegmentMS))
	for ctx.Err() == nil {
		d.drain(ctx)
		pol, c := d.cyclePolicy()
		if c != nil {
			d.splitFrame(ctx, c, pol)
			continue
		}
		var total float64
		for i, m := range d.sh.profile.SegmentMS {
			seg[i] = d.sampler.sample(m)
			total += seg[i]
		}
		if !sleep(ctx, msToDuration(total)) {
			return
		}
		d.win.add(seg)
	}
}

// cyclePolicy è la policy del prossimo frame e, in SPLIT, lo stream su cui
// mandarlo; c nil = LOCAL.
func (d *device) cyclePolicy() (pol api.Policy, c *conn) {
	pol = d.appliedPolicy()
	if pol.Mode != api.ModeSplit {
		return pol, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return pol, d.conn
}

// --- control plane -------------------------------------------------------

// heartbeatLoop chiama tick subito (il register all'avvio) e poi a ogni
// intervallo: quello del server una volta registrato, retryInterval prima.
func (d *device) heartbeatLoop(ctx context.Context) {
	for {
		d.tick(ctx)
		if !sleep(ctx, d.interval()) {
			return
		}
	}
}

func (d *device) interval() time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sess == nil {
		return retryInterval
	}
	return d.sess.interval
}

// tick fa un passo: register se il device non ha una sessione, altrimenti un
// heartbeat. Le regole sono quelle del client Python (heartbeat_loop.py,
// HeartbeatLoop._register e _heartbeat) e di docs/PROTOCOL.md.
//
// Il lock d.mu non si tiene durante d.post (una richiesta può durare
// secondi): si legge lo stato, si rilascia, si chiama, e si riprende il lock
// per scrivere.
func (d *device) tick(ctx context.Context) {
	d.mu.Lock()
	localOnly := d.localOnly
	d.mu.Unlock()
	if localOnly { // il server non conosce il modello
		return
	}
	if s := d.currentSession(); s == nil {
		d.register(ctx)
	} else {
		d.heartbeat(ctx, s)
	}
}

func (d *device) register(ctx context.Context) {
	req := api.RegisterRequest{
		ProtocolVersion: 1, DeviceID: d.id, DeviceType: "sciot-load", ModelHash: d.sh.modelHash,
		// Come il client Python che sa fare SPLIT: probe e regola della
		// finestra piena (il server la simula nel modello dei costi).
		Capabilities: api.Capabilities{Probe: true, WaitForWindow: true, MaxInflight: d.sh.maxInflight},
	}
	var resp api.RegisterResponse
	status, code, ms, err := d.post(ctx, "/api/v1/register", req, &resp)
	if ctx.Err() != nil { // spegnimento: non è un fallimento del server
		return
	}
	ev := &registerEvent{MS: ms, Status: status, Code: code}
	var s *session
	switch {
	case err != nil:
		ev.Error = err.Error()
	case status == http.StatusOK:
		ev.SessionID = resp.SessionID
		s = &session{
			id: resp.SessionID, model: resp.Model, dataPlane: resp.DataPlane,
			interval: time.Duration(resp.HeartbeatIntervalMS) * time.Millisecond,
		}
	case status == http.StatusNotFound && code == api.ErrCodeModelNotFound:
		d.mu.Lock()
		d.localOnly = true
		d.mu.Unlock()
	}
	// Ogni altro esito: fallback resta true, si riprova al prossimo tick.
	// L'evento register prima di setSession, che scrive l'evento policy.
	d.sh.out.write("register", d.id, ev)
	if s != nil {
		d.setSession(s, resp.Policy)
	}
}

func (d *device) heartbeat(ctx context.Context, s *session) {
	applied := d.appliedPolicy()
	t := d.win.snapshot()
	t.RTTMS = d.lastRTT
	req := api.HeartbeatRequest{
		DeviceID: d.id, SessionID: s.id,
		PolicyVersion: applied.PolicyVersion, Mode: applied.Mode, Telemetry: t,
	}
	var resp api.HeartbeatResponse
	status, code, ms, err := d.post(ctx, "/api/v1/heartbeat", req, &resp)
	if ctx.Err() != nil {
		return
	}
	ev := &heartbeatEvent{
		MS: ms, Status: status, Code: code,
		AppliedMode: string(applied.Mode), AppliedPolicy: applied.PolicyVersion,
		Inferences: t.InferenceCount,
	}
	switch {
	case err != nil:
		ev.Error = err.Error()
		d.heartbeatFailed()
	case status == http.StatusOK:
		d.lastRTT = &ms
		d.mu.Lock()
		d.fallback = false
		d.mu.Unlock()
		d.applyPolicy(resp.Policy, "heartbeat")
		ev.ServerMode, ev.ServerPolicy = string(resp.Policy.Mode), resp.Policy.PolicyVersion
	case status == http.StatusConflict:
		// Una risposta: il server c'è, ha perso la sessione.
		d.expireSession(s.id)
	default:
		d.heartbeatFailed()
	}
	d.sh.out.write("heartbeat", d.id, ev)
}

// heartbeatFailed: rete, 5xx o 400. Niente RTT, e si esegue LOCAL.
func (d *device) heartbeatFailed() {
	d.lastRTT = nil
	d.mu.Lock()
	d.fallback = true
	d.mu.Unlock()
}

// currentSession restituisce la sessione attuale (nil = da registrare).
func (d *device) currentSession() *session {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sess
}

// setSession salva la sessione di un register riuscito: la finestra riparte
// pulita (come _register del client) e la policy del register è quella del
// server.
func (d *device) setSession(s *session, p api.Policy) {
	d.mu.Lock()
	d.sess = s
	d.serverPolicy = &p
	d.fallback = false
	d.mu.Unlock()
	d.win.reset()
	d.sh.out.write("policy", d.id, &policyEvent{Source: "register", Mode: string(p.Mode), Version: p.PolicyVersion})
}

// expireSession dimentica la sessione id, se è ancora quella attuale: chi
// la scopre scaduta (heartbeat 409, stream chiuso con 4001) la fa
// rifare; un id vecchio non cancella una sessione più nuova.
func (d *device) expireSession(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sess != nil && d.sess.id == id {
		d.sess = nil
		d.fallback = true
	}
}

// appliedPolicy è la policy che il device esegue davvero, quella che
// l'heartbeat conferma: SPLIT solo con uno stream aperto (hello ricevuto),
// altrimenti LOCAL con la versione della policy del server, come il client
// Python senza data plane (HeartbeatLoop.policy). Il server vede così che
// la sua policy SPLIT non viene applicata.
//
// Differenza dal client: con lo stream caduto il client conferma ancora
// SPLIT e finisce ogni frame in locale (no_stream); qui il device passa a
// LOCAL finché lo stream non riapre. Il carico sul server è lo stesso
// (nessun frame), la telemetria è più onesta.
func (d *device) appliedPolicy() api.Policy {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.serverPolicy == nil {
		return api.Policy{Mode: api.ModeLocal}
	}
	if d.serverPolicy.Mode == api.ModeSplit && d.conn != nil {
		return *d.serverPolicy
	}
	return api.Policy{Mode: api.ModeLocal, PolicyVersion: d.serverPolicy.PolicyVersion}
}

// applyPolicy accetta p solo se è più nuova di quella attuale (stessa regola
// per heartbeat e stream: lo stream è la via veloce, l'heartbeat quella
// sicura). Una policy nuova fa ripartire la finestra: una finestra non
// mescola due policy.
func (d *device) applyPolicy(p api.Policy, source string) {
	d.mu.Lock()
	if d.serverPolicy != nil && p.PolicyVersion <= d.serverPolicy.PolicyVersion {
		d.mu.Unlock()
		return
	}
	d.serverPolicy = &p
	d.mu.Unlock()
	d.win.reset()
	d.sh.out.write("policy", d.id, &policyEvent{Source: source, Mode: string(p.Mode), Version: p.PolicyVersion})
}

// post manda req in JSON a path e decodifica in resp la risposta 200.
// Restituisce lo status (0 senza risposta), il codice di errore del
// protocollo (corpo {"error": {"code": ...}}) per gli altri status, la
// durata in ms e l'errore di rete o di decodifica.
func (d *device) post(ctx context.Context, path string, req, resp any) (status int, code string, ms float64, err error) {
	body, err := json.Marshal(req)
	if err != nil {
		return 0, "", 0, err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, d.sh.server+path, bytes.NewReader(body))
	if err != nil {
		return 0, "", 0, err
	}
	r.Header.Set("Content-Type", "application/json")
	start := time.Now()
	res, err := d.sh.http.Do(r)
	if err != nil {
		return 0, "", durationMS(time.Since(start)), err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	ms = durationMS(time.Since(start)) // fino all'ultimo byte della risposta
	if err != nil {
		return res.StatusCode, "", ms, err
	}
	if res.StatusCode != http.StatusOK {
		var e api.ErrorResponse
		_ = json.Unmarshal(data, &e) // un corpo non JSON lascia code vuoto
		return res.StatusCode, e.Error.Code, ms, nil
	}
	return res.StatusCode, "", ms, json.Unmarshal(data, resp)
}

// --- stream -----------------------------------------------------------------

// streamLoop tiene aperto lo stream della sessione attuale, quando il server
// ha il data plane. Se cade riprova dopo 1, 2, 4… fino a 30 s; dopo uno
// stream aperto l'attesa riparte da 1 s.
func (d *device) streamLoop(ctx context.Context) {
	wait := streamRetryMin
	for {
		s := d.currentSession()
		if s == nil || !s.dataPlane {
			// Nessuna sessione (o nessun data plane): si ricontrolla presto, il
			// register può arrivare a ogni tick.
			if !sleep(ctx, 100*time.Millisecond) {
				return
			}
			continue
		}
		opened, code := d.stream(ctx, s)
		if ctx.Err() != nil {
			return
		}
		switch code {
		case api.CloseSessionExpired:
			// Il device si è registrato di nuovo, o il server ha perso la
			// sessione: il register lo rifà l'heartbeat, lo stream riparte
			// con la sessione nuova.
			d.expireSession(s.id)
			wait = streamRetryMin
			continue
		case api.CloseReplaced:
			// Un altro stream con lo stesso device_id: due generatori con lo
			// stesso -id-prefix si chiuderebbero a vicenda per sempre.
			d.sh.out.write("stream", d.id, &streamEvent{Event: "stopped", CloseCode: int(code), Error: "replaced by another stream with the same device id"})
			return
		}
		if opened {
			wait = streamRetryMin
		}
		if !sleep(ctx, wait) {
			return
		}
		wait = min(2*wait, streamRetryMax)
	}
}

// stream apre uno stream con la sessione s e lo legge finché non si chiude.
// opened dice se l'upgrade è riuscito; code è il codice di chiusura (-1 se
// non è una chiusura WebSocket: rete, ctx).
func (d *device) stream(ctx context.Context, s *session) (opened bool, code websocket.StatusCode) {
	url := d.sh.server + "/api/v1/stream" // la libreria accetta http(s):// come ws(s)://
	h := http.Header{}
	h.Set(api.HeaderDevice, d.id)
	h.Set(api.HeaderSession, s.id)
	// Il ctx di Dial vale solo per l'upgrade: un timeout proprio, perché un
	// server che non risponde non blocchi il device per sempre.
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	ws, _, err := websocket.Dial(dialCtx, url, &websocket.DialOptions{HTTPHeader: h})
	cancel()
	if err != nil {
		d.sh.out.write("stream", d.id, &streamEvent{Event: "dial_failed", Error: err.Error()})
		return false, -1
	}
	defer ws.CloseNow()
	// Il limite di default della libreria è 32 KiB; i messaggi del server
	// sono piccoli in questa PR, ma un result con want_raw no.
	ws.SetReadLimit(8 << 20)
	d.sh.out.write("stream", d.id, &streamEvent{Event: "open"})

	err = d.readMessages(ctx, ws)
	d.dropConn(ctx, ws)
	code = websocket.CloseStatus(err)
	ev := &streamEvent{Event: "closed", CloseCode: int(code)}
	if code == -1 && err != nil && ctx.Err() == nil {
		ev.Error = err.Error()
	}
	d.sh.out.write("stream", d.id, ev)
	return true, code
}

// readMessages legge lo stream finché Read non dà un errore, e lo
// restituisce. Read risponde da sola ai ping del server (la libreria lo fa
// mentre si legge): la latenza misurata dal server è quella vera.
//
// Il probe si risponde SUBITO da qui: rispondere dopo il calcolo misurerebbe
// il device, non la rete (docs/CLIENT.md, "Probes"). Result ed error dei frame
// solo in coda (answerTo): li gestisce il calcolo. Un tipo sconosciuto o un
// JSON rotto si ignora: un server più nuovo può mandare messaggi che questo
// generatore non conosce.
func (d *device) readMessages(ctx context.Context, ws *websocket.Conn) error {
	for {
		typ, msg, err := ws.Read(ctx)
		if err != nil {
			return err // chiusura, rete, ctx
		}
		if typ == websocket.MessageBinary {
			// Un result: header inference-result.v1, payload vuoto (want_raw
			// false). Un messaggio rotto si ignora: il frame resta in volo e
			// lo riporta la chiusura dello stream.
			hdr, _, err := api.DecodeBinary(msg)
			var r api.InferenceResult
			if err == nil && json.Unmarshal(hdr, &r) == nil && r.Type == api.MsgResult {
				d.answerTo(ctx, ws, r.SequenceID, &r, "")
			}
			continue
		}
		var head struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(msg, &head) != nil {
			continue
		}
		switch head.Type {
		case api.MsgHello:
			var h api.Hello
			if json.Unmarshal(msg, &h) != nil {
				continue
			}
			// Da qui il data plane c'è: in SPLIT i frame partono.
			d.mu.Lock()
			d.conn = newConn(ws, h)
			d.mu.Unlock()
			d.applyPolicy(h.Policy, "stream")
		case api.MsgError:
			var e api.StreamError
			if json.Unmarshal(msg, &e) == nil {
				d.answerTo(ctx, ws, e.SequenceID, nil, e.Code)
			}
		case api.MsgPolicy:
			var m api.PolicyMessage
			if json.Unmarshal(msg, &m) == nil {
				d.applyPolicy(m.Policy, "stream")
			}
		case api.MsgProbeRequest:
			var req api.ProbeRequest
			if json.Unmarshal(msg, &req) != nil {
				continue
			}
			if err := d.sendProbe(ctx, ws, req); err != nil {
				return err
			}
		}
	}
}

// answerTo toglie dalla finestra il frame seq dello stream ws e mette in coda
// la sua risposta (result non nil, o il codice d'errore). Una risposta a un
// frame sconosciuto si ignora.
func (d *device) answerTo(ctx context.Context, ws *websocket.Conn, seq uint64, r *api.InferenceResult, code string) {
	at := time.Now()
	c := d.connOf(ws)
	if c == nil {
		return
	}
	p := c.take(seq)
	if p == nil {
		return
	}
	d.enqueue(ctx, answer{p: p, result: r, code: code, at: at, rttMS: durationMS(at.Sub(p.sentAt))})
}

// dropConn chiude il data plane dello stream ws, che si è chiuso: i frame
// ancora in volo tornano al calcolo come streamClosed, da finire in locale.
func (d *device) dropConn(ctx context.Context, ws *websocket.Conn) {
	d.mu.Lock()
	c := d.conn
	if c == nil || c.ws != ws {
		d.mu.Unlock()
		return
	}
	d.conn = nil
	d.mu.Unlock()
	now := time.Now()
	for _, p := range c.close() {
		d.enqueue(ctx, answer{p: p, code: streamClosed, at: now})
	}
}

// connOf è il data plane dello stream ws, se è ancora quello attuale.
func (d *device) connOf(ws *websocket.Conn) *conn {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.conn == nil || d.conn.ws != ws {
		return nil
	}
	return d.conn
}

func (d *device) enqueue(ctx context.Context, a answer) {
	select {
	case d.answers <- a:
	case <-ctx.Done():
	}
}

// sendProbe risponde a un probe_request con un messaggio binario "probe" di
// req.Bytes zeri (docs/PROTOCOL.md, "Probe").
func (d *device) sendProbe(ctx context.Context, ws *websocket.Conn, req api.ProbeRequest) error {
	hdr, err := json.Marshal(api.ProbeHeader{Type: api.MsgProbe, ProbeID: req.ProbeID})
	if err != nil {
		return err
	}
	if req.Bytes < 0 || req.Bytes > 64<<20 {
		return fmt.Errorf("probe of %d bytes: out of range", req.Bytes)
	}
	msg := api.EncodeBinary(hdr, make([]byte, req.Bytes))
	start := time.Now()
	err = ws.Write(ctx, websocket.MessageBinary, msg)
	ev := &probeEvent{ProbeID: req.ProbeID, Bytes: req.Bytes, MS: durationMS(time.Since(start))}
	if err != nil {
		ev.Error = err.Error()
	}
	d.sh.out.write("probe", d.id, ev)
	return err
}

// --- utilità ----------------------------------------------------------------

// sleep aspetta d o la cancellazione di ctx; false = ctx cancellato.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func msToDuration(ms float64) time.Duration { return time.Duration(ms * float64(time.Millisecond)) }
func durationMS(d time.Duration) float64    { return float64(d.Microseconds()) / 1000 }
