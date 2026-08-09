/*
Copyright 2026 The Kubernetes Authors.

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

package modelaware

import (
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	compbasemetrics "k8s.io/component-base/metrics"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	metricsutil "github.com/llm-d/llm-d-router/pkg/common/observability/metrics"
	eppmetrics "github.com/llm-d/llm-d-router/pkg/epp/metrics"
)

const metricsPrefix = "model_aware"

// selectionKind labels a no-match by what the request addressed. The requested
// model or group is deliberately not a label: it is client-controlled and would
// grow the series unboundedly.
const (
	kindModel = "model"
	kindGroup = "group"
)

var noMatchTotal = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Subsystem: eppmetrics.LLMDRouterEndpointPickerSubsystem,
		Name:      metricsPrefix + "_no_match_total",
		Help: metricsutil.HelpMsgWithStability(
			"Requests whose model or group matched no endpoint and failed closed.",
			compbasemetrics.ALPHA,
		),
	},
	[]string{"plugin_type", "plugin_name", "kind"},
)

var registerMetricsOnce sync.Once

func registerMetrics() {
	registerMetricsOnce.Do(func() {
		ctrlmetrics.Registry.MustRegister(noMatchTotal)
	})
}

func recordNoMatch(pluginName string, requested selection) {
	kind := kindModel
	if requested.group != "" {
		kind = kindGroup
	}
	noMatchTotal.WithLabelValues(PluginType, pluginName, kind).Inc()
}
