package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/GentleTomZerg/mio/internal/app"
	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/overlay"
	"github.com/GentleTomZerg/mio/internal/state"
	"github.com/GentleTomZerg/mio/internal/subscription"
)

const redactedValue = "<redacted>"

func exactArgs(n int, usage string) cobra.PositionalArgs {
	return func(_ *cobra.Command, args []string) error {
		if len(args) < n {
			return usagef("%s", usage)
		}
		if len(args) > n {
			return usagef("unexpected argument %q", args[n])
		}
		return nil
	}
}

func (c *cli) newProviderCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "provider",
		Short: "Inspect provider configuration and selection",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(c.newProviderListCommand())
	cmd.AddCommand(c.newProviderCurrentCommand())
	cmd.AddCommand(c.newProviderShowCommand())
	cmd.AddCommand(c.newProviderSwitchCommand())
	return cmd
}

type cacheView struct {
	Path       string `json:"path"`
	Exists     bool   `json:"exists"`
	AgeSeconds *int64 `json:"age_seconds"`
}

type importView struct {
	Path     string `json:"path"`
	Mode     string `json:"mode"`
	Required bool   `json:"required"`
}

type providerSummary struct {
	Name     string    `json:"name"`
	Type     string    `json:"type"`
	Selected bool      `json:"selected"`
	Deployed bool      `json:"deployed"`
	Cache    cacheView `json:"cache"`
}

type providerListView struct {
	Providers        []providerSummary `json:"providers"`
	SelectedProvider *string           `json:"selected_provider"`
	DeployedProvider *string           `json:"deployed_provider"`
}

type providerCurrentView struct {
	SelectedProvider string  `json:"selected_provider"`
	Source           string  `json:"source"`
	DeployedProvider *string `json:"deployed_provider"`
}

type providerShowView struct {
	Name    string            `json:"name"`
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Cache   cacheView         `json:"cache"`
	Imports []importView      `json:"imports"`
}

func (c *cli) newProviderListCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List providers, selection, deployment and cache",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return c.providerList(cmd.OutOrStdout(), asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	return cmd
}

func (c *cli) newProviderCurrentCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "current",
		Short: "Show the provider chosen for the next start",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return c.providerCurrent(cmd.OutOrStdout(), asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	return cmd
}

func (c *cli) newProviderShowCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show NAME",
		Short: "Describe one provider with credentials redacted",
		Args:  exactArgs(1, "provider show requires a provider name"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return c.providerShow(cmd.OutOrStdout(), args[0], asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	return cmd
}

func (c *cli) newProviderSwitchCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "switch NAME",
		Short: "Prepare, validate and select one provider",
		Args:  exactArgs(1, "provider switch requires a provider name"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(args[0]) == "" {
				return usagef("provider switch requires a provider name")
			}
			return c.providerSwitch(cmd.Context(), cmd.OutOrStdout(), args[0])
		},
	}
}

