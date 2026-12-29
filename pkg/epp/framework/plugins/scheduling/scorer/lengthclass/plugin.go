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

package lengthclass

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	dto "github.com/prometheus/client_model/go"
	"sigs.k8s.io/controller-runtime/pkg/log"

	logutil "github.com/llm-d/llm-d-router/pkg/common/observability/logging"
	fwkrequest "github.com/llm-d/llm-d-router/pkg/epp/framework/common/request"
	fwkdl "github.com/llm-d/llm-d-router/pkg/epp/framework/interface/datalayer"
	"github.com/llm-d/llm-d-router/pkg/epp/framework/interface/plugin"
	"github.com/llm-d/llm-d-router/pkg/epp/framework/interface/scheduling"
	attrconcurrency "github.com/llm-d/llm-d-router/pkg/epp/framework/plugins/datalayer/attribute/concurrency"
	sourcemetrics "github.com/llm-d/llm-d-router/pkg/epp/framework/plugins/datalayer/source/metrics"
	tokenproducer "github.com/llm-d/llm-d-router/pkg/epp/framework/plugins/requesthandling/dataproducer/tokenizer"
	"github.com/llm-d/llm-d-router/pkg/epp/framework/plugins/scheduling/filter/bylabel"
)

const (
	// PluginType is the type of the length-class scorer.
	PluginType = "length-class-scorer"

	// ClassLabel is the pod label that marks the endpoints of a short group.
	ClassLabel = "llm-d.ai/length-class"

	classShort = "short"
	classLong  = "long"
	// classUnknown is the class of a request whose length is unknown, or that came
	// before the first threshold. It is not a value of ClassLabel.
	classUnknown = "unknown"

	defaultThresholdPercentile = 50
	defaultUpdateInterval      = 60 * time.Minute
	defaultLoadLead            = 4
	defaultLoadRatio           = 4

	// noHistogramWarningDelay is how long requests are scored without a prompt
	// length histogram before the plugin warns. It must exceed the interval of the
	// metrics source.
	noHistogramWarningDelay = 5 * time.Minute
)

// promptLengthFamilies are the prompt length histograms of vLLM and SGLang.
var promptLengthFamilies = []string{"vllm:request_prompt_tokens", "sglang:prompt_tokens_histogram"}

type parameters struct {
	// ThresholdPercentile is the percentile of the observed prompt lengths that
	// separates short from long requests.
	ThresholdPercentile float64 `json:"thresholdPercentile"`
	// UpdateInterval is how often the threshold is recomputed.
	UpdateInterval string `json:"updateInterval"`
	// LoadLead is how far the load of the short endpoints must exceed that of the
	// long ones, in long requests, before a short request may use a long endpoint.
	LoadLead float64 `json:"loadLead"`
	// LoadRatio is the number of in-flight short requests that weigh as much as
	// one long request.
	LoadRatio float64 `json:"loadRatio"`
	// InFlightLoadProducerName is the name of the inflight-load-producer to read.
	// Empty means the default one.
	InFlightLoadProducerName string `json:"inFlightLoadProducerName,omitempty"`
	// PromptLengthMetrics names the prompt length histograms of other engines.
	// They take precedence over promptLengthFamilies.
	PromptLengthMetrics []string `json:"promptLengthMetrics,omitempty"`
}

var (
	_ scheduling.Scorer                                         = &LengthClass{}
	_ plugin.ConsumerPlugin                                     = &LengthClass{}
	_ fwkdl.PollingExtractor[sourcemetrics.PrometheusMetricMap] = &LengthClass{}
	_ sourcemetrics.FamilyReader                                = &LengthClass{}
)

// LengthClass scores the endpoints of a request's length class 1 and all others
// 0. As a metrics extractor, it derives the boundary between the classes from
// the prompt length histograms of the decode endpoints.
type LengthClass struct {
	typedName      plugin.TypedName
	updateInterval time.Duration
	loadLead       float64
	loadRatio      float64
	// inFlightLoadDataKey is the attribute that holds the in-flight load.
	inFlightLoadDataKey plugin.DataKey
	// families are the histograms to look for in a scrape, in this order.
	families []string

	tracker *tracker
	// threshold holds the float64 bits of the boundary in tokens, 0 until known.
	threshold atomic.Uint64

	histogramSeen   atomic.Bool
	firstScored     atomic.Int64
	warnNoHistogram sync.Once
}

