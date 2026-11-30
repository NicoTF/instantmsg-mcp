package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

func runHealthcheck(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("healthcheck", stderr)
	url := fs.String("url", "http://127.0.0.1:8080/readyz", "gateway endpoint to probe")
	grpcAddr := fs.String("grpc", "", "connector gRPC address to probe instead of an HTTP URL")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}

	if *grpcAddr != "" {
		return checkGRPC(ctx, *grpcAddr, stdout, stderr)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, *url, nil)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp healthcheck: %v\n", err)
		return 1
	}

	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp healthcheck: %v\n", err)
		return 1
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_, _ = fmt.Fprintf(stderr, "msgmcp healthcheck: %s: %s\n", resp.Status, strings.TrimSpace(string(body)))
		return 1
	}

	_, _ = fmt.Fprintln(stdout, "ok")
	return 0
}

func checkGRPC(ctx context.Context, address string, stdout, stderr io.Writer) int {
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp healthcheck: %v\n", err)
		return 1
	}
	defer func() { _ = conn.Close() }()
	if _, err := healthpb.NewHealthClient(conn).Check(callCtx, &healthpb.HealthCheckRequest{}); err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp healthcheck: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintln(stdout, "ok")
	return 0
}
