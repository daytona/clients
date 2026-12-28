// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/output"
	"github.com/spf13/cobra"
)

func init() {
	Register(newSecretCmd)
}

func newSecretCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "secret", Short: "Project secrets: set, list, get, delete", GroupID: GroupManagement}
	cmd.AddCommand(newSecretSetCmd(), newSecretListCmd(), newSecretGetCmd(), newSecretDeleteCmd())
	return cmd
}

func newSecretSetCmd() *cobra.Command {
	var value, fromFile string
	var useStdin bool
	var allowedDomains []string
	var description string
	cmd := &cobra.Command{Use: "set <name>", Short: "Create or update a project secret", Long: "Create or update a project secret and print it (never its value). The value is always required (--value, --from-file or --stdin) and is never returned by the API.\n" +
		"An existing secret is updated in place: the value is replaced, and the metadata options you do not pass (--allowed-domain, --description) keep their stored values. An existing secret with no allowed domains reaches no host, and the command warns until --allowed-domain sets them. A secret that does not exist yet is created, which also requires --allowed-domain.\n" +
		"Concurrent updates: two updates of an existing secret apply in turn, each changing only the fields it sends. A create fails with 412 SECRET_ALREADY_EXISTS if another caller created the secret first, or with 409 CONFLICT while another caller is creating it; run the command again to update it.", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if err := refuseResourceSearchName("secret", args[0]); err != nil {
			return err
		}
		count := 0
		if cmd.Flags().Changed("value") {
			count++
		}
		if cmd.Flags().Changed("from-file") {
			count++
		}
		if useStdin {
			count++
		}
		if err := mustOneOf(count, "--value", "--from-file", "--stdin"); err != nil {
			return err
		}
		if cmd.Flags().Changed("from-file") && strings.TrimSpace(fromFile) == "" {
			return cerr.Usage("--from-file is empty; pass the path of the file that holds the value")
		}
		secretValue, err := secretInputValue(value, fromFile, cmd.Flags().Changed("from-file"), useStdin)
		if err != nil {
			return err
		}
		// An empty value is never meant: it usually comes from an unset
		// variable or an empty file, and would overwrite the stored value,
		// which cannot be read back.
		if secretValue == "" {
			return cerr.Usage("the secret value is empty").
				WithHint("pass the value with --value, --from-file or --stdin; `daytona secret delete` removes a secret")
		}
		if cmd.Flags().Changed("value") {
			FromContext(cmd.Context()).Info("note: --value puts the secret in the process list and shell history; prefer --stdin or --from-file")
		}
		a := FromContext(cmd.Context())
		ctx := cmd.Context()
		client, _, err := a.WorkloadClient(ctx, pickProject(a))
		if err != nil {
			return err
		}
		path := "/secrets/" + url.PathEscape(args[0])
		input := secretSetInput{
			Value: secretValue, AllowedDomains: allowedDomains,
			Description: description, DescriptionSet: cmd.Flags().Changed("description"),
		}
		// An existing secret is updated in place: PATCH changes the value
		// and only the metadata options given, and the server keeps the
		// rest, so no read races a concurrent update.
		var stored api.Raw[gen.Secret]
		err = client.Do(ctx, http.MethodPatch, path, nil, secretPatchReq(input), &stored)
		if err == nil {
			if err := printSecret(a, stored); err != nil {
				return err
			}
			// The update keeps a stored empty scope (a secret from before
			// scopes were required), and an empty scope admits no host.
			if len(stored.V.AllowedDomains) == 0 {
				// Printed even with --quiet: the command succeeded, but the
				// secret it leaves is unusable.
				fmt.Fprintln(a.Stderr, output.SanitizeLine(fmt.Sprintf("warning: secret %s has no scope, so its value reaches no host until you set one: use --allowed-domain, or --allowed-domain '*' to allow any verified host", args[0])))
			}
			return nil
		}
		if cerr.ExitCode(err) != cerr.ExitNotFound {
			return err
		}
		putReq, err := secretCreateReq(input)
		if err != nil {
			return err
		}
		// The secret did not exist at the PATCH, so it is created only if it
		// still does not: a concurrent `secret set` that created it in the
		// meantime is reported (412 SECRET_ALREADY_EXISTS), not overwritten.
		headers := http.Header{"If-None-Match": {"*"}}
		if err := client.DoWithHeaders(ctx, http.MethodPut, path, nil, headers, putReq, &stored); err != nil {
			return err
		}
		return printSecret(a, stored)
	}}
	cmd.Flags().StringVar(&value, "value", "", "secret value on the command line — visible to other local users via the process list and shell history; prefer --stdin or --from-file")
	cmd.Flags().StringVar(&fromFile, "from-file", "", "read the secret value from a file; strips exactly one trailing newline (or CRLF)")
	cmd.Flags().BoolVar(&useStdin, "stdin", false, "read the secret value from stdin; strips exactly one trailing newline (or CRLF)")
	cmd.Flags().Var((*secretDomainFlag)(&allowedDomains), "allowed-domain", "hosts where this secret's value may be sent (repeatable or comma-separated; no empty entries; required when creating; omitted keeps an existing secret's allowed domains), or '*' to remove domain restrictions; '*' lets the value reach any HTTPS host including one a compromised sandbox controls")
	cmd.Flags().StringVar(&description, "description", "", "secret description (omitted keeps an existing secret's description; set to an empty string to clear it)")
	return cmd
}

