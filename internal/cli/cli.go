// Package cli defines the mio command surface and terminal output.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/spf13/cobra"

	"github.com/GentleTomZerg/mio/internal/config"
)

// Options supplies the process boundary for one CLI invocation.
type Options struct {
	Version string
	Stdout  io.Writer
	Stderr  io.Writer
	Getenv  func(string) string
	HomeDir func() (string, error)
	Getwd   func() (string, error)
}

func (o Options) withDefaults() Options {
	if o.Version == "" {
		o.Version = "dev"
	}
	if o.Stdout == nil {
		o.Stdout = os.Stdout
	}
	if o.Stderr == nil {
		o.Stderr = os.Stderr
	}
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.HomeDir == nil {
		o.HomeDir = os.UserHomeDir
	}
	if o.Getwd == nil {
		o.Getwd = os.Getwd
	}
	return o
}

type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

func usagef(format string, args ...any) error {
	return &exitError{code: 2, err: fmt.Errorf(format, args...)}
}

func noArgs(_ *cobra.Command, args []string) error {
	if len(args) != 0 {
		return usagef("unexpected argument %q", args[0])
	}
	return nil
}

type cli struct {
	opts Options

	configDir string
	verbose   bool

	pathsOnce  sync.Once
	paths      config.Paths
	pathsErr   error
	homeDir    string
	workingDir string
}

func (c *cli) resolvePaths() (config.Paths, error) {
	c.pathsOnce.Do(func() {
		home, err := c.opts.HomeDir()
		if err != nil {
			c.pathsErr = fmt.Errorf("resolve user home directory: %w", err)
			return
		}
		wd, err := c.opts.Getwd()
		if err != nil {
			c.pathsErr = fmt.Errorf("resolve working directory: %w", err)
			return
		}
		c.homeDir = home
		c.workingDir = wd
		c.paths, c.pathsErr = config.ResolvePaths(config.PathOptions{
			ConfigDirFlag: c.configDir,
			Getenv:        c.opts.Getenv,
			HomeDir:       home,
			WorkingDir:    wd,
		})
	})
	return c.paths, c.pathsErr
}

// Run executes the command line and translates the outcome to an exit code:
// 0 for success, 1 for operational failure, and 2 for usage errors.
func Run(ctx context.Context, args []string, opts Options) int {
	opts = opts.withDefaults()
	c := &cli{opts: opts}
	root := c.newRootCommand()
	root.SetArgs(args)

	err := root.ExecuteContext(ctx)
	if err == nil {
		return 0
	}

	var exitErr *exitError
	if errors.As(err, &exitErr) {
		fmt.Fprintln(opts.Stderr, exitErr.err)
		if exitErr.code == 2 {
			fmt.Fprintln(opts.Stderr, "Run 'mio --help' for usage.")
		}
		return exitErr.code
	}

	fmt.Fprintln(opts.Stderr, err)
	return 1
}

func (c *cli) newRootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:           "mio",
		Short:         "Build and control a mihomo runtime for one provider",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return usagef("unknown command %q", args[0])
			}
			return cmd.Help()
		},
	}
	root.SetOut(c.opts.Stdout)
	root.SetErr(c.opts.Stderr)
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return usagef("%v", err)
	})

	root.PersistentFlags().StringVar(&c.configDir, "config-dir", "", "configuration directory")
	root.PersistentFlags().BoolVar(&c.verbose, "verbose", false, "enable verbose diagnostics on stderr")

	root.AddCommand(c.newInitCommand())
	root.AddCommand(c.newProviderCommand())
	root.AddCommand(c.newConfigCommand())
	root.AddCommand(c.newStartCommand())
	root.AddCommand(c.newRestartCommand())
	root.AddCommand(c.newStopCommand())
	root.AddCommand(c.newRecoverCommand())
	root.AddCommand(c.newDoctorCommand())
	root.AddCommand(c.newStatusCommand())
	root.AddCommand(c.newVersionCommand())
	return root
}

func (c *cli) newVersionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the mio build version",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fmt.Fprintln(cmd.OutOrStdout(), c.opts.Version)
			return nil
		},
	}
}
