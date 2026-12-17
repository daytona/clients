// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/spf13/cobra"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
)

// loginOnlyFamilies are the command groups whose requests go only to
// operations that admit a user login session and no API key (user_jwt alone
// in contract/api-openapi.json). loginOnlyExceptions are the commands in
// those groups that accept an API key, by command path or by the path of a
// group above them (`org region` covers every organization-region command,
// whose routes admit an organization API key; `project list` / `get` /
// `create` / `update` / `use` take one a service account owns). The `key` commands
// are no family: their routes admit such a key too.
// TestLoginOnlyCommandsSendOnlyToLoginOnlyOperations fails when a command
// covered here sends a request an API key could make.
var (
	loginOnlyFamilies   = map[string]bool{"billing": true, "invite": true, "member": true, "org": true, "org-key": true, "project": true, "role": true, "service-account": true}
	loginOnlyExceptions = map[string]bool{"org limits": true, "org region": true, "project create": true, "project get": true, "project list": true, "project update": true, "project use": true, "role list": true}
)

const loginOnlyHelp = "Needs a `daytona login` session: an API key (--api-key, DAYTONA_API_KEY, or one saved with `daytona login --token`) is refused before any request."

// commandPath is the command's path below the root ("billing wallet").
func commandPath(cmd *cobra.Command) string {
	return strings.TrimPrefix(strings.TrimPrefix(cmd.CommandPath(), cmd.Root().Name()), " ")
}

// isLoginOnly reports whether cmd belongs to a login-only family and is not
// one of its exceptions. A group (a command with subcommands) only prints
// help and is never refused.
func isLoginOnly(cmd *cobra.Command) bool {
	path := commandPath(cmd)
	family, _, _ := strings.Cut(path, " ")
	if !loginOnlyFamilies[family] || cmd.HasSubCommands() {
		return false
	}
	for prefix := path; prefix != family; prefix = prefix[:strings.LastIndex(prefix, " ")] {
		if loginOnlyExceptions[prefix] {
			return false
		}
	}
	return true
}

// loginOnlyRejectedHint replaces the generic 401 hint on a login-only
// command, which sends only a login session or a JWT-shaped bearer.
const loginOnlyRejectedHint = "this command needs a `daytona login` session, and the server refused the one sent: run `daytona login` (an API key is not accepted here)"

// documentLoginOnly adds loginOnlyHelp to the help of every login-only
// command, and of every group whose commands are all login-only, and wraps
// each login-only command's errors in withLoginOnlyHints.
func documentLoginOnly(c *cobra.Command) bool {
	all := true
	for _, sub := range c.Commands() {
		if !sub.IsAvailableCommand() {
			continue
		}
		if !documentLoginOnly(sub) {
			all = false
		}
	}
	if c.HasSubCommands() {
		family, _, _ := strings.Cut(commandPath(c), " ")
		if !all || !loginOnlyFamilies[family] {
			return false
		}
	} else if !isLoginOnly(c) {
		if run := c.RunE; run != nil && takesOrgKeyOnly(c) {
			c.RunE = func(cmd *cobra.Command, args []string) error {
				return withOrgKeyHint(cmd.Context(), FromContext(cmd.Context()), run(cmd, args))
			}
		}
		return false
	} else if run := c.RunE; run != nil {
		c.RunE = func(cmd *cobra.Command, args []string) error {
			return withLoginOnlyHints(FromContext(cmd.Context()), run(cmd, args))
		}
	}
	long := strings.TrimSpace(c.Long)
	if long == "" {
		long = c.Short + "."
	}
	c.Long = long + "\n\n" + loginOnlyHelp
	return true
}

// refuseStaticCredential stops a login-only command that would send a static
// credential before it selects an organization or sends a request: the
// server refuses every API key there with the same 401 as an invalid key. A
// bearer shaped like a JWT, such as a login's access token passed with
// --api-key, is sent as usual.
func refuseStaticCredential(cmd *cobra.Command, a *app.App) error {
	if !isLoginOnly(cmd) {
		return nil
	}
	return refuseStaticCredentialFor(cmd.Context(), a, commandPath(cmd))
}

