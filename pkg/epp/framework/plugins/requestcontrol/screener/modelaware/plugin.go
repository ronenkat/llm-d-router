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
	"encoding/json"
	"fmt"

	fwkplugin "github.com/llm-d/llm-d-router/pkg/epp/framework/interface/plugin"
	fwkrc "github.com/llm-d/llm-d-router/pkg/epp/framework/interface/requestcontrol"
)

// PluginType is the plugin type for model and group based endpoint selection.
const PluginType = "model-aware-router"

// Router screens candidates by the model they serve and resolves the forwarded
// model name once an endpoint is selected.
type Router struct {
	typedName   fwkplugin.TypedName
	groupPrefix string
}

var (
	_ fwkplugin.Plugin = (*Router)(nil)
	_ fwkrc.Screener   = (*Router)(nil)
	_ fwkrc.PreRequest = (*Router)(nil)
)

// Factory creates a model-aware-router. Parameters are optional; the defaults
// screen on the model field with the "auto/" group prefix.
func Factory(name string, parameters *json.Decoder, _ fwkplugin.Handle) (fwkplugin.Plugin, error) {
	if name == "" {
		name = PluginType
	}
	config := Config{}
	if parameters != nil {
		if err := parameters.Decode(&config); err != nil {
			return nil, fmt.Errorf("decode model-aware-router parameters: %w", err)
		}
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	registerMetrics()
	return newRouter(name, config), nil
}

func newRouter(name string, config Config) *Router {
	return &Router{
		typedName:   fwkplugin.TypedName{Type: PluginType, Name: name},
		groupPrefix: config.GroupPrefix,
	}
}

func (r *Router) TypedName() fwkplugin.TypedName { return r.typedName }
