package main

import (
	"testing"
	"time"
)

func TestPercentileNearestRank(t *testing.T) {
	sorted := make([]float64, 100)
	for i := range sorted {
		sorted[i] = float64(i + 1) // 1..100
	}
	cases := []struct {
		p    float64
		want float64
	}{
		{50, 50},
		{95, 95},
		{99, 99},
		{100, 100},
		{1, 1},
	}
	for _, c := range cases {
		if got := Percentile(sorted, c.p); got != c.want {
			t.Errorf("Percentile(1..100, %v) = %v, want %v", c.p, got, c.want)
		}
	}
	if got := Percentile(nil, 99); got != 0 {
		t.Errorf("Percentile(nil, 99) = %v, want 0", got)
	}
	if got := Percentile([]float64{7}, 50); got != 7 {
		t.Errorf("Percentile([7], 50) = %v, want 7", got)
	}
}

func TestSummarizeAndOverhead(t *testing.T) {
	direct := summarize([]float64{3, 1, 2}, 0, time.Second)
	if direct.N != 3 || direct.P50MS != 2 || direct.MaxMS != 3 || direct.MeanMS != 2 {
		t.Fatalf("direct summary = %+v", direct)
	}
	if direct.AchievedRPS != 3 {
		t.Fatalf("achieved rps = %v, want 3", direct.AchievedRPS)
	}
	proxied := summarize([]float64{4, 2, 3}, 1, time.Second)
	oh := overhead(direct, proxied)
	if oh.P50 != 1 || oh.P99 != 1 {
		t.Fatalf("overhead = %+v, want p50/p99 = 1", oh)
	}
	if proxied.Errors != 1 {
		t.Fatalf("errors = %d, want 1", proxied.Errors)
	}
}

func TestParseRates(t *testing.T) {
	rates, err := parseRates("100, 500,1000")
	if err != nil || len(rates) != 3 || rates[2] != 1000 {
		t.Fatalf("parseRates = %v, %v", rates, err)
	}
	for _, bad := range []string{"", "0", "-5", "abc", "100,x"} {
		if _, err := parseRates(bad); err == nil {
			t.Errorf("parseRates(%q) succeeded, want error", bad)
		}
	}
}

// TestRunArmDirectAndProxy is the harness smoke test: both arms
// answer every request with matching ids and record one raw
// latency per request. It asserts shape, not speed, so CI timing
// noise cannot flake it.
func TestRunArmDirectAndProxy(t *testing.T) {
	for _, throughProxy := range []bool{false, true} {
		st, err := runArm(throughProxy, 200, 250*time.Millisecond, 10, 1024, 4096)
		if err != nil {
			t.Fatalf("runArm(proxy=%v): %v", throughProxy, err)
		}
		if st.N != 50 || len(st.RawLatenciesMS) != 50 {
			t.Fatalf("runArm(proxy=%v) n=%d raw=%d, want 50/50", throughProxy, st.N, len(st.RawLatenciesMS))
		}
		if st.Errors != 0 {
			t.Fatalf("runArm(proxy=%v) errors=%d, want 0", throughProxy, st.Errors)
		}
		if st.P99MS < st.P50MS || st.MaxMS < st.P99MS {
			t.Fatalf("runArm(proxy=%v) percentiles out of order: %+v", throughProxy, st)
		}
		if st.AchievedRPS <= 0 {
			t.Fatalf("runArm(proxy=%v) achieved rps = %v", throughProxy, st.AchievedRPS)
		}
	}
}
