// Package metrics is a small hand-rolled Prometheus exposition, to avoid the
// client-library dependency.
package metrics

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// latencyBuckets are in seconds. A streamed completion can run for minutes.
var latencyBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300}

// overheadBuckets measure the gateway's own work, normally tens of
// microseconds. The top is far above that, to show slow requests.
var overheadBuckets = []float64{
	0.0001, 0.00025, 0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 1,
}

// Label names of each keyed family, in the order their values are joined.
var (
	requestLabels = []string{"model", "org", "status"}
	modelLabels   = []string{"model", "org"}
	filterLabels  = []string{"filter", "org", "outcome", "shadow"}
	routerLabels  = []string{"router", "step", "org", "outcome", "destination"}
	// A tool's name is not a label: a client can send any name, and series are
	// never cleaned up.
	toolLabels = []string{"server", "org", "outcome"}
	// The deployment's provider keys, as the transport sees them and as
	// they are billed. Only the provider, so the two can be compared.
	keyCallLabels   = []string{"provider", "outcome"}
	keyBytesLabels  = []string{"provider", "direction"}
	billedLabels    = []string{"provider"}
	billedTokLabels = []string{"provider", "type"}
	checkLabels     = []string{"provider", "check"}
	// A field's name comes from the provider, not the client, and is cut
	// short; see UsageUnknownField.
	fieldLabels = []string{"provider", "field"}
)

// maxFieldLabel caps a field name used as a label.
const maxFieldLabel = 64

type series struct {
	count atomic.Int64
	sum   atomic.Int64 // tokens or micro-units, for counters that carry a value
	// micros is the histogram's sum, in microseconds so it stays an integer.
	micros  atomic.Int64
	buckets []float64
	hist    []atomic.Int64
}

func (s *series) observe(seconds float64, sum int64) {
	s.count.Add(1)
	s.sum.Add(sum)
	s.micros.Add(int64(seconds * 1e6))
	i, _ := slices.BinarySearch(s.buckets, seconds)
	s.hist[i].Add(1)
}

// Registry collects the gateway's counters.
type Registry struct {
	mu sync.RWMutex
	// Keyed maps hold label values joined by NUL, in label-name order.
	requests map[string]*series
	inflight atomic.Int64
	// rlFallback counts rate-limit decisions made locally because Redis was
	// unreachable. Above zero, the limits bind per replica.
	rlFallback   atomic.Int64
	upstreamErrs map[string]*series
	overhead     map[string]*series
	// A filter's cost and refusals hide inside the request's series, so it has
	// its own families to alert on.
	filters map[string]*series
	// The destination is a label: the split between them is a router's point.
	routers map[string]*series
	tools   map[string]*series
	// keyCalls and keyBytes count what went out on the deployment's provider
	// keys, below the gateway's own metering. billedCalls and billedTokens
	// are what was billed for them. A gap between the two is a call nobody
	// pays for.
	keyCalls     map[string]*series
	keyBytes     map[string]*series
	billedCalls  map[string]*series
	billedTokens map[string]*series
	// The usage records of those calls: checks that failed, fields nobody
	// told the gateway about, and calls billed as an estimate.
	usageChecks    map[string]*series
	unknownFields  map[string]*series
	usageEstimated map[string]*series
	// recorder is the usage recorder, read at each scrape. Lost usage is
	// lost billing, so it is the first thing to alert on.
	recorder Recorder
}

// Recorder is what the usage recorder reports about itself.
type Recorder interface {
	Dropped() int64
	Failing() bool
}

func New() *Registry {
	return &Registry{
		requests:     make(map[string]*series),
		upstreamErrs: make(map[string]*series),
		overhead:     make(map[string]*series),
		filters:      make(map[string]*series),
		routers:      make(map[string]*series),
		tools:        make(map[string]*series),
		keyCalls:     make(map[string]*series),
		keyBytes:     make(map[string]*series),
		billedCalls:  make(map[string]*series),
		billedTokens: make(map[string]*series),

		usageChecks:    make(map[string]*series),
		unknownFields:  make(map[string]*series),
		usageEstimated: make(map[string]*series),
	}
}

