// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	apiclient "github.com/daytona/clients/api-client-go"
	"github.com/daytona/clients/cli/auth"
	"github.com/daytona/clients/cli/cmd/common"
	"github.com/daytona/clients/cli/config"
	"github.com/daytona/clients/cli/internal"
	view_common "github.com/daytona/clients/cli/views/common"
	"github.com/pkg/browser"
	"github.com/spf13/cobra"
	"golang.org/x/oauth2"
)

var LoginCmd = &cobra.Command{
	Use:   "login",
	Short: "Log in to Daytona",
	Long: `Log in to Daytona with your browser or with an API key.

The browser login opens (and prints) a one-time sign-in link on localhost that sends
the browser on to the sign-in page. The login can be completed only with the cookie that
the link gives to the first client that opens it; if the link is opened again without
that cookie, the login stops and saves nothing. On Linux, where the system's socket
tables can be read, requests from another user's process are refused (root, and the
user who ran sudo, are allowed; a request the tables do not list relies on the cookie
alone). Another process
can still make the login fail or wait; run the login again then, or use --api-key. On a
remote machine that your browser cannot reach on localhost, use --api-key.`,
	Args:    cobra.NoArgs,
	GroupID: internal.USER_GROUP,
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx := context.Background()

		if apiKeyFlag != "" {
			return updateProfileWithLogin(nil, &apiKeyFlag)
		}

		items := []view_common.SelectItem{
			{Title: "Login with Browser", Desc: "Authenticate using OAuth in your browser"},
			{Title: "Set Daytona API Key", Desc: "Authenticate using Daytona API key"},
		}

		choice, err := view_common.Select("Select Authentication Method", items)
		if err != nil {
			return fmt.Errorf("error running selection prompt: %w", err)
		}

		if choice == "" {
			return nil
		}

		if choice == "Set Daytona API Key" {
			// Prompt for API key
			apiKey, err := view_common.PromptForInput("", "Enter your Daytona API key", "You can find it in the Daytona dashboard - https://app.daytona.io/dashboard")
			if err != nil {
				return err
			}
			return updateProfileWithLogin(nil, &apiKey)
		}

		token, err := login(ctx)
		if err != nil {
			return err
		}

		return updateProfileWithLogin(token, nil)
	},
}

var (
	apiKeyFlag string
)

func init() {
	LoginCmd.Flags().StringVar(&apiKeyFlag, "api-key", "", "API key to use for authentication")
}

func updateProfileWithLogin(tokenConfig *config.Token, apiKey *string) error {
	c, err := config.GetConfig()
	if err != nil {
		return err
	}

	activeProfile, err := c.GetActiveProfile()
	if err != nil {
		if err == config.ErrNoProfilesFound {
			activeProfile, err = createInitialProfile(c)
			if err != nil {
				return err
			}
		} else {
			return err
		}
	}

	if apiKey != nil {
		activeProfile.Api.Token = nil
		activeProfile.Api.Key = apiKey

		view_common.RenderInfoMessageBold("Successfully set Daytona API key!")
	}

	if tokenConfig != nil {
		activeProfile.Api.Key = nil
		activeProfile.Api.Token = tokenConfig

		err = c.EditProfile(activeProfile)
		if err != nil {
			return err
		}

		organizationList, err := common.ListOrganizations(activeProfile)
		if err != nil {
			return err
		}

		activeProfile.ActiveOrganizationId = organizationAfterLogin(organizationList, activeProfile.ActiveOrganizationId)
	}

	return c.EditProfile(activeProfile)
}

// organizationAfterLogin keeps the organization the profile was using, so that
// re-authenticating does not silently switch the CLI back to the personal organization.
// It falls back to the personal organization when the logged-in user is not a member of
// the stored one (e.g. a different account logged into the same profile).
func organizationAfterLogin(organizationList []apiclient.Organization, stored *string) *string {
	if stored != nil {
		for _, organization := range organizationList {
			if organization.Id == *stored {
				return stored
			}
		}
	}

	personalOrganizationId := common.PersonalOrganizationId(organizationList)

	return &personalOrganizationId
}

func createInitialProfile(c *config.Config) (config.Profile, error) {
	profile := config.Profile{
		Id:   "initial",
		Name: "initial",
		Api: config.ServerApi{
			Url: defaultApiUrl(),
		},
	}

	return profile, c.AddProfile(profile)
}

func defaultApiUrl() string {
	if internal.Version == "v0.0.0-dev" {
		return "http://localhost:3001/api"
	}

	return config.GetDaytonaApiUrl()
}

// loginApiUrl is the API the login is for: the active profile's, or the one a new
// initial profile will get. Any other config problem is reported here, before the
// browser opens, rather than after the user has completed the login.
func loginApiUrl() (string, error) {
	c, err := config.GetConfig()
	if err != nil {
		return "", err
	}

	activeProfile, err := c.GetActiveProfile()
	if errors.Is(err, config.ErrNoProfilesFound) {
		return defaultApiUrl(), nil
	}
	if err != nil {
		return "", err
	}

	return activeProfile.Api.Url, nil
}

