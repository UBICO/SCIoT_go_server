package costmodel

import "math"

// WindowMax è la finestra che basta a tenere il device sempre al lavoro allo
// split point split (opzione c della Fase 3.7, docs/OFFLOAD.md "Window"):
//
//	⌈(U + S + ritorno) / max(P + A, U − DownMS)⌉, tra 1 e limit
//
// Numeratore: quanto un frame resta nella finestra, dall'inizio dell'invio
// alla risposta: invio U (latenza compresa, netmeasure.State.UploadMS),
// servizio S, ritorno answerDelayMS come nella simulazione. Un frame occupa
// la finestra solo dopo il prefisso P, quindi P non c'è. L'attesa in coda è
// esclusa di proposito: con lei più finestra darebbe più coda e quindi più
// finestra.
//
// Denominatore: ogni quanto il device manda un frame. Il device ne prepara
// uno ogni P + A (l'invio non lo blocca, sim.go), ma il link ne trasmette
// uno ogni U − DownMS (la sola trasmissione, come in sim.go): se è più
// lungo, i posti in più riempirebbero solo la coda del link.
//
// Tutti gli ingressi sono medie mobili (ClientFrom: gli stessi tempi della
// previsione). ok = false se ne manca uno: la finestra è allora 1.
func WindowMax(in Inputs, split, last, limit int) (w int, ok bool) {
	c, ok := ClientFrom(in, split, 1, last)
	if !ok || limit < 1 {
		return 1, false
	}
	busy := c.U + c.S + answerDelayMS(c)
	// simMinCycleMS come in sim.go: allo split −1 P = 0 e A può essere ~0.
	cycle := max(c.P+c.A, c.U-c.DownMS, simMinCycleMS)
	// Confronto in float64 prima della conversione: un float enorme (o NaN)
	// convertito in int non è definito in Go. Scritto come !(r < limit)
	// perché con NaN ogni confronto è falso: anche NaN dà limit.
	r := math.Ceil(busy / cycle)
	if !(r < float64(limit)) {
		return limit, true
	}
	return max(int(r), 1), true
}
