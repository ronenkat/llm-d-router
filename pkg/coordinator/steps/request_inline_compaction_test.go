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
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/llm-d/llm-d-router/pkg/coordinator/gateway"
	"github.com/llm-d/llm-d-router/pkg/coordinator/pipeline"
)

const compactionHeader = "x-llm-d-optimization"
const compactionHeaderValue = "compaction"
const compactedValue = "compacted"

// largeBody returns a map[string]any whose JSON serialization exceeds 10 000 characters.
func largeBody() map[string]any {
	return map[string]any{
		"model":    "test-model",
		"messages": strings.Repeat("x", 10100),
	}
}

// smallBody returns a map[string]any whose JSON serialization is well under 10 000 characters.
func smallBody() map[string]any {
	return map[string]any{
		"model":    "test-model",
		"messages": "short",
	}
}

func compactionHeaders() http.Header {
	h := http.Header{}
	h.Set(compactionHeader, compactionHeaderValue)
	return h
}

// newCompactionStep builds a RequestInlineCompactionStep pointed at the given server URL.
func newCompactionStep(t *testing.T, serverURL string) pipeline.Step {
	t.Helper()
	step, err := NewRequestInlineCompactionStep(nil, map[string]any{})
	if err != nil {
		t.Fatalf("NewRequestInlineCompactionStep: %v", err)
	}
	step.(*RequestInlineCompactionStep).SetServiceAddress(serverURL)
	return step
}

// TestRequestInlineCompactionStep_SkipsWhenBodyTooSmall verifies that no upstream
// call is made when the serialized body is at or under 10 000 characters.
func TestRequestInlineCompactionStep_SkipsWhenBodyTooSmall(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("compaction server must not be called for small body")
	}))
	defer server.Close()

	step := newCompactionStep(t, server.URL)
	original := smallBody()
	reqCtx := &pipeline.RequestContext{
		OriginalPath:    gateway.PathChatCompletions,
		OriginalHeaders: compactionHeaders(),
		Body:            original,
	}

	if err := step.Execute(context.Background(), reqCtx); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if reqCtx.Body["messages"] != "short" {
		t.Fatal("body should not have been modified")
	}
}

// TestRequestInlineCompactionStep_SkipsWhenHeaderMissing verifies that no
// upstream call is made when the trigger header is absent.
func TestRequestInlineCompactionStep_SkipsWhenHeaderMissing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("compaction server must not be called without trigger header")
	}))
	defer server.Close()

	step := newCompactionStep(t, server.URL)
	reqCtx := &pipeline.RequestContext{
		OriginalPath:    gateway.PathChatCompletions,
		OriginalHeaders: http.Header{},
		Body:            largeBody(),
	}

	if err := step.Execute(context.Background(), reqCtx); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestRequestInlineCompactionStep_SkipsWhenHeaderWrongValue verifies that the
// step is skipped when the header is present but has a value other than "compaction".
func TestRequestInlineCompactionStep_SkipsWhenHeaderWrongValue(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("compaction server must not be called with wrong header value")
	}))
	defer server.Close()

	step := newCompactionStep(t, server.URL)
	h := http.Header{}
	h.Set(compactionHeader, "other-value")
	reqCtx := &pipeline.RequestContext{
		OriginalPath:    gateway.PathChatCompletions,
		OriginalHeaders: h,
		Body:            largeBody(),
	}

	if err := step.Execute(context.Background(), reqCtx); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestRequestInlineCompactionStep_ReplacesBodyOnSuccess_ChatCompletions verifies
// that reqCtx.Body is replaced with the server's response body for chat completions.
func TestRequestInlineCompactionStep_ReplacesBodyOnSuccess_ChatCompletions(t *testing.T) {
	compactedBody := map[string]any{"model": "test-model", "messages": compactedValue}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != gateway.PathChatCompletions {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.Header.Get(gateway.ContentTypeHeader) != gateway.ContentTypeJSON {
			t.Errorf("expected application/json content-type")
		}
		_ = json.NewEncoder(w).Encode(compactedBody)
	}))
	defer server.Close()

	step := newCompactionStep(t, server.URL)
	reqCtx := &pipeline.RequestContext{
		OriginalPath:    gateway.PathChatCompletions,
		OriginalHeaders: compactionHeaders(),
		Body:            largeBody(),
	}

	if err := step.Execute(context.Background(), reqCtx); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if reqCtx.Body["messages"] != compactedValue {
		t.Fatalf("expected body to be replaced; messages = %v", reqCtx.Body["messages"])
	}
}

// TestRequestInlineCompactionStep_ReplacesBodyOnSuccess_Completions verifies
// that reqCtx.Body is replaced for the /v1/completions path.
func TestRequestInlineCompactionStep_ReplacesBodyOnSuccess_Completions(t *testing.T) {
	compactedBody := map[string]any{"model": "test-model", "prompt": compactedValue}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != gateway.PathCompletions {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(compactedBody)
	}))
	defer server.Close()

	step := newCompactionStep(t, server.URL)
	body := map[string]any{
		"model":  "test-model",
		"prompt": strings.Repeat("y", 10100),
	}
	reqCtx := &pipeline.RequestContext{
		OriginalPath:    gateway.PathCompletions,
		OriginalHeaders: compactionHeaders(),
		Body:            body,
	}

	if err := step.Execute(context.Background(), reqCtx); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if reqCtx.Body["prompt"] != compactedValue {
		t.Fatalf("expected prompt to be replaced; prompt = %v", reqCtx.Body["prompt"])
	}
}

