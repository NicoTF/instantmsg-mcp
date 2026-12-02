package observability

import (
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// HTTPMiddleware adds an OpenTelemetry server span and Prometheus HTTP metrics.
// Health and metrics probes are excluded from spans to keep traces focused.
func HTTPMiddleware(next http.Handler, metrics *Metrics, serviceName string) http.Handler {
	if next == nil {
		next = http.NotFoundHandler()
	}
	if serviceName == "" {
		serviceName = "msgmcp"
	}

	instrumented := metricsHTTPMiddleware(next, metrics)
	return otelhttp.NewHandler(instrumented, serviceName,
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
			return r.Method + " " + RouteLabel(r.URL.Path)
		}),
		otelhttp.WithFilter(func(r *http.Request) bool {
			switch r.URL.Path {
			case "/healthz", "/readyz", "/metrics":
				return false
			}
			return true
		}),
	)
}

func metricsHTTPMiddleware(next http.Handler, metrics *Metrics) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if metrics == nil {
			next.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" || r.URL.Path == "/metrics" {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		recorder := &responseStatusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(recorder, r)
		metrics.ObserveHTTP(r.Method, RouteLabel(r.URL.Path), httpStatus(recorder.status), time.Since(start).Seconds())
	})
}

type responseStatusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *responseStatusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *responseStatusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// RouteLabel bounds Prometheus label cardinality to the known HTTP surface.
func RouteLabel(path string) string {
	switch path {
	case "/healthz", "/readyz", "/metrics", "/mcp":
		return path
	}
	if strings.HasPrefix(path, "/.well-known/oauth-protected-resource") {
		return "/.well-known/oauth-protected-resource"
	}
	return "other"
}

func httpStatus(status int) string {
	switch {
	case status >= 200 && status < 300:
		return "2xx"
	case status >= 300 && status < 400:
		return "3xx"
	case status >= 400 && status < 500:
		return "4xx"
	case status >= 500:
		return "5xx"
	default:
		return "unknown"
	}
}
