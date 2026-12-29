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
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr/funcr"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/log"

	fwkrequest "github.com/llm-d/llm-d-router/pkg/epp/framework/common/request"
	fwkdl "github.com/llm-d/llm-d-router/pkg/epp/framework/interface/datalayer"
	"github.com/llm-d/llm-d-router/pkg/epp/framework/interface/plugin"
	"github.com/llm-d/llm-d-router/pkg/epp/framework/interface/scheduling"
	attrconcurrency "github.com/llm-d/llm-d-router/pkg/epp/framework/plugins/datalayer/attribute/concurrency"
	sourcemetrics "github.com/llm-d/llm-d-router/pkg/epp/framework/plugins/datalayer/source/metrics"
	"github.com/llm-d/llm-d-router/pkg/epp/framework/plugins/scheduling/filter/bylabel"
)

const (
	testThreshold = 10000

	vllmFamily   = "vllm:request_prompt_tokens"
	sglangFamily = "sglang:prompt_tokens_histogram"
)

func newTestPlugin(t *testing.T, params string) *LengthClass {
	t.Helper()
	p, err := Factory(t.Name(), json.NewDecoder(strings.NewReader(params)), nil)
	require.NoError(t, err)
	return p.(*LengthClass)
}

func withThreshold(t *testing.T, params string) *LengthClass {
	t.Helper()
	p := newTestPlugin(t, params)
	p.threshold.Store(math.Float64bits(testThreshold))
	return p
}

func metadata(name string, labels map[string]string) *fwkdl.EndpointMetadata {
	return &fwkdl.EndpointMetadata{
		ID:          k8stypes.NamespacedName{Namespace: "default", Name: name},
		MetricsHost: name + ":8000",
		Labels:      labels,
	}
}

type load struct {
	class    string
	requests int64
}

func candidates(loads ...load) []scheduling.Endpoint {
	endpoints := make([]scheduling.Endpoint, len(loads))
	for i, l := range loads {
		var labels map[string]string
		if l.class != "" {
			labels = map[string]string{ClassLabel: l.class}
		}
		attrs := fwkdl.NewAttributes()
		attrs.Put(attrconcurrency.InFlightLoadDataKey, &attrconcurrency.InFlightLoad{Requests: l.requests})
		endpoints[i] = scheduling.NewEndpoint(metadata(fmt.Sprintf("pod-%d", i), labels), nil, attrs)
	}
	return endpoints
}

func requestOf(tokens int) *scheduling.InferenceRequest {
	return &scheduling.InferenceRequest{Body: &fwkrequest.InferenceRequestBody{
		TokenizedRequest: &fwkrequest.TokenizedRequest{Prompts: []fwkrequest.PromptTokens{{TokenIDs: make([]uint32, tokens)}}},
	}}
}

func scoresOf(p *LengthClass, t *testing.T, request *scheduling.InferenceRequest, endpoints []scheduling.Endpoint) []float64 {
	t.Helper()
	scores := p.Score(t.Context(), request, endpoints)
	got := make([]float64, len(endpoints))
	for i, endpoint := range endpoints {
		score, ok := scores[endpoint]
		require.True(t, ok, "endpoint %d has no score", i)
		got[i] = score
	}
	return got
}

