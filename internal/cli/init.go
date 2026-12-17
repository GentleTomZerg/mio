package cli

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	configassets "github.com/GentleTomZerg/mio/config"
)

var exampleFiles = []string{"base.yaml", "providers.yaml", "mio.yaml"}

func (c *cli) newInitCommand() *cobra.Command {
	var printOnly bool
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Seed missing configuration files from embedded examples",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return c.init(cmd.OutOrStdout(), printOnly)
		},
	}
	cmd.Flags().BoolVar(&printOnly, "print", false, "display embedded examples without writing or reading private values")
	return cmd
}

func (c *cli) init(out io.Writer, printOnly bool) error {
	if printOnly {
		return printExamples(out)
	}

	paths, err := c.resolvePaths()
	if err != nil {
		return err
	}
	return seedExamples(paths.ConfigDir, out)
}

func printExamples(out io.Writer) error {
	for _, name := range exampleFiles {
		data, err := fs.ReadFile(configassets.Examples, name)
		if err != nil {
			return fmt.Errorf("read embedded example %s: %w", name, err)
		}
		if _, err := fmt.Fprintf(out, "# ===== %s =====\n", name); err != nil {
			return err
		}
		if _, err := out.Write(data); err != nil {
			return err
		}
		if len(data) == 0 || data[len(data)-1] != '\n' {
			if _, err := fmt.Fprintln(out); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintln(out); err != nil {
			return err
		}
	}
	return nil
}

func seedExamples(configDir string, out io.Writer) error {
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return fmt.Errorf("create configuration directory: %w", err)
	}

	for _, name := range exampleFiles {
		data, err := fs.ReadFile(configassets.Examples, name)
		if err != nil {
			return fmt.Errorf("read embedded example %s: %w", name, err)
		}
		path := filepath.Join(configDir, name)

		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			if os.IsExist(err) {
				if _, err := fmt.Fprintf(out, "kept %s\n", path); err != nil {
					return err
				}
				continue
			}
			return fmt.Errorf("create %s: %w", path, err)
		}

		writeErr := writeAndClose(file, data)
		if writeErr != nil {
			_ = os.Remove(path)
			return fmt.Errorf("write %s: %w", path, writeErr)
		}
		if _, err := fmt.Fprintf(out, "created %s\n", path); err != nil {
			return err
		}
	}
	return nil
}

func writeAndClose(file *os.File, data []byte) error {
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}
