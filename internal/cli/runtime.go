package cli

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/GentleTomZerg/mio/internal/app"
	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/health"
)

func (c *cli) newStartCommand() *cobra.Command {
	var providerName string
	cmd := &cobra.Command{
		Use:   "start",
		Short: "Ensure the requested deployment is running and healthy",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("provider") && providerName == "" {
				return usagef("--provider requires a provider name")
			}
			return c.start(cmd.Context(), cmd.OutOrStdout(), providerName)
		},
	}
	cmd.Flags().StringVar(&providerName, "provider", "", "provider name for a temporary start")
	return cmd
}

func (c *cli) newRestartCommand() *cobra.Command {
	var providerName string
	cmd := &cobra.Command{
		Use:   "restart",
		Short: "Prepare a fresh generation and replace the owned process",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("provider") && providerName == "" {
				return usagef("--provider requires a provider name")
			}
			return c.restart(cmd.Context(), cmd.OutOrStdout(), providerName)
		},
	}
	cmd.Flags().StringVar(&providerName, "provider", "", "provider name for a temporary restart")
	return cmd
}

func (c *cli) newStopCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Universal clean slate: stop verified owned processes and restore DNS",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return c.stop(cmd.Context(), cmd.OutOrStdout())
		},
	}
}

func (c *cli) newStatusCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Report live identity, provider, generation, checks and interrupted state",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return c.status(cmd.Context(), cmd.OutOrStdout(), asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	return cmd
}

func (c *cli) start(ctx context.Context, out io.Writer, providerName string) error {
	paths, catalog, prefs, err := c.loadConfig()
	if err != nil {
		return err
	}
	a := app.New(paths, catalog, prefs)
	result, err := a.StartDetailed(ctx, app.StartOptions{Provider: providerName})
	if err != nil {
		return err
	}
	if result.Noop {
		if _, err := fmt.Fprintf(out, "Provider %s is already running (generation %s, pid %d)\n", result.Provider, result.Generation, result.Instance.PID); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintf(out, "Started provider %s (generation %s, pid %d)\n", result.Provider, result.Generation, result.Instance.PID); err != nil {
			return err
		}
	}
	for _, warning := range result.Warnings {
		if _, err := fmt.Fprintf(out, "Warning: %s\n", warning); err != nil {
			return err
		}
	}
	return nil
}

func (c *cli) restart(ctx context.Context, out io.Writer, providerName string) error {
	paths, catalog, prefs, err := c.loadConfig()
	if err != nil {
		return err
	}
	a := app.New(paths, catalog, prefs)
	result, err := a.RestartDetailed(ctx, app.StartOptions{Provider: providerName})
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Restarted provider %s (generation %s, pid %d)\n", result.Provider, result.Generation, result.Instance.PID); err != nil {
		return err
	}
	for _, warning := range result.Warnings {
		if _, err := fmt.Fprintf(out, "Warning: %s\n", warning); err != nil {
			return err
		}
	}
	return nil
}

func (c *cli) stop(ctx context.Context, out io.Writer) error {
	paths, err := c.resolvePaths()
	if err != nil {
		return err
	}
	catalog, catalogErr := config.LoadProviders(filepath.Join(paths.ConfigDir, "providers.yaml"))
	if catalogErr != nil {
		catalog = config.Catalog{}
	}
	prefs, prefsErr := config.LoadPreferences(filepath.Join(paths.ConfigDir, "mio.yaml"), config.PreferencesOptions{
		HomeDir:    c.homeDir,
		WorkingDir: c.workingDir,
		GOOS:       runtime.GOOS,
	})
	if prefsErr != nil {
		prefs = config.DefaultPreferencesFor(config.PreferencesOptions{
			HomeDir:    c.homeDir,
			WorkingDir: c.workingDir,
			GOOS:       runtime.GOOS,
		})
	}
	a := app.New(paths, catalog, prefs)
	result, err := a.StopDetailed(ctx)
	if err != nil {
		return err
	}
	if result.AlreadyStopped {
		if result.Provider != "" {
			if _, err := fmt.Fprintf(out, "Provider %s is already stopped (generation %s)\n", result.Provider, result.Generation); err != nil {
				return err
			}
		} else if _, err := fmt.Fprintln(out, "Already stopped"); err != nil {
			return err
		}
	} else if _, err := fmt.Fprintf(out, "Stopped provider %s (generation %s)\n", result.Provider, result.Generation); err != nil {
		return err
	}
	for _, warning := range result.Warnings {
		if _, err := fmt.Fprintf(out, "Warning: %s\n", warning); err != nil {
			return err
		}
	}
	return nil
}

