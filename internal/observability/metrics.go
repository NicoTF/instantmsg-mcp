// Package observability wires Prometheus metrics and OpenTelemetry traces for
// the gateway and connector processes. It never records message content: metric
// labels are limited to bounded operational dimensions.
package observability

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics owns the Prometheus registry and the msgmcp metric families.
type Metrics struct {
	registry *prometheus.Registry

	toolDuration       *prometheus.HistogramVec
	sendTotal          *prometheus.CounterVec
	messagesIngested   *prometheus.CounterVec
	connectorConnected *prometheus.GaugeVec
	floodWait          *prometheus.HistogramVec
	eventLag           *prometheus.GaugeVec
	httpRequests       *prometheus.CounterVec
	httpDuration       *prometheus.HistogramVec
}

// NewMetrics builds an isolated registry so tests and multiple processes do not
// share the Prometheus default registry.
func NewMetrics(version, commit string) *Metrics {
	registry := prometheus.NewRegistry()
	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)

	m := &Metrics{
		registry: registry,
		toolDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "tool_duration_seconds",
			Help:    "MCP tool call latency in seconds.",
			Buckets: prometheus.DefBuckets,
		}, []string{"tool", "result"}),
		sendTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "send_total",
			Help: "Write attempts by result.",
		}, []string{"result"}),
		messagesIngested: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "messages_ingested_total",
			Help: "Message events appended to the gateway read model.",
		}, []string{"account", "connector"}),
		connectorConnected: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "connector_connected",
			Help: "Whether a connector account is connected (1) or not (0).",
		}, []string{"account", "connector"}),
		floodWait: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "flood_wait_seconds",
			Help:    "FLOOD_WAIT durations observed by connectors in seconds.",
			Buckets: []float64{1, 5, 15, 30, 60, 300, 900, 3600},
		}, []string{"account", "connector"}),
		eventLag: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "event_lag_seconds",
			Help: "Age of the newest ingested event for an account.",
		}, []string{"account"}),
		httpRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "http_requests_total",
			Help: "HTTP requests served by the process.",
		}, []string{"method", "route", "status"}),
		httpDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "http_request_duration_seconds",
			Help:    "HTTP request latency in seconds.",
			Buckets: prometheus.DefBuckets,
		}, []string{"method", "route", "status"}),
	}
	registry.MustRegister(
		m.toolDuration,
		m.sendTotal,
		m.messagesIngested,
		m.connectorConnected,
		m.floodWait,
		m.eventLag,
		m.httpRequests,
		m.httpDuration,
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "msgmcp_build_info",
			Help: "Build metadata; the value is always 1.",
			ConstLabels: prometheus.Labels{
				"version": version,
				"commit":  commit,
			},
		}, func() float64 { return 1 }),
	)
	return m
}

// Handler returns the Prometheus scrape handler.
func (m *Metrics) Handler() http.Handler {
	if m == nil {
		return http.NotFoundHandler()
	}
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{EnableOpenMetrics: true})
}

// Registry exposes the registry for tests.
func (m *Metrics) Registry() *prometheus.Registry {
	if m == nil {
		return nil
	}
	return m.registry
}

// ObserveTool records one MCP tool call.
func (m *Metrics) ObserveTool(tool, result string, seconds float64) {
	if m == nil {
		return
	}
	m.toolDuration.WithLabelValues(tool, result).Observe(seconds)
}

// IncSend records one write attempt outcome.
func (m *Metrics) IncSend(result string) {
	if m == nil {
		return
	}
	m.sendTotal.WithLabelValues(result).Inc()
}

// IncMessagesIngested records appended message events.
func (m *Metrics) IncMessagesIngested(account, connector string) {
	if m == nil {
		return
	}
	m.messagesIngested.WithLabelValues(account, connector).Inc()
}

// SetConnectorConnected updates the account connection gauge.
func (m *Metrics) SetConnectorConnected(account, connector string, connected bool) {
	if m == nil {
		return
	}
	value := 0.0
	if connected {
		value = 1
	}
	m.connectorConnected.WithLabelValues(account, connector).Set(value)
}

// ObserveFloodWait records one FLOOD_WAIT duration.
func (m *Metrics) ObserveFloodWait(account, connector string, seconds float64) {
	if m == nil || seconds <= 0 {
		return
	}
	m.floodWait.WithLabelValues(account, connector).Observe(seconds)
}

// SetEventLag records the age of the newest ingested event.
func (m *Metrics) SetEventLag(account string, seconds float64) {
	if m == nil {
		return
	}
	if seconds < 0 {
		seconds = 0
	}
	m.eventLag.WithLabelValues(account).Set(seconds)
}

// ObserveHTTP records one HTTP request.
func (m *Metrics) ObserveHTTP(method, route, status string, seconds float64) {
	if m == nil {
		return
	}
	m.httpRequests.WithLabelValues(method, route, status).Inc()
	m.httpDuration.WithLabelValues(method, route, status).Observe(seconds)
}
