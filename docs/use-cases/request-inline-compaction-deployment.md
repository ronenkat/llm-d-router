# Deployment: Request-Inline-Compaction with Prefill/Decode

This document is instructions for a code agent, not a human reader. Execute the
steps in order. Each step states its precondition, action, and success criterion.
Stop and report if any step fails.

This deployment runs the `request-inline-compaction` pipeline step in front of
real P/D disaggregation: one prefill vLLM pod and one decode vLLM pod, each
with its own InferencePool and EPP, coordinated via vLLM's
`SharedStorageConnector` over a shared PVC.

## Topology

- One coordinator pod running the
  `request-inline-compaction -> prefill -> decode` pipeline.
- Two inference pools: one prefill pod, one decode pod (true P/D
  disaggregation).
- Two EPP (Endpoint Picker) pods, one per pool.
- One Istio Inference Gateway, routing on the `EPP-Phase` header to the
  matching pool.
- One shared `ReadWriteMany` PVC mounted by both vLLM pods for KV-cache
  handoff.
- One compaction server (provided externally — not deployed by this overlay).

```
Client
  |
  v
Coordinator :8080   (request-inline-compaction step -> prefill step -> decode step)
  |
  v
context-guru :4000  (token-compaction proxy)
  |
  v
Istio Gateway :80   (Inference Gateway, routes on EPP-Phase header)
  |
  +--- EPP-Phase: prefill --> EPP-P :9002 --> vLLM prefill pod :8000
  |
  +--- EPP-Phase: decode  --> EPP-D :9002 --> vLLM decode pod  :8000
```

## Source directory

All configuration files live in:

```
deploy/environments/request-inline-compaction-pd/
```

Files:
- `kustomization.yaml`      — Kustomize root; drives all other files
- `coordinator.yaml`        — Coordinator config (ConfigMap source), prefill+decode pipeline
- `compaction.yaml`         — context-guru ConfigMap, Service, and Deployment
- `epp-config-prefill.yaml` — Prefill EPP plugin config (ConfigMap source)
- `epp-config-decode.yaml`  — Decode EPP plugin config (ConfigMap source)
- `kv-cache-pvc.yaml`       — Shared PVC for the SharedStorageConnector
- `gateway.yaml`            — Istio Gateway + Service-type ConfigMap
- `httproute.yaml`          — HTTPRoute with EPP-Phase header-matched rules
- `hf-secret.yaml`          — HuggingFace token Secret
- `patch-vllm-prefill.yaml` — Patch: prefill vLLM image, model, replicas, HF env, KV config
- `patch-vllm-decode.yaml`  — Patch: decode vLLM image, model, replicas, HF env, KV config

The prefill/decode vLLM Deployments, per-phase EPP/InferencePool pairs, and
shared EPP RBAC Role come from
`deploy/coordinator/components/{vllm-prefill,vllm-decode,inference-gateway/base,inference-gateway/epd-pools/{prefill,decode}}/`.

## Prerequisites

1. Kubernetes cluster with Gateway API CRDs installed.
2. Istio installed in the cluster, with the inference extproc extension enabled
   (the `istio.io/enable-inference-extproc` gateway label).
3. Inference Gateway CRDs installed (`inference.networking.k8s.io/v1`).
4. `kustomize` and `envsubst` available in PATH.
5. Target namespace exists.
6. The context-guru proxy image available in your registry. Set
   `CONTEXT_GURU_IMAGE` to the fully-qualified image reference before deploying
   (default: `ghcr.io/ronenkat/context-guru-proxy`).
7. A compaction server reachable from within the cluster. Its base URL is
   required as `COMPACTION_ADDRESS`.
8. A `StorageClass` in the cluster that supports `ReadWriteMany` access mode,
   for the shared KV-cache PVC.

## Required environment variables

Source the repo-root `.env` file and set all defaults in the same exported
scope — Step 3 pipes the manifests through `envsubst`, an external process, so
any variable it must see has to be exported, not just assigned:

