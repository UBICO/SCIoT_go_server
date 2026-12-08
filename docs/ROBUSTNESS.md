# Robustness

How the server behaves with many devices, with faults during a run and over
runs of hours: what we measure, where each measure comes from, and how it is
presented. This page is the measurement plan; results are added per step as
they are measured.

Status: section A measured on Wi-Fi (2026-12-01, [results](#results-wi-fi));
MVA studied offline ([MVA gate](#mva-gate)) and measured live
([MVA live](#mva-live), 2026-12-05; with a 100 Mbit/s link 2026-12-08);
dynamic `max_inflight` checked on the bench
([Dynamic max_inflight](#dynamic-max_inflight), 2026-12-08); B and C to do.

## Order

1. Load generator: fake devices that speak the v1 protocol
   ([PROTOCOL.md](PROTOCOL.md)) without TensorFlow, N = 2…50 (the most
   devices expected on one edge server).
2. Decision on a queueing-network algorithm (MVA, see [MVA gate](#mva-gate))
   and a per-device dynamic `max_inflight`
   ([OFFLOAD.md](OFFLOAD.md#maximum-window)): implemented without a gate on
   the generator's data, because the test bench (a Pi, LAN/Wi-Fi) rarely
   needs a window above 3; on the bench the cap 3 never bound
   ([Dynamic max_inflight](#dynamic-max_inflight)).
3. Faults during a run.
4. Long runs: churn (2 × 30 min) and steady (1–2 h).

Faults do not depend on the offloading algorithm (supervisor, device store
and stream are the same with any algorithm), so they do not wait for step 2.

## Test bench

- Server: the Mac M4 of the phase 4 campaigns, on mains power with
  `caffeinate -dis` (on battery it went to idle sleep for 13 s in a run),
  managed worker (2 slots × 2 threads; it saturates from N = 10, so the
  planned 1 × 2 runs were left out).
- Server's link: Ethernet to the router; the fake devices reach it over
  Wi-Fi (one wireless hop, as an edge server next to the access point).
- Fake devices (`cmd/sciot-load`): MacBook M1 (8 GB) with Fedora Asahi, on
  Wi-Fi. Each fake device computes like a Raspberry Pi, in the same closed
  loop as the Python client (the next frame when the previous one leaves
  the window). Its compute is the Pi's; its network is
  not (see [Fidelity](#fidelity)).
  - Profile: the per-segment means of pi1's LOCAL windows in the server
    recording `sciot-20261109-170905.jsonl` (`yolo_small_320`, 78 windows,
    634 ms per frame; `sciot-20261109-171715.jsonl` gives 633.9 ms). Every
    fake device has this profile: a fleet of identical devices is a
    simplification (a real one mixes models and hardware).
  - Dispersion: each segment's time per frame is drawn from a lognormal with
    the profile's mean and CV 0.05 (`-cv 0.05`). The value is not measured
    (the recordings have per-window means, ~1.6 frames each, not per-frame
    times): it only breaks the synchronism of identical devices. With CV 0
    every frame lasts exactly the same, so the offsets between devices
    never change: two devices that send together at the start send together
    at every frame, and the queue waits depend on those starting offsets
    instead of on the load.
- Links: Wi-Fi is the main scenario (the devices will be on Wi-Fi). One
  radio carrying N devices is not N radios: there is no contention between
  stations, only one shared queue. The M1 stays in the same place for every
  Wi-Fi run (about 1.8 m from the access point, 5 GHz, channel 40, 80 MHz):
  the distance changes the link's speed. The same place does not give the
  same link, though: the Wi-Fi changes within a day (see
  [Fidelity](#fidelity)), so every run reports the median `bandwidth_bps`
  of its heartbeats. A controlled link (Ethernet with tc/netem, bandwidths
  chosen by us) was planned as a control and left out: the results that
  matter here are server-side.
- Reference: pi1 and pi2 with the real Python client ([CLIENT.md](CLIENT.md),
  static image), N = 2, 5 min, same server and configuration. They check
  that the fake devices give the same server-side numbers at small N.
- A Linux server was not used in these campaigns.

### Fidelity

The fake devices model the Pi's compute, not its network: they send through
the M1's Wi-Fi radio, whose speed is not controlled. Three runs at N = 2 on
2026-12-01, same server, configuration and places (split −1, 1 228 800 bytes
per frame; per device, the median `bandwidth_bps` of the heartbeats, the
median `receive_ms` of the frames and the results per second after the first
60 s):

| Run | Devices | Bandwidth | `receive_ms` | Results/s | Window |
|---|---|---|---|---|---|
| 15:02 | 2 fake | 190, 187 Mbit/s | 33, 35 ms | 20.9, 13.7 | 1–3 |
| 16:27 | pi1, pi2 | 95, 98 Mbit/s | 98, 97 ms | 6.5, 10.1 | 1, 2 |
| 16:36 | 2 fake | 48, 60 Mbit/s | 201, 190 ms | 4.4, 4.9 | 1–2 |

The server treats both kinds of device the same: `server_ms` 37–41 ms,
queue wait 0 at the median, decision `lag_ms` under 6 ms (p95), split −1
almost always (at 15:02 one fake device ran ~500 frames at split 4). What
changes is the M1's link: from twice the Pis' bandwidth to half of it in an
hour and a half, in the same place on 5 GHz. The Pi's camera
acquisition (~7 ms per frame, C1) is left out.

What this means for the results:

- **Server-side measures hold**: decision cost, heartbeats, queue,
  admission, predicted against measured wait, resources, leaks. From
  N = 10 the worker is the limit, not the link.
- **Network-side numbers (fps per device, `rtt`, `receive_ms`) depend on the
  link at that moment**, and are not those of a fleet of Pis: N fake
  devices share one radio, while N Pis would each hold the channel with a
  slower radio. Compare them only between runs with a similar bandwidth.
- The bandwidth column is comparable only at the same N: with many devices
  on one radio each device's estimate is roughly its share (valid samples
  only, see [RECORDING.md](RECORDING.md#network)).
- A per-device bandwidth cap in the generator was considered and left out:
  it would match a Pi with few devices, but not the airtime of many slow
  radios.

## Load generator

`cmd/sciot-load` runs N fake devices in one process. Each one registers,
sends heartbeats with the telemetry of its LOCAL frames, keeps the stream
open and answers probes, with the same rules as the Python client
([CLIENT.md](CLIENT.md)): register retried every 3 s, re-register after a
`409 session_expired` or a stream closed with 4001, LOCAL while the server
does not answer, stream reconnect after 1, 2, 4… up to 30 s.

In `SPLIT` (policy from the server, with the stream open) each frame runs the
prefix `0..k` for the profile's times and sends an activation of zeros of the
size in the `hello`, with `deadline_ms` = the profile's time of `k+1..last`
(the client uses its measured mean). It declares `wait_for_window` and
follows the window-full rule of [CLIENT.md](CLIENT.md#window-full), with no
acquisition time (no camera). A refused frame (`server_busy`, …), one in
flight when the stream closes, or one that finds the window full is finished
on the device for the time of `k+1..last`. The telemetry is the client's:
`inference_time_ms` is the prefix, `segment_ms` also has the local
completions, `wait_ms` the waits for a place, `answer_ms` the frames that
travelled alone. Differences from the client: with the stream down it
confirms `LOCAL` (the client confirms `SPLIT` and finishes every frame
locally), and the payload is zeros, so the result's detections mean nothing.

```bash
go run ./cmd/sciot-load -server http://192.168.1.10:23456 -n 50 \
    -profile sciot-20261109-170905.jsonl -profile-device pi1 -cv 0.05 \
    -duration 120s -out load-50.jsonl
```

| Flag | Meaning |
|---|---|
| `-server` | server URL (required) |
| `-n` | fake devices, 1–200 (default 10) |
| `-profile`, `-profile-device` | server recording and `device_id` whose LOCAL windows give the per-segment means (required) |
| `-model` | `model_key`; default the profile's model, which must be on the server (`GET /api/v1/models`) |
| `-cv` | coefficient of variation of each segment's time per frame (lognormal); 0 = always the mean |
| `-speed` | divide the profile's segment times by this, 0.01–100 (default 1): a device this many times faster. The rest of its cycle (the generator's own work) does not change |
| `-max-inflight` | declare the capability `max_inflight` with this value ([PROTOCOL.md](PROTOCOL.md#capabilities)); 0 = do not declare it (default) |
| `-duration` | how long to run; 0 = until Ctrl+C |
| `-spread` | registrations spread evenly over this time (default 5 s) |
| `-id-prefix` | device ids are `<prefix>-load-NNN` (default the short hostname): different per machine, or two generators replace each other's streams |
| `-out` | output file, never overwritten; default stdout |
| `-seed` | seed of the segment times and of the lifetimes |
| `-churn` | churn: mean lifetime of a device (uniform between 0.5 and 1.5 times it); then it leaves (no more heartbeats, stream closed abruptly, frames in flight lost, as a device switched off) and its slot joins again with a new device; 0 = no churn (default) |
| `-churn-off` | churn: how long a slot stays empty before joining again (default 1 s) |
| `-churn-new-ids` | churn: a new `device_id` at every join (`<prefix>-load-NNN-rK`); default the same one |

Output, one JSON object per line with `kind`, `ts`, `t_ms` (ms from start)
and `device`:

| `kind` | Fields |
|---|---|
| `start` | arguments, git commit, host, N, model, profile (file, device, windows, `segment_ms`), `cv`, `seed`; with churn `churn_ms`, `churn_off_ms`, `churn_new_ids` |
| `life` | only with churn: `event` (`join`, `leave`), `slot`, `life_ms` (the drawn lifetime, in `join`). A device still alive when the run ends has no `leave` |
| `register` | `ms`, `status` (absent = no response), `code`, `error`, `session_id` |
| `heartbeat` | `ms`, `status`, `code`, `error`, `applied_mode`, `applied_policy_version`, `server_mode`, `server_policy_version`, `inference_count` |
| `policy` | a newer policy accepted: `source` (register, heartbeat, stream), `mode`, `policy_version` |
| `stream` | `event` (open, closed, dial_failed, stopped), `close_code`, `error` |
| `probe` | `probe_id`, `bytes`, `ms` (time to write it on the stream), `error` |
| `frame` | a `SPLIT` frame done: `seq`, `split_point`, `policy_version`, `outcome` (`result`, the server's error code, `stream_closed`, `window_local`), `deadline_ms`, `prefix_ms`, `wait_ms` (wait for a place after the prefix), `alone`; for a result `rtt_ms`, `server_ms`, `receive_ms`, `queue_wait_ms`; for a local completion `local_ms`; `e2e_ms` from the start of the prefix to the result. `LOCAL` frames have no event: the heartbeats' `inference_count` counts them. Frames still in flight or being finished when the run ends have no event either: leave the last seconds out of the analysis |

## Sources

| Source | What | Status |
|---|---|---|
| Server recording (`sciot-record.v1`, [RECORDING.md](RECORDING.md)) | decisions and `lag_ms`, heartbeats, frame outcomes and timings, predicted vs measured wait, queue, lines written and dropped | exists |
| Generator, JSON Lines on the client side ([below](#load-generator)) | registers, heartbeats (response time, status), stream opened and closed (close code), probes, policies, `SPLIT` frames (outcome, end-to-end time seen by the device); later the time of each injected fault | exists (control plane, stream, `SPLIT` frames); injected faults later |
| Server runtime metrics | goroutines, heap, Go memory, open files, devices in the store, every 10 s | exists: `runtime` event in the recording ([RECORDING.md](RECORDING.md)); pprof only if a leak needs a cause |
| RSS of server and worker | resident memory | exists: from outside (`ps` loop, [A](#analysis)), the standard library does not read it portably |
| Worker restarts | when and why the managed worker restarted | TODO: today only in the server log |
| External scripts | RSS of the Python worker (`ps`); admin SSE rate and delay | TODO (the SSE script of the dashboard phase is not in the repo yet) |

With fake devices the device-side fields of the recording (device inference
times, `segment_ms`) are inputs chosen by the generator, not measurements.
Only server-side and network quantities are measured; results must say so.

Every run keeps: git commit, `config.json`, machines, N, Wi-Fi band,
channel and distance, model, duration, clock offset (chrony,
[RASPBERRY.md](RASPBERRY.md)).

## A. Number of devices

N = 2, 5, 10, 25, 50 on Wi-Fi, 5 min each, a fresh server per run.

| Question | Measure | Source |
|---|---|---|
| Cost of a decision | `lag_ms` p50/p95/max against N (`clients` in the decision) | `decision` |
| Heartbeats keep up | arrival regularity (`since_last_seen_ms`) | `heartbeat` |
| | response time and errors on the device side | generator |
| Data plane keeps up | frame outcomes (result, server_busy, deadline_exceeded, worker_unavailable), `queue_wait_ms`, `server_ms`, fps per device and in total, worker utilization | `frame`, `heartbeat.queue` |
| Predictions stay right | `admission.predicted_wait_ms` against `timing.queue_wait_ms` | `frame` |
| Server resources | goroutines, heap, Go memory, open files; RSS | `runtime`; `ps` |
| Dashboard keeps up | SSE events/s, bytes/s, delay from heartbeat to event | SSE script |
| Recording is complete | lines written and dropped | `end` |

Memory bound to check: frames waiting in the queue hold their tensor, up to
N × `max_inflight` × frame size (the device's maximum, at most
`stream.max_inflight`; admission keeps the queue shorter,
[OFFLOAD.md](OFFLOAD.md#maximum-window)).

### Analysis

During a run, on the server's machine, the RSS of server and worker every
minute:

```bash
while sleep 60; do date -u +%FT%TZ; ps -o pid=,rss=,command= -p "$(pgrep -d, -f 'sciot-server|sciot-worker')"; done >> rss-wifi-n10.log
```

Stop the server some 20 s after the generator ends: the next `runtime`
event shows whether goroutines and open files are back to their level
before the run. Then one row per run:

```bash
go run ./cmd/sciot-replay load [-skip 30s] [-tail 5s] \
    load-wifi-n10.jsonl,sciot-<run>.jsonl,rss-wifi-n10.log ...
```

`-skip` leaves out the start (devices begin in LOCAL), `-tail` the end
(frames still running write no event); the RSS log is optional. Generator
and server are matched on wall-clock `ts`, so their clocks must be in sync.

| Column | Meaning | Source |
|---|---|---|
| `N`, `win_s` | devices; length of the measured window | generator |
| `bw_Mbit` | median `bandwidth_bps` of the heartbeats, all devices, in Mbit/s (see [Fidelity](#fidelity)) | `heartbeat` |
| `res/s` | results per second, all devices | generator |
| `fps/dev` | frames done per second per device, `SPLIT` (frame events) and `LOCAL` (`inference_count` of the heartbeats in `LOCAL`) | generator |
| `split_dev`, `fps/split` | devices in `SPLIT` on average (share of the heartbeats with `applied_mode` `SPLIT`, times N); `SPLIT` frames per second per device in `SPLIT` | generator |
| `result`, `busy`, `expird`, `local` | frames by outcome (`server_busy`, `deadline_exceeded`, `window_local`); other outcomes on a separate line | generator |
| `rtt_p50/p95`, `e2e_p95`, `qwait_p50/95` | ms, results only | generator |
| `hb_p95`, `hb_err` | heartbeat response time; heartbeats without a 200 | generator |
| `lag_p95/max` | decision `lag_ms` | `decision` |
| `gor_max`, `fds_max` | goroutines and open files, whole run | `runtime` |
| `final_gor/fds`, `@end_s` | the last `runtime` sample, and its time minus the generator's end: < 0 means the return to idle was not checked | `runtime` |
| `rss_srv/wrk` | peak RSS, MB | `ps` log |

### Results (Wi-Fi)

2026-12-01. Server built from `221a5da`; `config.json`: worker 2 × 2,
`latency`, `max_inflight` 3, `default_deadline_ms` 1000, heartbeat 1 s,
probes every 5 s, `yolo_small_320` only. Generator:
pi1 profile, `-cv 0.05`, 5 min, a fresh server per run.
`sciot-replay load -skip 30s -tail 5s`: a window of 265 s per run.

| N | `bw_Mbit` | res/s | in `SPLIT` | fps per device: `SPLIT` / all | busy + expired | `window_local` | rtt p50/p95 ms | queue wait p50/p95 ms | heartbeat p95 ms (errors) | `lag_ms` p95/max | goroutines, fds max | after the run | RSS server/worker MB |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 2 | 187 | 33.9 | 2.0 | 17.0 / 17.0 | 0 + 2 | 29 | 87/193 | 0/5 | 43 (2) | 6/15 | 50, 16 | 39, 11 | 40/582 |
| 5 | 85 | 42.5 | 5.0 | 8.5 / 8.5 | 0 + 0 | 3 | 203/464 | 22/114 | 87 (0) | 48/70 | 65, 21 | 39, 11 | 67/650 |
| 10 | 54 | 45.4 | 9.9 | 4.6 / 4.6 | 0 + 0 | 98 | 359/804 | 169/436 | 100 (0) | 89/139 | 98, 29 | 39, 11 | 169/645 |
| 25 | 18 | 45.8 | 9.0 | 5.1 / 2.9 | 0 + 0 | 79 | 512/1044 | 295/463 | 87 (0) | 198/301 | 154, 51 | not checked | 181/666 |
| 50 | 14 | 45.3 | 8.9 | 5.1 / 2.2 | 0 + 3 | 110 | 475/956 | 239/457 | 90 (0) | 430/696 | 252, 99 | 39, 11 | 171/562 |

`after the run`: the first `runtime` sample after the generator's end:
39 goroutines and 11 open files after every checked run, whatever N (before
the run, with no device: 20–22 and 8–12). Notes on the
runs:

- N = 2: the Mac was on battery and went to idle sleep for 13 s
  (14:07:31–44 UTC): the two heartbeat errors (10 s client timeout) and the
  two `deadline_exceeded` come from it; the server recovered on its own.
  Its RSS log also has the test run's lines: the peak is over this run's
  samples only.
- N = 25: the last `runtime` sample is 5 s before the generator's end (the
  server was stopped before the next one), so the return to idle is not
  checked there; N = 50 checks it.
- A repeat at N = 25 (recording `sciot-20261201-153511`) lost its generator
  file and is left out.

What the runs show:

- **No failures up to N = 50**: every register and heartbeat answered
  (except the sleep), no line dropped from the recording, at most 3 frames
  refused or expired out of 9 000–12 000 per run. After the run goroutines
  and open files go back to the same level: no leak in 5 min runs.
- **The worker is the limit, not the server**: from N = 10 the results stay
  at ~45/s with 2 slots, whatever N.
- **With the worker saturated, `latency` admits a subset**: from N = 25 it
  keeps ~9 devices on the server (split −1, window 3, ~5 frames/s each)
  and sends the others to `LOCAL` (16 of 25, 41 of 50; 1.6 frames/s, the
  Pi's 634 ms per frame). Each decision is per device but sees the others'
  load, so the fleet splits between the server and `LOCAL`; the total
  grows with N (~71 frames/s at N = 25, ~110 at N = 50).
- **Overload becomes waiting, not errors**: the devices on the server wait
  for a place with the window-full rule, so the queue wait grows (p50 0 →
  ~240–300 ms, p95 capped at ~460 ms) while refusals stay near zero.
- **The decision lag is the first server-side limit**: `lag_ms` p95 6 → 48
  → 89 → 198 → 430 ms, faster than N; at N = 50 the maximum (696 ms) is
  70% of the heartbeat interval. With `offload.model: mva` it is under
  1 ms ([MVA live](#mva-live)).
- **The admission's predicted wait is right at every N**:
  `admission.predicted_wait_ms` against the measured `queue_wait_ms`,
  |error| p50 ≤ 2.2 ms and p95 ≤ 23 ms, mean bias under 2 ms.
- **Memory**: the server's RSS grows from ~40 MB (N = 2) to ~170–180 MB
  (N ≥ 10) and stays there; the worker stays at 560–670 MB.

The open-queue formulas of `sciot-replay queue` (M/M/c, G/G/c) do not fit
these runs: the devices' windows make it a closed loop, so the measured
wait stays bounded where they predict an unstable queue. Not measured yet:
the algorithm's prediction for the applied pair (`sciot-replay check`),
heartbeat regularity on the server (`since_last_seen_ms`), the dashboard's
SSE (TODO).

### MVA gate

The phase 4.2/4.3 campaigns chose the largest window in 1–7% of the
decisions (TODO: recompute from those recordings and cite the table), and in
phase 4.4 the p95 error with two devices came from the
shared Wi-Fi, not from the server queue ([COSTMODEL.md](COSTMODEL.md)). An
MVA algorithm models the server queue, so it is worth a study only if, with
the generator, the prediction error of the wait grows with N or `lag_ms`
becomes too large. Then it is studied offline (`sciot-replay algo`) before
any change to the server; otherwise the negative result is written here.

`lag_ms` did grow too large (see [Results](#results-wi-fi)), so MVA was
studied offline on the section A recordings (2026-12-02). MVA replaces only
the cost model under `latency`, not the algorithm. With the upload treated as
near-constant (the frame in transmission costs half its upload time), the
`latency` rules with the `mean` objective make the same decision with MVA as
with the simulation in 93–99% of the decisions, N = 2–50; against the
measures MVA errs like the simulation (~10%) from N = 10, more at N = 5
([COSTMODEL.md](COSTMODEL.md#frames-the-device-sends-mva)). A decision
costs microseconds instead of milliseconds
([OFFLOAD.md](OFFLOAD.md#cost)). Measured live in [MVA live](#mva-live).

### MVA live

2026-12-05. Server built from `ccb0080`, the configuration of
[Results](#results-wi-fi) with `offload.model: mva` and `objective: mean`;
same generator and analysis. MVA needs the `mean` objective while section A
used `p95`, so two control runs use the simulation with `objective: mean`,
each a few minutes from the MVA run at the same N (N = 10 and 50; N = 2, 5
and 25 have no control). These recordings do not say which model a run
used (the `start` event has `offload` only since, see
[RECORDING.md](RECORDING.md#start--always-the-first-line)): runs are told
apart by their file names.

| Model | N | `bw_Mbit` | res/s | in `SPLIT` | fps per device: `SPLIT` / all | busy + expired | `window_local` | rtt p50/p95 ms | queue wait p50/p95 ms | heartbeat p95 ms (errors) | `lag_ms` p95/max | goroutines, fds max | after the run | RSS server/worker MB |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| mva | 2 | 419 | 51.1 | 2.0 | 25.6 / 25.6 | 0 + 0 | 2 | 76/86 | 8/17 | 20 (0) | 0.03/0.9 | 50, 15 | 39, 11 | 39/703 |
| mva | 5 | 362 | 52.2 | 5.0 | 10.4 / 10.4 | 0 + 0 | 0 | 291/308 | 208/234 | 22 (0) | 0.06/0.33 | 73, 21 | 39, 11 | 98/669 |
| mva | 10 | 331 | 52.0 | 10.0 | 5.21 / 5.21 | 0 + 19 | 17 | 570/590 | 499/514 | 18 (0) | 0.07/0.19 | 104, 26 | 39, 11 | 171/600 |
| sim | 10 | 335 | 51.5 | 10.0 | 5.19 / 5.19 | 0 + 96 | 20 | 571/599 | 502/527 | 18 (0) | 63/105 | 104, 26 | 39, 11 | 184/692 |
| mva | 25 | 88 | 52.0 | 11.1 | 4.74 / 2.98 | 79 + 40 | 40 | 621/653 | 551/576 | 18 (0) | 0.10/0.83 | 160, 51 | 39, 11 | 195/551 |
| sim | 50 | 83 | 51.9 | 10.0 | 5.20 / 2.30 | 0 + 15 | 19 | 572/587 | 501/516 | 19 (0) | 213/299 | 236, 78 | 39, 11 | 184/694 |
| mva | 50 | 84 | 52.0 | 11.3 | 4.70 / 2.28 | 137 + 48 | 80 | 641/662 | 555/579 | 18 (0) | 0.10/0.40 | 245, 85 | 39, 11 | 201/697 |

The Wi-Fi was much faster than on 2026-12-01 (330–420 Mbit/s at N ≤ 10,
against 54–187): the worker was the limit at every N, N = 2 included
(~52 results/s), and the link mattered little.

- **The decision lag is gone**: `lag_ms` p95 63 → 0.07 ms at N = 10,
  213 → 0.10 ms at N = 50 (430 ms in section A, simulation with `p95`).
- **Same fleet, one device more**: both models keep ~10 devices at split −1,
  window 3, and send the others to `LOCAL`. From N = 25 MVA admits an
  eleventh: the queue wait grows by ~55 ms, its p95 (~580 ms) comes close to
  the deadline (634 ms), and admission refuses 1% of the frames
  (`server_busy`), which MVA does not predict. Total results and fps per
  device do not change. The eleventh place moves between devices: at N = 50,
  20 policy changes against 14, and 236 decisions kept by hysteresis.
- **Resources do not change** with the model.

Predicted against measured for the applied pair (median of the predictions
of the devices in `SPLIT` after the first 30 s; the prediction is a mean,
the rtt a median):

| N | fps predicted / measured | latency predicted / rtt p50 ms | queue wait predicted / measured ms |
|---|---|---|---|
| 2 | 20.1 / 25.6 | 96 / 76 | 25 / 8 |
| 5 | 10.4 / 10.4 | 286 / 291 | 214 / 208 |
| 10 | 5.21 / 5.21 | 572 / 570 | 495 / 499 |
| 25 | 4.76 / 4.74 | 627 / 621 | 552 / 551 |
| 50 | 4.73 / 4.70 | 630 / 641 | 556 / 555 |

From N = 5 MVA is within 3%. At N = 2 it overestimates the queue wait by
~17 ms, as offline (+19 ms; with few frames in circulation Seidmann's
approximation of the c slots is pessimistic), and underestimates the fps by
22%. The N = 5 error of the offline study (+29%) came with an 85 Mbit/s
link; with this fast link the link model was barely exercised: the run with
a slow link is below.

#### 100 Mbit/s link

2026-12-08. Same server (built from `3ee6f0e`, whose `start` event records
the model), configurations and generator, with the M1's Wi-Fi uplink capped
at 100 Mbit/s by `tc` (`tbf rate 100mbit burst 256kb latency 50ms` on the
M1's interface; same place, 5 GHz). The cap is on everything the M1 sends,
so the fake devices share it as they share the radio. N = 2, 5, 10, each a
pair simulation (`objective: mean`) / MVA 6–10 min apart. The link is now
the limit: queue wait p95 ≤ 20 ms, 10–13 results/s instead of 52.

| Model | N | `bw_Mbit` | res/s | in `SPLIT` | fps per device: `SPLIT` / all | busy + expired | `window_local` | rtt p50/p95 ms | queue wait p50/p95 ms | heartbeat p95 ms (errors) | `lag_ms` p95/max | policy changes | RSS server/worker MB |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| sim | 2 | 66 | 9.6 | 2.0 | 4.82 / 4.82 | 0 + 0 | 0 | 206/225 | 0/0 | 40 (0) | 0.05/0.32 | 3 | 34/669 |
| mva | 2 | 65 | 9.6 | 2.0 | 4.81 / 4.81 | 0 + 0 | 0 | 206/226 | 0/0 | 41 (0) | 0.06/0.26 | 3 | not logged |
| sim | 5 | 24 | 12.2 | 5.0 | 2.48 / 2.48 | 0 + 0 | 39 | 391/568 | 0/18 | 62 (0) | 17/37 | 9 | 43/658 |
| mva | 5 | 27 | 11.1 | 4.0 | 2.77 / 2.53 | 0 + 0 | 0 | 441/531 | 0/20 | 62 (0) | 0.16/1.0 | 8 | 38/662 |
| sim | 10 | 15 | 13.0 | 5.0 | 2.63 / 2.10 | 0 + 0 | 67 | 347/574 | 0/15 | 63 (0) | 16/42 | 18 | 43/594 |
| mva | 10 | 12 | 10.3 | 3.3 | 3.13 / 2.08 | 0 + 0 | 10 | 370/540 | 0/10 | 54 (0) | 0.21/1.36 | 28 | 40/635 |

Predicted against measured per device and policy (stretches of at least
40 s with the same policy, the first 5 s after a change left out; fps from
the generator's frames, upload against the server's `receive_ms`):

| Model | N | Split / window | fps predicted / measured | upload predicted / measured ms | latency predicted / rtt p50 ms |
|---|---|---|---|---|---|
| sim | 2 | −1 / 1 | 4.72 / 4.82 | 153 / 147 | 214 / 206 |
| mva | 2 | −1 / 1 | 4.57 / 4.81 | 153 / 150 | 216 / 206 |
| sim | 5 | −1 / 1 | 2.16 / 2.14 | 382 / 383 | 465 / 468 |
| sim | 5 | 4 / 1 | 2.78 / 2.75 | 289 / 272 | |
| mva | 5 | −1 / 1 | 2.22 / 2.26 | 367 / 359 | 447 / 439 |
| mva | 5 | 4 / 2 | 3.81 / 4.32 | 240 / 237 | |
| sim | 10 | 4 / 1 | 2.73 / 2.77 | 296 / 251 | |
| mva | 10 | −1 / 1 | 2.77 / 2.68 | 278 / 299 | 360 / 372 |
| mva | 10 | 4 / 2 | 3.66 / 4.45 | 252 / 226 | |

At split 4 the predicted latency includes the prefix on the device and the
rtt does not, so only split −1 compares latencies.

- **MVA is as accurate as the simulation with a slow link**: at split −1
  within ±5% on fps and latency, the upload within ~8%. The N = 5 error of
  the offline study (+29%) does not come back live; its link was not
  controlled, and why it erred is not known.
- **MVA is pessimistic with few frames in circulation**: at split 4,
  window 2 it underestimates the fps by 12–18% (one stretch per run,
  85–258 s), like the queue wait at N = 2 on the fast link.
- **The two models choose differently**: the simulation moves most devices
  to split 4, window 1 (less data to send), MVA keeps split −1, window 1
  and more devices in `LOCAL` (N = 10: 3.3 in `SPLIT` against 5). The fps
  per device over all devices is the same (2.48/2.53, 2.10/2.08); the
  server does 9–21% less work with MVA and fewer frames are finished on the
  device with the window full. MVA changes policy more often at N = 10 (28
  against 18).
- **The decision lag** is 16–17 ms (p95) with the simulation from N = 5,
  0.2 ms with MVA.

### Dynamic max_inflight

2026-12-08. Does the fixed cap `stream.max_inflight` 3 stop windows the
estimate ([OFFLOAD.md](OFFLOAD.md#maximum-window)) would open, and does the
dynamic maximum (default 8) cost anything where windows stay at 1–2? Same
bench, N = 5, 5 min, `latency` (simulation, `p95`), pi1 profile, `-cv 0.05`;
each pair cap 3 / dynamic back to back, a fresh server per run. Round trip
raised with `netem delay` on the M1's interface (no bandwidth cap); a faster
device with the generator's `-speed 4`.

| Run | `bw_Mbit` | res/s | in `SPLIT` | e2e p95 ms | windows chosen (`SPLIT` decisions) | `window_bound` |
|---|---|---|---|---|---|---|
| base, cap 3 | 27 | 8.7 | 3.0 | 905 | 1: 512, 2: 262 | `estimate` 262 |
| base, dynamic | 8 | 8.5 | 2.1 | 782 | 1: 224, 2: 300 | `estimate` 300 |
| +20 ms, cap 3 | 38 | 10.4 | 3.0 | 1154 | 1: 82, 2: 501, 3: 80 | `estimate` 266, `server` 80 (ties, see below) |
| +20 ms, dynamic | 31 | 12.2 | 3.4 | 1121 | 1: 191, 2: 473, 3: 71 | `estimate` 287 |
| +50 ms, cap 3 / dynamic / capability 2 | 13–14 | 0 | 0 | — | all `LOCAL` | — |
| `-speed 4`, cap 3 | 47 | 2.3 | 0.2 | 271 | 2: 48 | `estimate` 48 |
| `-speed 4`, dynamic | 60 | 0 | 0 | — | all `LOCAL` | — |

No run had busy, expired or deadline errors. The capability run (+50 ms,
`-speed 4`, `-max-inflight 2`) carried `device_max_inflight` 2 in every
heartbeat, but its devices stayed in `LOCAL`.

- **The cap 3 never bound.** With +20 ms, the dynamic run had a candidate
  window above 3 on the chosen split point in 1 decision out of 735. The
  cap 3 run, replayed (`sciot-replay algo`) with the heartbeats' maximum set
  to 8, chooses the same windows, and its estimate never goes above 3: the
  80 `server` decisions were ties (estimate = cap = 3). `window_bound` now
  reports a tie as `estimate`. The six runs of the
  [100 Mbit/s link](#100-mbits-link) campaign (simulation and MVA, N = 2,
  5, 10), replayed with the maximum set to 8, make the same decisions in
  100% of the cases: the comparison of the two models stands.
- **No regression where windows stay at 1–2**, but the pairs are weakly
  comparable: the base pair's bandwidth was 27 against 8 Mbit/s, and with
  +20 ms the two runs chose different split points (dynamic: more split 5).
- **More round trip and a faster device do not open windows here.** With
  +50 ms the measured bandwidth fell to 13–14 Mbit/s (against 31–38 with
  +20 ms; probably TCP over the longer round trip, not checked), so
  offloading lost to `LOCAL`. With `-speed 4` the device computes in about
  165 ms and `LOCAL` wins. The windows the estimate allows grow with
  (U + S + return) / cycle, and on this bench whatever lengthens the
  numerator also makes offloading lose on latency.

## B. Faults

For each fault, t0 = injection time. Measures: time until the server notices,
time until the run is back to steady state, frames by outcome in that
window, re-registers and fallbacks to LOCAL on the device side, resources
back to the level before t0. Presented as a timeline per fault (fps and
outcomes around t0) and a summary table.

| Fault | Today (from the code and the tests) | To check |
|---|---|---|
| Worker killed during a run | the supervisor restarts a worker that exits (unit test) | frames in flight: error or deadline; time without worker; profile redone |
| Server restarted with devices connected | sessions are in memory: heartbeats get `409 session_expired`, the Python client re-registers (unit test); pins are lost | the stream reopens; time spent in LOCAL |
| Wi-Fi drop with frames in flight | not tested | when the server notices and frees the slots; what the device does when the link is back |
| Device that disappears in SPLIT | the device store never removes a device; the fleet ignores it after `Expire` | memory with devices that come and go; frames in flight |
| Stuck worker (alive, not answering) | only an external worker is health-checked; a managed one is restarted only when it exits | frames expire at the deadline; the worker is never restarted |
| Disk full while recording | the recorder logs the first write error and goes on (no test) | the server stays healthy; how many events are lost |

## C. Long runs

Almost every leak grows with events (a register, a stream, a frame), not
with time: a goroutine not closed grows at every reconnection, the device
store at every new `device_id`. Events are therefore accelerated instead of
waiting for hours. What does depend on time is short (the estimates'
windows and timers, at most 60 s) or linear (the recording's size, computed
from a short run's bytes per second).

- **Churn runs, 2 × 30 min**, N = 50, `-churn 5s` (with the 1 s pause a
  slot joins every ~6 s: ~8 joins/s, ~15 000 per run, against a few a day
  for a real Pi). Two runs, so that each result reads on its own:
  - same `device_id` (default): every join replaces the session and the
    stream of the previous one; after the run the runtime metrics must be
    back to their level before it;
  - new ids (`-churn-new-ids`): the store grows by one device per join,
    because the server never removes a device (see [B](#b-faults)); the run
    measures the memory per device and how `lag_ms` grows with the store.
- **Steady run, 1–2 h**, N = 50 with the pi1 profile and CV 0.05 (frames in
  SPLIT need the generator's data plane): runtime metrics, worker RSS,
  `lag_ms` and heartbeat regularity stable, recording growing linearly.
- Longer (overnight) only if a slope is not clearly zero, or as a final
  check if the server must run for days unattended.

Every 10 s (the `runtime` event): goroutines, heap, Go memory, open files,
devices in the store; every minute from outside: RSS of server and worker,
size of the recording (one file, no rotation). A leak shows as a slope per
event (churn) or per hour (steady); summary table start against end.
