# Draft issue: associate an endpoint with the model it serves

Uses `.github/ISSUE_TEMPLATE/feature_request.md`. Not filed. Everything below the
horizontal rule is the issue body.

---

**What would you like to be added**:

Document the association between an endpoint and a model when EPP selects an inference pool (and not a model serving node). Enabling multiple endpoints for multiple models to be configured in one llm-d hub deployment.
And a mechanism to allow selecting the set of endpoints related to a model name.

Concretely:

1. An `EndpointModel` on `EndpointMetadata`, carrying the model's canonical name,
   optional client-facing aliases, and the groups the model belongs to.
2. A `model` block in the multi-cluster discovery file that populates it.
3. A request-control plugin that screens candidates by the requested model and
   resolves the forwarded model name once an endpoint is selected.

```yaml
endpoints:
  - name: cluster-Llama-3.1-8B-Instruct
    address: gw.cluster-a.example.com
    port: "443"
    model:
      name: meta-llama/Llama-3.1-8B-Instruct
      aliases: [llama-8b]
      groups: [chat, fast]

  - name: cluster-b-Qwen3-235B-A22B-Thinking
    address: gw.cluster-b.example.com
    port: "443"
    model:
      name: Qwen/Qwen3-235B-A22B-Thinking
      groups: [chat, thinking]
```

**Why is this needed**:

The llm-d router HUB coordinates multiple clusters endpoints, each potentially running a
different model, from one deployment. Today it has no notion of which model an
endpoint serves, which blocks two capabilities:

1. **Serving multiple models from one hub instance.** A single HUB deployment
   should be able to front several models, each backed by its own inference
   pool in its own cluster, and route each request to the pool for the model
   it names.
2. **Selecting and routing to the correct subset of inference pools.** Given a
   model name in the request, the router needs a way to resolve it to the
   inference pool(s) that serve it -- and to reject the request, rather than
   route it to an incompatible pool, when none does.

Without this, a llm-d router deployment must be created for each model, resulting
in extra resources deployed.

### Use cases

**1. Route a named model to compatible cluster endpoints.** The request body names a model. The
router scopes the selection only to whose endpoints that serve it, in whichever cluster they
live, and reject the request if none does.

```
"model": "meta-llama/Llama-3.1-8B-Instruct"
```

**2. Route to a subset of endpoints.** The request body names a group name that is
translated into a set of endpoints. For example, routing to a subset of the endpoint
that support a set of models. The router should choose among the endpoints whose model
belongs to that group, and the caller should not need to know which one answered
in order for the request to succeed.

```
"model": "auto/thinking"
"model": "auto/fast-answer"
```

### Conceptual design

**Data: `EndpointModel` on `EndpointMetadata`.** Extend the existing `EndpointMetadata`
with a model name, an optional client-facing aliases, and the groups it belongs to.
This is plain configuration, set once at discovery time and unchanged per request.

**Configuration: a `model` block in the multi-cluster discovery file.** Each
endpoint entry may declare the model it serves, per the example above. The
multi-cluster discovery source copies that block onto the endpoint's metadata
at load time; the single-cluster (pod) discovery source does not read it.

**Selection: a `Screener` plugin.** It runs at the `Screener` extension point,
before data production, admission, and every scheduling profile, and narrows
the candidate set to endpoints whose declared model matches the request.
Screening before scoring means the constraint cannot be undone by a later
filter or picker, and the scorers that do run compare only endpoints serving
the same model. The framework intersects screener results across plugins, so
this composes with any screeners already configured. If no candidate matches,
the request fails rather than being routed to a model the caller did not ask
for.

**The request body's `model` field is read two ways:** as an exact match
against a candidate endpoint's model name or alias, or, when prefixed to mark
it as a group reference, as a group name matched against the models each
candidate belongs to.

**Rewrite: `PreRequest`, after an endpoint is selected.** The upstream server
recognizes only its own canonical model name, not the alias or group the
caller addressed. Once an endpoint is selected, the plugin rewrites the body's
`model` field to that endpoint's canonical name before the request is
forwarded.

### Scope

In scope: the metadata field, the multi-cluster discovery `model` block, and the
screening and rewrite plugin.

Out of scope, each its own issue if wanted:

- Reading model information from Kubernetes pod labels for in-cluster pools.
- Weighted or scored selection within a group beyond what the configured scorers
  already provide.
