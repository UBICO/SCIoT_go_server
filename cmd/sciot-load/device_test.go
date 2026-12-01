package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/UBICO/SCIoT_go_server/internal/api"
	devstore "github.com/UBICO/SCIoT_go_server/internal/device" // il nome device è il tipo di questo package
	"github.com/UBICO/SCIoT_go_server/internal/registry"
	"github.com/UBICO/SCIoT_go_server/internal/registry/registrytest"
	"github.com/UBICO/SCIoT_go_server/internal/server"
	"github.com/UBICO/SCIoT_go_server/internal/stream"
)

// catalog dà allo stream le dimensioni dei tensori del modello di prova.
type catalog struct{ segments []api.SegmentSize }

func (c catalog) Segments(string) ([]api.SegmentSize, bool) { return c.segments, true }

// syncBuffer è un bytes.Buffer che si può leggere mentre out ci scrive.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) lines(t *testing.T) []map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(s.b.Bytes()))
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("output line is not JSON: %v: %s", err, sc.Text())
		}
		out = append(out, m)
	}
	return out
}

// testBench è il server vero (control plane + stream, worker finto) con un
// modello di 8 segmenti, e i device finti che gli parlano.
type testBench struct {
	devices *devstore.Store
	stream  *stream.Handler
	sh      *shared
	buf     *syncBuffer
}

// newTestBench: exec è il worker finto dello stream (nil = risponde subito).
func newTestBench(t *testing.T, exec *stream.FakeExecutor) *testBench {
	t.Helper()
	if exec == nil {
		exec = &stream.FakeExecutor{}
	}
	dir := t.TempDir()
	modelHash := registrytest.Write(t, dir, registrytest.Default())
	reg, err := registry.New(registry.Config{Models: []registry.ModelConfig{{ModelKey: "yolo_small_320", TFLiteDir: dir}}})
	if err != nil {
		t.Fatal(err)
	}
	devices := devstore.NewStore()
	srv := server.New(reg, devices, server.Config{HeartbeatInterval: 200 * time.Millisecond, MaxBodyBytes: 64 << 10}, nil)

	segs := make([]api.SegmentSize, 8)
	for i := range segs {
		segs[i] = api.SegmentSize{SplitPoint: i - 1, InputBytes: 1024}
	}
	cfg := stream.DefaultConfig()
	cfg.PingInterval = 100 * time.Millisecond
	cfg.ProbeInterval = 300 * time.Millisecond
	cfg.ProbeUnknownInterval = 300 * time.Millisecond
	cfg.ProbeBytes = 4096
	h := stream.NewHandler(server.Sessions(devices), catalog{segs}, exec, cfg)
	srv.SetStream(h, h)
	ts := httptest.NewServer(srv.Routes())
	t.Cleanup(func() {
		h.CloseAll()
		ts.Close()
	})

	buf := &syncBuffer{}
	prof := profile{ModelKey: "yolo_small_320", SegmentMS: []float64{1, 2, 1, 2, 1, 1, 3, 9}, Windows: 1}
	return &testBench{
		devices: devices, stream: h, buf: buf,
		sh: &shared{server: ts.URL, modelHash: modelHash, profile: prof, http: ts.Client(), out: newOut(buf)},
	}
}

// lines svuota il buffer di out (main lo fa ogni secondo) e legge le righe.
func (b *testBench) lines(t *testing.T) []map[string]any {
	t.Helper()
	if err := b.sh.out.flush(); err != nil {
		t.Fatal(err)
	}
	return b.buf.lines(t)
}

// start fa girare i device ids fino alla fine del test.
func (b *testBench) start(t *testing.T, ids ...string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for i, id := range ids {
		d := newDevice(id, b.sh, uint64(i))
		wg.Go(func() { d.run(ctx) })
	}
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})
}

// count conta le righe di kind del device che soddisfano ok.
func count(lines []map[string]any, kind, dev string, ok func(map[string]any) bool) int {
	n := 0
	for _, l := range lines {
		if l["kind"] == kind && l["device"] == dev && (ok == nil || ok(l)) {
			n++
		}
	}
	return n
}

func status(code float64) func(map[string]any) bool {
	return func(l map[string]any) bool { return l["status"] == code }
}