// seriesIn finds the series for one label set. It takes the write lock only
// for a new set.
func (r *Registry) seriesIn(m map[string]*series, buckets []float64, values ...string) *series {
	key := strings.Join(values, "\x00")
	r.mu.RLock()
	v, ok := m[key]
	r.mu.RUnlock()
	if ok {
		return v
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if v, ok = m[key]; ok {
		return v
	}
	v = &series{buckets: buckets, hist: make([]atomic.Int64, len(buckets)+1)}
	m[key] = v
	return v
}

// Observe records one finished request.
func (r *Registry) Observe(model, org string, status int, seconds float64, tokens int) {
	r.seriesIn(r.requests, latencyBuckets, model, org, strconv.Itoa(status)).
		observe(seconds, int64(tokens))
}

// Overhead records the time the gateway itself added, from reading the body to
// the upstream call, since request duration is mostly model time. Filters and
// routers have their own metrics. Refusals are not recorded.
func (r *Registry) Overhead(model, org string, seconds float64) {
	r.seriesIn(r.overhead, overheadBuckets, model, org).observe(seconds, 0)
}

// FilterRun records one filter's pass over one request. shadow is a label, to
// compare a filter before and after it was enforced.
func (r *Registry) FilterRun(filter, org, outcome string, shadow bool,
	seconds float64, micros int64,
) {
	r.seriesIn(r.filters, latencyBuckets, filter, org, outcome, strconv.FormatBool(shadow)).
		observe(seconds, micros)
}

// RouterRun records one route step's decision. dest is empty when the
// request went nowhere.
func (r *Registry) RouterRun(router, step, org, outcome, dest string,
	seconds float64, micros int64,
) {
	r.seriesIn(r.routers, latencyBuckets, router, step, org, outcome, dest).
		observe(seconds, micros)
}

// ToolCall records one MCP tool call through the gateway.
func (r *Registry) ToolCall(server, org, outcome string, seconds float64) {
	r.seriesIn(r.tools, latencyBuckets, server, org, outcome).observe(seconds, 0)
}

// UpstreamError records one failed attempt at a model: unreachable, too slow
// to answer, or a 5xx a router moved past. The org is a label because an alias
// is only unique inside one organisation.
func (r *Registry) UpstreamError(model, org string) {
	r.seriesIn(r.upstreamErrs, nil, model, org).count.Add(1)
}

// KeyCall records one call on the deployment's key at provider, by how it
// ended: answered, refused (4xx) or failed (5xx, or no answer).
func (r *Registry) KeyCall(provider, outcome string) {
	r.seriesIn(r.keyCalls, nil, provider, outcome).count.Add(1)
}

// KeyBytes records the bytes of one call on the deployment's key: the
// request's as sent, the answer's as received.
func (r *Registry) KeyBytes(provider string, sent, received int64) {
	r.seriesIn(r.keyBytes, nil, provider, "sent").sum.Add(sent)
	r.seriesIn(r.keyBytes, nil, provider, "received").sum.Add(received)
}

// Billed records one bill line for a call on the deployment's key at
// provider. input includes cached and cache-write tokens.
func (r *Registry) Billed(provider string, input, output int) {
	r.seriesIn(r.billedCalls, nil, provider).count.Add(1)
	r.seriesIn(r.billedTokens, nil, provider, "input").sum.Add(int64(input))
	r.seriesIn(r.billedTokens, nil, provider, "output").sum.Add(int64(output))
}

// UsageCheck records a usage record on the deployment's key at provider that
// failed check.
func (r *Registry) UsageCheck(provider, check string) {
	r.seriesIn(r.usageChecks, nil, provider, check).count.Add(1)
}

// UsageUnknownField records a usage record at provider with a field the
// gateway does not know.
func (r *Registry) UsageUnknownField(provider, field string) {
	if len(field) > maxFieldLabel {
		field = field[:maxFieldLabel]
	}
	r.seriesIn(r.unknownFields, nil, provider, field).count.Add(1)
}

// UsageEstimated records a call on the deployment's key at provider billed
// the most it may have used, for lack of a usable usage record.
func (r *Registry) UsageEstimated(provider string) {
	r.seriesIn(r.usageEstimated, nil, provider).count.Add(1)
}

// WatchRecorder reads rec's drops and failures at every scrape.
func (r *Registry) WatchRecorder(rec Recorder) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recorder = rec
}

