# Length Class Scorer

**Type:** `length-class-scorer`

Keeps short and long requests on separate groups of decode endpoints, so that
the decode steps of short requests are not slowed down by long contexts. The
plugin is a scorer and a metrics extractor.

- An endpoint is short when its pod has the label
  `llm-d.ai/length-class: short`. Every other endpoint is long.
- A request is short when its prompt has at most `T` tokens. `T` is a
  percentile of the prompt lengths that the decode endpoints observed. For a
  request with several prompts, the longest one counts.

| Request | Endpoints that score 1 |
|---|---|
| Long | Long |
| Short | Short |
| Short, and `shortLoad - longLoad >= loadLead` | Short and long |
| Unknown length, or `T` not computed yet | All |

`shortLoad` is the lowest number of in-flight requests on a short candidate,
divided by `loadRatio`. `longLoad` is the lowest number on a long candidate. All
other endpoints score 0.

A score is a preference. When all candidates have the wrong class, for example
because a filter removed the others, the remaining scorers decide.

## Threshold

`T` comes from the prompt length histogram of every endpoint whose
`llm-d.ai/role` includes decode, or that has no role. The counts are summed over
the endpoints, and `T` is interpolated linearly inside the bucket that holds the
percentile.

| Model server | Histogram |
|---|---|
| vLLM | `vllm:request_prompt_tokens` |
| SGLang, with `--enable-metrics` | `sglang:prompt_tokens_histogram` |
| Other | Set `promptLengthMetrics` |

The scorer uses the histogram that an endpoint reports, so endpoints need no
engine label and one pool can mix engines. An endpoint that reports none does not
affect `T`.

`T` is only as precise as the buckets. vLLM's bounds are 1, 2 and 5 times powers
of 10, so when all prompts have 5100 tokens, `T` is 7500, the middle of the bucket
from 5000 to 10000. SGLang's default buckets are narrower.

- The first value is computed at the first scrape that is at least 30 seconds, or
  `updateInterval` if that is shorter, after the initial one. It uses the counts
  since the engines started.
- Each later value uses the requests that finished since the last update. For an
  endpoint that is added or comes back, only requests after its first scrape
  count.
- With fewer than 1000 new requests, `T` is kept and the counts accumulate.

The counts are cumulative, so the `interval` of the metrics source can be much
shorter than `updateInterval`. It sets when the first value is available and how
many requests are missed when an engine restarts. Keep it below 5 minutes, after
which an endpoint no longer counts in the endpoints metric.

## Changing the groups

Label or unlabel pods while they run. Label all pods of a data-parallel group,
because their ranks step together.

```shell
kubectl label pod <pod> llm-d.ai/length-class=short
kubectl label pod <pod> llm-d.ai/length-class-
```

The label is not part of the pod template, so a recreated pod is long until it is
labeled again.

## Parameters

- `thresholdPercentile` (number, optional, default: `50`): Percentile of the
  observed prompt lengths used as `T`. Above 0 and below 100.
- `updateInterval` (duration, optional, default: `60m`): How often `T` is
  recomputed.
- `loadLead` (number, optional, default: `4`): How far `shortLoad` must exceed
  `longLoad` before short requests may use long endpoints. Must be positive.
- `loadRatio` (number, optional, default: `4`): Number of in-flight short
  requests that weigh as much as one long request. At least 1.
- `inFlightLoadProducerName` (string, optional): Name of the
  `inflight-load-producer` whose load is compared. Set it when the configuration
  names its producer; otherwise a second, default producer is created.
- `promptLengthMetrics` (list of strings, optional): Names of prompt length
  histograms of other model servers. They are looked for before the ones of vLLM
  and SGLang.

## Configuration

The plugin is Alpha, so the EPP needs `--allow-experimental-plugins`.

List the plugin in a scheduling profile and under the extractors of a
`metrics-data-source`. Without the second entry, `T` is never computed and all
endpoints score 1.

Give the plugin its own source, because the core metrics are scraped far more
often than the prompt lengths change. The EPP adds the core metrics source by
default only when the configuration has no `metrics-data-source`, so list that one
too. Without it, queue depth and KV cache usage are never collected, and the
default saturation detector treats the endpoints as saturated.

Set the weight to 1 plus the sum of the weights of the other scorers in the
profile. With a lower weight, a cached prefix or a load difference can outweigh
the length class.

```yaml
apiVersion: llm-d.ai/v1
kind: EndpointPickerConfig
plugins:
  - type: length-class-scorer
    name: decode-length-class
  - type: metrics-data-source
  - type: core-metrics-extractor
  - type: metrics-data-source
    name: isl-metrics-source
    parameters:
      interval: 1m
  - type: decode-filter
  - type: prefix-cache-scorer
  - type: active-request-scorer
  - type: max-score-picker
schedulingProfiles:
  - name: decode
    plugins:
      - pluginRef: decode-filter
      - pluginRef: decode-length-class
        weight: 3
      - pluginRef: prefix-cache-scorer
        weight: 1
      - pluginRef: active-request-scorer
        weight: 1
      - pluginRef: max-score-picker
dataLayer:
  sources:
    - pluginRef: metrics-data-source
      extractors:
        - pluginRef: core-metrics-extractor
    - pluginRef: isl-metrics-source
      extractors:
        - pluginRef: decode-length-class
```

Short endpoints hold more requests than long ones, so a
[concurrency detector](../../../flowcontrol/saturationdetector/concurrency/README.md)
with one cap for all endpoints limits them too early. Raise their cap with
`endpointOverrides`:

```yaml
  - type: concurrency-detector
    parameters:
      maxConcurrency: 20
      endpointOverrides:
        - matchLabels:
            llm-d.ai/length-class: short
          maxConcurrency: 80
```

## Metrics

See [Length class](../../../../../../../docs/metrics.md#length-class).
