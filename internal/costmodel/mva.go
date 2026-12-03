package costmodel

import "math"

// Mean Value Analysis (MVA) della rete chiusa dei device in SPLIT: la
// previsione a valori medi che sostituisce la simulazione (sim.go) con
// Inputs.Model = ModelMVA (docs/COSTMODEL.md, "MVA").
//
// Ogni device in SPLIT è una classe con Window frame in circolo (il client
// con wait_for_window non manda un frame nuovo finché uno non torna). Un
// frame passa da quattro stazioni:
//
//   - device: A + P, solo i frame della classe (coda);
//   - link: l'invio senza la latenza, U − DownMS, solo i frame della classe
//     (coda FIFO, come il link di un client in sim.go);
//   - server: c slot condivisi da tutte le classi, con l'approssimazione di
//     Seidmann: una coda con S/c più un ritardo S·(c−1)/c;
//   - ritorno: DownMS all'andata più il ritorno della risposta
//     (answerDelayMS), un ritardo senza coda.
//
// Con più classi MVA esatto costa Π(Window+1) passi: si usa
// l'approssimazione di Bard–Schweitzer (un frame in arrivo vede le code
// della rete piena, con un suo frame in meno), a punto fisso.
//
// Il link non è esponenziale: l'invio dura quasi sempre uguale (i byte sono
// gli stessi), e un frame in arrivo trova quello in trasmissione in media a
// metà. Il frame in trasmissione pesa quindi il suo residuo U·(1 + cs²)/2,
// non U (linkCS2 = cs², 0 = invio costante, 1 = MVA classico). Studio
// offline sulla campagna A (docs/ROBUSTNESS.md, "MVA gate"): con cs² = 0 le
// decisioni coincidono con quelle della simulazione nel 93–99% dei casi.
//
// Cosa MVA non prevede: il p95 (solo medie: P95MS è NaN, l'obiettivo deve
// essere la media), i frame rifiutati dall'ammissione e quelli finiti sul
// device con la finestra piena (sempre 0).

// Modelli di Inputs.Model.
const (
	ModelSim = "sim" // la simulazione a eventi (sim.go); anche ""
	ModelMVA = "mva" // MVA (questo file)
)

const (
	// mvaMaxIter ferma il punto fisso se non converge; mvaTol è la
	// tolleranza sulla lunghezza delle code, in frame.
	mvaMaxIter = 1000
	mvaTol     = 1e-6
)

// mvaClass è un device in SPLIT nella rete chiusa: le domande delle stazioni
// in millisecondi e i frame in circolo.
type mvaClass struct {
	device, link, server float64 // stazioni con coda: A+P, U−DownMS, S/c
	delay                float64 // senza coda: andata, ritorno, S·(c−1)/c
	window               float64
}

// mvaResp sono i tempi di risposta di una classe per stazione con coda (ms):
// servizio più attesa.
type mvaResp struct{ device, link, server float64 }

// mvaApplies dice se MVA vale per questi ingressi: tutti i client aspettano
// un posto con la finestra piena. Un client senza wait_for_window finisce i
// frame da sé, e quel ramo MVA non lo modella.
func mvaApplies(p simParams) bool {
	if !p.Waits {
		return false
	}
	for _, o := range p.Others {
		if !o.Waits {
			return false
		}
	}
	return true
}

// solveMVA prevede con MVA quello che simulate prevede simulando: stessi
// ingressi, stesso risultato (i campi che MVA non stima sono 0, P95MS NaN).
func solveMVA(p simParams, linkCS2 float64) simResult {
	c := float64(p.Slots)
	// Ripiego senza l'elenco degli altri: il loro flusso occupa una quota
	// fissa degli slot (rete mista), e il servizio per le classi chiuse si
	// allunga di 1/(1 − ρ).
	rhoOpen := 0.0
	if len(p.Others) == 0 && p.OthersPerMS > 0 {
		rhoOpen = p.OthersPerMS * p.OthersS / c
	}
	if rhoOpen >= 1 {
		// Gli altri da soli saturano il server: nessun frame del device
		// sarebbe servito.
		return simResult{TotalMS: math.Inf(1), ServerMS: math.Inf(1), WaitMS: math.Inf(1), P95MS: math.NaN(), Rho: rhoOpen}
	}
	own := Client{P: p.P, U: p.U, A: p.A, S: p.S, DownMS: p.DownMS, AnswerMS: p.AnswerMS, Window: p.Window}
	classes := []mvaClass{mvaClassOf(own, c, rhoOpen)}
	for _, o := range p.Others {
		classes = append(classes, mvaClassOf(o, c, rhoOpen))
	}
	x, r := mvaSolve(classes, linkCS2)

	fps := x[0] * 1000 // x è in frame al millisecondo
	wait := r[0].server - classes[0].server
	latency := p.P + r[0].link + r[0].server + classes[0].delay
	rho := rhoOpen
	for i, cl := range classes {
		rho += x[i] * cl.server * (1 - rhoOpen) // S_i/c: la domanda senza l'allungamento
	}
	return simResult{
		FramesPerSec: fps, ServerFramesPerSec: fps, ServerShare: 1,
		WaitMS: wait, ServerMS: latency, TotalMS: latency,
		P95MS: math.NaN(), Rho: rho,
	}
}