func TestScore(t *testing.T) {
	short, long := classShort, classLong
	tests := []struct {
		name   string
		params string
		tokens int
		loads  []load
		want   []float64
	}{
		{"short_request_uses_short", `{}`, 100, []load{{short, 0}, {long, 0}}, []float64{1, 0}},
		{"threshold_is_short", `{}`, testThreshold, []load{{short, 0}, {long, 0}}, []float64{1, 0}},
		{"above_threshold_is_long", `{}`, testThreshold + 1, []load{{short, 0}, {long, 0}}, []float64{0, 1}},
		{"long_request_ignores_load", `{}`, 200000, []load{{short, 0}, {long, 500}}, []float64{0, 1}},
		{"long_request_never_spills", `{}`, 200000, []load{{short, 500}, {long, 0}}, []float64{0, 1}},
		{"unlabeled_is_long", `{}`, 100, []load{{short, 0}, {"", 0}}, []float64{1, 0}},
		{"other_label_value_is_long", `{}`, 100, []load{{short, 0}, {"medium", 0}}, []float64{1, 0}},
		{"below_spill_point", `{}`, 100, []load{{short, 15}, {long, 0}}, []float64{1, 0}},
		{"at_spill_point", `{}`, 100, []load{{short, 16}, {long, 0}}, []float64{1, 1}},
		{"below_spill_point_busy_long", `{}`, 100, []load{{short, 35}, {long, 5}}, []float64{1, 0}},
		{"at_spill_point_busy_long", `{}`, 100, []load{{short, 36}, {long, 5}}, []float64{1, 1}},
		{"least_loaded_short_decides", `{}`, 100, []load{{short, 80}, {short, 15}, {long, 0}}, []float64{1, 1, 0}},
		{"least_loaded_long_decides", `{}`, 100, []load{{short, 16}, {long, 9}, {long, 0}}, []float64{1, 1, 1}},
		{"load_ratio_one_below", `{"loadRatio": 1}`, 100, []load{{short, 3}, {long, 0}}, []float64{1, 0}},
		{"load_ratio_one_at", `{"loadRatio": 1}`, 100, []load{{short, 4}, {long, 0}}, []float64{1, 1}},
		{"load_ratio_two_below", `{"loadRatio": 2}`, 100, []load{{short, 17}, {long, 5}}, []float64{1, 0}},
		{"load_ratio_two_at", `{"loadRatio": 2}`, 100, []load{{short, 18}, {long, 5}}, []float64{1, 1}},
		{"load_lead", `{"loadLead": 1}`, 100, []load{{short, 4}, {long, 0}}, []float64{1, 1}},
		{"only_long_candidates", `{}`, 100, []load{{long, 0}, {long, 9}}, []float64{0, 0}},
		{"only_short_candidates", `{}`, 200000, []load{{short, 0}, {short, 9}}, []float64{0, 0}},
		{"unknown_length", `{}`, 0, []load{{short, 0}, {long, 0}}, []float64{1, 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := withThreshold(t, tt.params)
			assert.Equal(t, tt.want, scoresOf(p, t, requestOf(tt.tokens), candidates(tt.loads...)))
		})
	}
}

func TestScoreReadsNamedInFlightLoadProducer(t *testing.T) {
	p := withThreshold(t, `{"inFlightLoadProducerName": "decode-load"}`)
	key := attrconcurrency.InFlightLoadDataKey.WithNonEmptyProducerName("decode-load")
	assert.Contains(t, p.Consumes().Required, key)
	assert.NotContains(t, p.Consumes().Required, attrconcurrency.InFlightLoadDataKey)

	endpoints := candidates(load{classShort, 0}, load{classLong, 0})
	endpoints[0].Put(key, &attrconcurrency.InFlightLoad{Requests: 16})
	assert.Equal(t, []float64{1, 1}, scoresOf(p, t, requestOf(100), endpoints))
}

func TestScorePromptLength(t *testing.T) {
	prompt := func(tokens int) fwkrequest.PromptTokens {
		return fwkrequest.PromptTokens{TokenIDs: make([]uint32, tokens)}
	}
	short, long := []float64{1, 0}, []float64{0, 1}
	tests := []struct {
		name    string
		scale   float64
		prompts []fwkrequest.PromptTokens
		want    []float64
	}{
		{"scale_unset", 0, []fwkrequest.PromptTokens{prompt(testThreshold)}, short},
		{"scaled_up", 2, []fwkrequest.PromptTokens{prompt(testThreshold/2 + 1)}, long},
		{"scaled_down", 0.5, []fwkrequest.PromptTokens{prompt(2 * testThreshold)}, short},
		{"prompts_are_not_added_up", 0, []fwkrequest.PromptTokens{prompt(testThreshold), prompt(testThreshold)}, short},
		{"longest_prompt_decides", 0, []fwkrequest.PromptTokens{prompt(1), prompt(testThreshold + 1)}, long},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := withThreshold(t, `{}`)
			request := &scheduling.InferenceRequest{Body: &fwkrequest.InferenceRequestBody{
				TokenizedRequest: &fwkrequest.TokenizedRequest{Prompts: tt.prompts, PromptTokenScale: tt.scale},
			}}
			assert.Equal(t, tt.want, scoresOf(p, t, request, candidates(load{classShort, 0}, load{classLong, 0})))
		})
	}
}

