package main

import (
	"context"
	"log"
	"time"

	"github.com/UBICO/SCIoT_go_server/internal/api"
)

// rttAlpha è il peso della media mobile del round trip (EWMA_ALPHA del
// client Python): la usa la regola della finestra piena.
const rttAlpha = 0.2

// splitFrame esegue un frame in SPLIT a split point k = *pol.SplitPoint:
// regola 1, prefisso 0..k, invio (o regola 2, o completamento in locale).
// Come SplitPipeline.before_acquire e handle_output del client Python.
func (d *device) splitFrame(ctx context.Context, c *conn, pol api.Policy) {
	k := *pol.SplitPoint
	prof := d.sh.profile.SegmentMS
	x := sum(prof[k+1:]) // finire il frame qui: la sua deadline
	p := sum(prof[:k+1]) // il prefisso (0 a split -1)

	d.waitBeforePrefix(ctx, c, pol.MaxInflight, x, p)

	pend := &pending{split: k, version: pol.PolicyVersion, deadlineMS: x, started: time.Now()}
	seg := make([]float64, k+1)
	for i := range seg {
		seg[i] = d.sampler.sample(prof[i])
	}
	pend.prefixMS = sum(seg)
	if !sleep(ctx, msToDuration(pend.prefixMS)) {
		return
	}
	d.win.add(seg) // la finestra misura il prefisso, come il client in SPLIT
	d.seq++
	pend.seq = d.seq

	if !d.sendAfterPrefix(ctx, c, pend, pol.MaxInflight) {
		outcome := "window_local"
		if c.isClosed() {
			outcome = streamClosed
		}
		d.finishLocally(ctx, pend, outcome)
	}
}

// waitBeforePrefix è la regola 1 di docs/CLIENT.md, "Window full": con la
// finestra piena, prima di iniziare il frame aspetta quanto basta perché il
// prefisso finisca quando si libera un posto. Così il frame è fresco quando
// parte. x = tempo per finire il frame in locale, p = tempo del prefisso.
//
// Niente attesa se il round trip non è ancora misurato, se la finestra non è
// piena, o se W >= x (non conviene: si finirà comunque in locale prima). Il
// client toglie da W anche l'acquisizione A; qui non c'è una camera, A = 0.
// L'attesa va in wait_ms della telemetria, NON nel frame: non è ancora iniziato.
func (d *device) waitBeforePrefix(ctx context.Context, c *conn, window *int, x, p float64) {
	w, ok := d.slotWait(c, window)
	if !ok || w >= x {
		return
	}
	if pre := w - p; pre > 0 {
		_, waited := c.waitSlot(ctx, window, msToDuration(pre))
		d.win.addWait(waited)
	}
}

// slotWait è fra quanti ms si libera un posto (mai negativo), con il round
// trip medio misurato; ok = false se non c'è un round trip, la finestra non è
// piena o lo stream è chiuso.
func (d *device) slotWait(c *conn, window *int) (ms float64, ok bool) {
	if d.rttMS == nil {
		return 0, false
	}
	eta, ok := c.slotETA(window, *d.rttMS)
	return max(0, eta), ok
}

// sendAfterPrefix manda il frame dopo il prefisso; con la finestra piena
// applica la regola 2 di docs/CLIENT.md, "Window full". true = il frame è
// partito (la risposta arriverà con drain); false = va finito in locale.
//
// Con la finestra piena e W < deadline, aspetta un posto al massimo
// pend.deadlineMS; l'attesa va in pend.waitMS e in wait_ms della telemetria.
func (d *device) sendAfterPrefix(ctx context.Context, c *conn, pend *pending, window *int) bool {
	sent, err := c.send(ctx, pend, window)
	if err != nil {
		log.Printf("%s: %v", d.id, err) // split point non nell'hello: un bug
		return false
	}
	if sent {
		return true
	}
	w, ok := d.slotWait(c, window)
	if !ok || w >= pend.deadlineMS {
		return false
	}
	free, waited := c.waitSlot(ctx, window, msToDuration(pend.deadlineMS))
	pend.waitMS = waited
	d.win.addWait(waited)
	if !free {
		return false
	}
	sent, err = c.send(ctx, pend, window)
	if err != nil {
		log.Printf("%s: %v", d.id, err)
		return false
	}
	return sent
}

// drain gestisce le risposte arrivate finora, senza aspettare.
func (d *device) drain(ctx context.Context) {
	for {
		select {
		case a := <-d.answers:
			d.handleAnswer(ctx, a)
		default:
			return
		}
	}
}

// handleAnswer gestisce la risposta a un frame (goroutine del calcolo).
//
// Un errore (qualunque codice, streamClosed compreso) finisce il frame sul
// device con il lavoro già fatto. Un result aggiorna la media mobile del round
// trip e scrive l'evento; E2EMS è fino all'ARRIVO, non a ora: il calcolo può
// essere stato occupato con un altro frame.
func (d *device) handleAnswer(ctx context.Context, a answer) {
	if a.result == nil {
		d.finishLocally(ctx, a.p, a.code)
		return
	}
	if d.rttMS == nil {
		d.rttMS = &a.rttMS
	} else {
		v := rttAlpha*a.rttMS + (1-rttAlpha)**d.rttMS
		d.rttMS = &v
	}
	ev := newFrameEvent(a.p, "result")
	ev.RTTMS = &a.rttMS
	t := a.result.Timing
	ev.ServerMS, ev.ReceiveMS, ev.QueueWaitMS = t.ServerMS, t.ReceiveMS, t.QueueWaitMS
	ev.E2EMS = durationMS(a.at.Sub(a.p.started))
	d.sh.out.write("frame", d.id, ev)
	// rtt e tempi del server vengono da due orologi: da qui il max.
	if a.p.alone && t.ServerMS != nil && t.ReceiveMS != nil {
		d.win.addAnswer(max(0, a.rttMS-*t.ReceiveMS-*t.ServerMS))
	}
}

// finishLocally finisce il frame sul device: i segmenti split+1..last, con
// il lavoro del prefisso già fatto. outcome è il motivo (codice d'errore del
// server, streamClosed, window_local).
func (d *device) finishLocally(ctx context.Context, p *pending, outcome string) {
	prof := d.sh.profile.SegmentMS
	seg := make([]float64, len(prof)-(p.split+1))
	for i := range seg {
		seg[i] = d.sampler.sample(prof[p.split+1+i])
	}
	local := sum(seg)
	if !sleep(ctx, msToDuration(local)) {
		return
	}
	// Nei segment_ms della finestra (record_segments del client), non nel
	// numero di inferenze: quello conta i prefissi.
	d.win.addSegments(p.split+1, seg)
	ev := newFrameEvent(p, outcome)
	ev.LocalMS = &local
	ev.E2EMS = durationMS(time.Since(p.started))
	d.sh.out.write("frame", d.id, ev)
}

// newFrameEvent riempie i campi del frame che non dipendono dall'esito.
func newFrameEvent(p *pending, outcome string) *frameEvent {
	return &frameEvent{
		Seq: p.seq, SplitPoint: p.split, PolicyVersion: p.version, Outcome: outcome,
		DeadlineMS: p.deadlineMS, PrefixMS: p.prefixMS, WaitMS: p.waitMS, Alone: p.alone,
	}
}
