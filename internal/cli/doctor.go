package cli

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"runtime"

	"github.com/spf13/cobra"

	"github.com/GentleTomZerg/mio/internal/app"
	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/health"
)

func (c *cli) newDoctorCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Inspect binary, paths, permissions, policy, cache, conflicts, interrupted operations and DNS",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return c.doctor(cmd.Context(), cmd.OutOrStdout(), asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	return cmd
}

func (c *cli) doctor(ctx context.Context, out io.Writer, asJSON bool) error {
	paths, err := c.resolvePaths()
	if err != nil {
		return err
	}
	prefsOptions := config.PreferencesOptions{
		HomeDir:    c.homeDir,
		WorkingDir: c.workingDir,
		GOOS:       runtime.GOOS,
	}
	prefs, prefsErr := config.LoadPreferences(filepath.Join(paths.ConfigDir, "mio.yaml"), prefsOptions)
	if prefsErr != nil {
		prefs = config.DefaultPreferencesFor(prefsOptions)
	}
	catalog, providersErr := config.LoadProviders(filepath.Join(paths.ConfigDir, "providers.yaml"))
	if providersErr != nil {
		catalog = config.Catalog{}
	}
	a := app.New(paths, catalog, prefs)
	report := a.Doctor(ctx, app.DoctorOptions{
		PreferencesError: prefsErr,
		ProvidersError:   providersErr,
	})
	if asJSON {
		if err := writeJSON(out, report); err != nil {
			return err
		}
	} else if err := writeDoctor(out, report); err != nil {
		return err
	}
	if report.HasFailure() {
		return &exitError{code: 1, err: fmt.Errorf("doctor found operational failures")}
	}
	return nil
}

func writeDoctor(out io.Writer, report app.DoctorReport) error {
	if _, err := fmt.Fprintln(out, "Checks:"); err != nil {
		return err
	}
	for _, check := range report.Checks {
		if check.Detail != "" {
			if _, err := fmt.Fprintf(out, "  %s: %s (%s)\n", check.Name, check.Status, check.Detail); err != nil {
				return err
			}
		} else {
			if _, err := fmt.Fprintf(out, "  %s: %s\n", check.Name, check.Status); err != nil {
				return err
			}
		}
		if check.Guidance != "" && check.Status != health.StatusPass {
			if _, err := fmt.Fprintf(out, "    Guidance: %s\n", check.Guidance); err != nil {
				return err
			}
		}
	}
	return nil
}
