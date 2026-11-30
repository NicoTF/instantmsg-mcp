//go:build conformance

package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

const conformanceVersion = "@modelcontextprotocol/conformance@0.2.0-alpha.12"

func TestMCPProtocolConformance(t *testing.T) {
	required := os.Getenv("MSGMCP_CONFORMANCE_REQUIRED") == "1"
	npx, err := exec.LookPath("npx")
	if err != nil {
		if required {
			t.Fatalf("npx is required for the conformance suite: %v", err)
		}
		t.Skip("npx not found; set MSGMCP_CONFORMANCE_REQUIRED=1 to require it")
	}

	// The official runner cannot send custom headers. Put a reverse proxy in
	// front of the authenticated gateway so the production auth middleware is
	// still exercised.
	target, err := url.Parse(newGatewayHarness(t, nil, readVerifier()).URL)
	if err != nil {
		t.Fatalf("parse target URL: %v", err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	director := proxy.Director
	proxy.Director = func(request *http.Request) {
		director(request)
		request.Header.Set("Authorization", "Bearer "+testToken)
	}
	proxyServer := httptest.NewServer(proxy)
	t.Cleanup(proxyServer.Close)

	baseline, err := filepath.Abs(filepath.Join("..", "..", ".github", "conformance-baseline.yml"))
	if err != nil {
		t.Fatalf("resolve conformance baseline: %v", err)
	}
	scenarios := []struct {
		name     string
		baseline string
	}{
		{name: "server-stateless", baseline: baseline},
		{name: "tools-list"},
		{name: "caching"},
		{name: "dns-rebinding-protection"},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			runConformance(t, npx, proxyServer.URL+"/mcp", scenario.name, scenario.baseline)
		})
	}
}

func runConformance(t *testing.T, npx, endpoint, scenario, baseline string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	workingDir := t.TempDir()
	args := []string{"--yes", conformanceVersion, "server",
		"--url", endpoint,
		"--scenario", scenario,
		"--spec-version", "2026-07-28",
	}
	if baseline != "" {
		args = append(args, "--expected-failures", baseline)
	}
	command := exec.CommandContext(ctx, npx, args...)
	command.Dir = workingDir
	command.Env = append(os.Environ(), "npm_config_cache="+filepath.Join(workingDir, "npm-cache"))
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("conformance scenario %s failed: %v\n%s", scenario, err, output)
	}
	t.Logf("conformance scenario %s passed:\n%s", scenario, output)
}
