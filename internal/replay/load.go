package replay

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/UBICO/SCIoT_go_server/internal/costmodel"
)

// Riassunto di un run del generatore di carico (fase di robustezza,
// docs/ROBUSTNESS.md, sezione A): il file del generatore (cmd/sciot-load),
// la registrazione del server e, se c'è, il log RSS (ps ogni minuto).
//
// Il generatore e il server girano su due macchine: le finestre di tempo si
// confrontano sull'ora assoluta (ts), quindi contano sugli orologi
// sincronizzati (NTP, errore di pochi ms).

// LoadRun è una riga della tabella della sezione A.
type LoadRun struct {
	Devices int     // dall'evento start del generatore
	WindowS float64 // durata della finestra misurata

	// Dal generatore, nella finestra.
	Outcomes      map[string]int // esito → frame (result, server_busy, window_local, ...)
	ResultsPerSec float64        // frame con esito result al secondo, tutti i device
	// FPSPerDevice: frame finiti al secondo per device, SPLIT (eventi frame)
	// e LOCAL (inference_count degli heartbeat in LOCAL). Con il worker
	// saturo l'algoritmo manda una parte dei device in LOCAL: contare solo
	// i frame SPLIT diviso N darebbe un ritmo che nessun device ha.
	FPSPerDevice float64
	// SplitDevices: device in SPLIT in media, la quota degli heartbeat con
	// applied_mode SPLIT per Devices; SplitFPS: frame SPLIT al secondo per
	// device in SPLIT (0 se nessuno).
	SplitDevices, SplitFPS float64
	// Percentili dei frame con esito result (costmodel.Percentile).
	RTTP50MS, RTTP95MS, E2EP95MS   float64
	QueueWaitP50MS, QueueWaitP95MS float64
	Heartbeats, HeartbeatsFailed   int     // failed: status diverso da 200 (anche nessuna risposta)
	HeartbeatP95MS                 float64 // solo quelli con status 200

	// Dalla registrazione del server.
	LagP95MS, LagMaxMS float64 // lag_ms delle decisioni nella finestra
	// BandwidthP50Mbps: mediana di network.bandwidth_bps degli heartbeat
	// nella finestra, di tutti i device, in Mbit/s (bandwidth_bps è in
	// byte/s); 0 senza stime. Dice in che condizioni di rete è stato
	// misurato il run: il Wi-Fi cambia nel corso della giornata.
	BandwidthP50Mbps            float64
	GoroutinesMax, OpenFilesMax int // su tutto il run
	// L'ultimo campione runtime e quanti secondi dopo la fine del generatore
	// è stato preso: < 0 vuol dire prima, e allora il ritorno ai valori di
	// partenza non è verificato.
	FinalGoroutines, FinalOpenFiles int
	FinalAfterEndS                  float64
	Dropped                         uint64 // dall'evento end; 0 se manca

	// Dal log RSS, massimi in MB; 0 senza log.
	ServerRSSMaxMB, WorkerRSSMaxMB float64
}

// loadEvent è la parte di una riga del generatore che serve qui
// (cmd/sciot-load, out.go).
type loadEvent struct {
	Kind    string    `json:"kind"`
	TS      time.Time `json:"ts"`
	Devices int       `json:"devices"` // start
	// frame
	Outcome     string   `json:"outcome"`
	RTTMS       *float64 `json:"rtt_ms"`
	QueueWaitMS *float64 `json:"queue_wait_ms"`
	E2EMS       float64  `json:"e2e_ms"`
	// heartbeat
	Status      int     `json:"status"`
	MS          float64 `json:"ms"`
	AppliedMode string  `json:"applied_mode"`    // LOCAL o SPLIT
	Inferences  int     `json:"inference_count"` // frame finiti dall'heartbeat prima
}

// serverEvent è la parte di una riga della registrazione che serve qui.
type serverEvent struct {
	Kind       string    `json:"kind"`
	TS         time.Time `json:"ts"`
	LagMS      *float64  `json:"lag_ms"`     // decision
	Goroutines int       `json:"goroutines"` // runtime
	OpenFiles  *int      `json:"open_files"` // runtime
	Dropped    uint64    `json:"dropped"`    // end
	// heartbeat; nil senza stream
	Network *struct {
		BandwidthBps float64 `json:"bandwidth_bps"` // byte/s; 0 senza stima
	} `json:"network"`
}

// readJSONL decodifica ogni riga di r in un T.
func readJSONL[T any](r io.Reader) ([]T, error) {
	var out []T
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 16<<20) // un heartbeat con molti segmenti è lungo
	for line := 1; sc.Scan(); line++ {
		var e T
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("line %d: %w", line, err)
		}
		out = append(out, e)
	}
	return out, sc.Err()
}

// Load riassume un run. skip toglie l'inizio (i device partono in LOCAL e
// passano a SPLIT dopo qualche heartbeat), tail la fine (i frame ancora in
// corso quando il generatore si ferma non scrivono un evento). rss può essere
// nil.
func Load(generator, server, rss io.Reader, skip, tail time.Duration) (LoadRun, error) {
	gen, err := readJSONL[loadEvent](generator)
	if err != nil {
		return LoadRun{}, fmt.Errorf("generator: %w", err)
	}
	if len(gen) == 0 || gen[0].Kind != "start" {
		return LoadRun{}, fmt.Errorf("generator: the first line is not a start event")
	}
	srv, err := readJSONL[serverEvent](server)
	if err != nil {
		return LoadRun{}, fmt.Errorf("recording: %w", err)
	}
	start, end := gen[0].TS, gen[len(gen)-1].TS
	from, to := start.Add(skip), end.Add(-tail)
	if !to.After(from) {
		return LoadRun{}, fmt.Errorf("the run lasts %v: nothing left after -skip %v and -tail %v", end.Sub(start), skip, tail)
	}
	run := LoadRun{Devices: gen[0].Devices, WindowS: to.Sub(from).Seconds()}
	summarizeGenerator(gen, from, to, &run)
	summarizeServer(srv, from, to, end, &run)
	if rss != nil {
		if run.ServerRSSMaxMB, run.WorkerRSSMaxMB, err = ReadRSS(rss); err != nil {
			return LoadRun{}, fmt.Errorf("rss: %w", err)
		}
	}
	return run, nil
}

