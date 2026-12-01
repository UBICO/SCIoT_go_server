package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"
)

// churn è il ricambio dei device, per il run di ricambio
// (docs/ROBUSTNESS.md, "C. Long runs"): una perdita che cresce a ogni
// ingresso o uscita si vede in un'ora invece che in settimane.
type churn struct {
	life   time.Duration // vita media di un device; 0 = nessun ricambio
	off    time.Duration // pausa del posto prima di rientrare
	newIDs bool          // a ogni rientro un device_id nuovo
}

// lifeEvent è un device che entra o esce (solo con il ricambio).
type lifeEvent struct {
	event
	Event  string  `json:"event"` // "join" o "leave"
	Slot   int     `json:"slot"`
	LifeMS float64 `json:"life_ms,omitempty"` // la vita estratta, in join
}

// slot fa girare il posto i del generatore finché ctx non viene cancellato.
//
// Senza ricambio (ch.life == 0) è un solo device, slotID(prefix, i, 0, …),
// per tutto il run, con il seme deviceSeed(seed, i, 0): come prima, nessun
// evento life.
//
// Con il ricambio, per k = 0, 1, 2, …: un device NUOVO (seme deviceSeed(seed,
// i, k)) gira con un ctx che scade dopo la sua vita: allo scadere smette di
// mandare heartbeat e lo stream si chiude di colpo, come un device spento.
// Le vite vengono da un generatore per posto, così lo stesso -seed dà le
// stesse vite. Se a finire è il ctx del run non c'è "leave": il device non è
// uscito, è finito il run.
func slot(ctx context.Context, sh *shared, ch churn, i int, prefix string, seed uint64) {
	if ch.life == 0 {
		newDevice(slotID(prefix, i, 0, false), sh, deviceSeed(seed, i, 0)).run(ctx)
		return
	}
	rng := rand.New(rand.NewPCG(deviceSeed(seed, i, 0), 1))
	for k := 0; ; k++ {
		id := slotID(prefix, i, k, ch.newIDs)
		life := lifetime(rng, ch.life)
		sh.out.write("life", id, &lifeEvent{Event: "join", Slot: i, LifeMS: durationMS(life)})
		lifeCtx, cancel := context.WithTimeout(ctx, life)
		newDevice(id, sh, deviceSeed(seed, i, k)).run(lifeCtx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		sh.out.write("life", id, &lifeEvent{Event: "leave", Slot: i})
		if !sleep(ctx, ch.off) {
			return
		}
	}
}

// slotID è il device_id dell'ingresso k del posto i: lo stesso a ogni
// ingresso, o con newIDs uno nuovo dal secondo in poi.
func slotID(prefix string, i, k int, newIDs bool) string {
	if !newIDs || k == 0 {
		return fmt.Sprintf("%s-load-%03d", prefix, i)
	}
	return fmt.Sprintf("%s-load-%03d-r%d", prefix, i, k)
}

// deviceSeed è il seme dei tempi dell'ingresso k del posto i; per k = 0 è
// quello di prima del ricambio (seed + i).
func deviceSeed(seed uint64, i, k int) uint64 {
	return seed + uint64(i) + uint64(k)<<32
}

// lifetime estrae una vita uniforme tra 0,5 e 1,5 volte mean: con la stessa
// vita i posti uscirebbero insieme, scaglionati solo da -spread.
func lifetime(rng *rand.Rand, mean time.Duration) time.Duration {
	return time.Duration((0.5 + rng.Float64()) * float64(mean))
}
