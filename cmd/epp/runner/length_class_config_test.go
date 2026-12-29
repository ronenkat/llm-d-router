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

package runner

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/llm-d/llm-d-router/pkg/epp/datastore"
	extractormetrics "github.com/llm-d/llm-d-router/pkg/epp/framework/plugins/datalayer/extractor/metrics"
	"github.com/llm-d/llm-d-router/pkg/epp/framework/plugins/scheduling/scorer/lengthclass"
	runserver "github.com/llm-d/llm-d-router/pkg/epp/server"
)

// TestLengthClassReadmeConfig loads the configuration in the README of the
// length-class-scorer. Its own metrics source suppresses the default one, so the
// configuration must keep the core metrics wired.
func TestLengthClassReadmeConfig(t *testing.T) {
	readme, err := os.ReadFile("../../../pkg/epp/framework/plugins/scheduling/scorer/lengthclass/README.md")
	require.NoError(t, err)
	_, config, found := strings.Cut(string(readme), "```yaml\napiVersion:")
	require.True(t, found, "the README has no configuration")
	config, _, _ = strings.Cut(config, "```")
	config = "apiVersion:" + config

	validateConfigText(t, config)

	opts := runserver.NewOptions()
	opts.ConfigText = config
	opts.PoolName = "length-class-pool"
	opts.AllowExperimentalPlugins = true
	r := NewRunner()
	rawConfig, err := r.parseConfigurationPhaseOne(t.Context(), opts)
	require.NoError(t, err)
	ds := datastore.NewDatastore(t.Context(), r.setupMetricsCollection(opts))
	_, err = r.parseConfigurationPhaseTwo(t.Context(), rawConfig, ds, opts.RefreshMetricsInterval)
	require.NoError(t, err)

	var extractors []string
	for _, source := range rawConfig.DataLayer.Sources {
		for _, extractor := range source.Extractors {
			extractors = append(extractors, r.PluginHandle.Plugin(extractor.PluginRef).TypedName().Type)
		}
	}
	require.ElementsMatch(t, []string{extractormetrics.MetricsExtractorType, lengthclass.PluginType}, extractors)
}