// RateLimitFallback records an admission or token charge that Redis could not
// answer.
func (r *Registry) RateLimitFallback() { r.rlFallback.Add(1) }

// InflightAdd tracks concurrent upstream requests, to show saturation.
func (r *Registry) InflightAdd(n int64) { r.inflight.Add(n) }

// Write renders the exposition format. It renders into memory first, so a
// slow reader never holds the lock and stalls requests.
func (r *Registry) Write(w io.Writer) {
	var buf bytes.Buffer
	r.render(&buf)
	_, _ = w.Write(buf.Bytes())
}

func (s *series) countValue() int64 { return s.count.Load() }
func (s *series) sumValue() int64   { return s.sum.Load() }

func (r *Registry) render(w io.Writer) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	requests := keyed{w: w, labels: requestLabels, m: r.requests}
	requests.counter("keera_requests_total", "Inference requests handled by the gateway.",
		(*series).countValue)
	requests.counter("keera_tokens_total", "Input plus output tokens.",
		(*series).sumValue)
	requests.histogram("keera_request_duration_seconds", "Wall time of an inference request.")

	upstream := keyed{w: w, labels: modelLabels, m: r.upstreamErrs}
	upstream.counter("keera_upstream_errors_total",
		"Failed attempts at a model: a backend not reached or too slow to answer, or a 5xx a router moved past.",
		(*series).countValue)

	header(w, "keera_ratelimit_fallback_total",
		"Rate-limit admissions and token charges made locally because Redis was unreachable.", "counter")
	_, _ = fmt.Fprintf(w, "keera_ratelimit_fallback_total %d\n", r.rlFallback.Load())

	overhead := keyed{w: w, labels: modelLabels, m: r.overhead}
	overhead.histogram("keera_gateway_overhead_seconds",
		"Time the gateway added ahead of the inference plane, excluding filters and routers.")

	filters := keyed{w: w, labels: filterLabels, m: r.filters}
	filters.counter("keera_filter_runs_total", "Filter runs, by what the filter did.",
		(*series).countValue)
	filters.counter("keera_filter_cost_micros_total",
		"What filter models spent, in micro-units of CHF.",
		(*series).sumValue)
	filters.histogram("keera_filter_duration_seconds",
		"What a filter added to the request that waited for it.")

	routers := keyed{w: w, labels: routerLabels, m: r.routers}
	routers.counter("keera_router_decisions_total", "Routing decisions, by where they sent the request.",
		(*series).countValue)
	routers.counter("keera_router_cost_micros_total",
		"What deciding cost, in micro-units of CHF.",
		(*series).sumValue)
	routers.histogram("keera_router_duration_seconds",
		"What deciding added to the request that waited for it.")

	tools := keyed{w: w, labels: toolLabels, m: r.tools}
	tools.counter("keera_tool_calls_total", "MCP tool calls through the gateway, by outcome.",
		(*series).countValue)
	tools.histogram("keera_tool_call_duration_seconds", "Wall time of an MCP tool call.")

	keyCalls := keyed{w: w, labels: keyCallLabels, m: r.keyCalls}
	keyCalls.counter("keera_provider_key_calls_total",
		"Calls on the deployment's provider keys, counted where they leave the gateway, by how they ended.",
		(*series).countValue)
	keyBytes := keyed{w: w, labels: keyBytesLabels, m: r.keyBytes}
	keyBytes.counter("keera_provider_key_bytes_total",
		"Bytes of the calls on the deployment's provider keys: requests sent, answers received.",
		(*series).sumValue)
	billedCalls := keyed{w: w, labels: billedLabels, m: r.billedCalls}
	billedCalls.counter("keera_billed_calls_total",
		"Bill lines for calls on the deployment's provider keys.", (*series).countValue)
	billedTokens := keyed{w: w, labels: billedTokLabels, m: r.billedTokens}
	billedTokens.counter("keera_billed_tokens_total",
		"Tokens billed for calls on the deployment's provider keys. Input includes cached and cache-write tokens.",
		(*series).sumValue)

	checks := keyed{w: w, labels: checkLabels, m: r.usageChecks}
	checks.counter("keera_usage_checks_failed_total",
		"Usage records on the deployment's provider keys that failed a check, so the provider may have changed its format.",
		(*series).countValue)
	unknown := keyed{w: w, labels: fieldLabels, m: r.unknownFields}
	unknown.counter("keera_usage_unknown_fields_total",
		"Usage records on the deployment's provider keys with a field the gateway does not know.",
		(*series).countValue)
	estimated := keyed{w: w, labels: billedLabels, m: r.usageEstimated}
	estimated.counter("keera_usage_estimated_total",
		"Calls on the deployment's provider keys billed the most they may have used, for lack of a usable usage record.",
		(*series).countValue)

	header(w, "keera_inflight_requests", "Requests waiting for the inference plane to start answering.", "gauge")
	_, _ = fmt.Fprintf(w, "keera_inflight_requests %d\n", r.inflight.Load())

	// Written before a recorder is watched too, so an alert on them never
	// reads an absent series as fine.
	var dropped int64
	failing := false
	if r.recorder != nil {
		dropped, failing = r.recorder.Dropped(), r.recorder.Failing()
	}
	header(w, "keera_usage_dropped_total",
		"Usage events lost before they reached the database. Each may be a request nobody pays for.", "counter")
	_, _ = fmt.Fprintf(w, "keera_usage_dropped_total %d\n", dropped)
	header(w, "keera_usage_recorder_failing",
		"1 while the usage recorder's last write to the database failed.", "gauge")
	_, _ = fmt.Fprintf(w, "keera_usage_recorder_failing %d\n", boolValue(failing))
}