// TestRequestInlineCompactionStep_PassthroughOnServerError verifies that a
// non-200 response from the compaction server leaves the body unchanged.
func TestRequestInlineCompactionStep_PassthroughOnServerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("internal error"))
	}))
	defer server.Close()

	step := newCompactionStep(t, server.URL)
	original := largeBody()
	reqCtx := &pipeline.RequestContext{
		OriginalPath:    gateway.PathChatCompletions,
		OriginalHeaders: compactionHeaders(),
		Body:            original,
	}

	if err := step.Execute(context.Background(), reqCtx); err != nil {
		t.Fatalf("expected passthrough on server error, got: %v", err)
	}
	if reqCtx.Body["messages"] == compactedValue {
		t.Fatal("body must not be replaced on server error")
	}
}

// TestRequestInlineCompactionStep_PassthroughOnEmptyResponse verifies that an
// empty 200 response from the compaction server leaves the body unchanged.
func TestRequestInlineCompactionStep_PassthroughOnEmptyResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		// write nothing
	}))
	defer server.Close()

	step := newCompactionStep(t, server.URL)
	original := largeBody()
	reqCtx := &pipeline.RequestContext{
		OriginalPath:    gateway.PathChatCompletions,
		OriginalHeaders: compactionHeaders(),
		Body:            original,
	}

	if err := step.Execute(context.Background(), reqCtx); err != nil {
		t.Fatalf("expected passthrough on empty response, got: %v", err)
	}
	if reqCtx.Body["messages"] != strings.Repeat("x", 10100) {
		t.Fatal("body must not be replaced on empty response")
	}
}

// TestRequestInlineCompactionStep_PassthroughOnTimeout verifies that a context
// deadline exceeded leaves the body unchanged and does not return an error.
func TestRequestInlineCompactionStep_PassthroughOnTimeout(t *testing.T) {
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-done // block until the test cancels the context
	}))
	defer func() {
		close(done)
		server.Close()
	}()

	step, err := NewRequestInlineCompactionStep(nil, map[string]any{"timeout": "1ms"})
	if err != nil {
		t.Fatal(err)
	}
	step.(*RequestInlineCompactionStep).SetServiceAddress(server.URL)

	reqCtx := &pipeline.RequestContext{
		OriginalPath:    gateway.PathChatCompletions,
		OriginalHeaders: compactionHeaders(),
		Body:            largeBody(),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	if err := step.Execute(ctx, reqCtx); err != nil {
		t.Fatalf("expected passthrough on timeout, got: %v", err)
	}
	if reqCtx.Body["messages"] != strings.Repeat("x", 10100) {
		t.Fatal("body must not be replaced on timeout")
	}
}

// TestRequestInlineCompactionStep_CustomMinSizeThreshold verifies that a
// configured min_size_threshold overrides the default and triggers compaction
// for a body that would otherwise be skipped as too small.
func TestRequestInlineCompactionStep_CustomMinSizeThreshold(t *testing.T) {
	compactedBody := map[string]any{"model": "test-model", "messages": compactedValue}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(compactedBody)
	}))
	defer server.Close()

	step, err := NewRequestInlineCompactionStep(nil, map[string]any{"min_size_threshold": 10})
	if err != nil {
		t.Fatal(err)
	}
	step.(*RequestInlineCompactionStep).SetServiceAddress(server.URL)

	reqCtx := &pipeline.RequestContext{
		OriginalPath:    gateway.PathChatCompletions,
		OriginalHeaders: compactionHeaders(),
		Body:            smallBody(),
	}

	if err := step.Execute(context.Background(), reqCtx); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if reqCtx.Body["messages"] != compactedValue {
		t.Fatalf("expected body to be replaced; messages = %v", reqCtx.Body["messages"])
	}
}

// TestRequestInlineCompactionStep_SkipsNonCompletionPath verifies that paths
// outside /v1/completions and /v1/chat/completions are skipped unconditionally.
func TestRequestInlineCompactionStep_SkipsNonCompletionPath(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("compaction server must not be called for non-completion path")
	}))
	defer server.Close()

	step := newCompactionStep(t, server.URL)
	reqCtx := &pipeline.RequestContext{
		OriginalPath:    "/inference/v1/generate",
		OriginalHeaders: compactionHeaders(),
		Body:            largeBody(),
	}

	if err := step.Execute(context.Background(), reqCtx); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestRequestInlineCompactionStep_PassthroughWhenNoAddressConfigured verifies
// that an unconfigured service address leaves the body unchanged without error.
func TestRequestInlineCompactionStep_PassthroughWhenNoAddressConfigured(t *testing.T) {
	step, err := NewRequestInlineCompactionStep(nil, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	// intentionally leave service address empty

	reqCtx := &pipeline.RequestContext{
		OriginalPath:    gateway.PathChatCompletions,
		OriginalHeaders: compactionHeaders(),
		Body:            largeBody(),
	}

	if err := step.Execute(context.Background(), reqCtx); err != nil {
		t.Fatalf("expected passthrough when address is not configured, got: %v", err)
	}
}
