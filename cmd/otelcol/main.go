// Command otelcol is the upstream collector CLI over the agent's components, config providers,
// converters and feature gate defaults: it runs a collector from --config, and serves the
// components, featuregate, print-config and validate subcommands. It is a test tool; releases
// do not ship it.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/observeinc/observe-agent/internal/commands/util/logger"
	"github.com/observeinc/observe-agent/observecol"
)

func main() {
	ctx := logger.WithCtx(context.Background(), logger.GetNop())
	// The agent also reports a gate it cannot set and keeps running.
	if err := observecol.ApplyFeatureGates(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "error applying feature gates:", err)
	}
	cmd, err := observecol.NewCollectorCommand(observecol.CollectorSettings(nil))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// cobra prints the error.
	if err := cmd.Execute(); err != nil {
		os.Exit(1)
	}
}
