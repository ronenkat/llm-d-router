# request_inline_compaction step

The `request_inline_compaction` step reduces large inference request bodies before
they are forwarded downstream. It POSTs the current request body to a compaction
server that exposes a standard OpenAI-compatible endpoint, waits for the response,
and replaces the body with the returned (compacted) version. The step is a
passthrough: if the server is unavailable, returns an error, times out, or returns
an empty body, the original body is left unchanged and the pipeline continues.

## When compaction runs

Both of the following criteria must be true for a request to be sent to the compaction
server:

| Criterion | Detail |
|-----------|--------|
| Body size | Serialized JSON body exceeds **10 000 characters** |
| Opt-in header | `x-llm-d-optimization: compaction` is present in the request |

Requests on paths other than `/v1/chat/completions` and `/v1/completions` are always
skipped.

## Configuration parameters

| Parameter | Type | Default | Description |
|-----------|------|---------|-------------|
| `address` | string | `""` | Base URL of the compaction server (e.g. `http://compactor:8080`). If empty the step is a no-op. |
| `timeout` | duration string | `30s` | Per-request timeout for calls to the compaction server. |
| `max_idle_conns_per_host` | int | `100` | Maximum idle HTTP connections kept open to the compaction server. |
| `idle_conn_timeout` | duration string | `90s` | How long an idle connection to the compaction server is kept alive. |

Duration values use Go duration syntax (`30s`, `1m`, `500ms`).

## Compaction server contract

The compaction server must expose the same paths as the original request:

| Inbound path | Compaction server path |
|---|---|
| `/v1/chat/completions` | `<address>/v1/chat/completions` |
| `/v1/completions` | `<address>/v1/completions` |

**Request:** `POST` with `Content-Type: application/json`. The body is the current
`reqCtx.Body` serialized as JSON. Original request headers (excluding hop-by-hop,
`Content-Length`, `Host`, and coordinator-internal headers) are forwarded.

**Response:** `200 OK` with `Content-Type: application/json`. The body must be a
JSON object whose fields are the new request body. Any non-200 status or empty body
causes a passthrough (original body kept, no error returned).

## Pipeline placement

Place `request_inline_compaction` before compute-heavy steps such as `render`,
`encode`, `prefill`, and `decode`. The compacted body is what those later steps
operate on.

Example pipeline fragment:

```yaml
steps:
  - type: replace_media_urls
  - type: request_inline_compaction
    params:
      address: http://compactor.inference.svc.cluster.local:8080
      timeout: 10s
  - type: render
    params:
      address: http://render.inference.svc.cluster.local:8080
  - type: prefill
  - type: decode
```

## Error handling and passthrough semantics

The step never returns an error to the pipeline. All failure modes — network errors,
upstream timeouts, non-200 responses, and malformed JSON responses — are treated as
"skip compaction" rather than request failures. This guarantees that adding the step
to a pipeline cannot break inference: the worst case is an un-compacted body reaching
downstream workers.

Log lines at `DEFAULT` verbosity report why compaction was skipped in each case.

## Header forwarding

The original request headers are forwarded to the compaction server after filtering
(see [`ForwardedHeaders`](../../pkg/coordinator/pipeline/context.go)). This lets the
compaction server use request metadata (e.g. model name, tenant headers) when
deciding how to compact the body.