// mvaClassOf sono le domande di un client: le stesse regole di sim.go
// (transfer, answerDelay), con rhoOpen la quota degli slot presa dal flusso
// degli altri.
func mvaClassOf(cl Client, slots, rhoOpen float64) mvaClass {
	return mvaClass{
		device: max(cl.A+cl.P, simMinCycleMS),
		link:   max(0, cl.U-cl.DownMS),
		server: cl.S / slots / (1 - rhoOpen),
		delay:  cl.DownMS + answerDelayMS(cl) + cl.S*(slots-1)/slots,
		window: float64(max(cl.Window, 1)),
	}
}

// mvaSolve è il punto fisso di Bard–Schweitzer: x[i] il throughput della
// classe i (frame al millisecondo), r[i] i suoi tempi di risposta.
//
// Per la classe i con N_i = window frame, a ogni iterazione:
//
//	visti  = (N_i − 1)/N_i                          quota delle code proprie vista da un frame in arrivo
//	R_dev  = D_dev · (1 + visti·Q_dev)
//	ρ_link = min(visti · x_i · D_link, visti·Q_link)  link occupato, visto in arrivo
//	R_link = D_link · (1 + visti·Q_link − ρ_link) + ρ_link · D_link · (1 + cs²)/2
//	R_srv  = D_srv · (1 + Σ_j Q_srv,j − Q_srv,i/N_i)
//	x_i    = N_i / (delay_i + R_dev + R_link + R_srv)
//	Q_m,i  = x_i · R_m                               per m = dev, link, srv
//
// Limite: una classe non può superare il throughput della sua stazione più
// lenta, x_i ≤ 1/max(D_dev, D_link). Il residuo dimezzato del link lo può
// sforare (con cs² = 0 e il link saturo, 10,6 frame/s con U = 100 ms); se
// succede, x_i = il limite e il tempo che manca al ciclo (Little:
// N_i/x_i − delay_i − ΣR) è attesa sulla stazione più lenta, e si aggiunge al
// suo R.
//
// x_i in ρ_link e le Q a destra sono quelli dell'iterazione precedente. Si
// itera fino a quando nessuna Q cambia più di mvaTol (al massimo mvaMaxIter
// iterazioni). Partenza: Q = N_i/3 per stazione, x_i = 0.
func mvaSolve(cl []mvaClass, linkCS2 float64) (x []float64, r []mvaResp) {
	x = make([]float64, len(cl))
	r = make([]mvaResp, len(cl))
	q := make([]mvaResp, len(cl)) // code medie per classe e stazione
	for i, c := range cl {
		q[i] = mvaResp{c.window / 3, c.window / 3, c.window / 3}
	}
	for range mvaMaxIter {
		var qSrv float64 // Σ_j Q_srv,j dell'iterazione precedente
		for _, qi := range q {
			qSrv += qi.server
		}
		maxDiff := 0.0
		// q[i] si aggiorna sul posto: qSrv è già calcolato e q[i] lo legge solo
		// la classe i, quindi ogni classe usa ancora l'iterazione precedente.
		for i, c := range cl {
			visti := (c.window - 1) / c.window
			rho := min(visti*x[i]*c.link, visti*q[i].link)
			ri := mvaResp{
				device: c.device * (1 + visti*q[i].device),
				link:   c.link*(1+visti*q[i].link-rho) + rho*c.link*(1+linkCS2)/2,
				server: c.server * (1 + qSrv - q[i].server/c.window),
			}
			xi := c.window / (c.delay + ri.device + ri.link + ri.server)
			// Il residuo dimezzato può sforare la stazione più lenta: xi si
			// ferma al suo throughput, il tempo che manca al ciclo è attesa lì.
			// device è sempre > 0 (simMinCycleMS), il limite è finito. A pari
			// merito l'attesa va sul link, che entra nella latenza.
			if xMax := 1 / max(c.device, c.link); xi > xMax {
				miss := c.window/xMax - (c.delay + ri.device + ri.link + ri.server)
				if c.link >= c.device {
					ri.link += miss
				} else {
					ri.device += miss
				}
				xi = xMax
			}
			x[i], r[i] = xi, ri
			n := mvaResp{xi * ri.device, xi * ri.link, xi * ri.server}
			maxDiff = max(maxDiff, math.Abs(n.device-q[i].device),
				math.Abs(n.link-q[i].link), math.Abs(n.server-q[i].server))
			q[i] = n
		}
		if maxDiff < mvaTol {
			break
		}
	}
	return x, r
}

// answerDelayMS è il tempo tra la fine del servizio e l'arrivo della risposta
// al device: answer_ms misurato meno la latenza all'andata, o la latenza di
// rete se answer_ms è sconosciuto; mai meno di simMinAnswerMS.
func answerDelayMS(c Client) float64 {
	if c.AnswerMS > 0 {
		return max(c.AnswerMS-c.DownMS, simMinAnswerMS)
	}
	return max(c.DownMS, simMinAnswerMS)
}
