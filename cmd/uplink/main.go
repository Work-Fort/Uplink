// SPDX-License-Identifier: Apache-2.0

// Command uplink runs the Uplink mail service, and is its client.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Uplink/internal/cli"
	"github.com/Work-Fort/Uplink/internal/config"
)

// Version is set at link time.
var Version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run is the whole program, and returns its exit code.
func run(ctx context.Context, args []string, in io.Reader, out, errs io.Writer) int {
	root := rootCommand()
	root.SetArgs(args)
	root.SetIn(in)
	root.SetOut(out)
	root.SetErr(errs)
	if err := root.ExecuteContext(ctx); err != nil {
		_, _ = fmt.Fprintln(errs, "uplink:", cli.Plain(err.Error())) // nowhere else to say it
		return 1
	}
	return 0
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
	root.AddCommand(cli.Commands()...)
	return root
}
