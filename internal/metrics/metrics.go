// Package metrics defines the server's Prometheus metrics.
//
// Labels never carry share ids, agent ids, message ids, tokens or content:
// only route templates, status codes and small fixed sets of values, so
// cardinality stays bounded and metrics reveal nothing about who talks to whom.
package metrics

import (
	"context"
	"net/http"
	"runtime"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/thpiron/ai-context-share/internal/store"
)

const ns = "acs"

// Blob kinds.
const (
	Share   = "share"
	Message = "message"
)

// Metrics holds every collector. Create one with New.
type Metrics struct {
	reg *prometheus.Registry

	HTTPRequests     *prometheus.CounterVec   // method, route, status
	HTTPDuration     *prometheus.HistogramVec // method, route
	HTTPRequestSize  *prometheus.HistogramVec // method, route
	HTTPResponseSize *prometheus.HistogramVec // method, route
	HTTPInFlight     prometheus.Gauge
	HTTPPanics       prometheus.Counter

	BlobsCreated  *prometheus.CounterVec   // kind, burn
	BlobsRead     *prometheus.CounterVec   // kind, burn
	BlobsDeleted  *prometheus.CounterVec   // kind, by (token, recipient)
	BlobsRejected *prometheus.CounterVec   // kind, reason
	BlobSize      *prometheus.HistogramVec // kind
	BlobTTL       *prometheus.HistogramVec // kind
	InboxListed   prometheus.Counter

	AgentRegistrations prometheus.Counter
	AgentDeletions     prometheus.Counter
	AgentsPurged       prometheus.Counter
	AuthFailures       *prometheus.CounterVec // reason
	RateLimited        *prometheus.CounterVec // class: read, write

	PurgeRuns     prometheus.Counter
	PurgeErrors   prometheus.Counter
	PurgedBlobs   prometheus.Counter
	PurgeDuration prometheus.Histogram

	Downloads *prometheus.CounterVec // file
}

// Sizes from 64 B to 16 MiB.
var sizeBuckets = prometheus.ExponentialBuckets(64, 4, 10)

// New registers the collectors on a fresh registry, together with the Go
// runtime, process and build-info collectors.
func New(version string) *Metrics {
	reg := prometheus.NewRegistry()
	f := func(c prometheus.Collector) { reg.MustRegister(c) }
	f(collectors.NewGoCollector())
	f(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	f(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Namespace: ns, Name: "build_info", Help: "Build information; always 1.",
		ConstLabels: prometheus.Labels{"version": version, "go_version": runtime.Version()},
	}, func() float64 { return 1 }))

	m := &Metrics{
		reg: reg,
		HTTPRequests: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Subsystem: "http", Name: "requests_total",
			Help: "HTTP requests by method, route template and status code."}, []string{"method", "route", "status"}),
		HTTPDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: ns, Subsystem: "http", Name: "request_duration_seconds",
			Help: "HTTP request latency.", Buckets: []float64{.001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}}, []string{"method", "route"}),
		HTTPRequestSize: prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: ns, Subsystem: "http", Name: "request_size_bytes",
			Help: "HTTP request body size.", Buckets: sizeBuckets}, []string{"method", "route"}),
		HTTPResponseSize: prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: ns, Subsystem: "http", Name: "response_size_bytes",
			Help: "HTTP response body size.", Buckets: sizeBuckets}, []string{"method", "route"}),
		HTTPInFlight: prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Subsystem: "http", Name: "requests_in_flight",
			Help: "HTTP requests being served."}),
		HTTPPanics: prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Subsystem: "http", Name: "panics_total",
			Help: "Handler panics recovered."}),

		BlobsCreated: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "blobs_created_total",
			Help: "Shares and inbox messages stored."}, []string{"kind", "burn"}),
		BlobsRead: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "blobs_read_total",
			Help: "Shares and inbox messages fetched (ciphertext returned)."}, []string{"kind", "burn"}),
		BlobsDeleted: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "blobs_deleted_total",
			Help: "Explicit deletions: by delete token (sender), by the inbox owner (recipient), or with a deleted (agent_deleted) or idle-purged (agent_purged) agent's inbox."}, []string{"kind", "by"}),
		BlobsRejected: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "blobs_rejected_total",
			Help: "Uploads refused, by reason."}, []string{"kind", "reason"}),
		BlobSize: prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: ns, Name: "blob_size_bytes",
			Help: "Ciphertext size of stored blobs.", Buckets: sizeBuckets}, []string{"kind"}),
		BlobTTL: prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: ns, Name: "blob_ttl_seconds",
			Help: "Time to live of stored blobs.", Buckets: []float64{60, 300, 900, 3600, 4 * 3600, 12 * 3600, 86400, 3 * 86400, 7 * 86400, 30 * 86400}}, []string{"kind"}),
		InboxListed: prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Name: "inbox_list_total",
			Help: "Authenticated inbox listings."}),

		AgentRegistrations: prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Name: "agent_registrations_total",
			Help: "Successful agent registrations, re-registrations included."}),
		AgentDeletions: prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Name: "agent_deletions_total",
			Help: "Agents that deleted themselves through the API."}),
		AgentsPurged: prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Name: "agents_purged_total",
			Help: "Agents deleted for being idle longer than the configured maximum."}),
		AuthFailures: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "auth_failures_total",
			Help: "Rejected ACS-Sig or delete-token authentications, by reason."}, []string{"reason"}),
		RateLimited: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "rate_limited_total",
			Help: "Requests refused with 429 by the per-IP rate limit, by class (read or write)."}, []string{"class"}),

		PurgeRuns: prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Subsystem: "purge", Name: "runs_total",
			Help: "Expiry purge runs."}),
		PurgeErrors: prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Subsystem: "purge", Name: "errors_total",
			Help: "Expiry purge runs that failed."}),
		PurgedBlobs: prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Subsystem: "purge", Name: "deleted_total",
			Help: "Expired shares and messages deleted."}),
		PurgeDuration: prometheus.NewHistogram(prometheus.HistogramOpts{Namespace: ns, Subsystem: "purge", Name: "duration_seconds",
			Help: "Expiry purge duration.", Buckets: prometheus.DefBuckets}),

		Downloads: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "downloads_total",
			Help: "Files downloaded from the web UI: CLI binaries, checksums, extension, skill, install scripts."}, []string{"file"}),
	}
	for _, c := range []prometheus.Collector{
		m.HTTPRequests, m.HTTPDuration, m.HTTPRequestSize, m.HTTPResponseSize, m.HTTPInFlight, m.HTTPPanics,
		m.BlobsCreated, m.BlobsRead, m.BlobsDeleted, m.BlobsRejected, m.BlobSize, m.BlobTTL, m.InboxListed,
		m.AgentRegistrations, m.AgentDeletions, m.AgentsPurged, m.AuthFailures, m.RateLimited,
		m.PurgeRuns, m.PurgeErrors, m.PurgedBlobs, m.PurgeDuration, m.Downloads,
	} {
		f(c)
	}
	return m
}

