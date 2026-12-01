package main

import (
	"testing"
	"time"

	"github.com/UBICO/SCIoT_go_server/internal/api"
	"github.com/UBICO/SCIoT_go_server/internal/stream"
)

// pinSplit aspetta che lo stream del device sia aperto e gli dà una policy
// SPLIT (come l'admin): nello store e subito sullo stream.
func pinSplit(t *testing.T, b *testBench, id string, split int, window *int) {
	t.Helper()
	waitFor(t, "stream open", func() bool {
		return count(b.lines(t), "stream", id, func(l map[string]any) bool { return l["event"] == "open" }) > 0
	})
	d, err := b.devices.SetPolicy(id, api.SetPolicyRequest{Mode: api.ModeSplit, SplitPoint: &split, MaxInflight: window})
	if err != nil {
		t.Fatal(err)
	}
	b.stream.NotifyPolicy(id, d.Policy)
}

func outcome(want string) func(map[string]any) bool {
	return func(l map[string]any) bool { return l["outcome"] == want }
}

func TestSplitFramesGetResults(t *testing.T) {
	b := newTestBench(t, nil)
	const id = "t-load-000"
	b.start(t, id)
	pinSplit(t, b, id, 3, nil)

	waitFor(t, "5 frames with a result and a heartbeat that applies SPLIT", func() bool {
		lines := b.lines(t)
		return count(lines, "frame", id, outcome("result")) >= 5 &&
			count(lines, "heartbeat", id, func(l map[string]any) bool { return l["applied_mode"] == "SPLIT" }) > 0
	})
	lines := b.lines(t)
	for _, l := range lines {
		switch {
		case l["kind"] == "heartbeat" && l["status"] != 200.0:
			t.Errorf("heartbeat not accepted (telemetry of a SPLIT window?): %v", l)
		case l["kind"] != "frame":
		case l["outcome"] == "result":
			if l["split_point"] != 3.0 || l["rtt_ms"] == nil || l["server_ms"] == nil {
				t.Errorf("result without split 3, rtt_ms or server_ms: %v", l)
			}
			if l["e2e_ms"].(float64) < l["prefix_ms"].(float64) {
				t.Errorf("e2e_ms shorter than the prefix: %v", l)
			}
		case l["outcome"] == api.ErrCodeInflightLimit || l["outcome"] == api.ErrCodeInvalidFrame:
			t.Errorf("the server refused a frame: %v", l)
		}
	}
}

func TestSplitServerBusyFinishesLocally(t *testing.T) {
	b := newTestBench(t, &stream.FakeExecutor{Err: stream.ErrBusy})
	const id = "t-load-000"
	b.start(t, id)
	pinSplit(t, b, id, 3, nil)

	waitFor(t, "3 frames refused and finished on the device", func() bool {
		return count(b.lines(t), "frame", id, func(l map[string]any) bool {
			return l["outcome"] == api.ErrCodeServerBusy && l["local_ms"] != nil
		}) >= 3
	})
}

// Il server non risponde (Block): la finestra si riempie, il device non
// manda di più e finisce il resto in locale; quando lo stream si chiude,
// i frame in volo si finiscono in locale.
func TestSplitWindowFullAndStreamClosed(t *testing.T) {
	block := make(chan struct{})
	exec := &stream.FakeExecutor{Block: block}
	b := newTestBench(t, exec)
	t.Cleanup(func() { close(block) }) // prima della chiusura del server (LIFO)
	const id = "t-load-000"
	b.start(t, id)
	one := 1
	pinSplit(t, b, id, 3, &one)

	waitFor(t, "3 frames finished on the device with the window full", func() bool {
		return count(b.lines(t), "frame", id, outcome("window_local")) >= 3
	})
	if n := len(exec.Jobs()); n != 1 {
		t.Errorf("%d frames reached the server, window 1", n)
	}

	b.stream.EndSession(id)
	waitFor(t, "the frame in flight finished on the device", func() bool {
		return count(b.lines(t), "frame", id, func(l map[string]any) bool {
			return l["outcome"] == streamClosed && l["local_ms"] != nil
		}) == 1
	})
}

// Con il round trip tra il prefisso e il tempo per finire in locale la
// regola della finestra piena aspetta un posto: la telemetria ha wait_ms.
// Con la finestra 1 ogni frame viaggia solo: la telemetria ha answer_ms.
func TestSplitWaitsForThePlaceAndSendsAnswerTime(t *testing.T) {
	exec := &stream.FakeExecutor{Delay: func(stream.Job) time.Duration { return 35 * time.Millisecond }}
	b := newTestBench(t, exec)
	// Split 1: prefisso P = 20 ms, finire in locale X = 60 ms; rtt ~35-45 ms.
	b.sh.profile.SegmentMS = []float64{10, 10, 10, 10, 10, 10, 10, 10}
	const id = "t-load-000"
	b.start(t, id)
	one := 1
	pinSplit(t, b, id, 1, &one)

	waitFor(t, "a heartbeat with wait_ms and the server's answer time", func() bool {
		d, ok := b.devices.Get(id)
		return ok && d.LastTelemetry.WaitMS != nil && *d.LastTelemetry.WaitMS > 0 && d.Answer.N() > 0
	})
	if n := count(b.lines(t), "frame", id, outcome("result")); n == 0 {
		t.Error("no frame with a result")
	}
}
