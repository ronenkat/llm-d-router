<!--
Draft issue. Template: bug_report.md. Labels: kind/bug, needs-triage
Title: [Bug]: a second `metrics-data-source` stops the EPP from collecting core metrics
Not part of the change: remove this file before the PR goes upstream.
-->

**What happened**:

The EPP adds its default `metrics-data-source` and `core-metrics-extractor` unless the configuration already lists a source of type `metrics-data-source`. It does not check whether that source feeds `core-metrics-extractor`. A configuration that adds a metrics source for another extractor therefore loses queue depth, running requests and KV cache usage.

The result depends on the other plugins:

- **No plugin requires a core metric.** The configuration loads, and `--validate-config` reports no error. The default `utilization-detector` scores endpoints without metrics as fully saturated, so an idle pool has a saturation of 1.0. Requests with negative priority are then rejected, and with the `flowControl` feature gate dispatch stops. The only hint is the detector's log about missing or stale metrics, which points to the scrape path, port, TLS and auth.
- **A plugin requires one, such as `queue-scorer`.** The EPP does not start. The error does not mention the source that caused it:

  ```
  failed to create missing data producers - no default producer found for missing data key ScalarSample:WaitingQueueSize/core-metrics-extractor, consumed by queue-scorer
  ```

**What you expected to happen**:

An additional metrics source does not affect the core metrics. The default source is left out only when `core-metrics-extractor` is already wired to a source, when a `multicluster-metrics-data-source` is listed, or when `dataLayer.injectDefaults` is `false`.

**How to reproduce it (as minimally and precisely as possible)**:

1. Load this configuration:

   ```yaml
   apiVersion: llm-d.ai/v1
   kind: EndpointPickerConfig
   plugins:
     - type: active-request-scorer
     - type: metrics-data-source
       name: extra-source
       parameters:
         interval: 1m
   schedulingProfiles:
     - name: default
       plugins:
         - pluginRef: active-request-scorer
           weight: 1
   dataLayer:
     sources:
       - pluginRef: extra-source
   ```

   It loads with `extra-source` as the only source, and no `core-metrics-extractor` exists. The source has no extractor to keep the example small. The result is the same with an extractor other than `core-metrics-extractor`.

2. Replace `active-request-scorer` with `queue-scorer`. The EPP fails to start with the error above.

**Anything else we need to know?**:

The cause is the early return in `ensureDataLayer` (`pkg/epp/config/loader/defaults.go`), which looks only at the type of the source. `docs/architecture.md` describes this rule, so the code does what is documented, but the rule assumes that every metrics source collects the core metrics.

Who is affected: any plugin that reads its own metrics at its own interval, in this repository or outside it. The `length-class-scorer` is one: it reads a histogram once a minute, while the core metrics are scraped every 50 ms.

Workaround: list the core source as well.

```yaml
plugins:
  - type: metrics-data-source
  - type: core-metrics-extractor
  # ... and the additional source
dataLayer:
  sources:
    - pluginRef: metrics-data-source
      extractors:
        - pluginRef: core-metrics-extractor
    # ... and the additional source
```

Proposed fix:

1. In `ensureDataLayer`, skip the defaults when an extractor of type `core-metrics-extractor` is wired to a source, instead of when a source of type `metrics-data-source` is listed.
2. If the configuration lists the source named `metrics-data-source` without that extractor, add the extractor to it. Appending a second entry would list the same source twice.
3. Update the rule in `docs/architecture.md`, and add loader tests for both cases.

A prototype of steps 1 and 2 wires the core metrics in both cases above, and the existing tests in `pkg/epp/config` pass unchanged.

Compatibility: a configuration that leaves out `core-metrics-extractor` on purpose would start to collect the core metrics. It can keep the current behavior with `dataLayer.injectDefaults: false`.

**Environment**:
- Kubernetes version (use `kubectl version`): not relevant, reproduced by loading the configuration
- llm-d-router version (use `git describe --tags --dirty --always` if you built from source, or specify the tag if you used a tagged version or image): `v1.0.0-rc.1-1371-g824ebf1d3`
- Cloud provider or hardware configuration: not relevant
- Install tools: built from source
- Others: none