// oidcConfig is the oidc block of /api/config: the login the API currently advertises.
type oidcConfig struct {
	Issuer   string `json:"issuer"`
	ClientId string `json:"clientId"`
	Provider string `json:"provider"`
	// Cli is the WorkOS application for the CLI, configured apart from the
	// dashboard's so CLI sessions can have their own lifetime. Absent on APIs
	// without one.
	Cli *config.WorkOSClient `json:"cli,omitempty"`
}

// workosClient is the WorkOS application to log in through: the CLI's own when
// the API advertises it, else the dashboard's.
func (c oidcConfig) workosClient() config.WorkOSClient {
	if c.Cli != nil && c.Cli.Issuer != "" && c.Cli.ClientId != "" {
		return *c.Cli
	}

	return config.WorkOSClient{Issuer: c.Issuer, ClientId: c.ClientId}
}

const (
	workosProvider     = "workos"
	loginConfigTimeout = 10 * time.Second
)

// fetchOidcConfig decodes only the oidc block, so an API that predates a field of the
// full configuration schema does not break login. An API without `provider` is Auth0.
func fetchOidcConfig(ctx context.Context, apiUrl string) (oidcConfig, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(apiUrl, "/")+"/config", nil)
	if err != nil {
		return oidcConfig{}, err
	}

	client := &http.Client{Timeout: loginConfigTimeout}
	response, err := client.Do(request)
	if err != nil {
		return oidcConfig{}, fmt.Errorf("failed to fetch the login configuration: %w", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return oidcConfig{}, fmt.Errorf("failed to fetch the login configuration: %s", response.Status)
	}

	var body struct {
		Oidc oidcConfig `json:"oidc"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		return oidcConfig{}, fmt.Errorf("failed to decode the login configuration: %w", err)
	}

	return body.Oidc, nil
}

func login(ctx context.Context) (*config.Token, error) {
	apiUrl, err := loginApiUrl()
	if err != nil {
		return nil, err
	}

	advertised, err := fetchOidcConfig(ctx, apiUrl)
	if err != nil {
		return nil, err
	}

	var token *config.Token
	if advertised.Provider == workosProvider {
		token, err = loginWithWorkOS(ctx, advertised.workosClient())
	} else {
		token, err = loginWithAuth0(ctx)
	}
	if err != nil {
		return nil, err
	}

	view_common.RenderInfoMessageBold("Successfully logged in!")

	return token, nil
}

func loginWithWorkOS(ctx context.Context, client config.WorkOSClient) (*config.Token, error) {
	oauth2Config, err := auth.WorkOSConfig(client)
	if err != nil {
		return nil, err
	}

	// provider=authkit opens the hosted AuthKit page instead of a single provider.
	token, err := authorize(ctx, oauth2Config, oauth2.SetAuthURLParam("provider", "authkit"))
	if err != nil {
		return nil, err
	}

	return auth.NewToken(token, &client)
}

func loginWithAuth0(ctx context.Context) (*config.Token, error) {
	oauth2Config, provider, err := auth.Auth0Config(ctx)
	if err != nil {
		return nil, err
	}

	token, err := authorize(ctx, oauth2Config, oauth2.SetAuthURLParam("audience", config.GetAuth0Audience()))
	if err != nil {
		return nil, err
	}

	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok {
		return nil, fmt.Errorf("no id_token in token response")
	}

	verifier := provider.Verifier(&oidc.Config{ClientID: oauth2Config.ClientID})
	_, err = verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return nil, fmt.Errorf("failed to verify ID token: %w", err)
	}

	return auth.NewToken(token, nil)
}

// openBrowser opens a URL in the user's browser; tests replace it.
var openBrowser = browser.OpenURL

// authorize runs the browser login: Authorization Code with PKCE (RFC 7636), which
// replaces a client secret for this public client, and a local callback server.
func authorize(ctx context.Context, oauth2Config oauth2.Config, authURLOptions ...oauth2.AuthCodeOption) (*oauth2.Token, error) {
	state, err := auth.GenerateRandomState()
	if err != nil {
		return nil, fmt.Errorf("failed to generate random state: %w", err)
	}

	pkceVerifier := oauth2.GenerateVerifier()

	authURL := oauth2Config.AuthCodeURL(state, append(authURLOptions, oauth2.S256ChallengeOption(pkceVerifier))...)

	// The browser opens a one-time local sign-in link that binds the login to it and
	// redirects to the authorization URL, so only that link reaches the opener's command
	// line and the terminal.
	callbackServer, err := auth.StartCallbackServer(state, authURL)
	if err != nil {
		return nil, fmt.Errorf("authentication failed: %w", err)
	}
	defer callbackServer.Close()
	startURL := callbackServer.StartURL()

	view_common.RenderInfoMessageBold("Opening the browser for authentication ...")

	view_common.RenderInfoMessage("If opening fails, visit:\n")

	fmt.Println(startURL)

	_ = openBrowser(startURL)

	code, err := callbackServer.Wait()
	if err != nil {
		return nil, fmt.Errorf("authentication failed: %w", err)
	}

	token, err := oauth2Config.Exchange(ctx, code, oauth2.VerifierOption(pkceVerifier))
	if err != nil {
		return nil, fmt.Errorf("failed to exchange token: %w", err)
	}

	// Close waits for in-flight requests, so no second browser can be noticed after the check.
	callbackServer.Close()
	if err := callbackServer.Conflict(); err != nil {
		return nil, fmt.Errorf("authentication failed: %w", err)
	}

	return token, nil
}
