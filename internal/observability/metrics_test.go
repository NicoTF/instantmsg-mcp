package observability

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func scrape(t *testing.T, m *Metrics) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	m.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	body, err := io.ReadAll(recorder.Body)
	if err != nil {
		t.Fatalf("read metrics: %v", err)
	}
	return string(body)
}

func TestMetricsExposesFamilies(t *testing.T) {
	m := NewMetrics("1.0.0", "abc123")
	m.ObserveTool("list_chats", "ok", 0.01)
	m.IncSend("allowed")
	m.IncMessagesIngested("tg:personal", "telegram")
	m.SetConnectorConnected("tg:personal", "telegram", true)
	m.ObserveFloodWait("tg:personal", "telegram", 30)
	m.SetEventLag("tg:personal", 1.5)
	m.ObserveHTTP(http.MethodPost, "/mcp", "2xx", 0.2)

	body := scrape(t, m)
	for _, want := range []string{
		`tool_duration_seconds_count{result="ok",tool="list_chats"} 1`,
		`send_total{result="allowed"} 1`,
		`messages_ingested_total{account="tg:personal",connector="telegram"} 1`,
		`connector_connected{account="tg:personal",connector="telegram"} 1`,
		`flood_wait_seconds_count{account="tg:personal",connector="telegram"} 1`,
		`event_lag_seconds{account="tg:personal"} 1.5`,
		`http_requests_total{method="POST",route="/mcp",status="2xx"} 1`,
		`msgmcp_build_info{commit="abc123",version="1.0.0"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics output missing %q", want)
		}
	}
}

func TestMetricsNilSafe(t *testing.T) {
	var m *Metrics
	m.ObserveTool("list_chats", "ok", 1)
	m.IncSend("denied")
	m.SetConnectorConnected("a", "b", true)
	m.ObserveFloodWait("a", "b", 1)
	m.SetEventLag("a", 1)
	m.ObserveHTTP("GET", "/mcp", "2xx", 1)
	if m.Registry() != nil {
		t.Fatal("nil metrics registry should be nil")
	}
}

func TestMetricsDoesNotRecordContent(t *testing.T) {
	m := NewMetrics("dev", "unknown")
	m.ObserveTool("send_message", "error", 0.1)
	body := scrape(t, m)
	if strings.Contains(body, "hello") {
		t.Fatal("metrics output must not contain message content")
	}
}
