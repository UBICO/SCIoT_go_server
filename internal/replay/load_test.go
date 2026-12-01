package replay

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// Un run di 2 device, 100 s: frame e heartbeat ogni secondo dal secondo 0 al
// 99; con -skip 10s e -tail 10s resta la finestra [10, 90) s, 80 s.
func loadFixture() (gen, srv, rss string) {
	t0 := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	ts := func(s float64) string {
		return t0.Add(time.Duration(s * float64(time.Second))).Format(time.RFC3339Nano)
	}
	var g, s strings.Builder
	g.WriteString(`{"kind":"start","ts":"` + ts(0) + `","devices":2}` + "\n")
	for i := range 100 {
		at := ts(float64(i))
		// Il frame i ha rtt e attesa in coda i ms; ogni 10 un window_local.
		if i%10 == 9 {
			g.WriteString(`{"kind":"frame","ts":"` + at + `","outcome":"window_local","e2e_ms":500}` + "\n")
		} else {
			g.WriteString(`{"kind":"frame","ts":"` + at + `","outcome":"result","rtt_ms":` + strconv.Itoa(i) +
				`,"queue_wait_ms":` + strconv.Itoa(i) + `,"e2e_ms":` + strconv.Itoa(i+5) + "}\n")
		}
		status := 200
		if i == 50 {
			status = 0 // nessuna risposta
		}
		// Un heartbeat su 4 in LOCAL con 2 frame; gli altri in SPLIT con 1
		// (i prefissi, già negli eventi frame: da non contare).
		mode, inferences := "SPLIT", 1
		if i%4 == 0 {
			mode, inferences = "LOCAL", 2
		}
		g.WriteString(`{"kind":"heartbeat","ts":"` + at + `","status":` + strconv.Itoa(status) + `,"ms":` + strconv.Itoa(i) +
			`,"applied_mode":"` + mode + `","inference_count":` + strconv.Itoa(inferences) + "}\n")
		s.WriteString(`{"kind":"decision","ts":"` + at + `","lag_ms":` + strconv.Itoa(i) + "}\n")
		// Banda: 1 MB/s (8 Mbit/s) nei primi 20 s, poi 2 MB/s (16 Mbit/s);
		// al secondo 30 un heartbeat senza stream, al 40 uno senza stima.
		switch {
		case i == 30:
			s.WriteString(`{"kind":"heartbeat","ts":"` + at + `"}` + "\n")
		case i == 40:
			s.WriteString(`{"kind":"heartbeat","ts":"` + at + `","network":{"bandwidth_bps":0}}` + "\n")
		case i < 20:
			s.WriteString(`{"kind":"heartbeat","ts":"` + at + `","network":{"bandwidth_bps":1000000}}` + "\n")
		default:
			s.WriteString(`{"kind":"heartbeat","ts":"` + at + `","network":{"bandwidth_bps":2000000}}` + "\n")
		}
		if i%10 == 0 {
			s.WriteString(`{"kind":"runtime","ts":"` + at + `","goroutines":` + strconv.Itoa(40+i) + `,"open_files":` + strconv.Itoa(10+i) + "}\n")
		}
	}
	g.WriteString(`{"kind":"stream","ts":"` + ts(100) + `","event":"closed"}` + "\n")
	s.WriteString(`{"kind":"runtime","ts":"` + ts(104) + `","goroutines":39,"open_files":11}` + "\n")
	s.WriteString(`{"kind":"end","ts":"` + ts(105) + `","written":500,"dropped":2}` + "\n")
	rss = "2026-12-01T14:00:00Z\n" +
		"1 40960 ./sciot-server -config c.json\n" +
		"2 14000 uv run --project worker sciot-worker\n" +
		"3 512000 /w/.venv/bin/python3 /w/.venv/bin/sciot-worker --slots 2\n" +
		"2026-12-01T14:01:00Z\n" +
		"1 81920 ./sciot-server -config c.json\n" +
		"3 409600 /w/.venv/bin/python3 /w/.venv/bin/sciot-worker --slots 2\n"
	return g.String(), s.String(), rss
}