func (c *cli) status(ctx context.Context, out io.Writer, asJSON bool) error {
	paths, catalog, prefs, err := c.loadConfig()
	if err != nil {
		return err
	}
	a := app.New(paths, catalog, prefs)
	status, err := a.Status(ctx)
	if err != nil {
		return err
	}
	if asJSON {
		if err := writeJSON(out, status); err != nil {
			return err
		}
	} else if err := writeStatus(out, status); err != nil {
		return err
	}
	if !status.Running {
		return &exitError{code: 1, err: fmt.Errorf("mio is not running")}
	}
	if !status.Healthy {
		return &exitError{code: 1, err: fmt.Errorf("mio is unhealthy: %s", failedChecksSummary(status.Checks))}
	}
	return nil
}

func writeStatus(out io.Writer, status app.Status) error {
	running := "no"
	if status.Running {
		running = "yes"
	}
	healthy := "no"
	if status.Healthy {
		healthy = "yes"
	}
	if _, err := fmt.Fprintf(out, "Running: %s\nHealthy: %s\nSelected provider: %s\nDeployed provider: %s\nGeneration: %s\n",
		running, healthy, status.SelectedProvider, status.DeployedProvider, status.Generation); err != nil {
		return err
	}
	if status.PID > 0 {
		if _, err := fmt.Fprintf(out, "PID: %d\n", status.PID); err != nil {
			return err
		}
	}
	if status.StartedAt != "" {
		if _, err := fmt.Fprintf(out, "Started: %s\n", status.StartedAt); err != nil {
			return err
		}
	}
	if status.UptimeSeconds != nil {
		if _, err := fmt.Fprintf(out, "Uptime: %s\n", (time.Duration(*status.UptimeSeconds) * time.Second).String()); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintln(out, "Checks:"); err != nil {
		return err
	}
	for _, check := range status.Checks {
		if check.Detail != "" {
			if _, err := fmt.Fprintf(out, "  %s: %s (%s)\n", check.Name, check.Status, check.Detail); err != nil {
				return err
			}
		} else {
			if _, err := fmt.Fprintf(out, "  %s: %s\n", check.Name, check.Status); err != nil {
				return err
			}
		}
	}
	if len(status.Warnings) == 0 {
		if _, err := fmt.Fprintln(out, "Warnings: none"); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintln(out, "Warnings:"); err != nil {
			return err
		}
		for _, warning := range status.Warnings {
			if _, err := fmt.Fprintf(out, "  %s\n", warning); err != nil {
				return err
			}
		}
	}
	interrupted := "no"
	if status.Interrupted {
		interrupted = "yes"
	}
	if _, err := fmt.Fprintf(out, "Interrupted: %s\n", interrupted); err != nil {
		return err
	}
	for _, reason := range status.InterruptedReasons {
		if _, err := fmt.Fprintf(out, "  %s\n", reason); err != nil {
			return err
		}
	}
	return nil
}

func failedChecksSummary(checks []health.CheckResult) string {
	parts := make([]string, 0)
	for _, check := range checks {
		if check.Status != health.StatusFail {
			continue
		}
		if check.Detail != "" {
			parts = append(parts, check.Name+": "+check.Detail)
		} else {
			parts = append(parts, check.Name)
		}
	}
	if len(parts) == 0 {
		return "critical check failed"
	}
	return strings.Join(parts, "; ")
}