func TestScoreBeforeThreshold(t *testing.T) {
	p := newTestPlugin(t, `{}`)
	for _, tokens := range []int{1, 1000000} {
		assert.Equal(t, []float64{1, 1}, scoresOf(p, t, requestOf(tokens), candidates(load{classShort, 0}, load{classLong, 0})))
	}
	assert.Equal(t, []float64{1}, scoresOf(p, t, nil, candidates(load{classLong, 0})))
}

func TestScoreCountsRequests(t *testing.T) {
	tests := []struct {
		name        string
		tokens      int
		shortLoad   int64
		class       string
		bothAllowed string
	}{
		{"short", 100, 0, classShort, "false"},
		{"short_spilled", 100, 16, classShort, "true"},
		{"long", testThreshold + 1, 0, classLong, "false"},
		{"unknown", 0, 0, classUnknown, "true"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := withThreshold(t, `{}`)
			counter := classRequests.WithLabelValues(t.Name(), tt.class, tt.bothAllowed)
			before := testutil.ToFloat64(counter)
			p.Score(t.Context(), requestOf(tt.tokens), candidates(load{classShort, tt.shortLoad}, load{classLong, 0}))
			assert.Equal(t, before+1, testutil.ToFloat64(counter))
		})
	}
}

func TestFactoryDefaults(t *testing.T) {
	p, err := Factory("scorer", nil, nil)
	require.NoError(t, err)
	got := p.(*LengthClass)
	assert.Equal(t, 50.0, got.tracker.percentile)
	assert.Equal(t, 60*time.Minute, got.updateInterval)
	assert.Equal(t, 4.0, got.loadLead)
	assert.Equal(t, 4.0, got.loadRatio)
}

func TestFactoryRejects(t *testing.T) {
	tests := []struct{ name, params, want string }{
		{"percentile_zero", `{"thresholdPercentile": 0}`, "thresholdPercentile"},
		{"percentile_hundred", `{"thresholdPercentile": 100}`, "thresholdPercentile"},
		{"interval_zero", `{"updateInterval": "0s"}`, "updateInterval"},
		{"interval_malformed", `{"updateInterval": "soon"}`, "updateInterval"},
		{"load_lead_zero", `{"loadLead": 0}`, "loadLead"},
		{"load_ratio_below_one", `{"loadRatio": 0.5}`, "loadRatio"},
		{"empty_metric_name", `{"promptLengthMetrics": [""]}`, "promptLengthMetrics"},
		{"wrong_type", `{"loadRatio": "four"}`, "loadRatio"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Factory("scorer", json.NewDecoder(strings.NewReader(tt.params)), nil)
			require.ErrorContains(t, err, tt.want)
		})
	}
}

// family builds a histogram from bound, count pairs, where count is that of the
// bucket alone. extra observations are above the highest bound.
func family(extra uint64, pairs ...float64) *dto.MetricFamily {
	h := &dto.Histogram{}
	var cumulative uint64
	for i := 0; i < len(pairs); i += 2 {
		cumulative += uint64(pairs[i+1])
		h.Bucket = append(h.Bucket, &dto.Bucket{UpperBound: proto.Float64(pairs[i]), CumulativeCount: proto.Uint64(cumulative)})
	}
	cumulative += extra
	h.Bucket = append(h.Bucket, &dto.Bucket{UpperBound: proto.Float64(math.Inf(1)), CumulativeCount: proto.Uint64(cumulative)})
	h.SampleCount = proto.Uint64(cumulative)
	return &dto.MetricFamily{
		Name:   proto.String(vllmFamily),
		Type:   dto.MetricType_HISTOGRAM.Enum(),
		Metric: []*dto.Metric{{Histogram: h}},
	}
}

