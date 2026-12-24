// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

// Package metrics is a tiny stdlib-only Prometheus text exporter.
package metrics

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Buckets for request duration, in seconds. Manifests answer in milliseconds;
// streamed layers can take minutes.
var buckets = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 15, 60, 300}

type histogram struct {
	counts []uint64 // one per bucket, cumulative on output
	sum    float64
	count  uint64
}

// Metrics is a tiny Prometheus text-format exporter (stdlib only).
//
// The useful one operationally is quay_virtual_repos_upstream_total{result="hit"}: it
// shows which namespace actually served each pull, so you can see when an old
// version (e.g. pipelines-1-19) has stopped receiving hits before deleting it.
type Metrics struct {
	mu        sync.Mutex
	requests  map[[2]string]uint64 // kind, code
	upstreams map[[4]string]uint64 // virtual, namespace, kind, result
	durations map[string]*histogram
	aborted   map[string]uint64    // kind -> responses cut off mid-body
	events    map[string]uint64    // named one-off counters
	results   map[[3]string]uint64 // virtual, kind, result

	inFlight    atomic.Int64
	bytesOut    atomic.Uint64
	configOK    atomic.Int64 // unix seconds of last successful config load
	configFails atomic.Uint64

	version string
	name    string // instance name, the proxy label
	started time.Time
}

// New returns an empty registry. version is reported in the build info metric.
func New(version string) *Metrics {
	return &Metrics{
		requests:  map[[2]string]uint64{},
		upstreams: map[[4]string]uint64{},
		durations: map[string]*histogram{},
		aborted:   map[string]uint64{},
		events:    map[string]uint64{},
		results:   map[[3]string]uint64{},
		version:   version,
		started:   time.Now(),
	}
}

func (m *Metrics) Request(kind string, code int) {
	m.mu.Lock()
	m.requests[[2]string{kind, strconv.Itoa(code)}]++
	m.mu.Unlock()
}

func (m *Metrics) Upstream(virtual, ns, kind, result string) {
	m.mu.Lock()
	m.upstreams[[4]string{virtual, ns, kind, result}]++
	m.mu.Unlock()
}

// Observe records how long a served request took, by kind.
func (m *Metrics) Observe(kind string, d time.Duration) {
	s := d.Seconds()
	m.mu.Lock()
	h := m.durations[kind]
	if h == nil {
		h = &histogram{counts: make([]uint64, len(buckets))}
		m.durations[kind] = h
	}
	for i, b := range buckets {
		if s <= b {
			h.counts[i]++
			break
		}
	}
	h.sum += s
	h.count++
	m.mu.Unlock()
}

// Aborted counts a response that started but did not finish (client went
// away, upstream stalled, or the stream timed out).
func (m *Metrics) Aborted(kind string) {
	m.mu.Lock()
	m.aborted[kind]++
	m.mu.Unlock()
}

// Event counts a named occurrence: shed, token_retry or rate_limit_retry.
func (m *Metrics) Event(name string) {
	m.mu.Lock()
	m.events[name]++
	m.mu.Unlock()
}

// SetName records the name of this instance.
func (m *Metrics) SetName(name string) { m.mu.Lock(); m.name = name; m.mu.Unlock() }

// Result counts the outcome of a client request: hit, not_found, auth,
// upstream_error, shed, read_only, bad_request or aborted.
func (m *Metrics) Result(virtual, kind, result string) {
	m.mu.Lock()
	m.results[[3]string{virtual, kind, result}]++
	m.mu.Unlock()
}

func (m *Metrics) InFlight(delta int64) { m.inFlight.Add(delta) }
func (m *Metrics) Bytes(n int64) {
	if n > 0 {
		m.bytesOut.Add(uint64(n))
	}
}
func (m *Metrics) ConfigLoaded(ok bool) {
	if ok {
		m.configOK.Store(time.Now().Unix())
	} else {
		m.configFails.Add(1)
	}
}

