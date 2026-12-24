// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func scrape(m *Metrics) string {
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	return rec.Body.String()
}

func TestExporterWritesEverySeries(t *testing.T) {
	m := New("1.2.3")
	m.Request("manifest", 200)
	m.Request("manifest", 200)
	m.Request("blob", 404)
	m.Result("redhat-operators", "manifest", "hit")
	m.Upstream("redhat-operators", "ops-4.21", "manifest", "miss")
	m.Upstream("redhat-operators", "ops-4.20", "manifest", "hit")
	m.Observe("manifest", 30*time.Millisecond)
	m.Observe("manifest", 2*time.Second)
	m.Aborted("blob")
	m.Event("token_retry")
	m.InFlight(3)
	m.InFlight(-1)
	m.Bytes(1500)
	m.ConfigLoaded(true)
	m.ConfigLoaded(false)

	out := scrape(m)
	for _, want := range []string{
		`quay_virtual_repos_build_info{version="1.2.3"} 1`,
		`quay_virtual_repos_requests_total{kind="manifest",code="200"} 2`,
		`quay_virtual_repos_requests_total{kind="blob",code="404"} 1`,
		`quay_virtual_repos_results_total{virtual="redhat-operators",kind="manifest",result="hit"} 1`,
		`quay_virtual_repos_upstream_total{virtual="redhat-operators",org="ops-4.21",kind="manifest",result="miss"} 1`,
		`quay_virtual_repos_upstream_total{virtual="redhat-operators",org="ops-4.20",kind="manifest",result="hit"} 1`,
		`quay_virtual_repos_request_duration_seconds_bucket{kind="manifest",le="+Inf"} 2`,
		`quay_virtual_repos_request_duration_seconds_count{kind="manifest"} 2`,
		`quay_virtual_repos_aborted_total{kind="blob"} 1`,
		`quay_virtual_repos_events_total{event="token_retry"} 1`,
		`quay_virtual_repos_in_flight_requests 2`,
		`quay_virtual_repos_response_bytes_total 1500`,
		`quay_virtual_repos_config_reload_failures_total 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing line: %s", want)
		}
	}
	if strings.Contains(out, "quay_virtual_repos_config_last_reload_success_timestamp_seconds 0\n") {
		t.Error("a successful config load was not recorded")
	}
}

func TestHistogramBucketsAreCumulative(t *testing.T) {
	m := New("dev")
	m.Observe("blob", time.Millisecond)
	m.Observe("blob", time.Hour)
	out := scrape(m)
	var last uint64
	seen := 0
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, `quay_virtual_repos_request_duration_seconds_bucket{kind="blob"`) {
			continue
		}
		seen++
		var n uint64
		for _, c := range line[strings.LastIndex(line, " ")+1:] {
			n = n*10 + uint64(c-'0')
		}
		if n < last {
			t.Fatalf("bucket count went down: %s", line)
		}
		last = n
	}
	if seen < 3 || last != 2 {
		t.Fatalf("buckets=%d, +Inf=%d, want +Inf=2", seen, last)
	}
}

func TestInstanceNameIsAddedToEverySample(t *testing.T) {
	m := New("dev")
	m.SetName("second")
	m.Request("manifest", 200)
	for _, line := range strings.Split(strings.TrimSpace(scrape(m)), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.Contains(line, `proxy="second"`) {
			t.Fatalf("sample without the instance label: %s", line)
		}
	}
}
