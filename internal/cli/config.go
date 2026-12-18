package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/overlay"
	"github.com/GentleTomZerg/mio/internal/state"
	"github.com/GentleTomZerg/mio/internal/subscription"
)

type explainRuleView struct {
	Path       string   `json:"path"`
	Mode       string   `json:"mode"`
	Required   bool     `json:"required"`
	Outcome    string   `json:"outcome"`
	Reason     string   `json:"reason"`
	Additions  int      `json:"additions"`
	Duplicates int      `json:"duplicates"`
	Collisions int      `json:"collisions"`
	Conflicts  []string `json:"conflicts"`
	Failed     bool     `json:"failed"`
}

type explainSummaryView struct {
	Additions  int `json:"additions"`
	Duplicates int `json:"duplicates"`
	Collisions int `json:"collisions"`
	Skips      int `json:"skips"`
	Warnings   int `json:"warnings"`
	Conflicts  int `json:"conflicts"`
	Failures   int `json:"failures"`
}

type explainView struct {
	Provider         string             `json:"provider"`
	Cache            cacheView          `json:"cache"`
	Rules            []explainRuleView  `json:"rules"`
	Summary          explainSummaryView `json:"summary"`
	RequiredFailures []string           `json:"required_failures"`
}

type offlineContext struct {
	paths      config.Paths
	provider   config.Provider
	resolution config.Resolution
	base       *yaml.Node
	snapshot   subscription.Snapshot
}

func (c *cli) newConfigCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Build, validate and explain configuration offline",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(c.newConfigBuildCommand())
	cmd.AddCommand(c.newConfigValidateCommand())
	cmd.AddCommand(c.newConfigExplainCommand())
	return cmd
}

func (c *cli) newConfigBuildCommand() *cobra.Command {
	var providerName, outputPath string
	cmd := &cobra.Command{
		Use:   "build",
		Short: "Assemble a runtime offline and report a summary",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			outputSet := cmd.Flags().Changed("output")
			if outputSet && outputPath == "" {
				return usagef("--output requires a file path")
			}
			return c.configBuild(cmd.OutOrStdout(), providerName, outputPath, outputSet)
		},
	}
	cmd.Flags().StringVar(&providerName, "provider", "", "provider name")
	cmd.Flags().StringVar(&outputPath, "output", "", "write secret-bearing runtime YAML to this private file")
	return cmd
}

func (c *cli) newConfigValidateCommand() *cobra.Command {
	var providerName string
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Check inputs, rules and assembled structure offline",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return c.configValidate(cmd.OutOrStdout(), providerName)
		},
	}
	cmd.Flags().StringVar(&providerName, "provider", "", "provider name")
	return cmd
}

func (c *cli) newConfigExplainCommand() *cobra.Command {
	var providerName string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "explain",
		Short: "Show cache provenance and import outcomes without values",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return c.configExplain(cmd.OutOrStdout(), providerName, asJSON)
		},
	}
	cmd.Flags().StringVar(&providerName, "provider", "", "provider name")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	return cmd
}

func (c *cli) loadOfflineContext(explicitProvider string) (offlineContext, error) {
	paths, catalog, prefs, err := c.loadConfig()
	if err != nil {
		return offlineContext{}, err
	}
	record, err := state.Load(paths.StateDir)
	if err != nil {
		return offlineContext{}, err
	}
	resolution, err := config.ResolveProvider(config.ResolveInput{
		Catalog:     catalog,
		Preferences: prefs,
		Persisted:   record.SelectedProvider,
		Explicit:    explicitProvider,
	})
	if err != nil {
		return offlineContext{}, err
	}
	provider, ok := catalog.Find(resolution.Name)
	if !ok {
		return offlineContext{}, fmt.Errorf("%w: provider %q does not exist", config.ErrProviderNotFound, resolution.Name)
	}
	base, err := config.LoadBase(filepath.Join(paths.ConfigDir, "base.yaml"))
	if err != nil {
		return offlineContext{}, err
	}
	snapshot, err := subscription.LoadSnapshot(provider, prefs.Mihomo.Home)
	if err != nil {
		return offlineContext{}, err
	}
	return offlineContext{
		paths:      paths,
		provider:   provider,
		resolution: resolution,
		base:       base,
		snapshot:   snapshot,
	}, nil
}