func boolValue(b bool) int {
	if b {
		return 1
	}
	return 0
}

func header(w io.Writer, name, help, typ string) {
	_, _ = fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
}

// keyed is one map of series, written out under its label names.
type keyed struct {
	w      io.Writer
	labels []string
	m      map[string]*series
}

func (f keyed) counter(name, help string, value func(*series) int64) {
	header(f.w, name, help, "counter")
	for _, k := range slices.Sorted(maps.Keys(f.m)) {
		_, _ = fmt.Fprintf(f.w, "%s{%s} %d\n", name, f.labelSet(k), value(f.m[k]))
	}
}

// histogram writes cumulative buckets, the count and the sum.
func (f keyed) histogram(name, help string) {
	header(f.w, name, help, "histogram")
	for _, k := range slices.Sorted(maps.Keys(f.m)) {
		s, labels := f.m[k], f.labelSet(k)
		var cum int64
		for i, ub := range s.buckets {
			cum += s.hist[i].Load()
			_, _ = fmt.Fprintf(f.w, "%s_bucket{%s,le=%q} %d\n",
				name, labels, strconv.FormatFloat(ub, 'g', -1, 64), cum)
		}
		cum += s.hist[len(s.buckets)].Load()
		_, _ = fmt.Fprintf(f.w, "%s_bucket{%s,le=\"+Inf\"} %d\n", name, labels, cum)
		_, _ = fmt.Fprintf(f.w, "%s_count{%s} %d\n", name, labels, cum)
		// Written in seconds, as the metric's name promises.
		_, _ = fmt.Fprintf(f.w, "%s_sum{%s} %s\n",
			name, labels, strconv.FormatFloat(float64(s.micros.Load())/1e6, 'f', 6, 64))
	}
}

// labelSet renders a NUL-joined key as name="value" pairs.
func (f keyed) labelSet(key string) string {
	values := strings.SplitN(key, "\x00", len(f.labels))
	pairs := make([]string, len(f.labels))
	for i, name := range f.labels {
		v := ""
		if i < len(values) {
			v = values[i]
		}
		pairs[i] = name + "=" + strconv.Quote(v)
	}
	return strings.Join(pairs, ",")
}