```bash
set -a
source .env

: "${NAMESPACE:?NAMESPACE must be set in the environment}"
: "${HF_TOKEN:?HF_TOKEN must be set in the environment}"

: "${MODEL_NAME:=Qwen/Qwen3-8B}"
: "${POOL_NAME:=qwen3-pool}"
: "${EPP_NAME:=qwen3-epp}"
: "${EPP_IMAGE:=ghcr.io/llm-d/llm-d-inference-scheduler:latest}"
: "${VLLM_IMAGE:=ghcr.io/llm-d/llm-d-cuda:v0.5.1}"
: "${VLLM_REPLICA_COUNT_P:=1}"
: "${VLLM_REPLICA_COUNT_D:=1}"
: "${VLLM_DATA_PARALLEL_SIZE:=1}"
: "${VLLM_EXTRA_ARGS_D:=}"
: "${KV_STORAGE_PATH:=/kv-cache}"
: "${KV_CACHE_PVC_SIZE:=10Gi}"
: "${HF_SECRET_KEY:=token}"
: "${GATEWAY_SERVICE_TYPE:=LoadBalancer}"
: "${METRICS_ENDPOINT_AUTH:=false}"
: "${ENABLE_LEADER_ELECTION:=false}"
: "${COMPACTION_ADDRESS:=http://context-guru.${NAMESPACE}.svc.cluster.local:4000}"
: "${COMPACTION_TIMEOUT:=10s}"

set +a
```

`VLLM_IMAGE` defaults to `ghcr.io/llm-d/llm-d-cuda`, the OpenShift-compatible
vLLM build (`patch-vllm-prefill.yaml`, `patch-vllm-decode.yaml`) — it supports
OpenShift's arbitrary-UID SCC, which upstream `vllm/vllm-openai` images do not.

## Deployment steps

### Step 1: Verify prerequisites

```bash
kubectl get crd gateways.gateway.networking.k8s.io \
  || { echo "ERROR: Gateway API CRDs not installed"; exit 1; }

kubectl get crd inferencepools.inference.networking.k8s.io \
  || { echo "ERROR: Inference Gateway CRDs not installed"; exit 1; }

kubectl get ns "${NAMESPACE}" \
  || kubectl create ns "${NAMESPACE}"
```

Success criterion: no errors from the above commands.

### Step 2: Deploy context-guru

context-guru is the token-compaction proxy that the coordinator's
`request-inline-compaction` step calls. Deploy it before the coordinator so the
address is resolvable when the coordinator starts.

```bash
CONTEXT_GURU_IMAGE="${CONTEXT_GURU_IMAGE}" \
  envsubst < deploy/environments/request-inline-compaction-pd/compaction.yaml \
  | kubectl apply -n "${NAMESPACE}" -f -
```

Wait for the pod to become ready:

```bash
kubectl rollout status deployment/context-guru -n "${NAMESPACE}" --timeout=120s
```

Success criterion: rollout prints "successfully rolled out".

To switch the active compaction config (e.g. from `toon` to `extract-code`),
edit the `CONFIG` env var in `compaction.yaml` and restart:

```bash
kubectl set env deployment/context-guru CONFIG=/app/configs/extract-code.yaml -n "${NAMESPACE}"
kubectl rollout status deployment/context-guru -n "${NAMESPACE}" --timeout=60s
```

For LLM-backed configs (`extract-code.yaml`, `summarize.yaml`) supply
credentials via a Secret and uncomment the corresponding env-var refs in
`compaction.yaml`:

```bash
kubectl create secret generic context-guru-llm \
  --from-literal=OPENAI_API_KEY=sk-... \
  -n "${NAMESPACE}"
```

### Step 3: Build and apply the manifests

The kustomization uses `${VAR}` placeholders. Pipe through `envsubst` before
applying so all variables are resolved before Kubernetes sees the YAML.

```bash
kustomize build deploy/environments/request-inline-compaction-pd/ \
  | envsubst \
  | kubectl apply -n "${NAMESPACE}" -f -
```

Success criterion: `kubectl apply` prints `created` or `configured` for each
resource with no errors.

### Step 4: Wait for pods to become ready

```bash
kubectl rollout status deployment/llm-d-coordinator      -n "${NAMESPACE}" --timeout=120s
kubectl rollout status deployment/context-guru           -n "${NAMESPACE}" --timeout=120s
kubectl rollout status deployment/vllm-p                 -n "${NAMESPACE}" --timeout=600s
kubectl rollout status deployment/vllm-d                 -n "${NAMESPACE}" --timeout=600s
kubectl rollout status deployment/"${EPP_NAME}"-prefill  -n "${NAMESPACE}" --timeout=120s
kubectl rollout status deployment/"${EPP_NAME}"-decode   -n "${NAMESPACE}" --timeout=120s
```

