// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"strings"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/input"
	"github.com/spf13/cobra"
)

const (
	imageRegionDeprecation     = "warning: Image region is deprecated. Use --builder-region or builder_sandbox.region_id."
	builderSandboxHint         = `use {"builder_sandbox": {"region_id": "<region>"}}`
	imageListRegionDeprecation = "warning: Filtering images by region is deprecated and will stop working."
)

// builderSandboxFields are the --file keys takeImageRegion reads.
var builderSandboxFields = &input.Fields{Object: map[string]*input.Fields{
	"builder_sandbox": {Object: map[string]*input.Fields{"region_id": nil}},
}}

// addImageRegionFlags registers --builder-region and the deprecated --region
// on a command that makes an image.
func addImageRegionFlags(cmd *cobra.Command, verb string) {
	cmd.Flags().String("builder-region", "", "region to "+verb+" the image in, from 'daytona region list' but not a group of regions such as earth (default: the project's, then the organization's, then the platform's); overrides --file's builder_sandbox.region_id")
	flagPlaceholder(cmd.Flags(), "builder-region", "REGION")
	addRegionFlag(cmd, "deprecated: use --builder-region")
}

// takeImageRegion removes region_id and builder_sandbox from body and returns
// the region the flags and --file select for the image's builder, "" for the
// default. Flags override the file, a lone wrong-typed region_id included; the
// two names of one level may not disagree. As in the SDKs, a blank region and
// "local" are the default. It warns once when a deprecated name is used, and
// deprecated is what the submission declares of it (deprecatedHeader).
func takeImageRegion(cmd *cobra.Command, a *app.App, body input.Body) (region, deprecated string, err error) {
	builderRegion := cmd.Flags().Lookup("builder-region")
	flagOld, oldFlag := a.Globals.Region, cmd.Flags().Changed("region")
	flagNew, newFlag := builderRegion.Value.String(), builderRegion.Changed
	fileOld, oldInFile, oldErr := takeRegionID(body, "region_id")
	if oldErr != nil && !oldFlag && !newFlag {
		return "", "", oldErr
	}
	fileNew, newInFile := "", false
	if value, ok := body["builder_sandbox"]; ok {
		delete(body, "builder_sandbox")
		object, isObject := value.(map[string]any)
		if !isObject && value != nil {
			return "", "", cerr.Usage("--file: %q must be an object", "builder_sandbox").WithHint(builderSandboxHint)
		}
		if _, misnamed := object["region"]; misnamed {
			return "", "", cerr.Usage("--file: unknown field %q (in %q)", "region", "builder_sandbox").WithHint(builderSandboxHint)
		}
		if err := input.CheckKeys(builderSandboxFields, map[string]any{"builder_sandbox": value}); err != nil {
			return "", "", err
		}
		if fileNew, newInFile, err = takeRegionID(object, "builder_sandbox.region_id"); err != nil {
			return "", "", err
		}
	}
	if oldErr != nil && newInFile {
		return "", "", oldErr
	}
	if oldInFile && newInFile && !sameRegion(fileOld, fileNew) {
		return "", "", cerr.Usage("--file: region_id and builder_sandbox.region_id name different regions").WithHint("set only builder_sandbox.region_id")
	}
	if oldFlag && newFlag && !sameRegion(flagOld, flagNew) {
		return "", "", cerr.Usage("--region and --builder-region name different regions").WithHint("pass only --builder-region")
	}
	deprecated = "none"
	if oldInFile || oldFlag {
		a.Info(imageRegionDeprecation)
		deprecated = "image-region"
	}
	region = fileOld
	switch {
	case newFlag:
		region = flagNew
	case oldFlag:
		region = flagOld
	case newInFile:
		region = fileNew
	}
	if normalizeRegion(region) == "" {
		return "", deprecated, nil
	}
	return region, deprecated, nil
}

// builderSandbox is the wire form of the region an image is made in, nil for
// the default region.
func builderSandbox(region string) *gen.BuilderSandbox {
	if region == "" {
		return nil
	}
	return &gen.BuilderSandbox{RegionId: &region}
}

// deprecatedHeader names the deprecated inputs a request's caller used, so the
// API can count their use; nil for none to name.
func deprecatedHeader(inputs string) http.Header {
	if inputs == "" {
		return nil
	}
	return http.Header{"X-Daytona-Deprecated": {inputs}}
}

// takeRegionID removes the region id from object and returns it; given is
// false when it is absent or null. name is what an error calls it.
func takeRegionID(object map[string]any, name string) (region string, given bool, err error) {
	value := object["region_id"]
	delete(object, "region_id")
	if value == nil {
		return "", false, nil
	}
	region, ok := value.(string)
	if !ok {
		return "", true, cerr.Usage("--file: %q must be a string", name)
	}
	return region, true, nil
}

// sameRegion reports whether the API reads two region selectors as one region.
func sameRegion(a, b string) bool {
	return normalizeRegion(a) == normalizeRegion(b)
}

// normalizeRegion is a region selector as the API reads it: trimmed, and ""
// (the default region) for a blank value or "local" in any letter case.
func normalizeRegion(region string) string {
	region = strings.TrimSpace(region)
	if strings.EqualFold(region, "local") {
		return ""
	}
	return region
}
