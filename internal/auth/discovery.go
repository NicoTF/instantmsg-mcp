package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// DiscoverAuthorizationServer fetches RFC 8414 authorization-server metadata for
// issuer. Both the RFC 8414 path insertion and the OpenID Connect discovery
// suffixes are tried, which covers the three authorization servers suggested by
// the project plan.
func DiscoverAuthorizationServer(ctx context.Context, issuer string, client *http.Client) (*oauthex.AuthServerMeta, error) {
	issuer = strings.TrimRight(strings.TrimSpace(issuer), "/")
	if issuer == "" {
		return nil, errors.New("oauth: issuer is required")
	}
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	candidates, err := authorizationServerMetadataURLs(issuer)
	if err != nil {
		return nil, err
	}

	var firstErr error
	for _, metadataURL := range candidates {
		meta, err := oauthex.GetAuthServerMeta(ctx, metadataURL, issuer, client)
		if err == nil && meta != nil {
			return meta, nil
		}
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return nil, fmt.Errorf("oauth: discover authorization server %q: %w", issuer, firstErr)
	}
	return nil, fmt.Errorf("oauth: authorization server metadata not found for %q", issuer)
}

// authorizationServerMetadataURLs returns the discovery candidates in order,
// without duplicates.
func authorizationServerMetadataURLs(issuer string) ([]string, error) {
	parsed, err := url.Parse(issuer)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("oauth: issuer %q is not an absolute URL", issuer)
	}
	base := parsed.Scheme + "://" + parsed.Host
	path := strings.TrimSuffix(parsed.Path, "/")

	candidates := []string{
		base + "/.well-known/oauth-authorization-server" + path,
		base + "/.well-known/openid-configuration" + path,
		issuer + "/.well-known/openid-configuration",
	}
	unique := make([]string, 0, len(candidates))
	seen := make(map[string]struct{}, len(candidates))
	for _, candidate := range candidates {
		if _, exists := seen[candidate]; exists {
			continue
		}
		seen[candidate] = struct{}{}
		unique = append(unique, candidate)
	}
	return unique, nil
}
