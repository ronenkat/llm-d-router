<!--
Draft issue. Template: feature_request.md. Labels: needs-triage
Title: [Feature]: keep short and long requests on separate decode endpoints
Not part of the change: remove this file before the PR goes upstream.
-->

**What would you like to be added**:

An Alpha scorer, `length-class-scorer`, that keeps short and long requests on separate groups of decode endpoints.

- **Groups:** the operator labels the pods of the short group with `llm-d.ai/length-class: short`. All other decode pods serve long requests. The label can change while the pods run.
- **Boundary:** a request is short when its prompt has at most `T` tokens. `T` is a percentile, by default the median, of the prompt lengths that the decode endpoints report. It is recomputed at an interval, by default 60 minutes.
- **Source of the lengths:** the prompt length histograms that the engines already expose, `vllm:request_prompt_tokens` and `sglang:prompt_tokens_histogram`. A parameter names the histogram of other engines.
- **Load:** a short request may use a long endpoint when the short group is more loaded. A long request does not use a short endpoint while a long one is available.
- **Preference, not a filter:** the class is a score, so a request is still served when only endpoints of the other class are left.

**Why is this needed**:

A decode step takes longer when the sequences in the batch have long contexts. All sequences in the batch get one token per step, so a few long requests raise the time per output token (TPOT) of every short request on the same endpoint. With data-parallel ranks that run each step together, such as for expert-parallel MoE models, one rank with long contexts slows down the short requests on all ranks of the group.

The existing plugins do not cover this:

- `context-length-aware` routes by a fixed token range in a pod label. The operator has to choose the boundary, and to relabel the pods when the traffic changes. It does not take load into account.
- `active-request-scorer` and `kv-cache-utilization-scorer` balance load without looking at the request length, so they mix both kinds of requests.

The effect on TPOT is not measured yet. The routing was tested with simulated model servers. A benchmark on GPUs should compare the TPOT of short and long requests with and without the scorer before the plugin moves beyond Alpha.
