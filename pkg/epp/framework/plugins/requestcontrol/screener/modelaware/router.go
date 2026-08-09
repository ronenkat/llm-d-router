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
	"context"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/log"

	logutil "github.com/llm-d/llm-d-router/pkg/common/observability/logging"
	fwkdl "github.com/llm-d/llm-d-router/pkg/epp/framework/interface/datalayer"
	fwksched "github.com/llm-d/llm-d-router/pkg/epp/framework/interface/scheduling"
)

// modelBodyField is the request-body field naming the model, across every
// supported API dialect.
const modelBodyField = "model"

// selection is the model or group a request addresses. At most one field is set;
// both are empty when the request names no model, which leaves the plugin inert.
type selection struct {
	name  string
	group string
}

func (s selection) empty() bool { return s.name == "" && s.group == "" }

// requested resolves what the request addresses. TargetModel is preferred over
// the body's incoming name: the director has already applied any weighted model
// rewrite to it and written it into the payload, so it is the name the upstream
// would otherwise receive.
func (r *Router) requested(request *fwksched.InferenceRequest) selection {
	if request == nil {
		return selection{}
	}
	model := request.TargetModel
	if model == "" && request.Body != nil {
		model = request.Body.Model
	}
	if group, isGroup := strings.CutPrefix(model, r.groupPrefix); isGroup && group != "" {
		return selection{group: group}
	}
	return selection{name: model}
}

// Screen narrows the candidates to endpoints that serve the requested model or a
// model in the requested group. An endpoint declaring no model is unconstrained,
// so a pool that has not adopted model metadata routes as it did before.
//
// An empty result fails the request with 503 rather than substituting a model the
// caller did not ask for.
func (r *Router) Screen(ctx context.Context, request *fwksched.InferenceRequest, endpoints []fwksched.Endpoint) []fwksched.Endpoint {
	requested := r.requested(request)
	if requested.empty() {
		return endpoints
	}

	kept := make([]fwksched.Endpoint, 0, len(endpoints))
	for _, endpoint := range endpoints {
		if endpoint == nil || endpoint.GetMetadata() == nil {
			continue
		}
		model := &endpoint.GetMetadata().Model
		if !model.Declared() || model.Serves(requested.name) || model.InGroup(requested.group) {
			kept = append(kept, endpoint)
		}
	}

	if len(kept) == 0 {
		recordNoMatch(r.typedName.Name, requested)
		log.FromContext(ctx).V(logutil.DEBUG).Info("no endpoint serves the requested model",
			"plugin", r.typedName, "model", requested.name, "group", requested.group)
	}
	return kept
}

// PreRequest resolves the forwarded model name to the canonical name of the model
// the selected endpoint serves, so a caller may address it by group or alias while
// the upstream server sees only the identifier it recognizes.
//
// The write is byte-for-byte what OpenAIParser.RewriteModelName performs: the
// director re-serializes the payload after PreRequest returns, and PayloadMap.AsMap
// hands back the live map rather than a copy.
func (r *Router) PreRequest(ctx context.Context, request *fwksched.InferenceRequest, result *fwksched.SchedulingResult) error {
	requested := r.requested(request)
	if requested.empty() || request.Body == nil || request.Body.Payload == nil {
		return nil
	}
	metadata := primaryEndpoint(result)
	if metadata == nil {
		return nil
	}
	model := metadata.GetModel()
	if !model.Declared() || model.Name == requested.name {
		return nil
	}
	payload, ok := request.Body.Payload.AsMap()
	if !ok {
		// Proto and raw payloads are forwarded unchanged, so there is nothing to rewrite.
		return nil
	}

	payload[modelBodyField] = model.Name
	// Keep the request's target model consistent with the body it now carries, for
	// plugins that read it on the response path. The director's own
	// TargetModelName is untouched, so the client's response reports the model
	// that actually served the request.
	request.TargetModel = model.Name

	log.FromContext(ctx).V(logutil.DEBUG).Info("resolved request model to the selected endpoint's model",
		"plugin", r.typedName, "requestedModel", requested.name, "requestedGroup", requested.group, "model", model.Name)
	return nil
}

// primaryEndpoint returns the metadata of the endpoint the primary profile chose.
func primaryEndpoint(result *fwksched.SchedulingResult) *fwkdl.EndpointMetadata {
	if result == nil {
		return nil
	}
	primary := result.ProfileResults[result.PrimaryProfileName]
	if primary == nil || len(primary.TargetEndpoints) == 0 || primary.TargetEndpoints[0] == nil {
		return nil
	}
	return primary.TargetEndpoints[0].GetMetadata()
}