func cacheViewFromSnapshot(snapshot subscription.Snapshot, now time.Time) cacheView {
	if snapshot.Path == "" {
		return cacheView{}
	}
	view := cacheView{Path: snapshot.Path, Exists: snapshot.Exists}
	if snapshot.Exists {
		age := now.Sub(snapshot.ModTime)
		if age < 0 {
			age = 0
		}
		seconds := int64(age / time.Second)
		view.AgeSeconds = &seconds
	}
	return view
}

func newExplainView(ctx offlineContext, report overlay.Report) explainView {
	view := explainView{
		Provider:         ctx.provider.Name,
		Cache:            cacheViewFromSnapshot(ctx.snapshot, time.Now()),
		Rules:            make([]explainRuleView, 0, len(report.Changes)),
		RequiredFailures: make([]string, 0, len(report.RequiredFailures)),
		Summary: explainSummaryView{
			Additions:  report.Summary.Additions,
			Duplicates: report.Summary.Duplicates,
			Collisions: report.Summary.Collisions,
			Skips:      report.Summary.Skips,
			Warnings:   report.Summary.Warnings,
			Conflicts:  report.Summary.Conflicts,
			Failures:   report.Summary.Failures,
		},
	}
	for _, change := range report.Changes {
		conflicts := make([]string, 0, len(change.Conflicts))
		conflicts = append(conflicts, change.Conflicts...)
		view.Rules = append(view.Rules, explainRuleView{
			Path:       change.Path,
			Mode:       string(change.Mode),
			Required:   change.Required,
			Outcome:    change.Outcome,
			Reason:     change.Reason,
			Additions:  change.Additions,
			Duplicates: change.Duplicates,
			Collisions: change.Collisions,
			Conflicts:  conflicts,
			Failed:     change.Failed,
		})
	}
	view.RequiredFailures = append(view.RequiredFailures, report.RequiredFailures...)
	return view
}

func formatSummary(summary explainSummaryView) string {
	return fmt.Sprintf("additions=%d duplicates=%d collisions=%d skips=%d warnings=%d conflicts=%d failures=%d",
		summary.Additions, summary.Duplicates, summary.Collisions, summary.Skips,
		summary.Warnings, summary.Conflicts, summary.Failures)
}

func formatImportSummary(summary overlay.Summary) string {
	return fmt.Sprintf("additions=%d duplicates=%d collisions=%d conflicts=%d skips=%d warnings=%d",
		summary.Additions, summary.Duplicates, summary.Collisions,
		summary.Conflicts, summary.Skips, summary.Warnings)
}

