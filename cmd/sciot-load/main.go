// sciot-load è il generatore di carico: N device finti che parlano il
// protocollo v1 (docs/PROTOCOL.md) senza TensorFlow, per misurare il server
// con molti device (docs/ROBUSTNESS.md). Ogni device calcola in LOCAL con i
// tempi di un device reale, presi da una registrazione del server.
//
//	go run ./cmd/sciot-load -server http://192.168.1.10:23456 -n 50 \
//	    -profile sciot-20261109-170905.jsonl -profile-device pi1 -cv 0.05 \
//	    -duration 120s -out load-50.jsonl
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/UBICO/SCIoT_go_server/internal/api"
)

// startEvent è la prima riga dell'uscita: il run si descrive da solo.
type startEvent struct {
	event
	Args          []string  `json:"args"`
	Commit        string    `json:"commit,omitempty"`
	Host          string    `json:"host"`
	Devices       int       `json:"devices"`
	ModelKey      string    `json:"model_key"`
	ModelHash     string    `json:"model_hash"`
	ProfileFile   string    `json:"profile_file"`
	ProfileDevice string    `json:"profile_device"`
	ProfileWins   int       `json:"profile_windows"`
	SegmentMS     []float64 `json:"segment_ms"`
	CV            float64   `json:"cv"`
	Speed         float64   `json:"speed"`                  // SegmentMS sono già divisi per Speed
	MaxInflight   int       `json:"max_inflight,omitempty"` // capability; assente = non dichiarata
	Seed          uint64    `json:"seed"`
	ChurnMS       float64   `json:"churn_ms,omitempty"` // vita media; assente = nessun ricambio
	ChurnOffMS    float64   `json:"churn_off_ms,omitempty"`
	ChurnNewIDs   bool      `json:"churn_new_ids,omitempty"`
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	host, _ := os.Hostname()
	shortHost, _, _ := strings.Cut(host, ".")
	server := flag.String("server", "", "server URL, e.g. http://192.168.1.10:23456 (required)")
	n := flag.Int("n", 10, "number of fake devices, 1-200")
	model := flag.String("model", "", "model_key; empty = the profile's model")
	profilePath := flag.String("profile", "", "server recording (JSON Lines) to take the device's segment times from (required)")
	profileDevice := flag.String("profile-device", "", "device_id in the recording whose LOCAL windows give the profile (required)")
	cv := flag.Float64("cv", 0, "coefficient of variation of each segment's time per frame (0 = always the mean)")
	duration := flag.Duration("duration", 0, "how long to run; 0 = until Ctrl+C")
	spread := flag.Duration("spread", 5*time.Second, "registrations spread evenly over this time")
	idPrefix := flag.String("id-prefix", shortHost, "device ids are <prefix>-load-NNN; different per machine")
	outPath := flag.String("out", "", "output file (JSON Lines); empty = stdout")
	speed := flag.Float64("speed", 1, "divide the profile's segment times by this: a device this many times faster, 0.01-100")
	maxInflight := flag.Int("max-inflight", 0, "declare the max_inflight capability (frames in flight the device can keep); 0 = do not declare it")
	seed := flag.Uint64("seed", 1, "seed of the segment times (with -cv) and of the lifetimes (with -churn)")
	churnLife := flag.Duration("churn", 0, "churn: mean lifetime of a device, then it leaves and its slot joins again; 0 = no churn")
	churnOff := flag.Duration("churn-off", time.Second, "churn: how long a slot stays empty before joining again")
	churnNewIDs := flag.Bool("churn-new-ids", false, "churn: a new device_id at every join (default: the same one)")
	flag.Parse()

	switch {
	case *server == "":
		return errors.New("-server is required")
	case *profilePath == "" || *profileDevice == "":
		return errors.New("-profile and -profile-device are required")
	case *n < 1 || *n > 200:
		return fmt.Errorf("-n %d: want 1-200", *n)
	case *cv < 0 || *cv > 3:
		return fmt.Errorf("-cv %g: want 0-3", *cv)
	case *speed < 0.01 || *speed > 100:
		return fmt.Errorf("-speed %g: want 0.01-100", *speed)
	case *maxInflight < 0:
		return fmt.Errorf("-max-inflight %d: want >= 0", *maxInflight)
	case *churnLife < 0 || *churnOff < 0:
		return errors.New("-churn and -churn-off must be >= 0")
	}
	ch := churn{life: *churnLife, off: *churnOff, newIDs: *churnNewIDs}
	base := strings.TrimSuffix(*server, "/")

	prof, err := loadProfile(*profilePath, *profileDevice)
	if err != nil {
		return fmt.Errorf("profile: %w", err)
	}
	if *model == "" {
		*model = prof.ModelKey
	}
	for i := range prof.SegmentMS {
		prof.SegmentMS[i] /= *speed
	}

	// Un solo client HTTP per tutti i device. MaxIdleConnsPerHost: il default
	// di Go tiene aperte solo 2 connessioni per host; con N device la maggior
	// parte degli heartbeat aprirebbe una connessione TCP nuova, e si
	// misurerebbe l'apertura della connessione invece del server.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 2 * *n
	transport.MaxIdleConnsPerHost = 2 * *n
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *duration)
		defer cancel()
	}

	entry, err := findModel(ctx, client, base, *model)
	if err != nil {
		return err
	}
	if len(prof.SegmentMS) != entry.NumLayers {
		return fmt.Errorf("profile has %d segments, model %s has %d", len(prof.SegmentMS), entry.ModelKey, entry.NumLayers)
	}

	w := os.Stdout
	if *outPath != "" {
		f, err := os.OpenFile(*outPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		w = f
	}
	o := newOut(w)
	start := &startEvent{
		Args: os.Args[1:], Commit: commit(), Host: host, Devices: *n,
		ModelKey: entry.ModelKey, ModelHash: entry.ModelHash,
		ProfileFile: *profilePath, ProfileDevice: *profileDevice, ProfileWins: prof.Windows,
		SegmentMS: prof.SegmentMS, CV: *cv, Speed: *speed, MaxInflight: *maxInflight, Seed: *seed,
	}
	if ch.life > 0 {
		start.ChurnMS, start.ChurnOffMS, start.ChurnNewIDs = durationMS(ch.life), durationMS(ch.off), ch.newIDs
	}
	o.write("start", "", start)
	log.Printf("%d devices, model %s, %.0f ms per LOCAL frame (profile: %s in %s, %d windows)",
		*n, entry.ModelKey, sum(prof.SegmentMS), *profileDevice, *profilePath, prof.Windows)

	sh := &shared{server: base, modelHash: entry.ModelHash, profile: prof, cv: *cv, maxInflight: *maxInflight, http: client, out: o}

	// Il buffer si svuota ogni secondo: un run interrotto perde al massimo
	// l'ultimo secondo, come la registrazione del server.
	flushDone := make(chan struct{})
	go func() {
		defer close(flushDone)
		for sleep(ctx, time.Second) {
			o.flush()
		}
	}()

	var wg sync.WaitGroup
	for i := range *n {
		// Register scaglionati: N register nello stesso istante misurerebbero
		// un picco che nessun impianto reale ha.
		if i > 0 && !sleep(ctx, *spread/time.Duration(*n)) {
			break
		}
		wg.Go(func() { slot(ctx, sh, ch, i, *idPrefix, *seed) })
	}
	<-ctx.Done()
	wg.Wait()
	<-flushDone
	return o.flush()
}