func TestPercentile(t *testing.T) {
	tests := []struct {
		name       string
		family     *dto.MetricFamily
		percentile float64
		want       float64
	}{
		{"first_bucket_from_zero", family(0, 10, 100, 20, 0), 50, 5},
		{"middle_of_bucket", family(0, 10, 25, 20, 50, 50, 25), 50, 15},
		{"bucket_upper_bound", family(0, 10, 50, 20, 50), 50, 10},
		{"bucket_upper_bound_before_empty_bucket", family(0, 10, 50, 20, 0, 50, 50), 50, 10},
		{"empty_buckets_skipped", family(0, 10, 25, 20, 0, 50, 0, 100, 75), 50, 50 + 50*25.0/75},
		{"last_finite_bucket", family(0, 10, 10, 20, 90), 90, 10 + 10*80.0/90},
		{"above_highest_bound", family(90, 10, 5, 20, 5), 50, 20},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.InDelta(t, tt.want, newHistogram(tt.family).percentile(tt.percentile), 1e-9)
		})
	}
}

func TestPercentileOfDifferentBuckets(t *testing.T) {
	// A few requests in narrow buckets must not move those in the wide one.
	h := newHistogram(family(0, 5000, 0, 10000, 1000))
	h.addSince(newHistogram(family(0, 5000, 0, 6000, 10, 10000, 0)), nil)
	assert.InDelta(t, 7475, h.percentile(50), 1)

	h = newHistogram(family(0, 100, 100))
	h.addSince(newHistogram(family(0, 50, 100, 100, 0)), nil)
	assert.InDelta(t, 100.0/3, h.percentile(50), 1e-9)
}

func TestNewHistogramSumsSeries(t *testing.T) {
	f := family(1, 10, 2, 20, 3)
	f.Metric = append(f.Metric, family(4, 10, 5, 20, 6).Metric...)
	assert.Equal(t, histogram{{0, 10}: 7, {10, 20}: 9, {20, math.Inf(1)}: 5}, newHistogram(f))
}

func scrape(t *testing.T, p *LengthClass, meta *fwkdl.EndpointMetadata, f *dto.MetricFamily) {
	t.Helper()
	require.NoError(t, p.Extract(t.Context(), fwkdl.PollInput[sourcemetrics.PrometheusMetricMap]{
		Payload:  sourcemetrics.PrometheusMetricMap{vllmFamily: f},
		Endpoint: fwkdl.NewEndpoint(meta, nil),
	}))
}

func endpointsOf(p *LengthClass) [2]int {
	short, long := p.tracker.countEndpoints()
	return [2]int{short, long}
}

func thresholdOf(p *LengthClass) float64 {
	return math.Float64frombits(p.threshold.Load())
}

func TestThresholdUpdates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newTestPlugin(t, `{}`)
		short := metadata("a", map[string]string{ClassLabel: classShort})
		long := metadata("b", nil)

		scrape(t, p, short, family(0, 1000, 1000, 2000, 0))
		scrape(t, p, long, family(0, 1000, 0, 2000, 1000))
		assert.Zero(t, thresholdOf(p), "computed before the startup delay")

		time.Sleep(startupDelay)
		scrape(t, p, short, family(0, 1000, 1000, 2000, 0))
		assert.InDelta(t, 1000, thresholdOf(p), 1e-9)
		assert.InDelta(t, 1000, testutil.ToFloat64(thresholdTokens.WithLabelValues(p.typedName.Name)), 1e-9)

		// Over all counts since the engine started, the median would be 1250.
		time.Sleep(defaultUpdateInterval - time.Second)
		scrape(t, p, long, family(0, 1000, 0, 2000, 3000))
		assert.InDelta(t, 1000, thresholdOf(p), 1e-9, "updated before the interval")
		time.Sleep(time.Second)
		scrape(t, p, long, family(0, 1000, 0, 2000, 3000))
		assert.InDelta(t, 1500, thresholdOf(p), 1e-9)
	})
}

func TestThresholdWaitsForRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newTestPlugin(t, `{}`)
		meta := metadata("a", nil)
		scrape(t, p, meta, family(0, 1000, 999))
		time.Sleep(time.Hour)
		scrape(t, p, meta, family(0, 1000, 999))
		assert.Zero(t, thresholdOf(p))
		time.Sleep(10 * time.Second)
		scrape(t, p, meta, family(0, 1000, 1000))
		assert.InDelta(t, 500, thresholdOf(p), 1e-9)
	})
}

func TestThresholdAfterEngineRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newTestPlugin(t, `{}`)
		meta := metadata("a", nil)
		scrape(t, p, meta, family(0, 1000, 5000, 2000, 0))
		time.Sleep(startupDelay)
		scrape(t, p, meta, family(0, 1000, 5000, 2000, 0))
		require.InDelta(t, 500, thresholdOf(p), 1e-9)

		time.Sleep(defaultUpdateInterval)
		scrape(t, p, meta, family(0, 1000, 0, 2000, 1000))
		assert.InDelta(t, 1500, thresholdOf(p), 1e-9)
	})
}

func TestThresholdWithRemovedAndAddedEndpoints(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newTestPlugin(t, `{}`)
		removed, added := metadata("a", nil), metadata("b", nil)
		scrape(t, p, removed, family(0, 1000, 1000, 2000, 0))
		time.Sleep(startupDelay)
		scrape(t, p, removed, family(0, 1000, 1000, 2000, 0))
		require.InDelta(t, 500, thresholdOf(p), 1e-9)

		for i := range 3 {
			time.Sleep(defaultUpdateInterval)
			scrape(t, p, added, family(0, 1000, 0, 2000, float64(1000*(i+1))))
		}
		assert.InDelta(t, 1500, thresholdOf(p), 1e-9)
		assert.Len(t, p.tracker.series, 1, "removed endpoint is still tracked")
		assert.Equal(t, [2]int{0, 1}, endpointsOf(p))
		assert.Len(t, p.tracker.endpoints, 1, "removed endpoint is still tracked")
	})
}

func TestReturningEndpointAddsOnlyNewRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newTestPlugin(t, `{}`)
		stays, returns := metadata("a", nil), metadata("b", nil)
		// b served 100000 short requests in the past. All current ones are long.
		scrape(t, p, stays, family(0, 1000, 0, 2000, 200000))
		scrape(t, p, returns, family(0, 1000, 100000, 2000, 0))
		time.Sleep(startupDelay)
		scrape(t, p, stays, family(0, 1000, 0, 2000, 200000))
		require.NotZero(t, thresholdOf(p))

		// b is away long enough for its series to be dropped.
		for i := range 2 {
			time.Sleep(defaultUpdateInterval)
			scrape(t, p, stays, family(0, 1000, 0, 2000, float64(201000+1000*i)))
			require.InDelta(t, 1500, thresholdOf(p), 1e-9)
		}
		require.Len(t, p.tracker.series, 1)

		scrape(t, p, returns, family(0, 1000, 100000, 2000, 0))
		time.Sleep(defaultUpdateInterval)
		scrape(t, p, returns, family(0, 1000, 100000, 2000, 1000))
		assert.InDelta(t, 1500, thresholdOf(p), 1e-9, "old requests counted as new")
	})
}

func TestEndpointsCountedBetweenScrapes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newTestPlugin(t, `{}`)
		f := family(0, 1000, 10)
		scrape(t, p, metadata("a", nil), f)
		scrape(t, p, metadata("b", nil), f)
		// Every scrape of a sees b at its oldest, just over a minute ago.
		for range 3 {
			time.Sleep(time.Minute + time.Second)
			scrape(t, p, metadata("a", nil), f)
			assert.Equal(t, [2]int{0, 2}, endpointsOf(p))
			scrape(t, p, metadata("b", nil), f)
		}
	})
}

func TestEndpointCollector(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collected := func(c *endpointCollector, short, long int) error {
			return testutil.CollectAndCompare(c, strings.NewReader(fmt.Sprintf(`
# HELP llm_d_epp_length_class_endpoints [ALPHA] Decode endpoints scraped in the last 5 minutes, by length class.
# TYPE llm_d_epp_length_class_endpoints gauge
llm_d_epp_length_class_endpoints{class="long",plugin_name="scorer"} %d
llm_d_epp_length_class_endpoints{class="short",plugin_name="scorer"} %d
`, long, short)))
		}
		c := newEndpointCollector()
		c.add("scorer", newTestPlugin(t, `{}`).tracker)
		p := newTestPlugin(t, `{}`)
		c.add("scorer", p.tracker) // replaces the first instance
		require.NoError(t, collected(c, 0, 0))

		scrape(t, p, metadata("a", map[string]string{ClassLabel: classShort}), family(0, 1000, 10))
		scrape(t, p, metadata("b", nil), family(0, 1000, 10))
		scrape(t, p, metadata("c", nil), family(0, 1000, 10))
		require.NoError(t, collected(c, 1, 2))

		time.Sleep(endpointExpiry + time.Second)
		require.NoError(t, collected(c, 0, 0), "endpoints count although scraping stopped")
	})
}

