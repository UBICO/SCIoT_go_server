# Robustness

How the server behaves with many devices, with faults during a run and over
runs of hours: what we measure, where each measure comes from, and how it is
presented. This page is the measurement plan; results are added per step as
they are measured.

Status: plan. Nothing measured yet.

## Order

1. Load generator: fake devices that speak the v1 protocol
   ([PROTOCOL.md](PROTOCOL.md)) without TensorFlow, N = 2…50 (the most
   devices expected on one edge server).
2. Decision on a queueing-network algorithm (MVA) and a per-device dynamic
   `max_inflight`, from the generator's data (see [MVA gate](#mva-gate)).
3. Faults during a run.
4. Long runs: churn (2 × 30 min) and steady (1–2 h).

Faults do not depend on the offloading algorithm (supervisor, device store
and stream are the same with any algorithm), so they do not wait for step 2.

## Test bench

- Server: the Mac M4 of the phase 4 campaigns, managed worker (2 slots × 2
  threads, and 1 × 2 to reach saturation).
- Server's link: Ethernet to the router; the fake devices reach it over
  Wi-Fi (one wireless hop, as an edge server next to the access point).
- Fake devices (`cmd/sciot-load`): MacBook M1 (8 GB) with Fedora Asahi, on
  Wi-Fi for the Wi-Fi runs and on Ethernet for the control, so that the two
  differ only in the link. Each fake device computes like a Raspberry Pi,
  in the same closed loop as the Python client (the next frame when the
  previous one leaves the window). Its compute is the Pi's; its network is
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
  the distance changes the link's speed, and a run must differ from the
  others only in N. A slower link is the Ethernet control's job, with
  bandwidths chosen by us; the server's `bandwidth_bps` in the heartbeats
  shows if the Wi-Fi changed between days. Control: Ethernet (USB-C adapter) with
  tc/netem, one link per group of devices (netns + veth), bandwidths as in
  R6a (40/20/10/5 Mbit/s, [RASPBERRY.md](RASPBERRY.md)), added latency
  20–50 ms; it separates what comes from the server from what comes from
  the link.
- Reference: Raspberry Pis with the real Python client ([CLIENT.md](CLIENT.md)).
  They check that the fake devices give the same server-side numbers at small
  N.
- A Linux server was not used in these campaigns.

### Fidelity

The fake devices model the Pi's compute, not its network: they send through
the M1's Wi-Fi radio, about 3 times faster than a Pi's. In the test run
(N = 2, Wi-Fi as above) a split −1 frame (1 228 800 bytes) took 28.5 ms to
reach the server (median `receive_ms`), against ~85 ms from pi1 and pi2 in
the phase 4 runs of 2026-11-09 (their `bandwidth_bps`, from valid samples
only: ~14.5 MB/s, ~115 Mbit/s). At split −1, where the device computes
nothing, a fake device ran ~21 frames/s, against 11.4 for a Pi at the same
window of 3 (phase 3.9, W1 in [COSTMODEL.md](COSTMODEL.md)). The Pi's camera
acquisition (~7 ms per frame, C1) is left out.

What this means for the results:

- **Server-side measures hold**, with a higher offered load per device than
  a Pi's: decision cost, heartbeats, queue, admission, predicted against
  measured wait, resources, leaks.
- **Network-side numbers are not those of a fleet of Pis.** With few devices
  each one sends about twice a Pi's frames; with many, all of them share the
  one fast radio of the M1, while N Pis would each hold the channel longer
  (slower radios) and saturate the Wi-Fi earlier.
- The Pi reference at N = 2 measures the difference. A per-device bandwidth
  cap in the generator was considered and left out: it would match a Pi with
  few devices, but not the airtime of many slow radios.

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
| RSS of server and worker | resident memory | TODO: from outside (`ps`), the standard library does not read it portably |
| Worker restarts | when and why the managed worker restarted | TODO: today only in the server log |
| External scripts | RSS of the Python worker (`ps`); admin SSE rate and delay | TODO (the SSE script of the dashboard phase is not in the repo yet) |

With fake devices the device-side fields of the recording (device inference
times, `segment_ms`) are inputs chosen by the generator, not measurements.
Only server-side and network quantities are measured; results must say so.

Every run keeps: git commit, `config.json`, machines, N, link profile (tc),
model, duration, clock offset (chrony, [RASPBERRY.md](RASPBERRY.md)).

## A. Number of devices

N = 2, 5, 10, 25, 50; Wi-Fi, and Ethernet with tc as the control.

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
N × `max_inflight` × frame size.

### MVA gate

The phase 4.2/4.3 campaigns chose the largest window in 1–7% of the
decisions (TODO: recompute from those recordings and cite the table), and in
phase 4.4 the p95 error with two devices came from the
shared Wi-Fi, not from the server queue ([COSTMODEL.md](COSTMODEL.md)). An
MVA algorithm models the server queue, so it is worth a study only if, with
the generator, the prediction error of the wait grows with N or `lag_ms`
becomes too large. Then it is studied offline (`sciot-replay algo`) before
any change to the server; otherwise the negative result is written here.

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
