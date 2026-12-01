package main

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeRecording(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rec.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadProfile(t *testing.T) {
	path := writeRecording(t,
		`{"kind":"start","schema":"sciot-record.v1"}`,
		`{"kind":"session","device_id":"pi1","model_key":"yolo_small_320"}`,
		`{"kind":"session","device_id":"pi2","model_key":"yolo_pico_320"}`,
		// Counted: pi1, LOCAL, every segment ran.
		`{"kind":"heartbeat","device_id":"pi1","applied":{"mode":"LOCAL"},"telemetry":{"segment_ms":[1,10,100],"segment_count":[2,2,2]}}`,
		`{"kind":"heartbeat","device_id":"pi1","applied":{"mode":"LOCAL"},"telemetry":{"segment_ms":[3,30,300],"segment_count":[1,1,1]}}`,
		// Not counted: no frame in the window.
		`{"kind":"heartbeat","device_id":"pi1","applied":{"mode":"LOCAL"},"telemetry":{"segment_ms":[null,null,null],"segment_count":[0,0,0]}}`,
		// Not counted: SPLIT (only the prefix ran).
		`{"kind":"heartbeat","device_id":"pi1","applied":{"mode":"SPLIT"},"telemetry":{"segment_ms":[9,null,null],"segment_count":[2,0,0]}}`,
		// Not counted: another device.
		`{"kind":"heartbeat","device_id":"pi2","applied":{"mode":"LOCAL"},"telemetry":{"segment_ms":[7,7,7],"segment_count":[1,1,1]}}`,
		`{"kind":"decision","device_id":"pi1","algorithm":"latency"}`,
	)
	p, err := loadProfile(path, "pi1")
	if err != nil {
		t.Fatal(err)
	}
	if p.ModelKey != "yolo_small_320" || p.Windows != 2 {
		t.Errorf("model %q windows %d, want yolo_small_320 and 2", p.ModelKey, p.Windows)
	}
	want := []float64{2, 20, 200} // mean of the two windows' means
	if len(p.SegmentMS) != len(want) {
		t.Fatalf("segment_ms = %v, want %v", p.SegmentMS, want)
	}
	for i := range want {
		if math.Abs(p.SegmentMS[i]-want[i]) > 1e-9 {
			t.Errorf("segment_ms = %v, want %v", p.SegmentMS, want)
			break
		}
	}
}

func TestLoadProfileLongLine(t *testing.T) {
	// A start line with many models can exceed bufio.Scanner's default 64 KiB.
	long := `{"kind":"start","models":"` + strings.Repeat("x", 200<<10) + `"}`
	path := writeRecording(t, long,
		`{"kind":"session","device_id":"pi1","model_key":"m"}`,
		`{"kind":"heartbeat","device_id":"pi1","applied":{"mode":"LOCAL"},"telemetry":{"segment_ms":[1],"segment_count":[1]}}`,
	)
	if p, err := loadProfile(path, "pi1"); err != nil || p.Windows != 1 {
		t.Fatalf("profile %+v, err %v: a 200 KiB line must be read", p, err)
	}
}

func TestLoadProfileErrors(t *testing.T) {
	hb := func(ms string) string {
		return `{"kind":"heartbeat","device_id":"pi1","applied":{"mode":"LOCAL"},"telemetry":{"segment_ms":` + ms + `,"segment_count":[1,1]}}`
	}
	t.Run("no LOCAL window", func(t *testing.T) {
		path := writeRecording(t, `{"kind":"session","device_id":"pi1","model_key":"m"}`)
		_, err := loadProfile(path, "pi1")
		if !errors.Is(err, errNoLocalWindows) || !strings.Contains(err.Error(), "pi1") {
			t.Errorf("err = %v, want errNoLocalWindows naming pi1", err)
		}
	})
	t.Run("device not in the file", func(t *testing.T) {
		path := writeRecording(t, `{"kind":"session","device_id":"pi1","model_key":"m"}`, hb("[1,2]"))
		if _, err := loadProfile(path, "pi9"); !errors.Is(err, errNoLocalWindows) {
			t.Errorf("err = %v, want errNoLocalWindows", err)
		}
	})
	t.Run("different number of segments", func(t *testing.T) {
		path := writeRecording(t, `{"kind":"session","device_id":"pi1","model_key":"m"}`, hb("[1,2]"),
			`{"kind":"heartbeat","device_id":"pi1","applied":{"mode":"LOCAL"},"telemetry":{"segment_ms":[1,2,3],"segment_count":[1,1,1]}}`)
		if _, err := loadProfile(path, "pi1"); err == nil {
			t.Error("windows with 2 and 3 segments: want an error")
		}
	})
	t.Run("broken line", func(t *testing.T) {
		path := writeRecording(t, `{"kind":"session","device_id":"pi1","model_key":"m"}`, hb("[1,2]"), `{"kind":`)
		_, err := loadProfile(path, "pi1")
		if err == nil || !strings.Contains(err.Error(), "line 3") {
			t.Errorf("err = %v, want one naming line 3", err)
		}
	})
	t.Run("missing file", func(t *testing.T) {
		if _, err := loadProfile(filepath.Join(t.TempDir(), "nope.jsonl"), "pi1"); err == nil {
			t.Error("want an error")
		}
	})
}

func TestSampler(t *testing.T) {
	if got := newSampler(0, 1).sample(42); got != 42 {
		t.Errorf("cv 0: sample = %v, want the mean 42", got)
	}
	const n, mean, cv = 200_000, 50.0, 0.3
	s := newSampler(cv, 7)
	var sum, sum2 float64
	for range n {
		x := s.sample(mean)
		if x <= 0 {
			t.Fatalf("sample %v: a lognormal is always positive", x)
		}
		sum += x
		sum2 += x * x
	}
	m := sum / n
	sd := math.Sqrt(sum2/n - m*m)
	if math.Abs(m-mean)/mean > 0.01 {
		t.Errorf("mean %.3f, want %.1f ±1%%", m, mean)
	}
	if math.Abs(sd/m-cv)/cv > 0.03 {
		t.Errorf("cv %.4f, want %.2f ±3%%", sd/m, cv)
	}
	a, b := newSampler(cv, 3), newSampler(cv, 3)
	for range 10 {
		if a.sample(mean) != b.sample(mean) {
			t.Fatal("same seed, different samples")
		}
	}
}