The vLLM pods may take several minutes on first start (model download).
Increase `--timeout` if the model is large.

Success criterion: all six rollouts print "successfully rolled out".

### Step 5: Verify the KV-cache PVC is bound

```bash
kubectl get pvc kv-cache -n "${NAMESPACE}" -o jsonpath='{.status.phase}'
```

Success criterion: prints `Bound`.

### Step 6: Verify both InferencePools are ready

`InferencePool` has no printer-column status; read the `Accepted` condition
under `status.parents`:

```bash
kubectl get inferencepool "${POOL_NAME}-prefill" -n "${NAMESPACE}" \
  -o jsonpath='{.status.parents[0].conditions[?(@.type=="Accepted")].status}'
kubectl get inferencepool "${POOL_NAME}-decode" -n "${NAMESPACE}" \
  -o jsonpath='{.status.parents[0].conditions[?(@.type=="Accepted")].status}'
```

Success criterion: both print `True`.

### Step 7: Verify the Gateway is programmed

```bash
kubectl get gateway inference-gateway -n "${NAMESPACE}"
```

Success criterion: PROGRAMMED column shows `True`.

### Step 8: Verify the HTTPRoute is accepted

`HTTPRoute` has no printer-column status either; read the `Accepted` condition
under `status.parents`:

```bash
kubectl get httproute "${POOL_NAME}-inference-route" -n "${NAMESPACE}" \
  -o jsonpath='{.status.parents[0].conditions[?(@.type=="Accepted")].status}'
```

Success criterion: prints `True`.

### Step 9: Smoke-test the coordinator

Expose the coordinator via port-forward:

```bash
kubectl port-forward svc/llm-d-coordinator 8080:8080 -n "${NAMESPACE}" &
PF_PID=$!
sleep 2
```

Send a test request without the compaction header (pure passthrough path):

```bash
curl -s -o /dev/null -w "%{http_code}" \
  http://localhost:8080/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d "{\"model\":\"${MODEL_NAME}\",\"messages\":[{\"role\":\"user\",\"content\":\"ping\"}],\"max_tokens\":1}"
```

Success criterion: HTTP 200.

Send a request with the compaction opt-in header to exercise the compaction step:

```bash
curl -s -o /dev/null -w "%{http_code}" \
  http://localhost:8080/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "x-llm-d-optimization: compaction" \
  -d "{\"model\":\"${MODEL_NAME}\",\"messages\":[{\"role\":\"user\",\"content\":\"ping\"}],\"max_tokens\":1}"
```

Success criterion: HTTP 200. If the compaction server is unreachable the step
logs a skip reason and passes through the original body — the request still
completes with 200. Both requests exercise the full
`request-inline-compaction -> prefill -> decode` pipeline.

```bash
kill "${PF_PID}" 2>/dev/null || true
```

## Testing context-guru directly

Before running a full end-to-end flow through the coordinator, verify
context-guru is working correctly by hitting it directly with `curl`.

Port-forward the service:

```bash
kubectl port-forward svc/context-guru 4000:4000 -n "${NAMESPACE}" &
CG_PID=$!
sleep 2
```

### Deterministic toon config (no LLM required)

Send a request that contains a JSON array tool output. context-guru will
re-encode it as TOON — field names once, then one comma-separated row per
element:

```bash
curl -s -XPOST localhost:4000/compact \
  -H 'content-type: application/json' \
  -d '{
    "model": "gpt-4o-mini",
    "messages": [
      {"role": "user", "content": "list users"},
      {"role": "tool", "tool_call_id": "c1",
       "content": "[{\"id\":1,\"name\":\"Alice\",\"role\":\"admin\"},{\"id\":2,\"name\":\"Bob\",\"role\":\"user\"},{\"id\":3,\"name\":\"Carol\",\"role\":\"admin\"},{\"id\":4,\"name\":\"Dave\",\"role\":\"user\"},{\"id\":5,\"name\":\"Eve\",\"role\":\"admin\"},{\"id\":6,\"name\":\"Frank\",\"role\":\"user\"}]"}
    ]
  }'
```

Success criterion: the response `messages` array contains a tool message whose
`content` starts with `[6]{id,name,role}:` — the TOON-encoded form of the array.

