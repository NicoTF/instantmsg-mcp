package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/NicoTF/instantmsg-mcp/internal/auth"
)

const oauthUsage = `Usage:
  msgmcp oauth check --issuer URL [--skip-cimd-check]

Verifies authorization-server discovery (RFC 8414), the JWKS endpoint and the
Client ID Metadata Document support required by MCP 2026-07-28.
`

func runOAuth(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, oauthUsage)
		return 2
	}
	switch args[0] {
	case "check":
		return runOAuthCheck(ctx, args[1:], stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "msgmcp oauth: unknown subcommand %q\n\n%s", args[0], oauthUsage)
		return 2
	}
}

func runOAuthCheck(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("oauth check", stderr)
	issuer := fs.String("issuer", "", "authorization server issuer URL")
	skipCIMD := fs.Bool("skip-cimd-check", false, "do not fail when CIMD is not advertised")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}

	value := strings.TrimSpace(*issuer)
	if value == "" {
		value = strings.TrimSpace(os.Getenv("MSGMCP_OAUTH_ISSUER"))
	}
	if value == "" {
		_, _ = fmt.Fprint(stderr, oauthUsage)
		return 2
	}

	client := &http.Client{Timeout: 10 * time.Second}
	meta, err := auth.DiscoverAuthorizationServer(ctx, value, client)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp oauth check: %v\n", err)
		return 1
	}
	verifier, err := auth.NewOAuthVerifier(ctx, auth.OAuthConfig{
		Issuer:     meta.Issuer,
		Audience:   meta.Issuer,
		JWKSURL:    meta.JWKSURI,
		HTTPClient: client,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp oauth check: %v\n", err)
		return 1
	}

	_, _ = fmt.Fprintf(stdout, "issuer: %s\n", meta.Issuer)
	_, _ = fmt.Fprintf(stdout, "jwks_uri: %s\n", meta.JWKSURI)
	_, _ = fmt.Fprintf(stdout, "jwks_keys: %d\n", verifier.KeyCount())
	_, _ = fmt.Fprintf(stdout, "pkce: %s\n", strings.Join(meta.CodeChallengeMethodsSupported, ","))
	_, _ = fmt.Fprintf(stdout, "scopes_supported: %s\n", strings.Join(meta.ScopesSupported, ","))
	_, _ = fmt.Fprintf(stdout, "cimd: %t\n", meta.ClientIDMetadataDocumentSupported)
	if !meta.ClientIDMetadataDocumentSupported && !*skipCIMD {
		_, _ = fmt.Fprintln(stderr, "msgmcp oauth check: the authorization server does not advertise client_id_metadata_document_supported; MCP 2026-07-28 clients require Client ID Metadata Documents")
		return 1
	}
	return 0
}
