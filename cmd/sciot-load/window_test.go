package main

import (
	"testing"
)

func TestWindowEmpty(t *testing.T) {
	tel := newWindow(3).snapshot()
	if tel.InferenceCount != 0 || tel.InferenceTimeMS != nil || tel.InferenceTimeMaxMS != nil {
		t.Errorf("empty window: count %d, time %v, max %v; want 0 and both absent",
			tel.InferenceCount, tel.InferenceTimeMS, tel.InferenceTimeMaxMS)
	}
	if len(tel.SegmentMS) != 3 || len(tel.SegmentCount) != 3 {
		t.Fatalf("segment_ms %v segment_count %v: want 3 entries even with no frame", tel.SegmentMS, tel.SegmentCount)
	}
	for i := range 3 {
		if tel.SegmentMS[i] != nil || tel.SegmentCount[i] != 0 {
			t.Errorf("segment %d: ms %v count %d, want null and 0", i, tel.SegmentMS[i], tel.SegmentCount[i])
		}
	}
	if err := tel.Validate(); err != nil {
		t.Errorf("the server would reject it: %v", err)
	}
}

func TestWindowSnapshot(t *testing.T) {
	w := newWindow(2)
	w.add([]float64{1, 3})  // 4 ms
	w.add([]float64{3, 13}) // 16 ms
	tel := w.snapshot()
	if tel.InferenceCount != 2 {
		t.Errorf("count = %d, want 2", tel.InferenceCount)
	}
	if tel.InferenceTimeMS == nil || *tel.InferenceTimeMS != 10 {
		t.Errorf("inference_time_ms = %v, want 10 (mean of 4 and 16)", tel.InferenceTimeMS)
	}
	if tel.InferenceTimeMaxMS == nil || *tel.InferenceTimeMaxMS != 16 {
		t.Errorf("inference_time_max_ms = %v, want 16", tel.InferenceTimeMaxMS)
	}
	if tel.SegmentMS[0] == nil || *tel.SegmentMS[0] != 2 || tel.SegmentMS[1] == nil || *tel.SegmentMS[1] != 8 {
		t.Errorf("segment_ms = [%v %v], want [2 8]", deref(tel.SegmentMS[0]), deref(tel.SegmentMS[1]))
	}
	if tel.SegmentCount[0] != 2 || tel.SegmentCount[1] != 2 {
		t.Errorf("segment_count = %v, want [2 2]", tel.SegmentCount)
	}
	if err := tel.Validate(); err != nil {
		t.Errorf("the server would reject it: %v", err)
	}

	// The snapshot resets the window, and what it returned must not change.
	w.add([]float64{5, 5})
	if tel.SegmentCount[0] != 2 || *tel.SegmentMS[0] != 2 {
		t.Errorf("a later frame changed the returned telemetry: %v %v", tel.SegmentCount, deref(tel.SegmentMS[0]))
	}
	next := w.snapshot()
	if next.InferenceCount != 1 || next.SegmentCount[0] != 1 || *next.SegmentMS[0] != 5 {
		t.Errorf("next window: count %d, segment_count %v, segment_ms[0] %v; want 1, [1 1], 5",
			next.InferenceCount, next.SegmentCount, deref(next.SegmentMS[0]))
	}
}

func TestWindowReset(t *testing.T) {
	w := newWindow(1)
	w.add([]float64{7})
	w.reset()
	if tel := w.snapshot(); tel.InferenceCount != 0 || tel.SegmentMS[0] != nil {
		t.Errorf("after reset: count %d, segment_ms %v", tel.InferenceCount, deref(tel.SegmentMS[0]))
	}
}

func deref(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

// Una finestra in SPLIT: il prefisso conta come inferenza, il completamento
// in locale solo nei segmenti; attese e answer_ms.
func TestWindowSplit(t *testing.T) {
	w := newWindow(3)
	if tel := w.snapshot(); tel.WaitMS != nil || tel.AnswerMS != nil {
		t.Errorf("empty window: wait_ms %v, answer_ms %v; want absent", deref(tel.WaitMS), deref(tel.AnswerMS))
	}

	w.add([]float64{2})               // prefisso 0..0
	w.addSegments(1, []float64{4, 6}) // completamento 1..2 di un frame rifiutato
	w.addWait(3)
	w.addWait(5)
	w.addAnswer(10)
	w.addAnswer(20)
	tel := w.snapshot()
	if tel.InferenceCount != 1 || *tel.InferenceTimeMS != 2 {
		t.Errorf("count %d, inference_time_ms %v; want 1, 2 (the prefix)", tel.InferenceCount, deref(tel.InferenceTimeMS))
	}
	if tel.SegmentCount[1] != 1 || *tel.SegmentMS[2] != 6 {
		t.Errorf("segment_count %v, segment_ms[2] %v: the local completion is missing", tel.SegmentCount, deref(tel.SegmentMS[2]))
	}
	if deref(tel.WaitMS) != 8.0 || deref(tel.AnswerMS) != 15.0 {
		t.Errorf("wait_ms %v, answer_ms %v; want 8 (sum), 15 (mean)", deref(tel.WaitMS), deref(tel.AnswerMS))
	}
	if err := tel.Validate(); err != nil {
		t.Errorf("the server would reject it: %v", err)
	}
	if next := w.snapshot(); next.WaitMS != nil || next.AnswerMS != nil {
		t.Error("the snapshot did not reset wait and answer")
	}
}
