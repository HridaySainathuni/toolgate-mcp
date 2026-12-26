// Command loadgen measures proxy overhead against a direct
// connection to the same fixture upstream, at several offered
// load levels, and writes raw per-request latencies as JSON.
//
// Both arms run in this process over OS pipes (the stdio shape):
// direct is client <-> fixture upstream, proxy is client <->
// ToolGate proxy (all stages off, no OTel provider configured, so
// spans are no-ops) <-> the same fixture upstream. Requests are
// pipelined tools/call messages with unique ids, paced at the
// offered rate; latency is send time to matching response read.
//
// This is not the DESIGN.md overhead target measurement (1,000
// req/s sustained 60 s over the streamable HTTP transport, with
// proxy CPU/RSS): the HTTP transport is not built yet, and an
// in-process run cannot separate proxy CPU from client/upstream
// CPU. The numbers here are stdio forwarding overhead at the
// stated rates and durations, labelled as such in the output.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/HridaySainathuni/toolgate-mcp/internal/proxy"
)

// Stats summarizes one arm's per-request latencies, in ms.
type Stats struct {
	N           int     `json:"n"`
	Errors      int     `json:"errors"`
	WallSeconds float64 `json:"wall_seconds"`
	AchievedRPS float64 `json:"achieved_rps"`
	MeanMS      float64 `json:"mean_ms"`
	P50MS       float64 `json:"p50_ms"`
	P95MS       float64 `json:"p95_ms"`
	P99MS       float64 `json:"p99_ms"`
	MaxMS       float64 `json:"max_ms"`
	// RawLatenciesMS is every measured request latency, in
	// response-arrival order. Raw data ships with the summary so
	// percentiles can be recomputed, not trusted.
	RawLatenciesMS []float64 `json:"raw_latencies_ms"`
}

// OverheadMS is proxy minus direct, per percentile. The arms are
// separate runs, so this is a difference of percentiles, not a
// percentile of paired per-request differences.
type OverheadMS struct {
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	P99 float64 `json:"p99"`
}

type Level struct {
	OfferedRPS int        `json:"offered_rps"`
	Direct     Stats      `json:"direct"`
	Proxy      Stats      `json:"proxy"`
	OverheadMS OverheadMS `json:"overhead_ms_proxy_minus_direct"`
}

type Report struct {
	Benchmark string `json:"benchmark"`
	Note      string `json:"note"`
	Date      string `json:"date"`
	GoVersion string `json:"go_version"`
	Platform  string `json:"platform"`
	GitRev    string `json:"git_rev,omitempty"`
	Config    struct {
		Rates         []int   `json:"rates_rps"`
		DurationSec   float64 `json:"duration_seconds_per_arm"`
		Warmup        int     `json:"warmup_requests_per_arm"`
		ArgBytes      int     `json:"argument_bytes"`
		ResultBytes   int     `json:"result_bytes"`
		Transport     string  `json:"transport"`
		ProxyStages   string  `json:"proxy_stages"`
		PercentileDef string  `json:"percentile_definition"`
	} `json:"config"`
	Target struct {
		Description string  `json:"description"`
		P99AddedMS  float64 `json:"p99_added_ms_under"`
		Status      string  `json:"status"`
	} `json:"target"`
	Levels []Level `json:"levels"`
}

// Percentile returns the nearest-rank percentile of sorted values:
// the smallest value at or above p percent of the data.
func Percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(math.Ceil(p / 100 * float64(len(sorted))))
	if rank < 1 {
		rank = 1
	}
	if rank > len(sorted) {
		rank = len(sorted)
	}
	return sorted[rank-1]
}

func summarize(latenciesMS []float64, errors int, wall time.Duration) Stats {
	sorted := append([]float64(nil), latenciesMS...)
	sort.Float64s(sorted)
	st := Stats{
		N:              len(latenciesMS),
		Errors:         errors,
		WallSeconds:    wall.Seconds(),
		RawLatenciesMS: latenciesMS,
	}
	if wall > 0 {
		st.AchievedRPS = float64(len(latenciesMS)) / wall.Seconds()
	}
	if len(sorted) == 0 {
		return st
	}
	sum := 0.0
	for _, v := range sorted {
		sum += v
	}
	st.MeanMS = sum / float64(len(sorted))
	st.P50MS = Percentile(sorted, 50)
	st.P95MS = Percentile(sorted, 95)
	st.P99MS = Percentile(sorted, 99)
	st.MaxMS = sorted[len(sorted)-1]
	return st
}

func overhead(direct, proxied Stats) OverheadMS {
	return OverheadMS{
		P50: proxied.P50MS - direct.P50MS,
		P95: proxied.P95MS - direct.P95MS,
		P99: proxied.P99MS - direct.P99MS,
	}
}

func parseRates(s string) ([]int, error) {
	var rates []int
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		n, err := strconv.Atoi(part)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("invalid rate %q: want positive integers, comma-separated", part)
		}
		rates = append(rates, n)
	}
	if len(rates) == 0 {
		return nil, fmt.Errorf("no rates given")
	}
	return rates, nil
}

