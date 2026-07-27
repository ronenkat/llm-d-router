/*
Copyright 2026 The llm-d Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package steps

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/log"

	logutil "github.com/llm-d/llm-d-router/pkg/common/observability/logging"

	"github.com/llm-d/llm-d-router/pkg/coordinator/gateway"
	"github.com/llm-d/llm-d-router/pkg/coordinator/pipeline"
)

const RequestInlineCompactionStepName = "request-inline-compaction"

// compactionBodySizeThreshold is the minimum serialized request body size in
// characters required to trigger compaction.
const compactionBodySizeThreshold = 10_000

// compactionTriggerHeader is the request header that opts a request into
// compaction. Its value must equal compactionTriggerValue.
const compactionTriggerHeader = "x-llm-d-optimization"
const compactionTriggerValue = "compaction"

func init() {
	pipeline.Register(RequestInlineCompactionStepName, NewRequestInlineCompactionStep)
}

// RequestInlineCompactionStep sends eligible requests to a compaction server
// that returns a condensed body. The original body is replaced only on a
// successful, non-empty response; errors and timeouts are treated as passthrough
// so that compaction failures never block inference.
type RequestInlineCompactionStep struct {
	serviceAddress   string
	client           *http.Client
	minSizeThreshold int
}

func NewRequestInlineCompactionStep(_ *gateway.Client, params map[string]any) (pipeline.Step, error) {
	timeout := 30 * time.Second
	if v, ok, err := paramDuration(params, "timeout"); err != nil {
		return nil, err
	} else if ok {
		timeout = v
	}

	maxIdleConnsPerHost := 100
	if v, ok, err := paramInt(params, "max_idle_conns_per_host"); err != nil {
		return nil, err
	} else if ok {
		maxIdleConnsPerHost = v
	}

	idleConnTimeout := 90 * time.Second
	if v, ok, err := paramDuration(params, "idle_conn_timeout"); err != nil {
		return nil, err
	} else if ok {
		idleConnTimeout = v
	}

	address, err := paramString(params, "address")
	if err != nil {
		return nil, err
	}

	minSizeThreshold := compactionBodySizeThreshold
	if v, ok, err := paramInt(params, "min_size_threshold"); err != nil {
		return nil, err
	} else if ok {
		minSizeThreshold = v
	}

	transport := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConnsPerHost: maxIdleConnsPerHost,
		IdleConnTimeout:     idleConnTimeout,
		ForceAttemptHTTP2:   true,
	}

	return &RequestInlineCompactionStep{
		serviceAddress:   address,
		client:           &http.Client{Timeout: timeout, Transport: transport},
		minSizeThreshold: minSizeThreshold,
	}, nil
}

// SetServiceAddress overrides the compaction server address. Used in tests.
func (s *RequestInlineCompactionStep) SetServiceAddress(addr string) {
	s.serviceAddress = addr
}

func (s *RequestInlineCompactionStep) Name() string { return RequestInlineCompactionStepName }

func (s *RequestInlineCompactionStep) Execute(ctx context.Context, reqCtx *pipeline.RequestContext) error {
	logger := log.FromContext(ctx).WithName(RequestInlineCompactionStepName)

	isChatCompletions := strings.Contains(reqCtx.OriginalPath, gateway.PathChatCompletions)
	isCompletions := strings.Contains(reqCtx.OriginalPath, gateway.PathCompletions)
	if !isChatCompletions && !isCompletions {
		logger.V(logutil.DEFAULT).Info("skipping: path is not a completions endpoint", "path", reqCtx.OriginalPath)
		return nil
	}

	if reqCtx.OriginalHeaders.Get(compactionTriggerHeader) != compactionTriggerValue {
		logger.V(logutil.DEFAULT).Info("skipping: trigger header not set")
		return nil
	}

	body, err := json.Marshal(reqCtx.Body)
	if err != nil {
		// Body is already parsed; marshaling failure is not expected. Treat as
		// passthrough to avoid blocking the request.
		logger.V(logutil.DEFAULT).Info("skipping: could not marshal body", "err", err)
		return nil
	}

	if len(body) <= s.minSizeThreshold {
		logger.V(logutil.DEFAULT).Info("skipping: body below size threshold", "size", len(body))
		return nil
	}

	if s.serviceAddress == "" {
		logger.V(logutil.DEFAULT).Info("skipping: service address not configured")
		return nil
	}

	url := s.serviceAddress
	logger.V(logutil.DEFAULT).Info("sending request", "url", url, "body_size", len(body))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		logger.V(logutil.DEFAULT).Info("skipping: could not build request", "err", err)
		return nil
	}
	req.ContentLength = int64(len(body))
	req.Header.Set(gateway.ContentTypeHeader, gateway.ContentTypeJSON)
	for k, v := range reqCtx.ForwardedHeaders() {
		req.Header.Set(k, v)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		logger.V(logutil.DEFAULT).Info("skipping: request failed", "err", err)
		return nil
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		logger.V(logutil.DEFAULT).Info("skipping: non-200 response", "status", resp.StatusCode)
		return nil
	}

	var compacted map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&compacted); err != nil {
		logger.V(logutil.DEFAULT).Info("skipping: could not decode response", "err", err)
		return nil
	}

	if len(compacted) == 0 {
		logger.V(logutil.DEFAULT).Info("skipping: empty response body")
		return nil
	}

	reqCtx.Body = compacted
	logger.V(logutil.DEFAULT).Info("complete: body replaced by compaction server")
	return nil
}
