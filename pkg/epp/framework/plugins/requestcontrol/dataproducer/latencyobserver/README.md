# Latency Observer Producer (`latency-observer-producer`)

A black-box observer that producer latency data for a black-box latency scorer.
It tracks requests and responses and publishes a small latency snapshot for TTFT percentiles thar are used by the scorer components.
It does not have a dependency on polling data from the endpoints.

## Motivation

Expected latency is an important factor in picking the endpoint for serving a request. To support wieghting in latency decision the [latency-observation scorer](../../../scheduling/scorer/latencyobservation/README.md) provide a relative score to every endpoint based on a TTFT latency prediction under its *current* load.
The scorer uses a TTFT latency curve taking into account how many requests are already inflight when a new one arrives. The scorer uses a linear interpolation between measured load points.
The producer's job is to find those two points
from traffic alone.
The observer data producer computes three anchor points: low-load, medium-load and average-load latency data points to be used by the scorer for linear interpolation between the anchor points to predict the current request TTFT.

The black-box apparoch support cases where scrapping metrics from the endpoints is not feasible.

## Architecture

The data producer adopts an observer pattern, passivly collecting metrics about the request/response traffic. It captures the latency in a sliding window and compute window-based percentiles to support the scorer.
It is based on the request-control hooks and publishes statistics as a datalayer attribute:

| hook | what it does |
|---|---|
| `Produce` | Pull endpoint precentiles to enable a scoring decision |
| `PreRequest` | Record the endpoint decision to enable capturing endpoint statistics |
| `ResponseBody`, first chunk | capture TTFT and appends to that endpoint's observation window |
| background ticker | every `intervalDuration`, recomputes the percentiles and publishes |

The latency producer leverages in-flight request count leveraging the `inflight-load-producer`'s counters.
The count is read in `Produce` rather than `PreRequest` as the count should reflect the information captured during decision (i.e., when the scorer run).

The producer latency snapshot is exposed through a `DynamicAttribute` attached once per endpoint, so each flush swaps
a pointer rather than writing the attribute map.

## Streaming responses only

A time-to-first-token exists only when the response arrives in chunks. If the whole body comes back
at once its latency is end-to-end — prefill plus every decode step — which sits far above the real
TTFT, so it is discarded rather than recorded.

A deployment whose responses are not streamed therefore produces no observations, every endpoint
stays cold, and the scorer scores them all equally. That is correct, but it means the plugin
contributes nothing there.

## Percentile computation

The producer collects request latencies for each endpoint. It uses a **sliding window** to keep the latest request TTFT latency and the assoctaed inflight load for the latency.

The producer compute load metrics by scanning the sliding window and filtering requests by age (configured by `maxObservationAge`) and total number of requests (configured by `maxRequests`).
Together, both reflect current behaviour and not stale metrics.
The computed load metrics are an **average-load** (by default the P50 TTFT percentile) and **medium-load** (P25 precentile by default),
In addition, the producer records the inflight load by capturing
the infligt load for the load points - the recored load is computed by 
averaging over the `[p-10, p+10]` percentile band around it. 

The above capture under-load operation, Now lets describe how we capture no-load to low-load latencies, by collecting long-term statistic, rather than recent statistics.
The producer capture the P10 percentile of the recent sliding window periodically, which is defined by `bucketDuration`. At such internals it captures the low latency and inflight load during the window. The P10 percentile is stored in a **long-term history window**. The history window reflects the endpoint latencies when not under load. The history window is bound in size, and hence trimmed by removing the maximal values (not old) when full.
We use the P10 percentile over the history window as the latency depicting low-loads.

All three are recomputed by a background ticker once per `intervalDuration` and published as one
snapshot, so no request pays for the work and an endpoint that goes quiet ages its window out rather
than freezing on stale anchors — while its long-term baseline survives the lull untouched.
The snapshot indicated the recency of the information and use a thershold (`minRequests`) when making a scoring decision.

## Load confidence

To guard aginst cases where there is not enough recent information to produce a percentiles, the producer
checks that there are **at least `MinRequests` observations**. If not enough requests the TTFT is predict to
zero, which in turn, triggers the scorer exploration logic (details available in the scorer).

## Published fields

| Field | Meaning |
|---|---|
| `P10LowTTFT` (rename to `LongTermLowLoadTTFT`) | load-invariant service floor (see below) |
| `P10TTFT` (rename to `WindowLowLoadTTFT`| 10th percentile TTFT over the short window (floor fallback) |
| `LowTTFT`, `HighTTFT` (rename to `mediumLoadTTFT` and `AverageLoadTTFT`| TTFT at the medium / average operating percentiles (default P25 / P50) — the scorer's two anchors |
| `InflightAtLow` (rename to `InflightAtMedium`)| average in-flight-at-dispatch in the band around `mediumPercentile` |
| `InflightAtHigh` (rename to `InflightAtAverage`)| average in-flight-at-dispatch in the band around `AveragePercentile` |
| `RecentN` (rename to `RecentRequestCount`)| observation count in the capped short window |
| `Observations` | cumulative observations that have fed the floor (gates `Floor()`) |
| `MinRequests` | trust threshold, copied from config so the scorer needs no separate param |

## Parameters

| Parameter | Default | Description |
|---|---|---|
| `intervalDuration` | 1s | How often the snapshot is recomputed and published |
| `maxObservationAge` | 3m | Time bound for the short window (P25 / P50 / P10) |
| `maxRequests` | 100 | Cap the short window to the most recent N observations |
| `minRequests` | 10 | Minimum observations before the floor and operating point are trusted |
| `lowPercentile` | 25 | Low operating-anchor percentile (published as `LowTTFT` / `InflightAtLow`) |
| `highPercentile` | 50 | High operating-anchor percentile (`HighTTFT` / `InflightAtHigh`); must satisfy `0 < low < high < 100` |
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