func TestFactoryRegistersMetricsOnce(t *testing.T) {
	registry := prometheus.NewRegistry()
	handle := plugin.NewEppHandle(t.Context(), nil, plugin.WithMetricsRecorder(registry))
	for _, name := range []string{"one", "two", "one"} {
		_, err := Factory(name, nil, handle)
		require.NoError(t, err)
	}
	_, err := registry.Gather()
	require.NoError(t, err)
}

func TestSharedMetricsAddressCountsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newTestPlugin(t, `{}`)
		rank0, rank1 := metadata("a-rank-0", nil), metadata("a-rank-1", nil)
		rank1.MetricsHost = rank0.MetricsHost
		for range 2 {
			scrape(t, p, rank0, family(0, 1000, 600))
			scrape(t, p, rank1, family(0, 1000, 600))
			time.Sleep(startupDelay)
		}
		assert.Zero(t, thresholdOf(p), "600 requests were counted twice")
	})
}

func TestRelabelKeepsThreshold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newTestPlugin(t, `{}`)
		f := family(0, 1000, 1000, 2000, 1000)
		scrape(t, p, metadata("a", nil), f)
		scrape(t, p, metadata("b", nil), f)
		time.Sleep(startupDelay)
		scrape(t, p, metadata("a", nil), f)
		before := thresholdOf(p)
		require.NotZero(t, before)
		assert.Equal(t, [2]int{0, 2}, endpointsOf(p))

		scrape(t, p, metadata("a", map[string]string{ClassLabel: classShort}), f)
		assert.Equal(t, before, thresholdOf(p))
		assert.Equal(t, [2]int{1, 1}, endpointsOf(p))
	})
}

func TestExtractSkipsEndpointsThatDoNotDecode(t *testing.T) {
	for _, role := range []string{bylabel.RolePrefill, bylabel.RoleEncode, bylabel.RoleEncodePrefill} {
		t.Run(role, func(t *testing.T) {
			p := newTestPlugin(t, `{}`)
			scrape(t, p, metadata("a", map[string]string{bylabel.RoleLabel: role}), family(0, 1000, 5000))
			assert.Empty(t, p.tracker.series)
			assert.Empty(t, p.tracker.endpoints)
		})
	}
}

func extract(t *testing.T, p *LengthClass, name string, payload sourcemetrics.PrometheusMetricMap) error {
	t.Helper()
	return p.Extract(t.Context(), fwkdl.PollInput[sourcemetrics.PrometheusMetricMap]{
		Payload:  payload,
		Endpoint: fwkdl.NewEndpoint(metadata(name, nil), nil),
	})
}

func TestExtractFindsHistogram(t *testing.T) {
	wanted, other := family(0, 1000, 1000), family(0, 1000, 0, 2000, 1000)
	tests := []struct {
		name    string
		params  string
		payload sourcemetrics.PrometheusMetricMap
	}{
		{"vllm", `{}`, sourcemetrics.PrometheusMetricMap{vllmFamily: wanted}},
		{"sglang", `{}`, sourcemetrics.PrometheusMetricMap{sglangFamily: wanted}},
		{"configured", `{"promptLengthMetrics": ["other:prompt_tokens"]}`, sourcemetrics.PrometheusMetricMap{"other:prompt_tokens": wanted}},
		{"configured_first", `{"promptLengthMetrics": ["other:prompt_tokens"]}`, sourcemetrics.PrometheusMetricMap{"other:prompt_tokens": wanted, vllmFamily: other}},
		{"built_in_next_to_configured", `{"promptLengthMetrics": ["other:prompt_tokens"]}`, sourcemetrics.PrometheusMetricMap{sglangFamily: wanted}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newTestPlugin(t, tt.params)
				for name := range tt.payload {
					assert.Contains(t, p.MetricFamilies(), name)
				}
				require.NoError(t, extract(t, p, "a", tt.payload))
				time.Sleep(startupDelay)
				require.NoError(t, extract(t, p, "a", tt.payload))
				assert.InDelta(t, 500, thresholdOf(p), 1e-9)
			})
		})
	}
}