// waitFor ripete cond finché è vera, al massimo per 5 s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("after 5 s: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestDevicesAgainstTheServer(t *testing.T) {
	b := newTestBench(t, nil)
	ids := []string{"t-load-000", "t-load-001", "t-load-002"}
	b.start(t, ids...)

	waitFor(t, "every device registered, sent 4 accepted heartbeats and answered a probe", func() bool {
		lines := b.lines(t)
		for _, id := range ids {
			if count(lines, "register", id, status(200)) == 0 ||
				count(lines, "heartbeat", id, status(200)) < 4 ||
				count(lines, "probe", id, func(l map[string]any) bool { return l["error"] == nil }) == 0 {
				return false
			}
		}
		return true
	})

	lines := b.lines(t)
	for _, id := range ids {
		if n := count(lines, "heartbeat", id, func(l map[string]any) bool { return l["status"] != 200.0 }); n > 0 {
			t.Errorf("%s: %d heartbeats not accepted", id, n)
		}
		if n := count(lines, "stream", id, func(l map[string]any) bool { return l["event"] == "open" }); n != 1 {
			t.Errorf("%s: stream opened %d times, want once", id, n)
		}
		if n := count(lines, "heartbeat", id, func(l map[string]any) bool { return l["inference_count"].(float64) > 0 }); n == 0 {
			t.Errorf("%s: no heartbeat with frames: the compute loop does not reach the telemetry", id)
		}
		// The server has the device's telemetry: the segments of the window.
		d, ok := b.devices.Get(id)
		if !ok || d.Policy.Mode != api.ModeLocal {
			t.Errorf("%s: device %+v in the store", id, d)
		}
	}
}

func TestDeviceRegistersAgainAfterSessionExpired(t *testing.T) {
	b := newTestBench(t, nil)
	b.start(t, "t-load-000")
	registered := func(n int) func() bool {
		return func() bool { return count(b.lines(t), "register", "t-load-000", status(200)) >= n }
	}
	waitFor(t, "first register", registered(1))

	// The server loses the session (as after a restart: here, a newer
	// registration in the store). The next heartbeat gets 409 and the device
	// registers again.
	b.devices.Register("t-load-000", "other", api.ModelInfo{}, api.Capabilities{})
	waitFor(t, "a 409 heartbeat, then a second register", registered(2))
	if n := count(b.lines(t), "heartbeat", "t-load-000", status(409)); n == 0 {
		t.Error("no 409 heartbeat recorded")
	}
}

func TestDeviceRegistersAgainAfterStreamClosed4001(t *testing.T) {
	b := newTestBench(t, nil)
	b.start(t, "t-load-000")
	waitFor(t, "stream open", func() bool {
		return count(b.lines(t), "stream", "t-load-000", func(l map[string]any) bool { return l["event"] == "open" }) == 1
	})

	// Close 4001: the device forgets its session, the heartbeat registers
	// again and the stream reopens with the new session.
	b.stream.EndSession("t-load-000")
	waitFor(t, "second register and second stream", func() bool {
		lines := b.lines(t)
		return count(lines, "register", "t-load-000", status(200)) >= 2 &&
			count(lines, "stream", "t-load-000", func(l map[string]any) bool { return l["event"] == "open" }) >= 2
	})
	closed := count(b.lines(t), "stream", "t-load-000", func(l map[string]any) bool {
		return l["event"] == "closed" && l["close_code"] == float64(api.CloseSessionExpired)
	})
	if closed == 0 {
		t.Error("no stream closed with 4001 recorded")
	}
}

func TestDeviceModelNotFoundStopsRegistering(t *testing.T) {
	b := newTestBench(t, nil)
	b.sh.modelHash = "00000000000000000000000000000000"
	b.start(t, "t-load-000")
	waitFor(t, "a 404 register", func() bool {
		return count(b.lines(t), "register", "t-load-000", func(l map[string]any) bool {
			return l["status"] == 404.0 && l["code"] == api.ErrCodeModelNotFound
		}) == 1
	})
	time.Sleep(retryInterval + 500*time.Millisecond)
	if n := count(b.lines(t), "register", "t-load-000", nil); n != 1 {
		t.Errorf("%d registers: after model_not_found the device must stop trying", n)
	}
	if n := count(b.lines(t), "heartbeat", "t-load-000", nil); n != 0 {
		t.Errorf("%d heartbeats without a session", n)
	}
}

// Il server non risponde: niente panic, si riprova ogni retryInterval.
func TestDeviceServerDown(t *testing.T) {
	b := newTestBench(t, nil)
	ts := httptest.NewServer(http.NotFoundHandler())
	ts.Close() // indirizzo valido, nessuno in ascolto
	b.sh.server = ts.URL
	b.start(t, "t-load-000")
	waitFor(t, "a failed register with a network error", func() bool {
		return count(b.lines(t), "register", "t-load-000", func(l map[string]any) bool {
			return l["status"] == nil && l["error"] != nil
		}) >= 1
	})
}