// refuseStaticCredentialFor is refuseStaticCredential for an invocation that
// needs a login session on a command that does not always need one
// (`role list --custom`); usage names it in the message.
func refuseStaticCredentialFor(ctx context.Context, a *app.App, usage string) error {
	var e *cerr.Error
	switch a.CredentialSource {
	case "flag":
		e = cerr.New(cerr.ExitAuth, "`daytona %s` needs a `daytona login` session and does not accept an API key (--api-key)", usage).
			WithHint("drop --api-key, which replaces the saved login for this call, and sign in with `daytona login` if you have not")
	case "env":
		e = cerr.New(cerr.ExitAuth, "`daytona %s` needs a `daytona login` session and does not accept an API key (DAYTONA_API_KEY)", usage).
			WithHint("unset DAYTONA_API_KEY, which replaces the saved login, and sign in with `daytona login` if you have not")
	case "profile-token":
		e = cerr.New(cerr.ExitAuth, "`daytona %s` needs a `daytona login` session and does not accept the API key saved in profile %q", usage, a.Profile.Name).
			WithHint("run `daytona login` to replace it with a login session, or `daytona login --profile NAME` to sign in under another profile")
	default:
		return nil
	}
	cred, err := a.Credential(ctx)
	if err != nil {
		return err
	}
	if looksLikeJWT(strings.TrimSpace(cred)) {
		return nil
	}
	return e
}

// looksLikeJWT reports whether s has a JWT's shape: three non-empty
// base64url segments separated by dots. Daytona API keys contain no dot.
func looksLikeJWT(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for _, ch := range part {
			if !(ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_') {
				return false
			}
		}
	}
	return true
}

// loginOnlyNotLoggedInHint replaces the "not logged in" hint on a login-only
// command, which would otherwise suggest an API key the command refuses.
const loginOnlyNotLoggedInHint = "run `daytona login`; this command needs a login session and does not accept an API key"

// orgKeyCommands are the commands whose routes admit a login session or an
// organization API key a service account owns, and no other API key.
var orgKeyCommands = map[string]bool{"key": true, "project create": true, "project get": true, "project list": true, "project update": true, "project use": true}

// takesOrgKeyOnly reports whether cmd is, or is below, an orgKeyCommands entry.
func takesOrgKeyOnly(cmd *cobra.Command) bool {
	path := commandPath(cmd)
	for prefix := path; prefix != ""; {
		if orgKeyCommands[prefix] {
			return true
		}
		i := strings.LastIndex(prefix, " ")
		if i < 0 {
			break
		}
		prefix = prefix[:i]
	}
	return false
}

// orgKeyRejectedHint replaces the generic 401 hint on an orgKeyCommands
// command run with a static API key. The API answers 401 there for a
// project API key and for an organization API key that is invalid, revoked
// or expired; an organization API key no service account owns gets the
// API's own 403, which keeps its message.
const orgKeyRejectedHint = "credential rejected — this command takes a `daytona login` session or an organization API key owned by a service account; a project API key is not accepted here, and an organization API key may be revoked or expired"

// withOrgKeyHint gives a 401 from the API orgKeyRejectedHint when the
// command sent a static API key. A login's access token passed as a static
// bearer (shaped like a JWT) keeps the generic hint, whose fix is a new
// login.
func withOrgKeyHint(ctx context.Context, a *app.App, err error) error {
	var ce *cerr.Error
	var ae *api.APIError
	if errors.As(err, &ce) && errors.As(err, &ae) && ae.Status == http.StatusUnauthorized && sendsStaticAPIKey(ctx, a) {
		ce.Hint = orgKeyRejectedHint
	}
	return err
}

// sendsStaticAPIKey reports whether the invocation sends a static credential
// (--api-key, DAYTONA_API_KEY, `login --token`) that is not a login's access
// token passed as a bearer (shaped like a JWT).
func sendsStaticAPIKey(ctx context.Context, a *app.App) bool {
	if a == nil || !(a.HasExplicitCredential() || a.CredentialSource == "profile-token") {
		return false
	}
	cred, err := a.Credential(ctx)
	return err == nil && !looksLikeJWT(strings.TrimSpace(cred))
}

// withLoginOnlyHints gives a 401 from the API loginOnlyRejectedHint, and the
// error for a missing credential loginOnlyNotLoggedInHint.
func withLoginOnlyHints(a *app.App, err error) error {
	var ce *cerr.Error
	if !errors.As(err, &ce) {
		return err
	}
	var ae *api.APIError
	switch {
	case errors.As(err, &ae) && ae.Status == http.StatusUnauthorized:
		ce.Hint = loginOnlyRejectedHint
	case errors.Is(err, app.ErrNotLoggedIn) && a != nil:
		ce.Hint = a.WithLegacyConfigHint(loginOnlyNotLoggedInHint)
	}
	return err
}