func TestExtractRejectsOtherMetricTypes(t *testing.T) {
	p := newTestPlugin(t, `{"promptLengthMetrics": ["other:prompt_tokens"]}`)
	gauge := &dto.MetricFamily{Type: dto.MetricType_GAUGE.Enum()}
	require.ErrorContains(t, extract(t, p, "a", sourcemetrics.PrometheusMetricMap{"other:prompt_tokens": gauge}), "not a histogram")
	assert.False(t, p.histogramSeen.Load())
}

func TestExtractWithoutHistogram(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newTestPlugin(t, `{}`)
		busy := func(count float64) sourcemetrics.PrometheusMetricMap {
			return sourcemetrics.PrometheusMetricMap{vllmFamily: family(0, 1000, 0, 2000, count)}
		}
		require.NoError(t, extract(t, p, "a", busy(1000)))
		time.Sleep(startupDelay)
		require.NoError(t, extract(t, p, "a", busy(1000)))
		require.InDelta(t, 1500, thresholdOf(p), 1e-9)

		// b was scraped before it served its first request, so all of them are new.
		require.NoError(t, extract(t, p, "b", sourcemetrics.PrometheusMetricMap{}))
		// A scrape without the histogram keeps the counts of a, so its old requests
		// are not new when the histogram is back.
		require.NoError(t, extract(t, p, "a", sourcemetrics.PrometheusMetricMap{}))
		for i := range 2 {
			time.Sleep(defaultUpdateInterval)
			require.NoError(t, extract(t, p, "b", sourcemetrics.PrometheusMetricMap{sglangFamily: family(0, 1000, float64(1000*(i+1)))}))
			assert.InDelta(t, 500, thresholdOf(p), 1e-9)
			require.NoError(t, extract(t, p, "a", busy(1000)))
		}
	})
}

func TestWarnsOnceWithoutHistogram(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var lines []string
		ctx := log.IntoContext(t.Context(), funcr.New(func(_, args string) { lines = append(lines, args) }, funcr.Options{}))
		p := newTestPlugin(t, `{}`)
		require.NoError(t, extract(t, p, "a", sourcemetrics.PrometheusMetricMap{}))
		endpoints := candidates(load{classLong, 0})
		p.Score(ctx, requestOf(100), endpoints)
		time.Sleep(noHistogramWarningDelay - time.Second)
		p.Score(ctx, requestOf(100), endpoints)
		assert.Empty(t, lines)
		time.Sleep(time.Second)
		p.Score(ctx, requestOf(100), endpoints)
		p.Score(ctx, requestOf(100), endpoints)
		require.Len(t, lines, 1)
		assert.Contains(t, lines[0], "metrics-data-source")
		assert.Contains(t, lines[0], sglangFamily)
	})
}

func TestScoreDuringUpdates(t *testing.T) {
	p := newTestPlugin(t, `{"updateInterval": "1ns"}`)
	endpoints := candidates(load{classShort, 0}, load{classLong, 0})
	var wg sync.WaitGroup
	for worker := range 4 {
		wg.Go(func() {
			meta := metadata(fmt.Sprintf("pod-%d", worker), nil)
			for i := range 200 {
				_ = p.Extract(t.Context(), fwkdl.PollInput[sourcemetrics.PrometheusMetricMap]{
					Payload:  sourcemetrics.PrometheusMetricMap{vllmFamily: family(0, 1000, float64(2000*(i+1)))},
					Endpoint: fwkdl.NewEndpoint(meta, nil),
				})
			}
		})
		wg.Go(func() {
			for range 200 {
				p.Score(t.Context(), requestOf(100), endpoints)
				p.tracker.countEndpoints()
			}
		})
	}
	wg.Wait()
	assert.NotZero(t, thresholdOf(p))
}
