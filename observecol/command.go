package observecol

import (
	"github.com/spf13/cobra"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/otelcol"
)

// printConfigGate guards the upstream print-config subcommand.
const printConfigGate = "otelcol.printInitialConfig"

// CollectorSettings returns the agent's collector settings (build info, components, config
// providers and converters) resolving uris.
func CollectorSettings(uris []string) *otelcol.CollectorSettings {
	return generateCollectorSettings(uris)
}

// NewCollectorCommand returns the upstream collector command over set: running the collector,
// plus its components, featuregate, print-config and validate subcommands. It enables the
// print-config feature gate in the global registry.
func NewCollectorCommand(set *otelcol.CollectorSettings) (*cobra.Command, error) {
	if err := featuregate.GlobalRegistry().Set(printConfigGate, true); err != nil {
		return nil, err
	}
	return otelcol.NewCommand(*set), nil
}
