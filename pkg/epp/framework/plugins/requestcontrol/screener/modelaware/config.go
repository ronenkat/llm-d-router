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

// Package modelaware provides a request-control plugin that routes by the model
// an endpoint serves.
//
// The multi-cluster router selects among cluster endpoints without knowing which
// model each one serves. This plugin closes that gap at two extension points:
//
//   - Screener: narrows the candidate set to endpoints serving the requested
//     model, by canonical name, by alias, or by group membership. Endpoints that
//     declare no model are unconstrained and always survive.
//
//   - PreRequest: rewrites the outgoing body's model field to the canonical name
//     of the model the selected endpoint serves, so an upstream server that knows
//     only its own model identifier accepts a request addressed by group or alias.
//
// A request addresses a group by prefixing the group name with Config.GroupPrefix
// (default "auto/"), for example "auto/thinking". The prefix is required because
// model identifiers routinely contain a slash, so a bare slash cannot signal the
// intent on its own.
package modelaware

import (
	"errors"
	"strings"
)

// DefaultGroupPrefix marks a request's model field as a group reference rather
// than a model identifier.
const DefaultGroupPrefix = "auto/"

// Config is the parameters block of a model-aware-router plugin.
type Config struct {
	// GroupPrefix marks a group reference in the request's model field. A model
	// field carrying this prefix selects among the endpoints whose model lists the
	// remainder as a group. Defaults to DefaultGroupPrefix.
	GroupPrefix string `json:"groupPrefix,omitempty"`
}

// Validate performs static config checks and fills in the group-prefix default.
func (c *Config) Validate() error {
	if c.GroupPrefix == "" {
		c.GroupPrefix = DefaultGroupPrefix
	}
	if strings.TrimSpace(c.GroupPrefix) != c.GroupPrefix {
		return errors.New("groupPrefix must not have leading or trailing whitespace")
	}
	return nil
}
