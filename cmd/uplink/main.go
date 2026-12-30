// SPDX-License-Identifier: Apache-2.0

// Command uplink runs the Uplink mail service.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Uplink/internal/config"
)

// Version is set at link time.
var Version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := rootCommand().ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "uplink:", err)
		stop()
		os.Exit(1) //nolint:gocritic // stop has run
	}
}

func rootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:           "uplink",
		Short:         "Mail for the people and agents of a WorkFort Fort",
		Version:       Version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	daemon := &cobra.Command{
		Use:   "daemon",
		Short: "Serve the API",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(cmd.Flags())
			if err != nil {
				return err
			}
			return runDaemon(cmd.Context(), cfg)
		},
	}
	config.AddFlags(daemon.Flags())
	root.AddCommand(daemon, probeCommand())
	return root
}
