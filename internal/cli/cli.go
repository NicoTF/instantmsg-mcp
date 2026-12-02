// Package cli implements the msgmcp command line entry points.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/NicoTF/instantmsg-mcp/internal/config"
	"github.com/NicoTF/instantmsg-mcp/internal/logging"
	"github.com/NicoTF/instantmsg-mcp/internal/version"
)

const usage = `msgmcp is the MCP messaging gateway and connector binary.

Usage:
  msgmcp <command> [flags]

Commands:
  gateway      run the stateless MCP gateway
  connector    run a messaging connector process ([telegram|whatsapp])
  login        log in a Telegram account interactively
  pair         link a WhatsApp account with a phone number or QR code
  migrate      apply pending database migrations
  token        create or revoke static API tokens
  oauth        verify an authorization server (CIMD, JWKS, discovery)
  healthcheck  probe a gateway HTTP endpoint (used by container healthchecks)
  version      print build information
  help         show this help

Use "msgmcp <command> -h" for command flags.
`

// Run dispatches a command line. It returns the process exit code.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}

	switch args[0] {
	case "gateway":
		return runGateway(ctx, args[1:], stderr)
	case "connector":
		return runConnector(ctx, args[1:], stderr)
	case "login":
		return runLogin(ctx, args[1:], stdin, stdout, stderr)
	case "pair":
		return runPair(ctx, args[1:], stdout, stderr)
	case "migrate":
		return runMigrate(ctx, args[1:], stderr)
	case "token":
		return runToken(ctx, args[1:], stdout, stderr)
	case "oauth":
		return runOAuth(ctx, args[1:], stdout, stderr)
	case "healthcheck":
		return runHealthcheck(ctx, args[1:], stdout, stderr)
	case "version":
		_, _ = fmt.Fprintln(stdout, version.String())
		return 0
	case "help", "-h", "--help":
		_, _ = fmt.Fprint(stdout, usage)
		return 0
	default:
		_, _ = fmt.Fprintf(stderr, "msgmcp: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

// parseFlags returns the exit code to use when parsing failed, and whether the
// caller should continue.
func parseFlags(fs *flag.FlagSet, args []string) (int, bool) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, false
		}
		return 2, false
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(fs.Output(), "msgmcp %s: unexpected arguments: %s\n", fs.Name(), strings.Join(fs.Args(), " "))
		return 2, false
	}
	return 0, true
}

func loadRuntime(configPath string, stderr io.Writer) (*config.Config, *slog.Logger, error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, nil, err
	}
	logger, err := logging.New(stderr, cfg.Log.Level, cfg.Log.Format)
	if err != nil {
		return nil, nil, err
	}
	return cfg, logger.With("service", "msgmcp", "version", version.Version), nil
}
