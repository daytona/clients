// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"net/url"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/spf13/cobra"
)

// The generated request's single pointers cannot distinguish omitted blocks
// from explicit nulls. An outer pointer selects a block; its nil value clears it.
type projectLifecycleUpdate struct {
	Ephemeral  **gen.UpdateEphemeralLifecycleDefaults  `json:"ephemeral,omitempty"`
	Persistent **gen.UpdatePersistentLifecycleDefaults `json:"persistent,omitempty"`
}

func newProjectLifecycleCmd() *cobra.Command {
	c := &cobra.Command{
		Use: "lifecycle", Short: "Get or replace project lifecycle defaults",
		Long: "Lifecycle defaults for new sandboxes, plus effective Linux and macOS policies.\n" +
			"macOS always uses platform defaults. Existing sandboxes are unchanged.",
	}
	c.AddCommand(&cobra.Command{
		Use: "get [id|name]", Short: "Show defaults and effective policies (default: selected project)",
		Args:    cobra.MaximumNArgs(1),
		Example: "  daytona project lifecycle get\n  daytona project lifecycle get lab -o json",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProjectLifecycle(cmd, args, nil)
		},
	})
	flags := &projectLifecycleFlags{}
	set := &cobra.Command{
		Use: "set [id|name]", Short: "Replace named lifecycle blocks (default: selected project)",
		Long: "Replace each block named by its flags; an omitted block is kept.\n" +
			"Fields omitted inside a replaced block are unset, not merged with current defaults.\n" +
			"--clear-ephemeral and --clear-persistent send null to clear a block; they cannot combine with that block's fields.\n" +
			"Timeouts take whole-second Go durations; idle timeouts must be at least 1m.\n" +
			"An omitted timeout inherits the platform limit; an omitted idle timeout disables it.\n" +
			"Actions take delete, stop or pause; class-specific support is decided by the API.",
		Args: cobra.MaximumNArgs(1),
		Example: "  daytona project lifecycle set --persistent-timeout 2h --persistent-on-timeout pause --persistent-wake-on-request\n" +
			"  daytona project lifecycle set lab --ephemeral-timeout 1h --ephemeral-idle-timeout 10m\n" +
			"  daytona project lifecycle set --clear-persistent",
		RunE: func(cmd *cobra.Command, args []string) error {
			request, err := flags.request(cmd)
			if err != nil {
				return err
			}
			return runProjectLifecycle(cmd, args, &request)
		},
	}
	flags.register(set)
	c.AddCommand(set)
	return c
}

func runProjectLifecycle(cmd *cobra.Command, args []string, request *projectLifecycleUpdate) error {
	a := FromContext(cmd.Context())
	mc, err := a.Client(cmd.Context())
	if err != nil {
		return err
	}
	id, err := budgetProjectID(cmd, mc, args)
	if err != nil {
		return err
	}
	path := "/projects/" + url.PathEscape(id) + "/lifecycle-policy"
	var response api.Raw[gen.ProjectLifecyclePolicy]
	if request == nil {
		err = mc.Do(cmd.Context(), http.MethodGet, path, nil, nil, &response)
	} else {
		err = mc.Do(cmd.Context(), http.MethodPatch, path, nil, request, &response)
	}
	if err != nil {
		return err
	}
	return a.Printer().Object(response, projectLifecycleKV(response.V))
}