func newSecretListCmd() *cobra.Command {
	var flags pageFlags
	probe := &searchProbe{}
	cmd := &cobra.Command{Use: "list", Short: "List project secrets (metadata only)", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		a := FromContext(cmd.Context())
		ctx := cmd.Context()
		client, _, err := a.WorkloadClient(ctx, pickProject(a))
		if err != nil {
			return err
		}
		fetch := func(ctx context.Context, cursor string) (output.List[api.Raw[gen.Secret]], error) {
			return getRawSearchOrListPage[gen.Secret](ctx, probe, client, "/secrets/search", "/secrets", listQuery(flags, cursor), "secrets")
		}
		var items output.List[api.Raw[gen.Secret]]
		if flags.all {
			items, err = collectPaged(ctx, flags.cursor, fetch)
		} else {
			items, err = fetch(ctx, flags.cursor)
		}
		if err != nil {
			return err
		}
		return listOutRaw(a.Printer(), listWithoutWriteOnly(items, writeOnlyFields.secret), func(rows []gen.Secret) output.Table {
			tableRows := make([][]string, 0, len(rows))
			for _, row := range rows {
				tableRows = append(tableRows, []string{row.Name, joinComma(row.AllowedDomains), row.UpdatedAt.Format(time.RFC3339)})
			}
			return output.Table{Headers: []string{"NAME", "ALLOWED_DOMAINS", "UPDATED_AT"}, Rows: tableRows}
		})
	}}
	addPageFlags(cmd, &flags)
	return cmd
}

func newSecretGetCmd() *cobra.Command {
	return &cobra.Command{Use: "get <name>", Short: "Show one project's secret metadata", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if err := refuseResourceSearchName("secret", args[0]); err != nil {
			return err
		}
		a := FromContext(cmd.Context())
		ctx := cmd.Context()
		client, _, err := a.WorkloadClient(ctx, pickProject(a))
		if err != nil {
			return err
		}
		var raw api.Raw[gen.Secret]
		if err := client.Do(ctx, http.MethodGet, "/secrets/"+url.PathEscape(args[0]), nil, nil, &raw); err != nil {
			return err
		}
		a.Info("Secret values are write-only and are never returned by the API.")
		return printSecret(a, raw)
	}}
}

