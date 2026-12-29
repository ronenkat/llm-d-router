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
	"math"
	"slices"

	dto "github.com/prometheus/client_model/go"
)

// bucket is the range of values above lower and up to upper.
type bucket struct{ lower, upper float64 }

// histogram maps a bucket to the number of observations in that bucket alone.
// Buckets keep both bounds, because engines with different bounds can be summed.
type histogram map[bucket]float64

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
		var lower float64
		for _, b := range buckets {
			if count := b.GetCumulativeCount(); count >= below {
				h[bucket{lower, b.GetUpperBound()}] += float64(count - below)
				below = count
			}
			lower = b.GetUpperBound()
		}
		if total := metric.GetHistogram().GetSampleCount(); total > below {
			h[bucket{lower, math.Inf(1)}] += float64(total - below)
		}
	}
	return h
}

func (h histogram) total() float64 {
	var total float64
	for _, count := range h {
		total += count
	}
	return total
}

// addSince adds the observations made since previous. A lower count than in
// previous means that the engine restarted, so all of latest is new.
func (h histogram) addSince(latest, previous histogram) {
	for b, count := range previous {
		if latest[b] < count {
			previous = nil
			break
		}
	}
	for b, count := range latest {
		h[b] += count - previous[b]
	}
}

// percentile interpolates linearly inside the buckets that hold the rank. h must
// not be empty and p must be above 0. A rank in the +Inf bucket yields the
// highest finite bound.
func (h histogram) percentile(p float64) float64 {
	rank := p / 100 * h.total()
	bounds := make([]float64, 0, 2*len(h))
	for b := range h {
		bounds = append(bounds, b.lower, b.upper)
	}
	slices.Sort(bounds)
	var below, lower float64
	for _, bound := range slices.Compact(bounds) {
		if math.IsInf(bound, 1) {
			break
		}
		upTo := h.countUpTo(bound)
		if upTo >= rank && upTo > below {
			return lower + (bound-lower)*(rank-below)/(upTo-below)
		}
		below, lower = upTo, bound
	}
	return lower
}

// countUpTo estimates the number of observations up to a finite value, taking
// those of a bucket as evenly spread. The +Inf bucket counts as above any value.
func (h histogram) countUpTo(value float64) float64 {
	var total float64
	for b, count := range h {
		switch {
		case value >= b.upper:
			total += count
		case value > b.lower && !math.IsInf(b.upper, 1):
			total += count * (value - b.lower) / (b.upper - b.lower)
		}
	}
	return total
}