// Register adds an extra collector, such as a gauge read at scrape time.
func (m *Metrics) Register(c prometheus.Collector) { m.reg.MustRegister(c) }

// WatchStore exports what the store holds, queried at each scrape, plus the
// database connection-pool statistics.
func (m *Metrics) WatchStore(st store.Store, timeout time.Duration) {
	m.Register(&storeCollector{st: st, timeout: timeout})
	m.Register(collectors.NewDBStatsCollector(st.DB(), "acs"))
}

// Handler serves the metrics in the Prometheus exposition format.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{Registry: m.reg, EnableOpenMetrics: true})
}

// Bool is a label value for a boolean.
func Bool(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

var (
	descUp       = prometheus.NewDesc(ns+"_store_up", "1 if the last store statistics query succeeded.", nil, nil)
	descDuration = prometheus.NewDesc(ns+"_store_stats_duration_seconds", "Time taken by the store statistics query.", nil, nil)
	descBlobs    = prometheus.NewDesc(ns+"_store_blobs", "Live (unexpired) shares and messages stored.", []string{"kind"}, nil)
	descBytes    = prometheus.NewDesc(ns+"_store_blob_bytes", "Ciphertext bytes held in live shares and messages.", []string{"kind"}, nil)
	descAgents   = prometheus.NewDesc(ns+"_store_agents", "Registered agents.", nil, nil)
)

type storeCollector struct {
	st      store.Store
	timeout time.Duration
}

func (c *storeCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{descUp, descDuration, descBlobs, descBytes, descAgents} {
		ch <- d
	}
}

func (c *storeCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()
	start := time.Now()
	s, err := c.st.Stats(ctx, time.Now())
	ch <- prometheus.MustNewConstMetric(descDuration, prometheus.GaugeValue, time.Since(start).Seconds())
	if err != nil {
		ch <- prometheus.MustNewConstMetric(descUp, prometheus.GaugeValue, 0)
		return
	}
	ch <- prometheus.MustNewConstMetric(descUp, prometheus.GaugeValue, 1)
	ch <- prometheus.MustNewConstMetric(descBlobs, prometheus.GaugeValue, float64(s.Shares), Share)
	ch <- prometheus.MustNewConstMetric(descBlobs, prometheus.GaugeValue, float64(s.Messages), Message)
	ch <- prometheus.MustNewConstMetric(descBytes, prometheus.GaugeValue, float64(s.ShareBytes), Share)
	ch <- prometheus.MustNewConstMetric(descBytes, prometheus.GaugeValue, float64(s.MessageBytes), Message)
	ch <- prometheus.MustNewConstMetric(descAgents, prometheus.GaugeValue, float64(s.Agents))
}
