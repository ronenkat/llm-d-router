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
	"slices"
	"sync"
	"time"

	fwkdl "github.com/llm-d/llm-d-router/pkg/epp/framework/interface/datalayer"
)

const (
	// startupDelay lets every endpoint be scraped once before the first
	// threshold: a sum over some of the endpoints is biased towards their class.
	startupDelay = 30 * time.Second
	// minRequests is the fewest finished requests a threshold is computed from.
	minRequests = 1000
	// endpointExpiry is how long an endpoint counts in the endpoints gauge after
	// its last scrape.
	endpointExpiry = time.Minute
)

// series is the prompt length histogram of one metrics address.
type series struct {
	latest     histogram
	previous   histogram
	lastScrape time.Time
}

type seenEndpoint struct {
	short      bool
	lastScrape time.Time
}

// tracker computes the threshold from the histograms of all decode endpoints.
type tracker struct {
	percentile float64
	interval   time.Duration

	mu         sync.Mutex
	series     map[string]*series
	endpoints  map[string]seenEndpoint
	lastUpdate time.Time
	nextUpdate time.Time
}

func newTracker(percentile float64, interval time.Duration) *tracker {
	return &tracker{
		percentile: percentile,
		interval:   interval,
		series:     map[string]*series{},
		endpoints:  map[string]seenEndpoint{},
	}
}

// observe records one scrape and returns the number of short and long
// endpoints, and a new threshold when an update is due.
func (t *tracker) observe(meta *fwkdl.EndpointMetadata, h histogram, now time.Time) (short, long int, threshold float64, updated bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	id := meta.ID.String()
	t.endpoints[id] = seenEndpoint{short: isShort(meta), lastScrape: now}
	for _, name := range slices.Sorted(maps.Keys(t.endpoints)) { //blis:wallclock-ok sorted before the loop
		endpoint := t.endpoints[name]
		switch {
		case now.Sub(endpoint.lastScrape) > endpointExpiry:
			delete(t.endpoints, name)
		case endpoint.short:
			short++
		default:
			long++
		}
	}

	// Ranks behind one port share a scrape, which must be counted once.
	address := meta.MetricsHost
	if address == "" {
		address = id
	}
	s, ok := t.series[address]
	if !ok {
		s = &series{}
		t.series[address] = s
	}
	s.latest, s.lastScrape = h, now

	if t.nextUpdate.IsZero() {
		t.nextUpdate = now.Add(min(startupDelay, t.interval))
	}
	if now.Before(t.nextUpdate) {
		return short, long, 0, false
	}
	threshold, updated = t.update(now)
	return short, long, threshold, updated
}

// update keeps the previous counts when there are too few new requests, so they
// accumulate until the next scrape.
func (t *tracker) update(now time.Time) (float64, bool) {
	sum := histogram{}
	for _, address := range slices.Sorted(maps.Keys(t.series)) { //blis:wallclock-ok sorted before the loop
		s := t.series[address]
		sum.addSince(s.latest, s.previous)
	}
	if sum.total() < minRequests {
		return 0, false
	}
	for _, address := range slices.Sorted(maps.Keys(t.series)) { //blis:wallclock-ok sorted before the loop
		s := t.series[address]
		if s.lastScrape.Before(t.lastUpdate) {
			delete(t.series, address)
			continue
		}
		s.previous = s.latest
	}
	t.lastUpdate = now
	t.nextUpdate = now.Add(t.interval)
	return sum.percentile(t.percentile), true
}