// Factory defines the factory function for the length-class scorer.
func Factory(name string, decoder *json.Decoder, handle plugin.Handle) (plugin.Plugin, error) {
	params := parameters{
		ThresholdPercentile: defaultThresholdPercentile,
		UpdateInterval:      defaultUpdateInterval.String(),
		LoadLead:            defaultLoadLead,
		LoadRatio:           defaultLoadRatio,
	}
	if decoder != nil {
		if err := decoder.Decode(&params); err != nil {
			return nil, fmt.Errorf("failed to parse the parameters of the '%s' scorer: %w", PluginType, err)
		}
	}
	p, err := newLengthClass(name, params)
	if err != nil {
		return nil, fmt.Errorf("invalid configuration for '%s' scorer: %w", PluginType, err)
	}
	classEndpoints.add(name, p.tracker)
	if handle != nil {
		if err := registerMetrics(handle.Metrics()); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func newLengthClass(name string, params parameters) (*LengthClass, error) {
	interval, err := time.ParseDuration(params.UpdateInterval)
	if err != nil {
		return nil, fmt.Errorf("updateInterval: %w", err)
	}
	switch {
	case params.ThresholdPercentile <= 0 || params.ThresholdPercentile >= 100:
		return nil, fmt.Errorf("thresholdPercentile must be between 0 and 100, exclusive, got %v", params.ThresholdPercentile)
	case interval <= 0:
		return nil, fmt.Errorf("updateInterval must be positive, got %s", interval)
	case params.LoadLead <= 0:
		return nil, fmt.Errorf("loadLead must be positive, got %v", params.LoadLead)
	case params.LoadRatio < 1:
		return nil, fmt.Errorf("loadRatio must be at least 1, got %v", params.LoadRatio)
	case slices.Contains(params.PromptLengthMetrics, ""):
		return nil, errors.New("promptLengthMetrics must not contain an empty name")
	}
	return &LengthClass{
		typedName:      plugin.TypedName{Type: PluginType, Name: name},
		updateInterval: interval,
		loadLead:       params.LoadLead,
		loadRatio:      params.LoadRatio,
		tracker:        newTracker(params.ThresholdPercentile, interval),

		inFlightLoadDataKey: attrconcurrency.InFlightLoadDataKey.WithNonEmptyProducerName(params.InFlightLoadProducerName),
		families:            slices.Concat(params.PromptLengthMetrics, promptLengthFamilies),
	}, nil
}

// TypedName returns the typed name of the plugin.
func (p *LengthClass) TypedName() plugin.TypedName {
	return p.typedName
}

// Category returns the preference the scorer applies when scoring candidate endpoints.
func (p *LengthClass) Category() scheduling.ScorerCategory {
	return scheduling.Affinity
}

// Consumes returns the prompt tokens and the in-flight load.
func (p *LengthClass) Consumes() plugin.DataDependencies {
	return plugin.DataDependencies{
		Required: map[plugin.DataKey]any{
			tokenproducer.TokenizedPromptDataKey: fwkrequest.TokenizedRequest{},
			p.inFlightLoadDataKey:                attrconcurrency.InFlightLoad{},
		},
	}
}

// MetricFamilies returns the prompt length histograms of all engines.
func (p *LengthClass) MetricFamilies() []string {
	return p.families
}

// Extract records the prompt length histogram of a decode endpoint, and
// recomputes the threshold when an update is due.
func (p *LengthClass) Extract(ctx context.Context, in fwkdl.PollInput[sourcemetrics.PrometheusMetricMap]) error {
	if in.Endpoint == nil || in.Endpoint.GetMetadata() == nil {
		return errors.New("scrape has no endpoint metadata")
	}
	meta := in.Endpoint.GetMetadata()
	switch meta.Labels[bylabel.RoleLabel] {
	case bylabel.RolePrefill, bylabel.RoleEncode, bylabel.RoleEncodePrefill:
		return nil
	}
	// An endpoint without a histogram is no error: SGLang reports none before its
	// first request has finished.
	var h histogram
	for _, name := range p.families {
		family, ok := in.Payload[name]
		if !ok {
			continue
		}
		if family.GetType() != dto.MetricType_HISTOGRAM {
			return fmt.Errorf("metric family %q is a %v, not a histogram", name, family.GetType())
		}
		h = newHistogram(family)
		p.histogramSeen.Store(true)
		break
	}

	if threshold, updated := p.tracker.observe(meta, h); updated {
		p.threshold.Store(math.Float64bits(threshold))
		thresholdTokens.WithLabelValues(p.typedName.Name).Set(threshold)
		short, long := p.tracker.countEndpoints()
		log.FromContext(ctx).V(logutil.DEFAULT).Info("Length class threshold updated",
			"plugin", p.typedName, "thresholdTokens", threshold, "shortEndpoints", short, "longEndpoints", long)
	}
	return nil
}

// Score returns 1 for the endpoints whose class the request may use, else 0. All
// endpoints score 1 while the prompt length or the threshold is unknown.
func (p *LengthClass) Score(ctx context.Context, request *scheduling.InferenceRequest, endpoints []scheduling.Endpoint) map[scheduling.Endpoint]float64 {
	scores := make(map[scheduling.Endpoint]float64, len(endpoints))
	length := promptLength(request)
	threshold := math.Float64frombits(p.threshold.Load())
	if length == 0 || threshold == 0 {
		p.checkHistogramSeen(ctx)
		for _, endpoint := range endpoints {
			scores[endpoint] = 1
		}
		p.recordScored(ctx, length, threshold, classUnknown, true, endpoints)
		return scores
	}

	short := length <= threshold
	bothAllowed := short && p.shortOverloaded(endpoints)
	for _, endpoint := range endpoints {
		if bothAllowed || isShort(endpoint.GetMetadata()) == short {
			scores[endpoint] = 1
		} else {
			scores[endpoint] = 0
		}
	}
	p.recordScored(ctx, length, threshold, className(short), bothAllowed, endpoints)
	return scores
}

func (p *LengthClass) recordScored(ctx context.Context, length, threshold float64, class string, bothAllowed bool, endpoints []scheduling.Endpoint) {
	recordRequest(p.typedName.Name, class, bothAllowed)
	if logger := log.FromContext(ctx).V(logutil.DEFAULT); logger.Enabled() {
		var short, long int
		for _, endpoint := range endpoints {
			if isShort(endpoint.GetMetadata()) {
				short++
			} else {
				long++
			}
		}
		shortLoad, longLoad := p.classLoads(endpoints)
		logger.Info("Scored endpoints by length class", "plugin", p.typedName,
			"promptTokens", length, "thresholdTokens", threshold, "class", class, "bothAllowed", bothAllowed,
			"shortCandidates", short, "longCandidates", long,
			"shortLoad", finiteOr(shortLoad, -1), "longLoad", finiteOr(longLoad, -1))
	}
}

// finiteOr returns v, or other when v is infinite, which JSON cannot encode.
func finiteOr(v, other float64) float64 {
	if math.IsInf(v, 0) {
		return other
	}
	return v
}

// shortOverloaded compares the least loaded endpoint of each class.
func (p *LengthClass) shortOverloaded(endpoints []scheduling.Endpoint) bool {
	shortLoad, longLoad := p.classLoads(endpoints)
	if math.IsInf(shortLoad, 1) || math.IsInf(longLoad, 1) {
		return false
	}
	return shortLoad/p.loadRatio-longLoad >= p.loadLead
}

// classLoads returns the lowest number of in-flight requests on an endpoint of
// each class, +Inf for a class without endpoints.
func (p *LengthClass) classLoads(endpoints []scheduling.Endpoint) (shortLoad, longLoad float64) {
	shortLoad, longLoad = math.Inf(1), math.Inf(1)
	for _, endpoint := range endpoints {
		var load float64
		if inFlight, ok := fwkdl.ReadAttribute[*attrconcurrency.InFlightLoad](endpoint, p.inFlightLoadDataKey); ok && inFlight != nil {
			load = float64(inFlight.Requests)
		}
		if isShort(endpoint.GetMetadata()) {
			shortLoad = min(shortLoad, load)
		} else {
			longLoad = min(longLoad, load)
		}
	}
	return shortLoad, longLoad
}

// checkHistogramSeen warns once when requests have been scored for
// noHistogramWarningDelay and no scrape has had a prompt length histogram.
func (p *LengthClass) checkHistogramSeen(ctx context.Context) {
	if p.histogramSeen.Load() {
		return
	}
	now := time.Now()
	if p.firstScored.CompareAndSwap(0, now.UnixNano()) || now.Sub(time.Unix(0, p.firstScored.Load())) < noHistogramWarningDelay {
		return
	}
	p.warnNoHistogram.Do(func() {
		log.FromContext(ctx).Error(nil, "No prompt length histogram received, so requests are not separated by length; list the plugin under the extractors of a metrics-data-source in dataLayer.sources, and check that the decode endpoints report one of the metrics",
			"plugin", p.typedName, "metrics", p.families)
	})
}

// promptLength returns the length of the longest prompt, 0 when unknown.
// Engines observe each prompt of a multi-prompt request separately.
func promptLength(request *scheduling.InferenceRequest) float64 {
	if request == nil || request.Body == nil {
		return 0
	}
	return float64(request.Body.TokenizedRequest.MaxPromptTokenCount())
}

func isShort(meta *fwkdl.EndpointMetadata) bool {
	return meta != nil && meta.Labels[ClassLabel] == classShort
}

func className(short bool) string {
	if short {
		return classShort
	}
	return classLong
}