func TestLoad(t *testing.T) {
	gen, srv, rss := loadFixture()
	run, err := Load(strings.NewReader(gen), strings.NewReader(srv), strings.NewReader(rss), 10*time.Second, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// Finestra [10, 90) s: frame 10..89, di cui 8 window_local (19, 29, ..., 89).
	if run.Devices != 2 || !near(run.WindowS, 80) {
		t.Errorf("devices %d window %v, attesi 2 e 80", run.Devices, run.WindowS)
	}
	if run.Outcomes["result"] != 72 || run.Outcomes["window_local"] != 8 {
		t.Errorf("outcomes = %v, attesi result 72, window_local 8", run.Outcomes)
	}
	// 80 frame SPLIT e 20 heartbeat LOCAL (12, 16, ..., 88) da 2 frame: 120
	// frame in 80 s su 2 device. In SPLIT 60 heartbeat su 80: 1.5 device,
	// con 80 frame in 80 s.
	if !near(run.ResultsPerSec, 72.0/80) || !near(run.FPSPerDevice, 120.0/80/2) {
		t.Errorf("results/s %v fps/device %v", run.ResultsPerSec, run.FPSPerDevice)
	}
	if !near(run.SplitDevices, 1.5) || !near(run.SplitFPS, 80.0/80/1.5) {
		t.Errorf("split devices %v, fps per split device %v", run.SplitDevices, run.SplitFPS)
	}
	// Percentili a rango più vicino sui 72 result.
	if run.RTTP50MS <= 10 || run.RTTP95MS <= run.RTTP50MS || run.RTTP95MS > 88 {
		t.Errorf("rtt p50 %v p95 %v", run.RTTP50MS, run.RTTP95MS)
	}
	if run.QueueWaitP95MS != run.RTTP95MS || run.E2EP95MS <= run.RTTP95MS {
		t.Errorf("queue wait p95 %v e2e p95 %v (rtt p95 %v)", run.QueueWaitP95MS, run.E2EP95MS, run.RTTP95MS)
	}
	if run.Heartbeats != 80 || run.HeartbeatsFailed != 1 || run.HeartbeatP95MS <= 0 {
		t.Errorf("heartbeats %d failed %d p95 %v", run.Heartbeats, run.HeartbeatsFailed, run.HeartbeatP95MS)
	}
	// Server: lag nella finestra (10..89), runtime su tutto il run.
	if run.LagMaxMS != 89 || run.LagP95MS <= 10 || run.LagP95MS > 89 {
		t.Errorf("lag p95 %v max %v", run.LagP95MS, run.LagMaxMS)
	}
	if run.GoroutinesMax != 130 || run.OpenFilesMax != 100 {
		t.Errorf("goroutines max %d open files max %d, attesi 130 e 100", run.GoroutinesMax, run.OpenFilesMax)
	}
	if run.FinalGoroutines != 39 || run.FinalOpenFiles != 11 || !near(run.FinalAfterEndS, 4) || run.Dropped != 2 {
		t.Errorf("final %d/%d after %v s, dropped %d", run.FinalGoroutines, run.FinalOpenFiles, run.FinalAfterEndS, run.Dropped)
	}
	// Nella finestra 10 heartbeat a 8 Mbit/s (10..19) e 68 a 16: mediana 16.
	if !near(run.BandwidthP50Mbps, 16) {
		t.Errorf("bandwidth p50 %v Mbit/s, attesi 16", run.BandwidthP50Mbps)
	}
	if !near(run.ServerRSSMaxMB, 80) || !near(run.WorkerRSSMaxMB, 500) {
		t.Errorf("rss server %v worker %v, attesi 80 e 500", run.ServerRSSMaxMB, run.WorkerRSSMaxMB)
	}
}

func TestLoadServerStoppedBeforeLastSample(t *testing.T) {
	gen, srv, _ := loadFixture()
	// Senza le ultime due righe (runtime dopo la fine, end): l'ultimo campione
	// è quello del secondo 90, 10 s prima della fine del generatore.
	lines := strings.Split(strings.TrimSpace(srv), "\n")
	srv = strings.Join(lines[:len(lines)-2], "\n") + "\n"
	run, err := Load(strings.NewReader(gen), strings.NewReader(srv), nil, 10*time.Second, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !near(run.FinalAfterEndS, -10) || run.FinalGoroutines != 130 || run.Dropped != 0 {
		t.Errorf("final %d after %v s, dropped %d", run.FinalGoroutines, run.FinalAfterEndS, run.Dropped)
	}
	if run.ServerRSSMaxMB != 0 || run.WorkerRSSMaxMB != 0 {
		t.Errorf("rss senza log = %v, %v", run.ServerRSSMaxMB, run.WorkerRSSMaxMB)
	}
}

func TestLoadTooShort(t *testing.T) {
	gen, srv, _ := loadFixture()
	if _, err := Load(strings.NewReader(gen), strings.NewReader(srv), nil, 60*time.Second, 50*time.Second); err == nil {
		t.Error("nessun errore con skip + tail più lunghi del run")
	}
	if _, err := Load(strings.NewReader(`{"kind":"frame"}`), strings.NewReader(srv), nil, 0, 0); err == nil {
		t.Error("nessun errore senza l'evento start")
	}
}