// fixtureUpstream answers every request with a fixed-size result,
// echoing the request id. It is the same code in both arms.
func fixtureUpstream(in io.Reader, out io.Writer, resultBytes int, done chan<- struct{}) {
	defer close(done)
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64<<10), proxy.DefaultMaxMessageBytes)
	w := bufio.NewWriter(out)
	suffix := `,"result":{"content":[{"type":"text","text":"` +
		strings.Repeat("b", resultBytes) + `"}]}}` + "\n"
	for sc.Scan() {
		var env struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(sc.Bytes(), &env); err != nil {
			continue
		}
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d%s`, env.ID, suffix)
		_ = w.Flush()
	}
}

type responseEvent struct {
	id     int64
	recvAt time.Time
	err    error
}

// arm is one wired-up client endpoint: either straight to the
// fixture upstream or through the proxy.
type arm struct {
	toServer   *os.File // client writes requests
	fromServer *os.File // client reads responses
	closers    []*os.File
	cancel     context.CancelFunc
	events     chan responseEvent
}

func newArm(throughProxy bool, resultBytes int) (*arm, error) {
	a := &arm{events: make(chan responseEvent, 4096)}
	pipe := func() (*os.File, *os.File, error) {
		r, w, err := os.Pipe()
		if err == nil {
			a.closers = append(a.closers, r, w)
		}
		return r, w, err
	}
	upstreamInR, upstreamInW, err := pipe() // -> upstream
	if err != nil {
		return nil, err
	}
	upstreamOutR, upstreamOutW, err := pipe() // upstream ->
	if err != nil {
		return nil, err
	}
	upDone := make(chan struct{})
	go fixtureUpstream(upstreamInR, upstreamOutW, resultBytes, upDone)

	if throughProxy {
		clientInR, clientInW, err := pipe()
		if err != nil {
			return nil, err
		}
		clientOutR, clientOutW, err := pipe()
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithCancel(context.Background())
		a.cancel = cancel
		p := &proxy.Proxy{
			Logger:          slog.New(slog.NewJSONHandler(io.Discard, nil)),
			MaxMessageBytes: proxy.DefaultMaxMessageBytes,
		}
		go func() { _ = p.Serve(ctx, clientInR, clientOutW, upstreamOutR, upstreamInW) }()
		a.toServer = clientInW
		a.fromServer = clientOutR
	} else {
		a.toServer = upstreamInW
		a.fromServer = upstreamOutR
	}

	go func() {
		sc := bufio.NewScanner(a.fromServer)
		sc.Buffer(make([]byte, 0, 64<<10), proxy.DefaultMaxMessageBytes)
		for sc.Scan() {
			var env struct {
				ID int64 `json:"id"`
			}
			if err := json.Unmarshal(sc.Bytes(), &env); err != nil {
				a.events <- responseEvent{err: err, recvAt: time.Now()}
				continue
			}
			a.events <- responseEvent{id: env.ID, recvAt: time.Now()}
		}
	}()
	return a, nil
}

func (a *arm) close() {
	if a.cancel != nil {
		a.cancel()
	}
	for _, f := range a.closers {
		_ = f.Close()
	}
}

// runPhase sends n pipelined requests paced at rate req/s (rate
// <= 0 sends as fast as the pipe accepts) starting at idBase, and
// returns per-request latencies in ms and the error count.
func (a *arm) runPhase(n, rate int, idBase int64, argBytes int) ([]float64, int, time.Duration, error) {
	arg := strings.Repeat("a", argBytes)
	var mu sync.Mutex
	starts := make(map[int64]time.Time, n)
	sendErr := make(chan error, 1)
	phaseStart := time.Now()
	go func() {
		w := bufio.NewWriter(a.toServer)
		interval := time.Duration(0)
		if rate > 0 {
			interval = time.Second / time.Duration(rate)
		}
		for i := 0; i < n; i++ {
			if interval > 0 {
				deadline := phaseStart.Add(time.Duration(i) * interval)
				if d := time.Until(deadline); d > 0 {
					time.Sleep(d)
				}
			}
			id := idBase + int64(i)
			mu.Lock()
			starts[id] = time.Now()
			mu.Unlock()
			req := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"echo","arguments":{"x":"%s"}}}`+"\n", id, arg)
			if _, err := w.WriteString(req); err != nil {
				sendErr <- err
				return
			}
			if err := w.Flush(); err != nil {
				sendErr <- err
				return
			}
		}
		sendErr <- nil
	}()

	latencies := make([]float64, 0, n)
	errs := 0
	timeout := time.NewTimer(60 * time.Second)
	defer timeout.Stop()
	for len(latencies)+errs < n {
		select {
		case ev := <-a.events:
			if ev.err != nil {
				errs++
				continue
			}
			mu.Lock()
			start, ok := starts[ev.id]
			if ok {
				delete(starts, ev.id)
			}
			mu.Unlock()
			if !ok {
				errs++
				continue
			}
			latencies = append(latencies, float64(ev.recvAt.Sub(start).Microseconds())/1000.0)
		case <-timeout.C:
			return latencies, errs, time.Since(phaseStart),
				fmt.Errorf("timed out: %d/%d responses (%d errors)", len(latencies), n, errs)
		}
	}
	wall := time.Since(phaseStart)
	if err := <-sendErr; err != nil {
		return latencies, errs, wall, fmt.Errorf("send: %w", err)
	}
	return latencies, errs, wall, nil
}