func newSecretDeleteCmd() *cobra.Command {
	return &cobra.Command{Use: "delete <name>", Short: "Delete a project secret", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if err := refuseResourceSearchName("secret", args[0]); err != nil {
			return err
		}
		a := FromContext(cmd.Context())
		if err := a.Confirm("delete", "secret "+args[0]); err != nil {
			return err
		}
		ctx := cmd.Context()
		client, _, err := a.WorkloadClient(ctx, pickProject(a))
		if err != nil {
			return err
		}
		if err := client.Do(ctx, http.MethodDelete, "/secrets/"+url.PathEscape(args[0]), nil, nil, nil); err != nil {
			return err
		}
		return printAck(a, "name", args[0], "deleted", "")
	}}
}

type secretSetInput struct {
	Value          string
	AllowedDomains []string
	Description    string
	DescriptionSet bool
}

// secretPatchReq is the partial update of an existing secret: the value and
// the metadata options the caller gave; the server keeps every field the
// body omits. An empty --description is sent as "", as on a create.
func secretPatchReq(input secretSetInput) gen.UpdateSecretRequest {
	value := input.Value
	req := gen.UpdateSecretRequest{Value: &value}
	if len(input.AllowedDomains) > 0 {
		domains := input.AllowedDomains
		req.AllowedDomains = &domains
	}
	if input.DescriptionSet {
		desc := input.Description
		req.Description = &desc
	}
	return req
}

// secretCreateReq is the body that creates a secret, which needs a scope.
func secretCreateReq(input secretSetInput) (gen.SetSecretRequest, error) {
	if len(input.AllowedDomains) == 0 {
		return gen.SetSecretRequest{}, cerr.New(cerr.ExitUsage,
			"--allowed-domain is required when creating a secret; use --allowed-domain '*' to allow any verified host")
	}
	req := gen.SetSecretRequest{Value: &input.Value, AllowedDomains: &input.AllowedDomains}
	if input.DescriptionSet {
		desc := input.Description
		req.Description = &desc
	}
	return req, nil
}

// secretDomainFlag refuses empty CSV entries before pflag can discard them.
type secretDomainFlag []string

func (f *secretDomainFlag) String() string { return strings.Join(*f, ",") }

func (*secretDomainFlag) Type() string { return "strings" }

func (f *secretDomainFlag) Set(value string) error {
	if value == "" {
		return cerr.Usage("invalid allowed_domains entry: %q", value)
	}
	entries, err := csv.NewReader(strings.NewReader(value)).Read()
	if err != nil {
		return cerr.Usage("invalid --allowed-domain list: %v", err)
	}
	for i, entry := range entries {
		entries[i] = strings.TrimSpace(entry)
		if entries[i] == "" {
			return cerr.Usage("invalid allowed_domains entry: %q", entry)
		}
	}
	*f = append(*f, entries...)
	return nil
}

// secretInputValue reads the value from the one source the caller selected
// (by flag presence, never by the flag's content).
func secretInputValue(value, fromFile string, fromFileSet, useStdin bool) (string, error) {
	if fromFileSet {
		body, err := os.ReadFile(fromFile)
		if err != nil {
			return "", cerr.Wrap(cerr.ExitFailure, err, "read %s: %v", fromFile, err)
		}
		return trimOneTrailingLineEnding(string(body)), nil
	}
	if useStdin {
		body, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", cerr.Wrap(cerr.ExitFailure, err, "read stdin: %v", err)
		}
		return trimOneTrailingLineEnding(string(body)), nil
	}
	return value, nil
}

func trimOneTrailingLineEnding(value string) string {
	if strings.HasSuffix(value, "\r\n") {
		return strings.TrimSuffix(value, "\r\n")
	}
	return strings.TrimSuffix(value, "\n")
}

// printSecret prints a secret's metadata: the API's JSON without any value
// field, or a table.
func printSecret(a *app.App, raw api.Raw[gen.Secret]) error {
	raw = withoutWriteOnly(raw, writeOnlyFields.secret)
	resp := raw.V
	return a.Printer().Object(raw, [][2]string{{"name", resp.Name}, {"allowed_domains", joinComma(resp.AllowedDomains)}, {"updated_at", resp.UpdatedAt.Format(time.RFC3339)}})
}
