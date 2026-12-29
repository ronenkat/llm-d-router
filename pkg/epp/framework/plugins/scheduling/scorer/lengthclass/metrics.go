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

	classEndpoints = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Subsystem: eppmetrics.LLMDRouterEndpointPickerSubsystem,
			Name:      "length_class_endpoints",
			Help:      metricsutil.HelpMsgWithStability("Decode endpoints scraped in the last 5 minutes, by length class.", compbasemetrics.ALPHA),
		},
		[]string{"plugin_name", "class"},
	)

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

func recordRequest(pluginName string, short, bothAllowed bool) {
	classRequests.WithLabelValues(pluginName, className(short), strconv.FormatBool(bothAllowed)).Inc()
}

func recordEndpoints(pluginName string, short, long int) {
	classEndpoints.WithLabelValues(pluginName, classShort).Set(float64(short))
	classEndpoints.WithLabelValues(pluginName, classLong).Set(float64(long))
}