// findModel cerca modelKey tra i modelli del server (GET /api/v1/models).
func findModel(ctx context.Context, client *http.Client, base, modelKey string) (api.ModelEntry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/models", nil)
	if err != nil {
		return api.ModelEntry{}, err
	}
	res, err := client.Do(req)
	if err != nil {
		return api.ModelEntry{}, fmt.Errorf("models: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return api.ModelEntry{}, fmt.Errorf("models: status %d", res.StatusCode)
	}
	var models api.ModelsResponse
	if err := json.NewDecoder(res.Body).Decode(&models); err != nil {
		return api.ModelEntry{}, fmt.Errorf("models: %w", err)
	}
	var keys []string
	for _, m := range models.Models {
		if m.ModelKey == modelKey {
			return m, nil
		}
		keys = append(keys, m.ModelKey)
	}
	return api.ModelEntry{}, fmt.Errorf("model %q not served (server has %v)", modelKey, keys)
}

// commit è il commit da cui è stato compilato il binario (go build lo
// scrive nel binario; con go run c'è solo se l'albero è pulito).
func commit() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	var rev, dirty string
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			if s.Value == "true" {
				dirty = "+dirty"
			}
		}
	}
	if rev == "" {
		return ""
	}
	return rev + dirty
}

func sum(xs []float64) float64 {
	var s float64
	for _, x := range xs {
		s += x
	}
	return s
}