func (c *cli) configBuild(out io.Writer, providerName, outputPath string, outputSet bool) error {
	ctx, err := c.loadOfflineContext(providerName)
	if err != nil {
		return err
	}
	var resolvedOutput string
	if outputSet {
		resolvedOutput, err = c.resolveOutputPath(outputPath)
		if err != nil {
			return err
		}
		if err := ensureOutsideManagedGenerations(resolvedOutput, ctx.paths.StateDir); err != nil {
			return err
		}
	}

	result, buildErr := config.Build(config.BuildInput{
		Base:         ctx.base,
		Subscription: ctx.snapshot.Node,
		Provider:     ctx.provider,
	})
	if buildErr != nil {
		return buildErr
	}
	view := newExplainView(ctx, result.Report)

	if outputSet {
		if err := writePrivateFile(resolvedOutput, result.Runtime); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(out, "Provider: %s\nCache: %s\nSummary: %s\n",
		view.Provider, humanCache(view.Cache), formatSummary(view.Summary)); err != nil {
		return err
	}
	if outputSet {
		_, err := fmt.Fprintf(out, "Output: %s (mode 0600, outside managed generations)\n", resolvedOutput)
		return err
	}
	_, err = fmt.Fprintln(out, "Output: not written (use --output FILE to write private YAML)")
	return err
}

func (c *cli) configExplain(out io.Writer, providerName string, asJSON bool) error {
	ctx, err := c.loadOfflineContext(providerName)
	if err != nil {
		return err
	}
	result, buildErr := config.Build(config.BuildInput{
		Base:         ctx.base,
		Subscription: ctx.snapshot.Node,
		Provider:     ctx.provider,
	})
	view := newExplainView(ctx, result.Report)
	if asJSON {
		if err := writeJSON(out, view); err != nil {
			return err
		}
	} else if err := writeExplain(out, view); err != nil {
		return err
	}
	return buildErr
}

func writeExplain(out io.Writer, view explainView) error {
	if _, err := fmt.Fprintf(out, "Provider: %s\nCache: %s\n", view.Provider, humanCache(view.Cache)); err != nil {
		return err
	}
	if len(view.Rules) == 0 {
		if _, err := fmt.Fprintln(out, "Rules: none"); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintln(out, "Rules:"); err != nil {
			return err
		}
		for _, rule := range view.Rules {
			required := "false"
			if rule.Required {
				required = "true"
			}
			if _, err := fmt.Fprintf(out, "  %s [%s, required=%s] %s (additions=%d duplicates=%d collisions=%d): %s",
				rule.Path, rule.Mode, required, rule.Outcome,
				rule.Additions, rule.Duplicates, rule.Collisions, rule.Reason); err != nil {
				return err
			}
			if len(rule.Conflicts) > 0 {
				if _, err := fmt.Fprintf(out, " conflicts=%s", strings.Join(rule.Conflicts, ",")); err != nil {
					return err
				}
			}
			if _, err := fmt.Fprintln(out); err != nil {
				return err
			}
		}
	}
	if _, err := fmt.Fprintf(out, "Summary: %s\n", formatSummary(view.Summary)); err != nil {
		return err
	}
	if len(view.RequiredFailures) > 0 {
		_, err := fmt.Fprintf(out, "Required failures: %s\n", strings.Join(view.RequiredFailures, ", "))
		return err
	}
	_, err := fmt.Fprintln(out, "Required failures: none")
	return err
}

func (c *cli) configValidate(out io.Writer, providerName string) error {
	ctx, err := c.loadOfflineContext(providerName)
	if err != nil {
		return err
	}
	result, buildErr := config.Build(config.BuildInput{
		Base:         ctx.base,
		Subscription: ctx.snapshot.Node,
		Provider:     ctx.provider,
	})

	inputFailed := buildErr != nil && len(result.Report.Changes) == 0 && len(result.Report.RequiredFailures) == 0
	if _, err := fmt.Fprintln(out, "Checks:"); err != nil {
		return err
	}
	if inputFailed {
		if _, err := fmt.Fprintf(out, "  inputs: failed (%v)\n", buildErr); err != nil {
			return err
		}
	} else if _, err := fmt.Fprintln(out, "  inputs: ok (base.yaml, providers.yaml, mio.yaml)"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  selection: ok (%s from %s)\n", ctx.resolution.Name, humanSelectionSource(ctx.resolution.Source)); err != nil {
		return err
	}
	if len(ctx.provider.Imports) == 0 {
		if _, err := fmt.Fprintln(out, "  import policy: ok (no import rules configured)"); err != nil {
			return err
		}
	} else if _, err := fmt.Fprintf(out, "  import policy: ok (%d rules)\n", len(ctx.provider.Imports)); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  cache snapshot: %s\n", describeValidateCache(ctx)); err != nil {
		return err
	}

	if inputFailed {
		if _, err := fmt.Fprintln(out, "  imports: not checked (inputs failed)"); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(out, "  assembled structure: not checked (inputs failed)"); err != nil {
			return err
		}
		return buildErr
	}

	if buildErr != nil {
		detail := buildErr.Error()
		if len(result.Report.RequiredFailures) > 0 {
			detail = "required failures: " + strings.Join(result.Report.RequiredFailures, ", ")
		}
		if _, err := fmt.Fprintf(out, "  imports: failed (%s)\n", detail); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(out, "  assembled structure: not checked (imports failed)"); err != nil {
			return err
		}
		return buildErr
	}

	if _, err := fmt.Fprintf(out, "  imports: ok (%s)\n", formatImportSummary(result.Report.Summary)); err != nil {
		return err
	}
	if err := config.ValidateRuntime(result.Runtime, ctx.provider.Name); err != nil {
		if _, writeErr := fmt.Fprintf(out, "  assembled structure: failed (%v)\n", err); writeErr != nil {
			return writeErr
		}
		return err
	}
	_, err = fmt.Fprintf(out, "  assembled structure: ok (exactly one provider %q; no private metadata)\n", ctx.provider.Name)
	return err
}

