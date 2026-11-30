// Package version exposes build metadata for msgmcp binaries. The variables
// are overridden at build time with -ldflags -X.
package version

import (
	"fmt"
	"runtime"
)

var (
	// Version is the release version, e.g. "1.0.0" or "dev".
	Version = "dev"
	// Commit is the git commit the binary was built from.
	Commit = "unknown"
	// Date is the UTC build timestamp.
	Date = "unknown"
)

// String returns a single-line human readable build description.
func String() string {
	return fmt.Sprintf("msgmcp %s (commit %s, built %s, %s)", Version, Commit, Date, runtime.Version())
}