> If the tool output is below the component's `min_tokens` gate it passes through
> unchanged. Use a larger array or lower `min_tokens` in the ConfigMap if needed.

### Health check

```bash
curl -s -o /dev/null -w "%{http_code}" http://localhost:4000/healthz
```

Success criterion: HTTP 200.

### Switch to an LLM-backed config

To test the `extract-code` or `summarize` configs, update the `CONFIG` env var
(requires credentials — see Step 2) and confirm context-guru restarts cleanly:

```bash
kubectl set env deployment/context-guru \
  CONFIG=/app/configs/extract-code.yaml \
  -n "${NAMESPACE}"
kubectl rollout status deployment/context-guru -n "${NAMESPACE}" --timeout=60s
```

Re-run the `/compact` curl above to verify the new pipeline is active.

```bash
kill "${CG_PID}" 2>/dev/null || true
```

## Compaction step behavior

The `request-inline-compaction` step in `coordinator.yaml` engages only when
all three conditions are met:

1. The request path contains `/completions` or `/chat/completions`.
2. The request body exceeds 10 000 characters (serialized JSON).
3. The request carries the `x-llm-d-optimization: compaction` header.

Any failure talking to the compaction server is non-fatal: the original body is
forwarded unchanged. This means the step can be deployed before the compaction
server is available.

## Troubleshooting

**vLLM prefill pod stuck in ContainerCreating / ImagePullBackOff**
- Check image: `kubectl describe pod -l llm-d.ai/role=prefill -n ${NAMESPACE}`
- Verify `HF_TOKEN` secret: `kubectl get secret hf-token -n ${NAMESPACE} -o yaml`

**vLLM decode pod stuck in ContainerCreating / ImagePullBackOff**
- Check image: `kubectl describe pod -l llm-d.ai/role=decode -n ${NAMESPACE}`
- Verify `HF_TOKEN` secret: `kubectl get secret hf-token -n ${NAMESPACE} -o yaml`

**vLLM pod CrashLoopBackOff with a KV-transfer-config error**
- Confirm the `kv-cache` PVC is `Bound` (Step 5) before checking pod logs.
- Check logs: `kubectl logs deploy/vllm-p -n ${NAMESPACE}` and
  `kubectl logs deploy/vllm-d -n ${NAMESPACE}` for `SharedStorageConnector`
  errors — a common cause is the storage class not supporting
  `ReadWriteMany`, so both pods cannot mount the volume simultaneously.

**context-guru pod CrashLoopBackOff**
- Check logs: `kubectl logs deploy/context-guru -n ${NAMESPACE}`
- Verify `context-guru-config` ConfigMap: `kubectl get configmap context-guru-config -n ${NAMESPACE} -o yaml`
- Confirm the active config key exists in the ConfigMap (e.g. `toon.yaml`).

**EPP pod CrashLoopBackOff**
- Check logs: `kubectl logs deploy/${EPP_NAME}-prefill -n ${NAMESPACE}` or
  `kubectl logs deploy/${EPP_NAME}-decode -n ${NAMESPACE}`
- Verify the matching ConfigMap exists:
  `kubectl get configmap epp-config-prefill -n ${NAMESPACE}` or
  `kubectl get configmap epp-config-decode -n ${NAMESPACE}`

**Coordinator pod CrashLoopBackOff**
- Check logs: `kubectl logs deploy/llm-d-coordinator -n ${NAMESPACE}`
- Verify `llm-d-coordinator-config` ConfigMap: `kubectl get configmap llm-d-coordinator-config -n ${NAMESPACE} -o yaml`
- Confirm `COMPACTION_ADDRESS` resolves to the context-guru Service (`http://context-guru.${NAMESPACE}.svc.cluster.local:4000`) and the pod is Running.

**InferencePool not Ready**
- Confirm the matching EPP pod is Running and its gRPC health port (9003) is responding.
- Check EPP logs for pool-watch errors.

**HTTPRoute not Accepted**
- Confirm the Gateway is Programmed.
- Verify the pool names in `httproute.yaml` match `${POOL_NAME}-prefill` and
  `${POOL_NAME}-decode`.

## Teardown

```bash
kustomize build deploy/environments/request-inline-compaction-pd/ \
  | envsubst \
  | kubectl delete -n "${NAMESPACE}" -f -
```
