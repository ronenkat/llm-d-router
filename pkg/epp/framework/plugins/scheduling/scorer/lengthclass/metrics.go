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
	"errors"
	"fmt"
	"strconv"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	compbasemetrics "k8s.io/component-base/metrics"

	metricsutil "github.com/llm-d/llm-d-router/pkg/common/observability/metrics"
	eppmetrics "github.com/llm-d/llm-d-router/pkg/epp/metrics"
)

var (
	thresholdTokens = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Subsystem: eppmetrics.LLMDRouterEndpointPickerSubsystem,
			Name:      "length_class_threshold_tokens",
			Help:      metricsutil.HelpMsgWithStability("Longest prompt, in tokens, that the length-class scorer treats as short.", compbasemetrics.ALPHA),
		},
		[]string{"plugin_name"},
	)

	classEndpoints = newEndpointCollector()

	classRequests = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Subsystem: eppmetrics.LLMDRouterEndpointPickerSubsystem,
			Name:      "length_class_requests_total",
			Help:      metricsutil.HelpMsgWithStability("Requests scored by the length-class scorer, by request class and whether both endpoint classes were allowed.", compbasemetrics.ALPHA),
		},
		[]string{"plugin_name", "request_class", "both_allowed"},
	)
)

// registerMetrics tolerates repeated registration, so several instances of the
// plugin share the collectors. A nil registerer leaves the metrics unexported.
func registerMetrics(registerer prometheus.Registerer) error {
	if registerer == nil {
		return nil
	}
	for _, collector := range []prometheus.Collector{thresholdTokens, classEndpoints, classRequests} {
		if err := registerer.Register(collector); err != nil {
			var alreadyRegistered prometheus.AlreadyRegisteredError
			if errors.As(err, &alreadyRegistered) && alreadyRegistered.ExistingCollector == collector {
				continue
			}
			return fmt.Errorf("register length-class metric: %w", err)
		}
	}
	return nil
}

func recordRequest(pluginName, class string, bothAllowed bool) {
	classRequests.WithLabelValues(pluginName, class, strconv.FormatBool(bothAllowed)).Inc()
}

// endpointCollector counts the endpoints of each plugin instance when Prometheus
// collects them, so the counts stay current when no scrape arrives.
type endpointCollector struct {
	endpoints *prometheus.Desc

	mu       sync.Mutex
	trackers map[string]*tracker // by plugin name
}

func newEndpointCollector() *endpointCollector {
	return &endpointCollector{
		endpoints: prometheus.NewDesc(
			prometheus.BuildFQName("", eppmetrics.LLMDRouterEndpointPickerSubsystem, "length_class_endpoints"),
			metricsutil.HelpMsgWithStability("Decode endpoints scraped in the last 5 minutes, by length class.", compbasemetrics.ALPHA),
			[]string{"plugin_name", "class"}, nil),
		trackers: map[string]*tracker{},
	}
}

// add reports the endpoints of t, which replaces an earlier instance of the plugin.
func (c *endpointCollector) add(pluginName string, t *tracker) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.trackers[pluginName] = t
}

// Describe implements prometheus.Collector.
func (c *endpointCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.endpoints
}

// Collect implements prometheus.Collector.
func (c *endpointCollector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for pluginName, t := range c.trackers {
		short, long := t.countEndpoints()
		ch <- prometheus.MustNewConstMetric(c.endpoints, prometheus.GaugeValue, float64(short), pluginName, classShort)
		ch <- prometheus.MustNewConstMetric(c.endpoints, prometheus.GaugeValue, float64(long), pluginName, classLong)
	}
}