// summarizeGenerator riempie i campi del generatore con gli eventi in
// [from, to).
func summarizeGenerator(evs []loadEvent, from, to time.Time, run *LoadRun) {
	run.Outcomes = map[string]int{}
	var rtt, queue, e2e, hb []float64
	frames, splitHB, localFrames := 0, 0, 0
	for _, e := range evs {
		if e.TS.Before(from) || !e.TS.Before(to) {
			continue
		}
		switch e.Kind {
		case "frame":
			frames++
			run.Outcomes[e.Outcome]++
			if e.Outcome != "result" {
				continue
			}
			e2e = append(e2e, e.E2EMS)
			if e.RTTMS != nil {
				rtt = append(rtt, *e.RTTMS)
			}
			if e.QueueWaitMS != nil {
				queue = append(queue, *e.QueueWaitMS)
			}
		case "heartbeat":
			// Prima del controllo dello status: anche un heartbeat fallito porta
			// i conteggi della sua finestra (il generatore la azzera a ogni
			// invio). Inferences di un heartbeat in SPLIT conta i prefissi, già
			// contati dagli eventi frame: non si somma.
			// shortcut: un heartbeat che cambia modo a metà finestra attribuisce
			// tutta la finestra al modo applicato all'invio; l'errore è di un
			// heartbeat per cambio di policy.
			switch e.AppliedMode {
			case "SPLIT":
				splitHB++
			case "LOCAL":
				localFrames += e.Inferences
			}
			run.Heartbeats++
			if e.Status != 200 {
				run.HeartbeatsFailed++
				continue
			}
			hb = append(hb, e.MS)
		}
	}
	run.ResultsPerSec = float64(run.Outcomes["result"]) / run.WindowS
	run.FPSPerDevice = float64(frames+localFrames) / run.WindowS / float64(run.Devices)
	if run.Heartbeats > 0 {
		run.SplitDevices = float64(splitHB) / float64(run.Heartbeats) * float64(run.Devices)
	}
	if run.SplitDevices > 0 {
		run.SplitFPS = float64(frames) / run.WindowS / run.SplitDevices
	}
	run.RTTP50MS, run.RTTP95MS = costmodel.Percentile(rtt, 0.5), costmodel.Percentile(rtt, 0.95)
	run.QueueWaitP50MS, run.QueueWaitP95MS = costmodel.Percentile(queue, 0.5), costmodel.Percentile(queue, 0.95)
	run.E2EP95MS = costmodel.Percentile(e2e, 0.95)
	run.HeartbeatP95MS = costmodel.Percentile(hb, 0.95)
}

// summarizeServer riempie i campi del server. end è l'ultimo evento del
// generatore.
func summarizeServer(evs []serverEvent, from, to, end time.Time, run *LoadRun) {
	var lag, bw []float64
	for _, e := range evs {
		switch e.Kind {
		case "decision":
			if e.LagMS != nil && !e.TS.Before(from) && e.TS.Before(to) {
				lag = append(lag, *e.LagMS)
			}
		case "runtime":
			run.GoroutinesMax = max(run.GoroutinesMax, e.Goroutines)
			run.FinalGoroutines, run.FinalOpenFiles = e.Goroutines, 0
			if e.OpenFiles != nil {
				run.OpenFilesMax = max(run.OpenFilesMax, *e.OpenFiles)
				run.FinalOpenFiles = *e.OpenFiles
			}
			run.FinalAfterEndS = e.TS.Sub(end).Seconds()
		case "end":
			run.Dropped = e.Dropped
		case "heartbeat":
			// Senza stream o senza stima la banda è assente, non zero.
			if e.Network != nil && e.Network.BandwidthBps > 0 && !e.TS.Before(from) && e.TS.Before(to) {
				bw = append(bw, e.Network.BandwidthBps*8/1e6) // byte/s → Mbit/s
			}
		}
	}
	run.BandwidthP50Mbps = costmodel.Percentile(bw, 0.5)
	run.LagP95MS = costmodel.Percentile(lag, 0.95)
	run.LagMaxMS = costmodel.Percentile(lag, 1)
}

// ReadRSS legge il log del ciclo ps di docs/ROBUSTNESS.md (una riga con
// l'ora, poi "pid rss_kb command" per processo) e restituisce l'RSS massimo
// del server e del worker, in MB. Il worker è il processo python: la riga
// "uv run ... sciot-worker" è solo il lanciatore.
func ReadRSS(r io.Reader) (serverMB, workerMB float64, err error) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 3 {
			continue // la riga con l'ora
		}
		kb, err := strconv.ParseFloat(f[1], 64)
		if err != nil {
			return 0, 0, fmt.Errorf("%q: %w", sc.Text(), err)
		}
		cmd := strings.Join(f[2:], " ")
		switch {
		case strings.Contains(cmd, "sciot-server"):
			serverMB = max(serverMB, kb/1024)
		case strings.Contains(cmd, "python") && strings.Contains(cmd, "sciot-worker"):
			workerMB = max(workerMB, kb/1024)
		}
	}
	return serverMB, workerMB, sc.Err()
}
