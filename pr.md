<!--
Draft PR description. Template: PULL_REQUEST_TEMPLATE.md
Title: feat(epp): add length-class-scorer
Before opening upstream:
- Replace ISSUE_NUMBER with the number of the issue in issue.md, and LOADER_ISSUE_NUMBER with the one in issues-to-fix.md.
- Run the unchecked items of the test plan.
- Remove issue.md, pr.md and issues-to-fix.md from the branch, and squash the commits with only a sign-off trailer.
-->

**What type of PR is this?**

/kind feature

**What this PR does / why we need it**:

Adds `length-class-scorer`, an Alpha scorer that keeps short and long requests on separate groups of decode endpoints. Long contexts slow down the decode steps of the short requests that share an endpoint, and the scorer avoids that mix.

It uses metrics that vLLM and SGLang already expose and needs no framework change: one plugin directory, one registration, one configuration test and the docs.

### How it works

The plugin's `README.md` has the full description. In short:

- **Classes.** Pods labeled `llm-d.ai/length-class: short` form the short group, all other decode pods the long group. Endpoints of the request's class score 1, the others 0.
- **Boundary.** `T` is a percentile (default: the median) of the prompt lengths in the engines' histograms, summed over the decode endpoints. It is recomputed every `updateInterval` (default 60m) from the requests that finished since the last update, and needs at least 1000 of them.
- **Load.** Short requests may also use long endpoints when the least loaded short endpoint is busier than the least loaded long one by a configurable margin. Long requests get no such option.
- **Engines.** The scorer uses the histogram an endpoint reports, so a pool can mix vLLM and SGLang without engine labels. `promptLengthMetrics` names the histogram of other engines.
- **Until `T` is known,** and for requests of unknown length, all endpoints score 1.

The scorer is also a metrics extractor with its own `metrics-data-source`, because the histogram is needed once a minute and the core metrics are scraped every 50 ms. Reading it with the core metrics would raise the parsing time from 10 to 56 microseconds for each endpoint and scrape (measured on an Apple M1 Max with a histogram up to 1M tokens). Such a configuration has to list the core metrics source as well, see #LOADER_ISSUE_NUMBER. The README does, and a test loads that configuration.

### Evidence

The routing was tested on Kubernetes with the EPP, Envoy, 3 groups of 2 decode pods and 1 prefill pod. The model servers were CPU-only simulators, so this shows the routing and not an improvement in TPOT. The tests ran on the first revision of the plugin; later changes are covered by unit tests.

| Behavior | Result |
|---|---|
| Short requests on short groups, long requests on long groups | 150 of 150 each |
| A cached conversation leaves the short group once it passes `T` | 12 of 12 |
| Long requests avoid the short groups during overload | 20 of 20 |
| Short requests use long groups when the short ones are overloaded | None at 24 concurrent requests, 32 of 120 at 120 concurrent |
| Relabeling running pods | Took effect without restarts |
| `T` follows the traffic | 497 for a true median of 506 |

### Limitations

- `T` is as precise as the histogram buckets. When all prompts have 5100 tokens, `T` is 7500 with vLLM's buckets.
- The EPP estimates token counts by default. With the `vllm` backend or the calibration of `token-producer`, requests near `T` are classified more reliably.
- Each EPP replica computes its own `T`.
- Not tested: a real SGLang server, and TPOT on GPUs.

### Test plan

- [x] Class of a request at, below and above `T`, with scaled token counts and with several prompts
- [x] Use of long endpoints at and below the load margin, also with a named in-flight load producer
- [x] `T` over time: startup, too few requests, engine restart, endpoints that are added, removed or come back
- [x] vLLM, SGLang and configured histograms, endpoints without one, and pools that mix bucket bounds
- [x] Metrics: request counts, endpoint counts when scraping stops, repeated registration
- [x] Scoring during concurrent updates, with the race detector
- [x] The README configuration loads and keeps the core metrics
- [ ] `make presubmit`
- [ ] `make test-integration-hermetic`

**Which issue(s) this PR fixes**:

Fixes #ISSUE_NUMBER

**Release note** _(write `NONE` if no user-facing change)_:
```release-note
Add the Alpha `length-class-scorer` plugin, which keeps short and long requests on separate groups of decode endpoints. The boundary is a percentile of the prompt lengths that vLLM or SGLang report. Label the pods of the short group with `llm-d.ai/length-class: short`. Requires `--allow-experimental-plugins`.
```
