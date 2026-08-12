# Latency Observer Producer

**Type:** `latency-observer-producer`

A black-box observer that produces latency data for a black-box latency scorer.
It tracks requests and responses and publishes a small latency snapshot of TTFT percentiles that the
scorer components use.
It does not depend on polling data from the endpoints.

## Motivation

Expected latency is an important factor in picking the endpoint for serving a request. To support
weighting latency in the decision, the
[latency-observation scorer](../../../scheduling/scorer/latencyobservation/README.md) provides a
relative score to every endpoint based on a TTFT latency prediction under its *current* load.
The scorer uses a TTFT latency curve that takes into account how many requests are already in flight
when a new one arrives, interpolating linearly between measured load points.
The producer's job is to find the anchor points based on the observed request traffic. It computes
three anchor points — low-load, medium-load and typical-load latency data points — for the scorer to
interpolate between when predicting the current request's TTFT.

The black-box approach supports cases where scraping metrics from the endpoints is not feasible.

## Architecture

The data producer adopts an observer pattern, passively collecting metrics about the request/response
traffic. It captures latency in a sliding window and computes window-based percentiles for the
scorer.
It builds on the request-control hooks and publishes statistics as a datalayer attribute:

| hook | what it does |
|---|---|
| `Produce` | Update inflight load at the time of current request |
| `PreRequest` | Record the endpoint decision to enable capturing endpoint statistics |
| `ResponseBody`, first chunk | Capture TTFT and append it to that endpoint's observation window |
| background ticker | Every `intervalDuration`, recompute the percentiles and publish |

The latency producer reads the in-flight request count from the `inflight-load-producer`'s counters.
The count is read in `Produce` rather than `PreRequest` so it reflects the load captured during the
decision (i.e., when the scorer runs).

The latency snapshot is exposed through a `DynamicAttribute` attached once per endpoint, so each
flush swaps a pointer rather than writing the attribute map.

## Streaming responses only

A time-to-first-token exists only when the response arrives in chunks. If the whole body comes back
at once its latency is end-to-end — prefill plus every decode step — which sits far above the real
TTFT, so it is discarded rather than recorded.

A deployment whose responses are not streamed therefore produces no observations, every endpoint
stays cold, and the scorer scores them all equally. That is correct, but it means the plugin
contributes nothing there.

## Percentile computation

The producer collects request latencies for each endpoint. It uses a **sliding window** to keep the
recent request TTFT latencies and the in-flight load associated with each of them.

The producer computes load metrics by scanning the sliding window and filtering requests by age
(configured by `maxObservationAge`) and by count (configured by `maxRequests`).
Together, both keep the metrics reflecting current behaviour rather than stale measurements.
The computed load metrics are a **medium-load** latency (by default the P25 TTFT percentile) and a
**typical-load** latency (P50 by default). For each of them the producer also records the in-flight
load, averaged over the `[p-10, p+10]` percentile band around the percentile.

Those two describe the endpoint under load. The no-load to low-load latency comes from long-term
statistics instead of recent ones. Once per `bucketDuration` the producer takes the P10 percentile of
the observations in that bucket and stores it in a **long-term history window**, which therefore
reflects the endpoint's latency when it is not under load. The history window is bound in size, and
is trimmed by removing its maximal values, not its oldest ones, when full. The P10 percentile over
the history window is the latency depicting low load.

Until the history window holds an entry, the P10 of the short window stands in as the low-load
latency, so an endpoint has a usable floor from its first flush.

All three are published as one snapshot by a background ticker once per `intervalDuration`, so no
request pays for the work and an endpoint that goes quiet ages its window out rather than freezing on
stale anchors — while its long-term baseline survives the lull untouched.

## Load confidence

A percentile over a handful of requests is noise, so `minRequests` gates the snapshot twice: the
low-load anchor on `Observations` (cumulative), the loaded anchors on `RecentN` (short window). Below
the threshold the low-load anchor reads as zero, marking the endpoint cold for the scorer exploration
logic; with a floor but too few recent requests the scorer predicts at the low-load anchor alone. The
split lets a calibrated endpoint keep its floor through an idle spell while it re-earns the loaded
anchors. Both counts and the threshold travel in the snapshot, so the scorer needs no parameter of its
own.

## Published fields

`Field` is the name in the published snapshot; `Proposed rename` is the name it should carry once the
snapshot is renamed to the low / medium / typical load vocabulary.

| Field | Proposed rename | Meaning |
|---|---|---|
| `P10LowTTFT` | `LongTermLowLoadTTFT` | Load-invariant service floor: the P10 over the long-term history window |
| `P10TTFT` | `WindowLowLoadTTFT` | P10 TTFT over the short window; the floor until the history window fills |
| `LowTTFT` | `MediumLoadTTFT` | TTFT at the medium operating percentile (`lowPercentile`, default P25) |
| `HighTTFT` | `TypicalLoadTTFT` | TTFT at the typical operating percentile (`highPercentile`, default P50) |
| `InflightAtLow` | `InflightAtMedium` | Average in-flight-at-dispatch in the band around `lowPercentile` |
| `InflightAtHigh` | `InflightAtTypical` | Average in-flight-at-dispatch in the band around `highPercentile` |
| `RecentN` | `RecentRequestCount` | Observation count in the capped short window |
| `Observations` | none | Cumulative observations that have fed the floor (gates `Floor()`) |
| `MinRequests` | `CalibrationThreshold` | Calibration threshold, copied from config so the scorer needs no separate param |

`CalibrationThreshold` separates the published field from the `minRequests` parameter it copies: the
parameter configures the threshold, the field carries it to consumers. The percentile parameters take
the same vocabulary under that rename, `lowPercentile` becoming `mediumPercentile` and
`highPercentile` becoming `typicalPercentile`.

## Parameters

| Parameter | Default | Description |
|---|---|---|
| `intervalDuration` | 1s | How often the snapshot is recomputed and published |
| `maxObservationAge` | 3m | Time bound for the short window |
| `maxRequests` | 100 | Cap the short window to the most recent N observations. Must be `<= windowSize` |
| `minRequests` | 10 | Minimum observations before an anchor is calibrated; published as the snapshot's calibration threshold |
| `lowPercentile` | 25 | Medium-load anchor percentile (published as `LowTTFT` / `InflightAtLow`) |
| `highPercentile` | 50 | Typical-load anchor percentile (`HighTTFT` / `InflightAtHigh`); must satisfy `0 < low < high < 100` |
| `windowSize` | 5000 | Ring buffer capacity per endpoint, allocated up front (~200 KB) |
| `bucketDuration` | 1m | Window for each floor-history entry's P10; keep `<= maxObservationAge` |
| `bucketHistorySize` | 1000 | Per-bucket P10s kept for the floor; the slowest is evicted when full. Must be >= 2 |
| `inFlightLoadProducerName` | "" | Which `inflight-load-producer` instance to read. Empty uses the default producer |

## Configuration

Usually nothing: the scorer declares this producer's data key as `Required`, so it is auto-created
with defaults. Configure it explicitly only to tune the windows:

```yaml
plugins:
  - type: latency-observer-producer
    name: ttft-observer
    parameters:
      intervalDuration: 1s
      minRequests: 10
      bucketDuration: 1m
      bucketHistorySize: 1000
  - type: latency-observation-scorer
    name: ttft
    parameters:
      ttftPercentilesProducerName: ttft-observer
```

See the [scorer README](../../../scheduling/scorer/latencyobservation/README.md) for the prediction model and
an end-to-end pipeline.
