# Request Inline Compaction

Use-case story — llm-d Router | Signal-Driven · Compaction · Cost Reduction · Experimental

## Motivation

Multi-turn conversations and agentic workloads have a compounding context problem.
Each turn appends the full prior exchange: user messages, assistant replies, tool
call outputs, and retrieved documents. An agent that executes ten steps before
producing a final answer may carry a context window that is ninety percent
historical scaffolding and only ten percent new instruction. The model pays the
full prefill and KV cache cost for every token regardless of how much information
it actually contributes to the next generation.

At the platform level this manifests as inflating prefill latency turn over turn,
KV cache blocks occupied by redundant or low-entropy message content, and reduced
concurrency as long contexts crowd out shorter, lower-latency requests on the same
pool. The problem is structural: it will worsen as agent chains grow longer and as
retrieval-augmented steps inject fresh documents into an already lengthy history.

> **Core insight**
> Compaction is triggered by *prompt length and prompt clarity*: a message
> history that is long and contains redundant or low-entropy turns is a strong
> candidate regardless of cluster state. Platform signals — pool-level KV cache
> utilization and request concurrency — act as a *tolerance dial*. When
> the pool is lightly loaded, long prompts are tolerated and compaction is deferred.
> When KV cache pressure rises or concurrency is high, the platform lowers its
> tolerance and compaction is triggered earlier, protecting the pool for all tenants.

## Scenario

In multi-turn and agentic workloads, each request carries the full prior
`messages[]` history: user turns, assistant replies, tool call inputs
and outputs, and any retrieved context injected by RAG steps. By the time an
agent reaches step five of a plan-execute loop, the majority of that history is
low-information-density content — superseded intermediate plans, verbose
API response payloads, and repeated confirmation turns. The model re-encodes
every token on every turn regardless of its contribution to the next generation.

Compaction removes that dead weight before the request reaches the model.
The router evaluates the `messages[]` array for redundancy and
entropy, and when pool-level KV cache utilization exceeds 80% and concurrency
is high, asynchronously produces a condensed version. Subsequent turns of the
same session use the compacted history, keeping per-turn token count
approximately constant as the session grows.

## Request Flow

```mermaid
sequenceDiagram
    autonumber
    participant C  as Client
    participant RC as request-compaction
    participant CS as Compaction Server
    participant RS as Request Store
    participant R  as llm-d Router
    participant M  as Model Server

    C->>RC: POST /v1/chat/completions
    RC->>RS: lookup session hash
    alt cache hit
        RS-->>RC: compacted messages
        RC->>RC: replace messages[]
    else cache miss
        RS-->>RC: miss
        RC->>RC: evaluate: count, redundancy, entropy
        alt static compaction eligible
            RC->>CS: POST compact (inline, sync)
            CS-->>RC: compacted messages[]
            RC->>RC: replace messages[]
        end
    end
    RC->>R: forward (original or compacted)
    R->>M: route via EPP
    M-->>R: inference response
    R-->>RC: response + pool-level metadata (kv_cache_utilization, num_requests_running)
    RC-->>C: response (unblocked)
    Note over RC: off-path, non-blocking
    alt large prompt + KV cache > 80% AND high concurrency
        RC->>CS: POST compact (async)
        CS-->>RC: compacted messages[]
        RC->>RS: store session hash -> compacted
    end
```

*The inner `alt` (static eligible) is synchronous inline compaction on the hot path. The bottom `alt` is async, fires after the client response, and applies only to large prompts where another turn is expected.*

## Step-by-Step Technical Detail

**1. Client sends request**
The client POSTs to `/v1/chat/completions` carrying the full `messages[]` array for the current agent turn. The opt-in header `x-llm-d-optimization: compaction` signals that the router may rewrite the message history. Requests without this header pass through unchanged.

**2. Cache lookup in the Request Store**
The `request-compaction` middleware hashes the session identifier and message history and checks the request store for a previously computed compact version of that history. On a hit the `messages[]` array is replaced inline before forwarding — zero added latency, no compaction server call.

**3. Eligibility check and inline compaction**
On a cache miss the step evaluates the message history for compaction candidates. The primary signal is the content itself: message count, turn redundancy, and information entropy. Messages that are statically eligible for compaction — turns whose content is deterministically reducible without model inference, such as repeated system-prompt fragments, superseded tool outputs with fixed structure, or verbatim duplicates — are sent synchronously to the compaction server on the hot path. The result replaces the corresponding messages before the request is forwarded. The serialized body must exceed the minimum size threshold (10,000 characters) to be considered; short histories produce negligible savings.

**4. Forward to llm-d Router**
The (original or cache-compacted) request is forwarded to the llm-d router. The router's EPP selects the optimal decode pod based on KV cache prefix affinity and predicted latency headroom, then dispatches the request.

**5. Model server produces response**
The selected pod processes the prompt and streams tokens back through the router.

**6. Inference response with pool-level metadata**
The llm-d router attaches inference pool metadata to the response on the return path. The metadata reflects the state of the entire pool, not a single pod: pool-level KV cache block utilization (`kv_cache_utilization`) and pool-level running request count (`num_requests_running`). These are the two signals that govern whether background compaction is worth the cost. Using pool-level aggregates avoids acting on transient hot-pod noise.

**7. Response forwarded to client immediately**
The response is delivered to the client without waiting for any compaction decision. The client never observes added latency from the background step.

**8. Async compaction trigger (off-path)**
After the response is sent, the middleware evaluates two conditions. First, the request must be a large prompt (above the size threshold) in a session where another turn is expected — single-shot or terminal requests are not worth compacting because there is no future turn to benefit. Second, the pool metadata must indicate congestion: KV cache utilization above 80% *and* high concurrency simultaneously. Either signal alone is insufficient — high cache utilization under low concurrency may resolve naturally; high concurrency with a mostly-empty cache does not benefit from compaction. When both conditions hold, the full message history is sent asynchronously to the compaction server. The compacted result is stored in the request store keyed by session hash, so all subsequent turns of the same session arrive pre-compacted without any hot-path cost.

## Platform Signals

The two signals that govern async compaction are collected by the EPP's existing metrics pipeline and aggregated at pool level. No additional scraping is required.

| Signal | Source | Trigger threshold | Role in compaction decision |
|---|---|---|---|
| **KV cache utilization** | `core-metrics-extractor` / vLLM `gpu_cache_usage_perc`, aggregated at pool level | >80% | Cache pressure forces block evictions. Compacting reduces the block footprint of future turns from the same session. |
| **Concurrency (running requests)** | vLLM `num_requests_running`, summed across pool | Above pool concurrency threshold | High concurrency amplifies the benefit of token reduction: shorter prompts release slots sooner and reduce queuing time for all tenants. |

## Expected Outcomes

- **Contained context growth**: multi-turn and agentic sessions no longer accumulate unbounded token histories; compacted histories keep per-turn prefill cost approximately constant across a session.
- **Lower KV cache pressure**: shorter message arrays produce smaller block footprints, reducing eviction rates and improving cache hit rates for all concurrent sessions.
- **Higher sustainable concurrency**: freeing KV cache blocks allows more requests to be admitted without evicting live sessions.
- **Adaptive tolerance**: under light load the platform tolerates verbose histories; under congestion it compacts them, concentrating the cost of compaction exactly where it yields the highest return.
- **Zero hot-path regression**: the step is a passthrough for requests without the opt-in header and for sessions that fall below the size threshold. Compaction failures never block inference.