// runArm runs warmup (discarded, unpaced) then one measured phase
// at the offered rate for duration.
func runArm(throughProxy bool, rate int, duration time.Duration, warmup, argBytes, resultBytes int) (Stats, error) {
	a, err := newArm(throughProxy, resultBytes)
	if err != nil {
		return Stats{}, err
	}
	defer a.close()
	if warmup > 0 {
		if _, _, _, err := a.runPhase(warmup, 0, 1, argBytes); err != nil {
			return Stats{}, fmt.Errorf("warmup: %w", err)
		}
	}
	n := int(float64(rate) * duration.Seconds())
	if n < 1 {
		n = 1
	}
	latencies, errs, wall, err := a.runPhase(n, rate, int64(warmup)+1, argBytes)
	if err != nil {
		return Stats{}, err
	}
	return summarize(latencies, errs, wall), nil
}

func gitRev() string {
	out, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func main() {
	ratesFlag := flag.String("rates", "100,500,1000,2000", "offered load levels, req/s, comma-separated")
	duration := flag.Duration("duration", 3*time.Second, "measured duration per arm per level")
	warmup := flag.Int("warmup", 200, "warmup requests per arm (discarded)")
	argBytes := flag.Int("arg-bytes", 1024, "tools/call argument size in bytes (DESIGN.md: 1 KiB)")
	resultBytes := flag.Int("result-bytes", 4096, "fixture result text size in bytes (DESIGN.md: 4 KiB)")
	out := flag.String("out", "", "raw JSON results path (required)")
	flag.Parse()

	if *out == "" {
		fmt.Fprintln(os.Stderr, "-out is required")
		os.Exit(2)
	}
	rates, err := parseRates(*ratesFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if *duration <= 0 || *warmup < 0 || *argBytes < 0 || *resultBytes < 0 {
		fmt.Fprintln(os.Stderr, "duration must be > 0; warmup/arg-bytes/result-bytes must be >= 0")
		os.Exit(2)
	}

	report := Report{
		Benchmark: "proxy_overhead_vs_direct_by_load_level",
		Note: "In-process over OS pipes (stdio shape), pipelined tools/call, " +
			"same fixture upstream in both arms, all proxy stages off and no " +
			"OTel provider configured (spans are no-ops). Not the DESIGN.md " +
			"target measurement: that is 1,000 req/s sustained 60 s over the " +
			"streamable HTTP transport with proxy CPU/RSS, which waits for " +
			"the HTTP transport. Overhead is a difference of percentiles " +
			"between separate direct/proxy runs, not paired per request.",
		Date:      time.Now().Format("2006-01-02"),
		GoVersion: runtime.Version(),
		Platform:  runtime.GOOS + "/" + runtime.GOARCH,
		GitRev:    gitRev(),
	}
	report.Config.Rates = rates
	report.Config.DurationSec = duration.Seconds()
	report.Config.Warmup = *warmup
	report.Config.ArgBytes = *argBytes
	report.Config.ResultBytes = *resultBytes
	report.Config.Transport = "stdio (OS pipes, in-process)"
	report.Config.ProxyStages = "all off; tracing no-op (no OTel provider)"
	report.Config.PercentileDef = "nearest-rank"
	report.Target.Description = "DESIGN.md: p99 added latency under 3 ms at 1,000 req/s sustained 60 s over streamable HTTP, 1 KiB arguments, 4 KiB result, plus proxy CPU/RSS"
	report.Target.P99AddedMS = 3
	report.Target.Status = "not yet measured under target conditions; this run is the stdio short-duration version"

	for _, rate := range rates {
		direct, err := runArm(false, rate, *duration, *warmup, *argBytes, *resultBytes)
		if err != nil {
			fmt.Fprintf(os.Stderr, "direct arm at %d rps: %v\n", rate, err)
			os.Exit(1)
		}
		proxied, err := runArm(true, rate, *duration, *warmup, *argBytes, *resultBytes)
		if err != nil {
			fmt.Fprintf(os.Stderr, "proxy arm at %d rps: %v\n", rate, err)
			os.Exit(1)
		}
		level := Level{
			OfferedRPS: rate,
			Direct:     direct,
			Proxy:      proxied,
			OverheadMS: overhead(direct, proxied),
		}
		report.Levels = append(report.Levels, level)
		fmt.Printf("%5d rps offered | direct p50 %.3f ms p99 %.3f ms (%.0f rps achieved) | proxy p50 %.3f ms p99 %.3f ms (%.0f rps achieved) | overhead p50 %+.3f ms p99 %+.3f ms\n",
			rate, direct.P50MS, direct.P99MS, direct.AchievedRPS,
			proxied.P50MS, proxied.P99MS, proxied.AchievedRPS,
			level.OverheadMS.P50, level.OverheadMS.P99)
	}

	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(*out, append(data, '\n'), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("raw JSON: %s\n", *out)
}
