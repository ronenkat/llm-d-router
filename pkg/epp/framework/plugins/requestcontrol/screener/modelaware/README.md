# Model Aware Router

**Type:** `model-aware-router`
**Interfaces:** `requestcontrol.Screener`, `requestcontrol.PreRequest`

This plugin routes by the model an endpoint serves. It narrows the candidate set
to endpoints that serve the requested model before any scheduling profile runs,
and rewrites the outgoing model name once an endpoint is selected.

## Why Model Screening Is Needed

The multi-cluster router selects among endpoints that front inference pools in
different clusters. It compares them on load, latency, and cache locality, but
it has no notion of which model each pool serves. Two consequences follow.

A request naming a specific model can land on a cluster that does not serve it.
The upstream rejects the request, and the router has spent a scheduling cycle
discovering something it could have known from configuration.

Endpoints serving different models cannot be compared. Queue depth, time to
first token, and KV-cache utilization all depend on the model behind the
endpoint. Scoring a 8B model's endpoint against a 120B model's endpoint on the
same scale produces a ranking that reflects model size rather than endpoint
health. Screening to one model first makes the remaining comparison meaningful.

A model group extends this to the case where the caller does not care which
model answers, only that it has some capability. A request for
`auto/thinking` selects among every endpoint whose model belongs to the
`thinking` group, and the router picks the healthiest of them.

## Endpoint Model Metadata

An endpoint declares its model in `EndpointMetadata.Model`. The multi-cluster
file discovery reads it from a `model` block:

```yaml
endpoints:
  - name: cluster-a
    address: gw.cluster-a.example.com
    port: "443"
    model:
      name: meta-llama/Llama-3.1-8B-Instruct
      aliases: [llama-8b]
      groups: [chat, fast]

  - name: cluster-b
    address: gw.cluster-b.example.com
    port: "443"
    model:
      name: Qwen/Qwen3-235B-A22B-Thinking
      groups: [chat, thinking]
```

| Field | Meaning |
|---|---|
| `name` | The identifier the endpoint's server expects in the request body. |
| `aliases` | Additional client-facing names that resolve to `name`. |
| `groups` | Sets of interchangeable models this endpoint's model belongs to. |

An endpoint serves at most one model. An endpoint fronting several models blends
their performance profiles into one signal that no scorer can separate back out.

An endpoint with no `model` block is unconstrained and survives every screen, so
enabling the plugin against a pool that has not declared models changes nothing.

## Request Matching

The plugin reads the request's target model, which is the client's model field
after the director has applied any weighted model rewrite. A model field
carrying the group prefix (`auto/` by default) addresses a group; anything else
addresses a model by name or alias. The prefix is required because model
identifiers routinely contain a slash, so a bare slash cannot carry the intent.

| Request `model` | Endpoints kept |
|---|---|
| `meta-llama/Llama-3.1-8B-Instruct` | cluster-a |
| `llama-8b` | cluster-a, by alias |
| `auto/chat` | cluster-a and cluster-b |
| `auto/thinking` | cluster-b |
| absent | all, the plugin is inert |

When nothing matches, the candidate set empties and the request fails with 503.
Serving a request from a model the caller did not ask for is worse than failing
it. The `model_aware_no_match_total` counter records each occurrence.

## Model Name Rewriting

Once an endpoint is selected, `PreRequest` writes the canonical name of that
endpoint's model into the request body. An upstream server recognizes only its
own model identifier, so a request addressed as `auto/thinking` or by an alias
would otherwise be rejected.

The response carries the model that actually served the request, not the group
reference or alias the caller sent. A caller asking for `auto/thinking` sees
`Qwen/Qwen3-235B-A22B-Thinking` in the response, which is how it learns which
model answered.

## Configuration

```yaml
plugins:
  - type: multicluster-file-discovery
    name: discovery
    parameters:
      path: /etc/llm-d/clusters.yaml
      watchFile: true

  - type: model-aware-router
    name: model-router

  - type: max-score-picker
  - type: single-profile-handler

dataLayer:
  discovery:
    pluginRef: discovery
```

| Parameter | Default | Meaning |
|---|---|---|
| `groupPrefix` | `auto/` | Marks a group reference in the request's model field. |

The plugin has no data-layer dependency: it reads the model from endpoint
metadata, so it participates in no attribute, `DataKey`, or producer DAG.
