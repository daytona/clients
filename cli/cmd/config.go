// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"strconv"

	"github.com/spf13/cobra"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/config"
)

func init() {
	Register(func() *cobra.Command {
		c := &cobra.Command{Use: "config", Short: "Read and change CLI settings", GroupID: GroupOther, Annotations: map[string]string{annotationProfileOptional: "true"}}
		c.AddCommand(&cobra.Command{
			Use:   "get <key>",
			Short: "Print a setting (confirm)",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				a := FromContext(cmd.Context())
				switch args[0] {
				case "confirm":
					v := a.Config.Settings.ConfirmEnabled()
					return a.Printer().Raw(strconv.FormatBool(v), map[string]any{"confirm": v})
				}
				return cerr.Usage("unknown setting %q (known: confirm)", args[0])
			},
		})
		c.AddCommand(&cobra.Command{
			Use: "set <key> <value>",
			// The value is checked below, with a message naming true|false.
			Annotations: map[string]string{annotationFreeTextFrom: "1"},
			Short:       "Change a setting (confirm true|false — whether the commands --yes lists prompt at a terminal)",
			Long: "Change a setting.\n\n" +
				"confirm true|false: whether the commands that confirm ask at a terminal: every delete, remove,\n" +
				"revoke and leave command, Mac reservation purchases (reservation create, sandbox create-macos\n" +
				"without a reservation, a macOS sandbox start that auto-reserves), reservation renew,\n" +
				"reservation update --auto-renew=true or --auto-renew-when-empty=true,\n" +
				"org region proxy-token rotate with no or a zero --overlap,\n" +
				"billing plan set and billing automatic-top-up set.\n" +
				"It affects prompts only: in non-interactive mode (no terminal, --output json or yaml, or CI)\n" +
				"those commands always need --yes or DAYTONA_YES=1. --dry-run previews and every other\n" +
				"command, including creates that buy no Mac reservation and the other billing writes, never ask.",
			Args: cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				a := FromContext(cmd.Context())
				switch args[0] {
				case "confirm":
					// Only the two spellings the help names; strconv.ParseBool
					// would also take 1, t, TRUE and the like.
					var v bool
					switch args[1] {
					case "true":
						v = true
					case "false":
					default:
						return cerr.Usage("confirm wants true|false, got %q", args[1])
					}
					return a.Store.Update(func(c *config.Config, _ *config.Credentials) (bool, bool, error) {
						c.Settings.Confirm = &v
						return true, false, nil
					})
				}
				return cerr.Usage("unknown setting %q (known: confirm)", args[0])
			},
		})
		c.AddCommand(&cobra.Command{
			Use:   "path",
			Short: "Print the config directory",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				a := FromContext(cmd.Context())
				return a.Printer().Raw(a.Store.Dir, map[string]any{"path": a.Store.Dir})
			},
		})
		return c
	})
}
