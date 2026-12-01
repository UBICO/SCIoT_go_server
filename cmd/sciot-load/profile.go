package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"

	"github.com/UBICO/SCIoT_go_server/internal/api"
)

// profile è come calcola un device reale: il tempo medio di ogni segmento del
// modello, preso da una registrazione del server.
type profile struct {
	ModelKey  string    // il modello del device nella registrazione
	SegmentMS []float64 // media per segmento, 0..last
	Windows   int       // finestre di heartbeat usate per la media
}

var errNoLocalWindows = errors.New("no LOCAL heartbeat with every segment measured")

// loadProfile legge la registrazione del server in path (JSON Lines,
// docs/RECORDING.md) e calcola il profilo di deviceID.
//
// Una finestra conta solo se è un heartbeat di deviceID in LOCAL con OGNI
// segment_count > 0: in LOCAL un frame esegue tutti i segmenti, una finestra
// senza frame non è una misura. SegmentMS[i] è la media delle medie per
// finestra (con ~1,6 frame per finestra è quasi la media per frame, ed è ciò
// che il server stesso vede). Una riga che non è JSON valido è un errore con
// il numero di riga: la registrazione è scritta dal server, una riga rotta va
// vista (si usa un file chiuso, quindi niente ultima riga incompleta).
func loadProfile(path, deviceID string) (profile, error) {
	f, err := os.Open(path)
	if err != nil {
		return profile{}, err
	}
	defer f.Close()

	var p profile
	sc := bufio.NewScanner(f)
	// Le righe della registrazione possono superare i 64 KiB di default.
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	for n := 1; sc.Scan(); n++ {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var l struct {
			Kind     string `json:"kind"`
			DeviceID string `json:"device_id"`
			ModelKey string `json:"model_key"`
			Applied  struct {
				Mode api.ExecutionMode `json:"mode"`
			} `json:"applied"`
			Telemetry struct {
				SegmentMS    []*float64 `json:"segment_ms"`
				SegmentCount []int      `json:"segment_count"`
			} `json:"telemetry"`
		}
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			return profile{}, fmt.Errorf("%s: line %d: %w", path, n, err)
		}
		if l.DeviceID != deviceID {
			continue
		}
		switch l.Kind {
		case "session":
			p.ModelKey = l.ModelKey // l'ultima vince
		case "heartbeat":
			ms, cnt := l.Telemetry.SegmentMS, l.Telemetry.SegmentCount
			if l.Applied.Mode != api.ModeLocal || len(ms) == 0 || len(ms) != len(cnt) {
				continue
			}
			if p.Windows > 0 && len(ms) != len(p.SegmentMS) {
				return profile{}, fmt.Errorf("%s: line %d: %d segments, earlier windows have %d (two models in one file?)",
					path, n, len(ms), len(p.SegmentMS))
			}
			if !fullWindow(ms, cnt) {
				continue
			}
			if p.Windows == 0 {
				p.SegmentMS = make([]float64, len(ms))
			}
			for i, v := range ms {
				p.SegmentMS[i] += *v // per ora la somma, sotto la media
			}
			p.Windows++
		}
	}
	if err := sc.Err(); err != nil {
		return profile{}, fmt.Errorf("%s: %w", path, err)
	}
	if p.Windows == 0 {
		return profile{}, fmt.Errorf("%s: %w", deviceID, errNoLocalWindows)
	}
	for i := range p.SegmentMS {
		p.SegmentMS[i] /= float64(p.Windows)
	}
	return p, nil
}

// fullWindow dice se ogni segmento della finestra ha girato e ha un tempo.
func fullWindow(ms []*float64, cnt []int) bool {
	for i := range ms {
		if ms[i] == nil || cnt[i] <= 0 {
			return false
		}
	}
	return true
}

// sampler estrae il tempo di un segmento per un frame.
//
// Con cv = 0 è la media, sempre: il caso deterministico. Con cv > 0 una
// lognormale con quella media e quel coefficiente di variazione (std/media):
// sempre positiva e con la coda a destra, come i tempi di calcolo reali. Per
// una lognormale di parametri mu e sigma la media è exp(mu + sigma²/2) e
// CV² = exp(sigma²) − 1, da cui sigma² = ln(1 + CV²) e mu = ln(media) − sigma²/2.
type sampler struct {
	rng   *rand.Rand
	sigma float64
}

func newSampler(cv float64, seed uint64) *sampler {
	return &sampler{
		// PCG con seme fisso: lo stesso -seed dà gli stessi tempi.
		rng:   rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
		sigma: math.Sqrt(math.Log1p(cv * cv)),
	}
}

func (s *sampler) sample(meanMS float64) float64 {
	if s.sigma == 0 || meanMS <= 0 {
		return meanMS
	}
	mu := math.Log(meanMS) - s.sigma*s.sigma/2
	return math.Exp(mu + s.sigma*s.rng.NormFloat64())
}