func (c *cli) providerSwitch(ctx context.Context, out io.Writer, name string) error {
	paths, catalog, prefs, err := c.loadConfig()
	if err != nil {
		return err
	}
	a := app.New(paths, catalog, prefs)
	result, err := a.SwitchDetailed(ctx, name)
	if err != nil {
		return err
	}
	if result.Running {
		if _, err := fmt.Fprintf(out, "Switched provider %s (generation %s, pid %d)\n", result.Provider, result.Generation, result.Instance.PID); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintf(out, "Selected provider %s (generation %s, stopped)\n", result.Provider, result.Generation); err != nil {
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

// loadConfigTolerant loads config for cleanup/inspection commands that must
// keep working with missing or invalid configuration: providers fall back to
// an empty catalog and preferences fall back to documented defaults.
func (c *cli) loadConfigTolerant(paths config.Paths) (config.Catalog, config.Preferences, error, error) {
	opts := config.PreferencesOptions{
		HomeDir:    c.homeDir,
		WorkingDir: c.workingDir,
		GOOS:       runtime.GOOS,
	}
	catalog, providersErr := config.LoadProviders(filepath.Join(paths.ConfigDir, "providers.yaml"))
	if providersErr != nil {
		catalog = config.Catalog{}
	}
	prefs, prefsErr := config.LoadPreferences(filepath.Join(paths.ConfigDir, "mio.yaml"), opts)
	if prefsErr != nil {
		prefs = config.DefaultPreferencesFor(opts)
	}
	return catalog, prefs, providersErr, prefsErr
}

func (c *cli) loadConfig() (config.Paths, config.Catalog, config.Preferences, error) {
	paths, err := c.resolvePaths()
	if err != nil {
		return config.Paths{}, config.Catalog{}, config.Preferences{}, err
	}
	catalog, err := config.LoadProviders(filepath.Join(paths.ConfigDir, "providers.yaml"))
	if err != nil {
		return config.Paths{}, config.Catalog{}, config.Preferences{}, err
	}
	prefs, err := config.LoadPreferences(filepath.Join(paths.ConfigDir, "mio.yaml"), config.PreferencesOptions{
		HomeDir:    c.homeDir,
		WorkingDir: c.workingDir,
		GOOS:       runtime.GOOS,
	})
	if err != nil {
		return config.Paths{}, config.Catalog{}, config.Preferences{}, err
	}
	return paths, catalog, prefs, nil
}

func (c *cli) providerList(out io.Writer, asJSON bool) error {
	paths, catalog, prefs, err := c.loadConfig()
	if err != nil {
		return err
	}
	record, err := state.Load(paths.StateDir)
	if err != nil {
		return err
	}

	now := time.Now()
	names := catalog.Names()
	view := providerListView{
		Providers: make([]providerSummary, 0, len(names)),
	}
	if record.SelectedProvider != "" {
		selected := record.SelectedProvider
		view.SelectedProvider = &selected
	}
	if record.Deployment != nil && record.Deployment.Provider != "" {
		deployed := record.Deployment.Provider
		view.DeployedProvider = &deployed
	}

	for _, name := range names {
		provider, ok := catalog.Find(name)
		if !ok {
			continue
		}
		summary := providerSummary{
			Name:     provider.Name,
			Type:     provider.Type(),
			Selected: provider.Name == record.SelectedProvider,
			Deployed: record.Deployment != nil && provider.Name == record.Deployment.Provider,
			Cache:    inspectCache(provider, prefs.Mihomo.Home, now),
		}
		view.Providers = append(view.Providers, summary)
	}

	if asJSON {
		return writeJSON(out, view)
	}
	return writeProviderList(out, view)
}

func writeProviderList(out io.Writer, view providerListView) error {
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "NAME\tTYPE\tSELECTED\tDEPLOYED\tCACHE"); err != nil {
		return err
	}
	for _, provider := range view.Providers {
		selected := "no"
		if provider.Selected {
			selected = "yes"
		}
		deployed := "no"
		if provider.Deployed {
			deployed = "yes"
		}
		if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", provider.Name, provider.Type, selected, deployed, humanCache(provider.Cache)); err != nil {
			return err
		}
	}
	return tw.Flush()
}

func humanCache(cache cacheView) string {
	if cache.Path == "" {
		return "absent"
	}
	if !cache.Exists {
		return fmt.Sprintf("absent (%s)", cache.Path)
	}
	if cache.AgeSeconds == nil {
		return fmt.Sprintf("present (%s)", cache.Path)
	}
	age := (time.Duration(*cache.AgeSeconds) * time.Second).String()
	return fmt.Sprintf("%s (%s)", age, cache.Path)
}

func (c *cli) providerCurrent(out io.Writer, asJSON bool) error {
	paths, catalog, prefs, err := c.loadConfig()
	if err != nil {
		return err
	}
	record, err := state.Load(paths.StateDir)
	if err != nil {
		return err
	}
	resolution, err := config.ResolveProvider(config.ResolveInput{
		Catalog:     catalog,
		Preferences: prefs,
		Persisted:   record.SelectedProvider,
	})
	if err != nil {
		return err
	}

	view := providerCurrentView{
		SelectedProvider: resolution.Name,
		Source:           string(resolution.Source),
	}
	a := app.New(paths, catalog, prefs)
	runningProvider, running, err := a.RunningProvider(record)
	if err != nil {
		return err
	}
	if running {
		deployed := runningProvider
		view.DeployedProvider = &deployed
	}
	if asJSON {
		return writeJSON(out, view)
	}
	if _, err := fmt.Fprintf(out, "%s (%s)\n", view.SelectedProvider, humanSelectionSource(resolution.Source)); err != nil {
		return err
	}
	if view.DeployedProvider != nil {
		if *view.DeployedProvider != view.SelectedProvider {
			_, err = fmt.Fprintf(out, "Running provider: %s (deployed, different from selection)\n", *view.DeployedProvider)
		} else {
			_, err = fmt.Fprintf(out, "Running provider: %s (deployed)\n", *view.DeployedProvider)
		}
	}
	return err
}

func humanSelectionSource(source config.SelectionSource) string {
	switch source {
	case config.SourcePersisted:
		return "persisted selection"
	case config.SourceDefault:
		return "default-provider"
	case config.SourceSole:
		return "sole provider"
	case config.SourceExplicit:
		return "explicit provider"
	default:
		return string(source)
	}
}

func (c *cli) providerShow(out io.Writer, name string, asJSON bool) error {
	_, catalog, prefs, err := c.loadConfig()
	if err != nil {
		return err
	}
	if _, err := config.ResolveProvider(config.ResolveInput{Catalog: catalog, Explicit: name}); err != nil {
		return err
	}
	provider, ok := catalog.Find(name)
	if !ok {
		return fmt.Errorf("%w: provider %q does not exist", config.ErrProviderNotFound, name)
	}

	now := time.Now()
	view := providerShowView{
		Name:    provider.Name,
		Type:    provider.Type(),
		Headers: make(map[string]string),
		Cache:   inspectCache(provider, prefs.Mihomo.Home, now),
		Imports: make([]importView, 0, len(provider.Imports)),
	}
	if rawURL, ok := provider.URL(); ok {
		view.URL = config.RedactURL(rawURL)
	}
	for _, key := range provider.HeaderKeys() {
		view.Headers[key] = redactedValue
	}
	for _, rule := range provider.Imports {
		view.Imports = append(view.Imports, importView{
			Path:     overlay.FormatPath(rule.Path),
			Mode:     string(rule.Mode),
			Required: rule.Required,
		})
	}

	if asJSON {
		return writeJSON(out, view)
	}
	return writeProviderShow(out, view)
}

func writeProviderShow(out io.Writer, view providerShowView) error {
	if _, err := fmt.Fprintf(out, "Name: %s\nType: %s\n", view.Name, view.Type); err != nil {
		return err
	}
	if view.URL != "" {
		if _, err := fmt.Fprintf(out, "URL: %s\n", view.URL); err != nil {
			return err
		}
	}
	if len(view.Headers) == 0 {
		if _, err := fmt.Fprintln(out, "Headers: none"); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintln(out, "Headers:"); err != nil {
			return err
		}
		keys := make([]string, 0, len(view.Headers))
		for key := range view.Headers {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if _, err := fmt.Fprintf(out, "  %s: %s\n", key, view.Headers[key]); err != nil {
				return err
			}
		}
	}
	if _, err := fmt.Fprintf(out, "Cache: %s\n", humanCache(view.Cache)); err != nil {
		return err
	}
	if len(view.Imports) == 0 {
		if _, err := fmt.Fprintln(out, "Imports: none"); err != nil {
			return err
		}
		return nil
	}
	if _, err := fmt.Fprintln(out, "Imports:"); err != nil {
		return err
	}
	for _, rule := range view.Imports {
		suffix := ""
		if rule.Required {
			suffix = " (required)"
		}
		if _, err := fmt.Fprintf(out, "  %s: %s%s\n", rule.Path, rule.Mode, suffix); err != nil {
			return err
		}
	}
	return nil
}

func inspectCache(provider config.Provider, upstreamHome string, now time.Time) cacheView {
	path, ok := subscription.CachePath(provider, upstreamHome)
	if !ok {
		return cacheView{}
	}

	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return cacheView{Path: path, Exists: false}
	}
	age := now.Sub(info.ModTime())
	if age < 0 {
		age = 0
	}
	seconds := int64(age / time.Second)
	return cacheView{Path: path, Exists: true, AgeSeconds: &seconds}
}

func writeJSON(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}
