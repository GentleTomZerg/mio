package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/GentleTomZerg/mio/internal/app"
	"github.com/GentleTomZerg/mio/internal/state"
)

func (c *cli) newRecoverCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "recover",
		Short: "Reconcile an interrupted operation from recorded evidence",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return c.recover(cmd.Context(), cmd.OutOrStdout())
		},
	}
}

func (c *cli) recover(ctx context.Context, out io.Writer) error {
	paths, err := c.resolvePaths()
	if err != nil {
		return err
	}
	if _, exists, err := state.LoadPending(paths.StateDir); err != nil {
		return err
	} else if !exists {
		_, err := fmt.Fprintln(out, "Nothing to recover")
		return err
	}
	_, catalog, prefs, err := c.loadConfig()
	if err != nil {
		return err
	}
	a := app.New(paths, catalog, prefs)
	result, err := a.RecoverDetailed(ctx)
	if err != nil {
		return err
	}
	if !result.Recovered {
		_, err := fmt.Fprintln(out, "Nothing to recover")
		return err
	}
	if _, err := fmt.Fprintf(out, "Recovered %s operation: %s\n", result.Operation, result.Action); err != nil {
		return err
	}
	for _, warning := range result.Warnings {
		if _, err := fmt.Fprintf(out, "Warning: %s\n", warning); err != nil {
			return err
		}
	}
	return nil
}
