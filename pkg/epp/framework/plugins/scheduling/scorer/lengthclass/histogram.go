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
	"maps"
	"math"
	"slices"

	dto "github.com/prometheus/client_model/go"
)

// histogram maps a bucket's upper bound to the number of observations in that
// bucket alone.
type histogram map[float64]float64

// newHistogram sums every series of the family.
func newHistogram(family *dto.MetricFamily) histogram {
	h := histogram{}
	for _, metric := range family.GetMetric() {
		buckets := slices.Clone(metric.GetHistogram().GetBucket())
		slices.SortFunc(buckets, func(a, b *dto.Bucket) int {
			if a.GetUpperBound() < b.GetUpperBound() {
				return -1
			}
			return 1
		})
		var below uint64
		for _, bucket := range buckets {
			if count := bucket.GetCumulativeCount(); count >= below {
				h[bucket.GetUpperBound()] += float64(count - below)
				below = count
			}
		}
		if total := metric.GetHistogram().GetSampleCount(); total > below {
			h[math.Inf(1)] += float64(total - below)
		}
	}
	return h
}

func (h histogram) total() float64 {
	var total float64
	for _, bound := range slices.Sorted(maps.Keys(h)) { //blis:wallclock-ok sorted before the loop
		total += h[bound]
	}
	return total
}

// addSince adds the observations made since previous. A lower count than in
// previous means that the engine restarted, so all of latest is new.
func (h histogram) addSince(latest, previous histogram) {
	for _, bound := range slices.Sorted(maps.Keys(previous)) { //blis:wallclock-ok sorted before the loop
		if latest[bound] < previous[bound] {
			previous = nil
			break
		}
	}
	for _, bound := range slices.Sorted(maps.Keys(latest)) { //blis:wallclock-ok sorted before the loop
		h[bound] += latest[bound] - previous[bound]
	}
}

// percentile interpolates linearly inside the bucket that holds the rank. h must
// not be empty and p must be above 0. A rank in the +Inf bucket yields the
// highest finite bound.
func (h histogram) percentile(p float64) float64 {
	rank := p / 100 * h.total()
	var below, lower float64
	for _, bound := range slices.Sorted(maps.Keys(h)) { //blis:wallclock-ok sorted before the loop
		if math.IsInf(bound, 1) {
			break
		}
		if below+h[bound] >= rank {
			return lower + (bound-lower)*(rank-below)/h[bound]
		}
		below += h[bound]
		lower = bound
	}
	return lower
}
