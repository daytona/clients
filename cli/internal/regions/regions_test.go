// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package regions

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

func TestTagOf(t *testing.T) {
	cases := map[string]string{
		"sbx_37EWfWxhwVEGTT5BcjfE2L-regionc":       "regionc",
		"37EWfWxhwVEGTT5BcjfE2L-regionc":           "regionc",
		"sbx_37EWfWxhwVEGTT5BcjfE2L-us-east-iad-2": "us-east-iad-2",
		"sbx_37EWfWxhwVEGTT5BcjfE2L":               "",
		"sbx_37EWfWxhwVEGTT5BcjfE2L-":              "",
		"dff9d7a8-8afd-4b06-8622-12913af6a130":     "",
		// Sandbox names carry no region, whatever their hyphens.
		"primes-sum":                 "",
		"wk-998-primes-sum":          "",
		"my-box-us-east-iad-2":       "",
		"sbx_box-us-east-iad-2":      "",
		"7fJk2mQpXv9dLc3RtY-regionc": "",
		"abc-":                       "",
	}
	for in, want := range cases {
		if got := TagOf(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestIsSandboxID(t *testing.T) {
	for _, id := range []string{
		"sbx_37EWfWxhwVEGTT5BcjfE2L-us-east-iad-2",
		"37EWfWxhwVEGTT5BcjfE2L",
		"sbx_1111111111111111",
		"dff9d7a8-8afd-4b06-8622-12913af6a130",
		"DFF9D7A88AFD4B06862212913AF6A130",
		"{dff9d7a8-8afd-4b06-8622-12913af6a130}",
		"urn:uuid:dff9d7a8-8afd-4b06-8622-12913af6a130",
	} {
		require.True(t, IsSandboxID(id), id)
	}
	for _, name := range []string{
		"primes-sum", "box", "sbx_box", "sbx-region-a", "s1",
		"sbx_37EWfWxhwVEGTT5BcjfE2L-",
		"sbx_37EWfWxhwVEGTT5BcjfE2LL",
		"dff9d7a8-8afd-4b06-8622-12913af6a13g",
	} {
		require.False(t, IsSandboxID(name), name)
	}
}

func TestTagOf_withCatalogTakesOnlyListedRegions(t *testing.T) {
	cat := &Catalog{Regions: []gen.Region{{Id: "b", ApiBaseUrl: str("https://one.example")}, {Id: "parent-region-b", ApiBaseUrl: str("https://other.example")}}}
	require.Equal(t, "parent-region-b", TagOf("sbx_37EWfWxhwVEGTT5BcjfE2L-parent-region-b", cat))
	require.Equal(t, "b", TagOf("sbx_37EWfWxhwVEGTT5BcjfE2L-b", cat))
	require.Equal(t, "Parent-Region-B", TagOf("sbx_37EWfWxhwVEGTT5BcjfE2L-Parent-Region-B", cat))
	require.Equal(t, "", TagOf("sbx_37EWfWxhwVEGTT5BcjfE2L-unknown", cat))
	require.Equal(t, "", TagOf("sbx_37EWfWxhwVEGTT5BcjfE2L-region-b", cat))
	// A name ending in a listed region is still a name.
	require.Equal(t, "", TagOf("abc-parent-region-b", cat))
}

func TestCatalogFind_matchesEveryListedRegion(t *testing.T) {
	home := "https://home"
	cat := &Catalog{Regions: []gen.Region{
		{Id: "region-root"},
		{Id: "group-z"},
		{Id: "group-z-sub"},
		{Id: "parent-region-b", Available: true},
		{Id: "region-a-1", ApiBaseUrl: str("https://other.example/"), Available: true},
	}}
	require.NotNil(t, cat.Find("PARENT-REGION-B"))
	require.Equal(t, home, BaseFor(*cat.Find("parent-region-b"), home), "a region without a URL uses the client base URL")
	require.Equal(t, "https://other.example", BaseFor(*cat.Find("region-a-1"), home))
	require.Equal(t, home, BaseFor(*cat.Find("region-root"), home))
	require.Nil(t, cat.Find("region-missing"))
}

func TestListRegionKeys_oneEndpointPerAPINamedByItsMostSpecificRegion(t *testing.T) {
	cat := &Catalog{Regions: []gen.Region{
		{Id: "region-root"},
		{Id: "group-a", ParentRegionIds: []string{"region-root"}},
		{Id: "region-a-1", ApiBaseUrl: str("https://other.example"), Available: true, ParentRegionIds: []string{"region-root", "group-a"}},
		{Id: "region-a-2", ApiBaseUrl: str("https://other.example"), Available: true, ParentRegionIds: []string{"region-root", "group-a"}},
		{Id: "group-z", ParentRegionIds: []string{"region-root"}},
		{Id: "group-z-sub", ParentRegionIds: []string{"region-root", "group-z"}},
		{Id: "parent-region-b", Available: true, ParentRegionIds: []string{"region-root", "group-z", "group-z-sub"}},
	}}
	require.Equal(t, map[string]string{
		"region-root": "parent-region-b", "group-z": "parent-region-b", "group-z-sub": "parent-region-b", "parent-region-b": "parent-region-b", "group-a": "parent-region-b",
		"region-a-1": "region-a-1", "region-a-2": "region-a-1",
	}, cat.ListRegionKeys("https://home", ""),
		"parent regions use the default URL, labeled by its most specific region")
}

func TestOrderedRegions_ordersParentsByParentRegionIDsNotByIDPrefix(t *testing.T) {
	// `region-a` sits under `parent-b` although no ID is a prefix of
	// the other; `group-z-old` shares a prefix with `group-z` but is not inside it.
	cat := &Catalog{Regions: []gen.Region{
		{Id: "region-root"},
		{Id: "region-a", ParentRegionIds: []string{"region-root", "group-z", "parent-b"}},
		{Id: "parent-b", ParentRegionIds: []string{"region-root", "group-z"}},
		{Id: "group-z", ParentRegionIds: []string{"region-root"}},
		{Id: "group-z-old", ParentRegionIds: []string{"region-root", "parent-c"}},
		{Id: "parent-c", ParentRegionIds: []string{"region-root"}},
	}}
	var ids []string
	for _, r := range cat.OrderedRegions() {
		ids = append(ids, r.Id)
	}
	require.Equal(t, []string{"group-z-old", "region-a", "group-z", "parent-b", "parent-c", "region-root"}, ids)
}

func TestSplitCursor(t *testing.T) {
	m := SplitCursor("region-c:aaa,region-d:bbb")
	if m["region-c"] != "aaa" || m["region-d"] != "bbb" {
		t.Fatal(m)
	}
	if SplitCursor("plain")[""] != "plain" {
		t.Fatal()
	}
}

func str(s string) *string { return &s }

func TestFanOutPartial(t *testing.T) {
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"sandboxes": []map[string]string{{"id": "a"}}, "next_cursor": "c1"})
	}))
	defer good.Close()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(502)
		_, _ = w.Write([]byte(`{"code":"BAD_GATEWAY","message":"down","source":"DAYTONA_API"}`))
	}))
	defer bad.Close()
	homeServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"sandboxes": []map[string]string{}})
	}))
	defer homeServer.Close()
	cat := &Catalog{Regions: []gen.Region{
		{Id: "region-root"},
		{Id: "region-c", ApiBaseUrl: str(good.URL), ParentRegionIds: []string{"region-root"}},
		{Id: "region-d", ApiBaseUrl: str(bad.URL), ParentRegionIds: []string{"region-root"}},
		// Regions without a URL share one request to the client base URL.
		{Id: "group-z", ParentRegionIds: []string{"region-root"}},
		{Id: "parent-region-b", Available: true, ParentRegionIds: []string{"region-root", "group-z"}},
	}}
	home := api.New(homeServer.URL, "k", "t")
	type item struct{ ID string }
	l, _ := FanOut(context.Background(), home, cat, "", func(ctx context.Context, c *api.Client, region string) (Page[item], error) {
		var resp struct {
			Sandboxes  []item `json:"sandboxes"`
			NextCursor string `json:"next_cursor"`
		}
		if err := c.Do(ctx, "GET", "/sandboxes", nil, nil, &resp); err != nil {
			return Page[item]{}, err
		}
		return Page[item]{Items: resp.Sandboxes, NextCursor: resp.NextCursor}, nil
	}, nil)
	if !l.Incomplete || len(l.Items) != 1 || len(l.Errors) != 1 || l.Errors[0].Region != "region-d" || l.Errors[0].Status != 502 {
		t.Fatalf("%+v", l)
	}
	// The default URL, labeled by parent-region-b, returned no continuation;
	// only region-c continues.
	if l.NextCursor != "region-c:c1" {
		t.Fatalf("cursor %q", l.NextCursor)
	}
	err := PartialError(l)
	if cerr.ExitCode(err) != cerr.ExitPartial || !strings.Contains(err.Error(), "region-d") {
		t.Fatal(err)
	}
	if d := cerr.DetailsOf(err); d.Source != "" || d.Code != "" {
		t.Fatalf("a partial list is not the CLI's own failure: %+v", d)
	}
	// An unknown --region is a usage error before any list request.
	called := false
	_, err = FanOut(context.Background(), home, cat, "nope", func(context.Context, *api.Client, string) (Page[item], error) {
		called = true
		return Page[item]{}, nil
	}, nil)
	if cerr.ExitCode(err) != cerr.ExitUsage || called {
		t.Fatalf("unknown region: %v (called=%v)", err, called)
	}
	// When no endpoint answers, the failure is the first endpoint's own.
	_, err = FanOut(context.Background(), home, cat, "region-d", func(ctx context.Context, c *api.Client, region string) (Page[item], error) {
		return Page[item]{}, c.Do(ctx, "GET", "/sandboxes", nil, nil, nil)
	}, nil)
	if cerr.ExitCode(err) != cerr.ExitFailure || !strings.Contains(err.Error(), "502") {
		t.Fatalf("all failed: %v", err)
	}
}

