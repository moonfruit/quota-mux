package main

import (
	"io"
	"strings"

	"github.com/spf13/cobra"
)

func newRootCommand(output io.Writer) *cobra.Command {
	var configPath string
	cmd := &cobra.Command{
		Use:           "quota-mux",
		Short:         "Aggregate subscription quotas for T3 Code",
		Args:          cobra.NoArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		CompletionOptions: cobra.CompletionOptions{
			DisableDefaultCmd: true,
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return serve(cmd.Context(), configPath, cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "config.json", "JSON configuration file")
	cmd.SetOut(output)
	cmd.SetErr(output)
	return cmd
}

// Translate only the old standard-library spellings. Cobra owns all parsing.
// Flag values and everything following -- must remain untouched.
func legacyArgs(args []string) []string {
	result := make([]string, len(args))
	copy(result, args)
	for i := 0; i < len(result); i++ {
		switch arg := result[i]; {
		case arg == "--":
			return result
		case arg == "-config", arg == "--config", arg == "-c":
			if arg == "-config" {
				result[i] = "--config"
			}
			i++ // Skip the config path, even if it begins with a dash.
		case strings.HasPrefix(arg, "-config="):
			result[i] = "-" + arg
		case arg == "-help":
			result[i] = "--help"
		}
	}
	return result
}