func (m *Metrics) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var b strings.Builder

	b.WriteString("# HELP quay_virtual_repos_build_info Build version of the proxy.\n# TYPE quay_virtual_repos_build_info gauge\n")
	fmt.Fprintf(&b, "quay_virtual_repos_build_info{version=%q} 1\n", m.version)
	b.WriteString("# HELP quay_virtual_repos_start_time_seconds Process start time.\n# TYPE quay_virtual_repos_start_time_seconds gauge\n")
	fmt.Fprintf(&b, "quay_virtual_repos_start_time_seconds %d\n", m.started.Unix())

	b.WriteString("# HELP quay_virtual_repos_requests_total Client requests by kind and HTTP status.\n")
	b.WriteString("# TYPE quay_virtual_repos_requests_total counter\n")
	var rk [][2]string
	for k := range m.requests {
		rk = append(rk, k)
	}
	sort.Slice(rk, func(i, j int) bool { return rk[i][0]+rk[i][1] < rk[j][0]+rk[j][1] })
	for _, k := range rk {
		fmt.Fprintf(&b, "quay_virtual_repos_requests_total{kind=%q,code=%q} %d\n", k[0], k[1], m.requests[k])
	}

	b.WriteString("# HELP quay_virtual_repos_results_total Client requests by virtual repo, kind and outcome (hit, not_found, auth, upstream_error, shed, read_only, bad_request, aborted).\n")
	b.WriteString("# TYPE quay_virtual_repos_results_total counter\n")
	var sk [][3]string
	for k := range m.results {
		sk = append(sk, k)
	}
	sort.Slice(sk, func(i, j int) bool { return strings.Join(sk[i][:], "|") < strings.Join(sk[j][:], "|") })
	for _, k := range sk {
		fmt.Fprintf(&b, "quay_virtual_repos_results_total{virtual=%q,kind=%q,result=%q} %d\n",
			k[0], k[1], k[2], m.results[k])
	}

	b.WriteString("# HELP quay_virtual_repos_upstream_total Upstream lookups by virtual repo, Quay org, kind and result (hit, miss, auth_denied, error).\n")
	b.WriteString("# TYPE quay_virtual_repos_upstream_total counter\n")
	var uk [][4]string
	for k := range m.upstreams {
		uk = append(uk, k)
	}
	sort.Slice(uk, func(i, j int) bool { return strings.Join(uk[i][:], "|") < strings.Join(uk[j][:], "|") })
	for _, k := range uk {
		fmt.Fprintf(&b, "quay_virtual_repos_upstream_total{virtual=%q,org=%q,kind=%q,result=%q} %d\n",
			k[0], k[1], k[2], k[3], m.upstreams[k])
	}

	b.WriteString("# HELP quay_virtual_repos_request_duration_seconds Time to serve a successful request, including streamed bodies.\n")
	b.WriteString("# TYPE quay_virtual_repos_request_duration_seconds histogram\n")
	for _, kind := range sortedKeys(m.durations) {
		h := m.durations[kind]
		var cum uint64
		for i, le := range buckets {
			cum += h.counts[i]
			fmt.Fprintf(&b, "quay_virtual_repos_request_duration_seconds_bucket{kind=%q,le=%q} %d\n",
				kind, strconv.FormatFloat(le, 'g', -1, 64), cum)
		}
		fmt.Fprintf(&b, "quay_virtual_repos_request_duration_seconds_bucket{kind=%q,le=\"+Inf\"} %d\n", kind, h.count)
		fmt.Fprintf(&b, "quay_virtual_repos_request_duration_seconds_sum{kind=%q} %g\n", kind, h.sum)
		fmt.Fprintf(&b, "quay_virtual_repos_request_duration_seconds_count{kind=%q} %d\n", kind, h.count)
	}

	b.WriteString("# HELP quay_virtual_repos_aborted_total Responses cut off before the body finished.\n# TYPE quay_virtual_repos_aborted_total counter\n")
	for _, k := range sortedKeys(m.aborted) {
		fmt.Fprintf(&b, "quay_virtual_repos_aborted_total{kind=%q} %d\n", k, m.aborted[k])
	}
	b.WriteString("# HELP quay_virtual_repos_events_total Internal events (shed, token_retry, rate_limit_retry).\n# TYPE quay_virtual_repos_events_total counter\n")
	for _, k := range sortedKeys(m.events) {
		fmt.Fprintf(&b, "quay_virtual_repos_events_total{event=%q} %d\n", k, m.events[k])
	}

	b.WriteString("# HELP quay_virtual_repos_in_flight_requests Registry requests being served now.\n# TYPE quay_virtual_repos_in_flight_requests gauge\n")
	fmt.Fprintf(&b, "quay_virtual_repos_in_flight_requests %d\n", m.inFlight.Load())
	b.WriteString("# HELP quay_virtual_repos_response_bytes_total Body bytes sent to clients (manifests and streamed layers).\n# TYPE quay_virtual_repos_response_bytes_total counter\n")
	fmt.Fprintf(&b, "quay_virtual_repos_response_bytes_total %d\n", m.bytesOut.Load())
	b.WriteString("# HELP quay_virtual_repos_config_last_reload_success_timestamp_seconds Last successful config load.\n# TYPE quay_virtual_repos_config_last_reload_success_timestamp_seconds gauge\n")
	fmt.Fprintf(&b, "quay_virtual_repos_config_last_reload_success_timestamp_seconds %d\n", m.configOK.Load())
	b.WriteString("# HELP quay_virtual_repos_config_reload_failures_total Config reloads rejected (bad file kept out, last good config still active).\n# TYPE quay_virtual_repos_config_reload_failures_total counter\n")
	fmt.Fprintf(&b, "quay_virtual_repos_config_reload_failures_total %d\n", m.configFails.Load())

	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	out := b.String()
	if m.name != "" {
		out = withLabel(out, "proxy", m.name)
	}
	w.Write([]byte(out))
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// withLabel adds one label to every sample line, so each series says which
// instance it came from without any scrape-side relabelling.
func withLabel(text, key, value string) string {
	label := fmt.Sprintf("%s=%q", key, value)
	var out strings.Builder
	for _, line := range strings.SplitAfter(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			out.WriteString(line)
			continue
		}
		if i := strings.Index(line, "{"); i >= 0 {
			out.WriteString(line[:i+1] + label + "," + line[i+1:])
		} else if i := strings.Index(line, " "); i >= 0 {
			out.WriteString(line[:i] + "{" + label + "}" + line[i:])
		} else {
			out.WriteString(line)
		}
	}
	return out.String()
}