func TestClientFor(t *testing.T) {
	cat := &Catalog{Regions: []gen.Region{{Id: "region-c", ApiBaseUrl: str("https://region-c.example")}}}
	home := api.New("https://home", "k", "t")
	if c := ClientFor(context.Background(), home, cat, "sbx_37EWfWxhwVEGTT5BcjfE2L-region-c"); c.BaseURL != "https://region-c.example" {
		t.Fatal(c.BaseURL)
	}
	if c := ClientFor(context.Background(), home, cat, "abc-zzz"); c.BaseURL != "https://home" {
		t.Fatal("unknown tag falls back to home")
	}
	if c := ClientFor(context.Background(), home, nil, "sbx_37EWfWxhwVEGTT5BcjfE2L-region-c"); c.BaseURL != "https://home" {
		t.Fatal("nil catalog -> home")
	}
}

func TestClientFor_refusesAPlainHTTPRegionAPIURL(t *testing.T) {
	// Given an https deployment whose catalog lists a region with a plain
	// http API URL for a public host, and one on a loopback host.
	var hits atomic.Int32
	loopback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer loopback.Close()
	cat := &Catalog{Regions: []gen.Region{
		{Id: "region-c", ApiBaseUrl: str("http://192.0.2.1")},
		{Id: "region-l", ApiBaseUrl: str(loopback.URL)},
	}}
	home := api.New("https://home.example", "secret-key", "t")
	// When a sandbox of each region is read.
	err := ClientFor(context.Background(), home, cat, "sbx_37EWfWxhwVEGTT5BcjfE2L-region-c").Do(context.Background(), http.MethodGet, "/sandboxes/sbx_37EWfWxhwVEGTT5BcjfE2L-region-c", nil, nil, nil)
	// Then the public http one fails before any request, naming no URL or key.
	require.Error(t, err)
	require.Contains(t, err.Error(), "regional API URL that does not use https")
	require.NotContains(t, err.Error(), "192.0.2.1")
	require.NotContains(t, err.Error(), "secret-key")
	// And the loopback one is used.
	require.NoError(t, ClientFor(context.Background(), home, cat, "sbx_37EWfWxhwVEGTT5BcjfE2L-region-l").Do(context.Background(), http.MethodGet, "/sandboxes/sbx_37EWfWxhwVEGTT5BcjfE2L-region-l", nil, nil, nil))
	require.Equal(t, int32(1), hits.Load())
}