func describeValidateCache(ctx offlineContext) string {
	view := cacheViewFromSnapshot(ctx.snapshot, time.Now())
	if view.Path == "" {
		if len(ctx.provider.Imports) > 0 {
			return "warning (no cache path configured)"
		}
		return "ok (no cache path configured)"
	}
	if !view.Exists {
		if ctx.provider.Type() == "file" {
			return fmt.Sprintf("warning (local file provider cache missing at %s)", view.Path)
		}
		if len(ctx.provider.Imports) > 0 {
			return fmt.Sprintf("warning (missing at %s; optional imports will be skipped)", view.Path)
		}
		return fmt.Sprintf("ok (absent at %s; no imports configured)", view.Path)
	}
	age := "unknown age"
	if view.AgeSeconds != nil {
		age = (time.Duration(*view.AgeSeconds) * time.Second).String()
	}
	return fmt.Sprintf("ok (%s at %s)", age, view.Path)
}

func (c *cli) resolveOutputPath(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("output path must not be empty")
	}
	path := raw
	if path == "~" || strings.HasPrefix(path, "~/") {
		if c.homeDir == "" {
			return "", fmt.Errorf("resolve output path: home directory is unavailable")
		}
		if path == "~" {
			path = c.homeDir
		} else {
			path = filepath.Join(c.homeDir, strings.TrimPrefix(path, "~/"))
		}
	}
	if !filepath.IsAbs(path) {
		if c.workingDir == "" {
			return "", fmt.Errorf("resolve output path: working directory is unavailable")
		}
		path = filepath.Join(c.workingDir, path)
	}
	return filepath.Clean(path), nil
}

func ensureOutsideManagedGenerations(outputPath, stateDir string) error {
	generations := filepath.Clean(filepath.Join(stateDir, "generations"))
	if pathWithin(outputPath, generations) || pathWithin(canonicalPath(outputPath), canonicalPath(generations)) {
		return fmt.Errorf("output path %s must be outside managed generations %s", outputPath, generations)
	}
	return nil
}

func pathWithin(path, dir string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func canonicalPath(path string) string {
	path = filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(canonicalPath(parent), filepath.Base(path))
}

func writePrivateFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create output directory %s: %w", dir, err)
	}
	if info, err := os.Lstat(path); err == nil && info.IsDir() {
		return fmt.Errorf("output path %s is a directory", path)
	} else if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("inspect output path %s: %w", path, err)
	}
	tmp, err := os.CreateTemp(dir, ".mio-runtime-*")
	if err != nil {
		return fmt.Errorf("create temporary output in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("set output permissions: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write output %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync output %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close output %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace output %s: %w", path, err)
	}
	cleanup = false
	if dirFile, err := os.Open(dir); err == nil {
		_ = dirFile.Sync()
		_ = dirFile.Close()
	}
	return nil
}
