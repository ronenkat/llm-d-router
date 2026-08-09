/*
Copyright 2025 The Kubernetes Authors.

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

package datalayer

import (
	"fmt"
	"maps"
	"slices"

	"k8s.io/apimachinery/pkg/types"
)

// ID uniquely identifies an endpoint. It aliases types.NamespacedName so the identity
// can later move off the Kubernetes-specific type without churning datastore keys.
// Every discovery source must set it uniquely.
type ID = types.NamespacedName

// EndpointModel identifies the model an endpoint serves. An endpoint serves at
// most one model: an endpoint fronting models with different performance
// characteristics blends their profiles into one signal, which no scorer can
// separate back out.
//
// The zero value means the endpoint declares no model. Such an endpoint is
// unconstrained, so a discovery source that does not populate this field routes
// exactly as it did before.
type EndpointModel struct {
	// Name is the model identifier the endpoint's server expects in the request body.
	Name string `json:"name"              yaml:"name"`
	// Aliases are additional client-facing names that resolve to Name, for callers
	// that address the model by a name the server does not itself recognize.
	Aliases []string `json:"aliases,omitempty" yaml:"aliases,omitempty"`
	// Groups name the sets of interchangeable models this endpoint's model belongs
	// to, letting a caller ask for a capability instead of a specific model.
	Groups []string `json:"groups,omitempty"  yaml:"groups,omitempty"`
}

// Declared reports whether a model was configured for the endpoint.
func (m *EndpointModel) Declared() bool {
	return m != nil && m.Name != ""
}

// Serves reports whether name addresses this model, by canonical name or alias.
func (m *EndpointModel) Serves(name string) bool {
	if m == nil || name == "" {
		return false
	}
	return m.Name == name || slices.Contains(m.Aliases, name)
}

// InGroup reports whether this model belongs to group.
func (m *EndpointModel) InGroup(group string) bool {
	if m == nil || group == "" {
		return false
	}
	return slices.Contains(m.Groups, group)
}

// Clone returns a copy sharing no backing array with m.
func (m *EndpointModel) Clone() EndpointModel {
	if m == nil {
		return EndpointModel{}
	}
	return EndpointModel{
		Name:    m.Name,
		Aliases: slices.Clone(m.Aliases),
		Groups:  slices.Clone(m.Groups),
	}
}

// Equal reports whether two models are identical. Alias and group order is
// significant, matching the order the discovery source declared.
func (m *EndpointModel) Equal(other *EndpointModel) bool {
	if m == nil || other == nil {
		return m == other
	}
	return m.Name == other.Name &&
		slices.Equal(m.Aliases, other.Aliases) &&
		slices.Equal(m.Groups, other.Groups)
}

// EndpointMetadata describes an inference endpoint.
type EndpointMetadata struct {
	// ID is the endpoint's unique identity, and the datastore key.
	ID      ID
	Name    string
	Address string
	// NodeAddress is the node IP hosting this pod (pod.Status.HostIP).
	// Empty for non-Kubernetes discovery sources (e.g. file discovery).
	NodeAddress string
	Port        string
	MetricsHost string
	Labels      map[string]string
	// RankIndex is this endpoint's position in the pool's TargetPorts,
	// identifying the pod-local rank in multi-port deployments.
	RankIndex int
	// Model is the model this endpoint serves. Populated only by discovery
	// sources that carry model information; see EndpointModel.
	Model EndpointModel
}

// String returns a string representation of the endpoint.
func (epm *EndpointMetadata) String() string {
	if epm == nil {
		return ""
	}
	return fmt.Sprintf("%+v", *epm)
}

// Clone returns a full copy of the object.
func (epm *EndpointMetadata) Clone() *EndpointMetadata {
	if epm == nil {
		return nil
	}

	clonedLabels := make(map[string]string, len(epm.Labels))
	maps.Copy(clonedLabels, epm.Labels)
	return &EndpointMetadata{
		ID: types.NamespacedName{
			Name:      epm.ID.Name,
			Namespace: epm.ID.Namespace,
		},
		Name:        epm.Name,
		Address:     epm.Address,
		NodeAddress: epm.NodeAddress,
		Port:        epm.Port,
		MetricsHost: epm.MetricsHost,
		Labels:      clonedLabels,
		RankIndex:   epm.RankIndex,
		Model:       epm.Model.Clone(),
	}
}

// Equal reports whether two EndpointMetadata values describe the same endpoint
// metadata. A nil Labels map and an empty Labels map are treated as equal.
func (epm *EndpointMetadata) Equal(other *EndpointMetadata) bool {
	if epm == nil || other == nil {
		return epm == other
	}
	return epm.ID == other.ID &&
		epm.Name == other.Name &&
		epm.Address == other.Address &&
		epm.NodeAddress == other.NodeAddress &&
		epm.Port == other.Port &&
		epm.MetricsHost == other.MetricsHost &&
		epm.RankIndex == other.RankIndex &&
		epm.Model.Equal(&other.Model) &&
		maps.Equal(epm.Labels, other.Labels)
}

// GetModel returns the model this endpoint serves.
func (epm *EndpointMetadata) GetModel() EndpointModel {
	if epm == nil {
		return EndpointModel{}
	}
	return epm.Model
}

// GetRankIndex returns the rank index of this endpoint within the pool's
// TargetPorts list.
func (epm *EndpointMetadata) GetRankIndex() int {
	if epm == nil {
		return 0
	}
	return epm.RankIndex
}

// GetID returns the endpoint's unique identity.
func (epm *EndpointMetadata) GetID() ID {
	return epm.ID
}

// GetNamespacedName returns the endpoint's unique identity as a types.NamespacedName.
func (epm *EndpointMetadata) GetNamespacedName() types.NamespacedName {
	if epm == nil {
		return types.NamespacedName{}
	}
	return epm.ID
}

// GetIPAddress returns the Endpoint's IP address.
func (epm *EndpointMetadata) GetIPAddress() string {
	return epm.Address
}

// GetNodeAddress returns the IP of the node hosting this endpoint.
func (epm *EndpointMetadata) GetNodeAddress() string {
	if epm == nil {
		return ""
	}
	return epm.NodeAddress
}

// GetPort returns the Endpoint's inference port.
func (epm *EndpointMetadata) GetPort() string {
	return epm.Port
}

// GetMetricsHost returns the Endpoint's metrics host (ip:port)
func (epm *EndpointMetadata) GetMetricsHost() string {
	return epm.MetricsHost
}
