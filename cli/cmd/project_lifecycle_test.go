// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"testing"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/config"
	"github.com/stretchr/testify/require"
)

func projectLifecycleFixture() gen.ProjectLifecyclePolicy {
	seconds := int64(7200)
	pause := gen.LifecycleActionPause
	p := gen.EffectiveLifecyclePolicy{TimeoutSeconds: &seconds, OnTimeout: &pause, TimeoutSource: "project", WakeOnRequest: true}
	return gen.ProjectLifecyclePolicy{
		Policy: gen.ProjectLifecycleDefaults{Persistent: gen.PersistentLifecycleDefaults{TimeoutSeconds: &seconds, OnTimeout: &pause, WakeOnRequest: true}},
		Effective: gen.EffectiveLifecyclePolicies{
			Linux: gen.EffectiveLinuxLifecyclePolicies{Ephemeral: p, Persistent: p},
			Macos: gen.EffectiveMacosLifecyclePolicies{Ephemeral: p, Persistent: p},
		},
	}
}

func TestProjectLifecycleGet_returnsPolicy_whenSelectedOrNamed(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		args         []string
	}{
		{"selected", "json", nil},
		{"id", "json", []string{testProjA1}},
		{"name", "table", []string{"default"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			f := newFakeAPI(t)
			d := cfgDir(t)
			oidcProfile(t, d, f.srv.URL, time.Hour)
			store, err := config.Open(d)
			require.NoError(t, err)
			require.NoError(t, store.Update(func(c *config.Config, _ *config.Credentials) (bool, bool, error) {
				profile, ok := c.Profile("default")
				require.True(t, ok)
				profile.OrgID = testOrgA
				profile.ProjectByOrg[testOrgA] = testProjA1
				return true, false, nil
			}))
			path := "/projects/" + testProjA1 + "/lifecycle-policy"
			f.on("GET", "/orgs/"+testOrgA+"/projects", 200, projectsFixture(testOrgA, "default", "lab"))
			f.on("GET", path, 200, projectLifecycleFixture())
			args := append([]string{"--api-url", f.srv.URL, "-o", tc.output, "project", "lifecycle", "get"}, tc.args...)
			// When
			out, errb, code := run(t, d, nil, args...)
			// Then
			require.Zero(t, code, errb)
			assertBudgetAuthJWT(t, f, path)
			if tc.output == "json" {
				require.JSONEq(t, fixtureJSON(projectLifecycleFixture()), out)
			} else {
				require.Contains(t, out, "effective.linux.persistent.wake_on_request")
				require.Contains(t, out, "policy.persistent.timeout_seconds")
				require.Contains(t, out, "7200")
			}
		})
	}
}

func TestProjectLifecycleSet_replacesOnlyNamedBlocks_whenFlagsGiven(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		flags      []string
	}{
		{"ephemeral", `{"ephemeral":{"timeout_seconds":3600,"idle_timeout_seconds":600}}`,
			[]string{"--ephemeral-timeout", "1h", "--ephemeral-idle-timeout", "10m"}},
		{"persistent", `{"persistent":{"timeout_seconds":7200,"on_timeout":"pause","idle_timeout_seconds":300,"on_idle_timeout":"stop","wake_on_request":true}}`,
			[]string{"--persistent-timeout", "2h", "--persistent-on-timeout", "pause", "--persistent-idle-timeout", "5m", "--persistent-on-idle-timeout", "stop", "--persistent-wake-on-request"}},
		{"false retained", `{"persistent":{"wake_on_request":false}}`, []string{"--persistent-wake-on-request=false"}},
		{"clear ephemeral", `{"ephemeral":null}`, []string{"--clear-ephemeral"}},
		{"clear persistent", `{"persistent":null}`, []string{"--clear-persistent"}},
		{"both", `{"ephemeral":{"timeout_seconds":60},"persistent":{"wake_on_request":true}}`,
			[]string{"--ephemeral-timeout", "1m", "--persistent-wake-on-request"}},
		{"clear and replace", `{"ephemeral":null,"persistent":{"wake_on_request":false}}`,
			[]string{"--clear-ephemeral", "--persistent-wake-on-request=false"}},
		{"clear both", `{"ephemeral":null,"persistent":null}`, []string{"--clear-ephemeral", "--clear-persistent"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			f := newFakeAPI(t)
			d := cfgDir(t)
			oidcProfile(t, d, f.srv.URL, time.Hour)
			path := "/projects/" + testProjA1 + "/lifecycle-policy"
			f.on("PATCH", path, 200, projectLifecycleFixture())
			args := append([]string{"--api-url", f.srv.URL, "--org", testOrgA, "--project", testProjA1, "-o", "json", "project", "lifecycle", "set"}, tc.flags...)
			// When
			out, errb, code := run(t, d, nil, args...)
			// Then
			require.Zero(t, code, errb)
			require.Len(t, f.requests, 1, "no read-merge-write")
			require.JSONEq(t, tc.body, fixtureJSON(f.requests[0].Body))
			require.JSONEq(t, fixtureJSON(projectLifecycleFixture()), out)
			assertBudgetAuthJWT(t, f, path)
		})
	}
}

func TestProjectLifecycleSet_refusesInvalidFlags_beforeRequest(t *testing.T) {
	for _, flags := range [][]string{
		{}, {"--clear-persistent", "--persistent-wake-on-request=false"},
		{"--clear-ephemeral", "--ephemeral-timeout", "1h"},
		{"--persistent-on-timeout", "restart"}, {"--persistent-on-idle-timeout", "restart"},
		{"--ephemeral-timeout", "0s"}, {"--persistent-timeout", "-1s"},
		{"--ephemeral-timeout", "1.5s"}, {"--persistent-timeout", "2147483648s"},
		{"--ephemeral-idle-timeout", "59s"}, {"--persistent-idle-timeout", "59s"},
		{"--persistent-wake-on-request=maybe"},
	} {
		t.Run(fixtureJSON(flags), func(t *testing.T) {
			// Given
			f := newFakeAPI(t)
			d := cfgDir(t)
			oidcProfile(t, d, f.srv.URL, time.Hour)
			args := append([]string{"--api-url", f.srv.URL, "--org", testOrgA, "--project", testProjA1, "project", "lifecycle", "set"}, flags...)
			// When
			_, errb, code := run(t, d, nil, args...)
			// Then
			require.Equal(t, cerr.ExitUsage, code, errb)
			require.Empty(t, f.requests)
		})
	}
}

func TestProjectLifecycleGet_preservesFutureTimeoutSource_whenAPIAddsOne(t *testing.T) {
	// Given
	f := newFakeAPI(t)
	d := cfgDir(t)
	oidcProfile(t, d, f.srv.URL, time.Hour)
	policy := projectLifecycleFixture()
	policy.Effective.Linux.Persistent.TimeoutSource = "future_source"
	f.on(http.MethodGet, "/projects/"+testProjA1+"/lifecycle-policy", 200, policy)
	// When
	out, errb, code := run(t, d, nil, "--api-url", f.srv.URL, "--project", testProjA1, "--org", testOrgA, "-o", "json", "project", "lifecycle", "get")
	// Then (CLI resource JSON is the API's JSON, not SDK-normalized enums.)
	require.Zero(t, code, errb)
	require.JSONEq(t, fixtureJSON(policy), out)
}
