package costmodel

import (
	"math"
	"testing"
)

// pi: un device come quelli della campagna A (docs/ROBUSTNESS.md) a split
// −1: prefisso 5, invio 117 (latenza 0, tutto trasferimento), S = 39 su 2
// slot, ciclo 3,6, answer_ms 33,7.
func pi(window int) Client {
	return Client{P: 5, U: 117, S: 39, A: 3.6, AnswerMS: 33.7, Window: window, Waits: true}
}

func mvaParams(own Client, others ...Client) simParams {
	return simParams{
		P: own.P, U: own.U, S: own.S, A: own.A, DownMS: own.DownMS, AnswerMS: own.AnswerMS,
		Window: own.Window, Waits: own.Waits, Slots: 2, Others: others,
	}
}

func TestMVAOneFrameIsTheSumOfItsTimes(t *testing.T) {
	// Un device, un frame in volo: nessuna coda. Seidmann con un solo frame
	// dà esattamente S (S/c in coda + S·(c−1)/c di ritardo).
	r := solveMVA(mvaParams(pi(1)), 0)
	cycle := 3.6 + 5 + 117 + 39 + 33.7
	if !within(r.FramesPerSec, 1000/cycle, 1e-6) || !within(r.TotalMS, 5+117+39+33.7, 1e-6) {
		t.Errorf("fps %v latenza %v, attesi %v e %v", r.FramesPerSec, r.TotalMS, 1000/cycle, 5+117+39+33.7)
	}
	if !near(r.WaitMS, 0) || !math.IsNaN(r.P95MS) || r.RejectedPerSec != 0 || r.WindowFullPerSec != 0 {
		t.Errorf("attesa %v p95 %v rifiuti %v finestra piena %v", r.WaitMS, r.P95MS, r.RejectedPerSec, r.WindowFullPerSec)
	}
}

func TestMVALinkBound(t *testing.T) {
	// Invio 100 ms, il resto quasi nullo: con molti frame in volo il link è
	// sempre occupato e il device fa ~10 frame/s, qualunque cs². Mai di più:
	// senza il limite 1/D, con cs² 0 il residuo dimezzato dava 10,6.
	c := Client{P: 0.1, U: 100, S: 1, A: 0.1, AnswerMS: 1, Window: 8, Waits: true}
	for _, cs2 := range []float64{0, 1} {
		if r := solveMVA(mvaParams(c), cs2); !within(r.FramesPerSec, 10, 0.03) || r.FramesPerSec > 10+1e-9 {
			t.Errorf("cs² %v: fps %v, attesi ~10 e non di più", cs2, r.FramesPerSec)
		}
	}
	// Con l'invio costante il frame in trasmissione pesa metà: meno latenza
	// che con l'invio esponenziale (MVA classico), a finestra 2.
	c.Window = 2
	r0, r1 := solveMVA(mvaParams(c), 0), solveMVA(mvaParams(c), 1)
	if r0.TotalMS >= r1.TotalMS {
		t.Errorf("latenza con cs² 0 = %v, non sotto quella con cs² 1 = %v", r0.TotalMS, r1.TotalMS)
	}
}

func TestMVAMatchesPrototype(t *testing.T) {
	// Il device a finestra 1..3 con altri 3 uguali a finestra 2: i numeri del
	// prototipo Python dello studio (mva_batch, 2026-12-02).
	want := map[float64][3][2]float64{ // cs² → finestra-1 → fps, latenza
		0: {{4.6633, 210.838}, {7.5366, 261.485}, {8.5470, 346.957}},
		1: {{4.7191, 208.303}, {6.8207, 289.364}, {7.6642, 387.437}},
	}
	for cs2, ws := range want {
		for i, w := range ws {
			r := solveMVA(mvaParams(pi(i+1), pi(2), pi(2), pi(2)), cs2)
			if !within(r.FramesPerSec, w[0], 0.001) || !within(r.TotalMS, w[1], 0.001) {
				t.Errorf("cs² %v finestra %d: fps %.4f latenza %.3f, attesi %.4f e %.3f", cs2, i+1, r.FramesPerSec, r.TotalMS, w[0], w[1])
			}
		}
	}
}

func TestMVAOpenStream(t *testing.T) {
	// Ripiego: gli altri come flusso. Metà degli slot occupati rallenta il
	// device; tutti occupati: nessun frame servito.
	alone := solveMVA(mvaParams(pi(2)), 0)
	p := mvaParams(pi(2))
	p.OthersPerMS, p.OthersS = 1.0/39, 39 // 1 erlang su 2 slot
	if half := solveMVA(p, 0); half.TotalMS <= alone.TotalMS || !within(half.Rho, 0.5+half.FramesPerSec/1000*39/2, 1e-9) {
		t.Errorf("con mezzo server occupato: latenza %v (da solo %v), ρ %v (da solo %v)", half.TotalMS, alone.TotalMS, half.Rho, alone.Rho)
	}
	p.OthersPerMS = 2.0 / 39
	if full := solveMVA(p, 0); !math.IsInf(full.TotalMS, 1) || full.FramesPerSec != 0 {
		t.Errorf("con il server saturo dagli altri: latenza %v fps %v", full.TotalMS, full.FramesPerSec)
	}
}

func TestPredictWithMVA(t *testing.T) {
	in := inputs()
	in.WaitForWindow, in.MaxInflight, in.Model = true, 2, ModelMVA
	p := Predict(in, 1, 2)
	if len(p.Missing) > 0 || !math.IsNaN(p.P95MS) || p.FramesPerSec <= 0 || p.Bound != BoundDevice {
		t.Errorf("MVA: %+v", p)
	}
	// Senza wait_for_window MVA non vale: resta la simulazione.
	in.WaitForWindow = false
	if p := Predict(in, 1, 2); math.IsNaN(p.P95MS) {
		t.Error("client senza wait_for_window previsto con MVA")
	}
	// Con un altro device senza wait_for_window, lo stesso.
	in.WaitForWindow = true
	in.Queue.Clients = []Client{{P: 30, U: 12, A: 2, S: 4, Window: 1}}
	if p := Predict(in, 1, 2); math.IsNaN(p.P95MS) {
		t.Error("altro device senza wait_for_window previsto con MVA")
	}
}
