// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/input"
	"github.com/daytona/clients/cli/internal/regions"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/spf13/cobra"
)

func newImageImportCommand() *cobra.Command {
	ref := ""
	idle := newIdleExpiryFlag()
	createTimeout := &secondsFlag{}
	cmd := &cobra.Command{
		Use:   "create [name]",
		Short: "Import an image from a registry ref",
		Long: "Import an image from a registry ref.\n" +
			imageNameRulesHelp +
			"A name that already exists for different content or import options (ref, builder region, CPU architecture) answers\n" +
			"409 IMAGE_NAME_TAKEN and changes nothing; repeating an identical import returns the existing image.\n" +
			"Without a name (here or in --file) the image is anonymous: it is kept for --idle-expiry after its last use\n" +
			"(omitted, the longest the platform allows: 7 days by default);\n" +
			"`daytona image promote` names it and makes it permanent.\n" +
			"Examples:\n  daytona image create my-base --ref python:3.12\n  daytona image create --ref python:3.12 --idle-expiry 24h\n  daytona image create my-base --ref python:3.12 --builder-region '<region>'",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := FromContext(cmd.Context())
			if cmd.Flags().Changed("ref") && strings.TrimSpace(ref) == "" {
				return cerr.Usage("--ref must be a non-empty registry reference")
			}
			body, err := input.Load(a.Globals.File, os.Stdin, false)
			if err != nil {
				return err
			}
			if _, ok := lookupField(body, "dockerfile"); ok {
				return cerr.Usage("--file: \"dockerfile\" is not a field of image create").
					WithHint("build from a Dockerfile with `daytona image build <name> --context DIR`")
			}
			if len(args) == 1 {
				body.Set("name", args[0])
			}
			if err := setImageIdleExpiry(cmd, body, idle); err != nil {
				return err
			}
			region, deprecated, err := takeImageRegion(cmd, a, body)
			if err != nil {
				return err
			}
			workload.SetIfChanged(body, cmd.Flags(), "ref", "source", map[string]any{"type": string(gen.PublicImageSource0TypeRegistry), "ref": ref})
			workload.SetIfChanged(body, cmd.Flags(), "create-timeout", "create_timeout_seconds", createTimeout.seconds)
			req, err := workload.DecodeBody[gen.CreateImageRequest](body)
			if err != nil {
				return err
			}
			req.BuilderSandbox = regions.BuilderSandbox(region)
			if seconds := req.CreateTimeoutSeconds; seconds != nil && (*seconds == 0 || *seconds < -1) {
				return cerr.Usage("create_timeout_seconds must be greater than zero, or -1 for the deployment's maximum (got %d)", *seconds)
			}
			if source, ok := body["source"]; !ok || source == nil {
				return cerr.Usage("--ref is required")
			}
			client, _, err := a.WorkloadClient(cmd.Context(), pickProject(a))
			if err != nil {
				return err
			}
			var created api.Raw[gen.AsyncOperation]
			if err := client.DoWithHeaders(cmd.Context(), http.MethodPost, "/images", nil, regions.DeprecatedHeader(deprecated), req, &created); err != nil {
				return err
			}
			return printCreatedImage(cmd.Context(), a, client, created)
		},
	}
	cmd.Flags().StringVar(&ref, "ref", "", "registry ref to import")
	addSecondsFlag(cmd.Flags(), idle, "idle-expiry", "", imageIdleExpiryHelp)
	addImageCreateTimeoutFlag(cmd, createTimeout)
	// Not MarkFlagRequired: `source` may come from --file (the RunE checks
	// the merged body).
	addImageRegionFlags(cmd, "create")
	addFileFlag(cmd, "")
	addWaitFlags(cmd)
	return cmd
}

func newImageBuildCommand() *cobra.Command {
	dockerfilePath := ""
	contextPath := ""
	createTimeout := &secondsFlag{}
	cmd := &cobra.Command{
		Use:   "build <name>",
		Short: "Build an image from a Dockerfile context",
		Long: "Build an image from a Dockerfile context: a directory, or a tar file uploaded as is.\n" +
			"A directory is uploaded without what its ignore file excludes, with Docker's rules: <Dockerfile>.dockerignore\n" +
			"next to the Dockerfile when it exists, else .dockerignore at the context root. The Dockerfile and the\n" +
			"ignore file are always sent. The 1 GiB context limit counts what is uploaded.\n" +
			imageNameRulesHelp +
			"Examples:\n  daytona image build my-base --dockerfile Dockerfile --context .\n  daytona image build my-base --context . --builder-region '<region>'",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := FromContext(cmd.Context())
			meta, dockerfile, contextFile, err := buildImageMultipartMeta(cmd, a, args[0], dockerfilePath, contextPath)
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("create-timeout") {
				meta.fields["create_timeout_seconds"] = strconv.FormatInt(createTimeout.seconds, 10)
			}
			if err := checkImageDockerfile(contextFile, dockerfile); err != nil {
				return err
			}
			client, _, err := a.WorkloadClient(cmd.Context(), pickProject(a))
			if err != nil {
				return err
			}
			resp, err := postImageMultipart(cmd.Context(), client, meta, dockerfile, contextFile)
			if err != nil {
				return err
			}
			return printCreatedImage(cmd.Context(), a, client, resp)
		},
	}
	cmd.Flags().StringVar(&dockerfilePath, "dockerfile", "", "path to the Dockerfile inside the context (default Dockerfile)")
	cmd.Flags().StringVar(&contextPath, "context", "", "path to the build context tar or directory")
	addImageCreateTimeoutFlag(cmd, createTimeout)
	// Not MarkFlagRequired: both may come from --file
	// (buildImageMultipartMeta checks the merged values).
	addFileFlag(cmd, `JSON object {"name", "builder_sandbox": {"region_id"}, "cpu_arch", "dockerfile", "context"} from a file (or - for stdin); explicit flags override its fields`)
	addImageRegionFlags(cmd, "build")
	addWaitFlags(cmd)
	return cmd
}

// addImageCreateTimeoutFlag registers --create-timeout, sent as
// create_timeout_seconds only when given.
func addImageCreateTimeoutFlag(cmd *cobra.Command, target *secondsFlag) {
	target.keywords = map[string]int64{"max": -1}
	addSecondsFlag(cmd.Flags(), target, "create-timeout", "", "how long the build may wait for a builder (Go duration; max = the deployment's maximum); server default one day, capped by the deployment. "+
		"When it passes the image ends failed with queue_timed_out (exit code 8); once a builder starts, the build's own limits apply")
}

func buildImageMultipartMeta(cmd *cobra.Command, a *app.App, name, dockerfilePath, contextPath string) (imageBuildMeta, string, string, error) {
	meta := imageBuildMeta{fields: map[string]string{"name": name}}
	body, err := input.Load(a.Globals.File, os.Stdin, false)
	if err != nil {
		return meta, "", "", err
	}
	for field, value := range body {
		switch field {
		case "name", "region_id", "cpu_arch", "dockerfile", "context":
			if _, ok := value.(string); !ok {
				return meta, "", "", cerr.Usage("image build field %q must be a string", field)
			}
		case "builder_sandbox":
		default:
			return meta, "", "", cerr.Usage("--file: unknown field %q (image build takes name, context, dockerfile, builder_sandbox, cpu_arch, region_id (deprecated))", field)
		}
	}
	if meta.region, meta.deprecated, err = takeImageRegion(cmd, a, body); err != nil {
		return meta, "", "", err
	}
	if value, ok := body["cpu_arch"].(string); ok && value != "" {
		meta.fields["cpu_arch"] = value
	}
	// An explicit flag wins over --file, even an explicitly empty one (which
	// is then refused rather than replaced by the file's value).
	if cmd.Flags().Changed("dockerfile") {
		if strings.TrimSpace(dockerfilePath) == "" {
			return meta, "", "", cerr.Usage("--dockerfile is empty; omit it to use Dockerfile")
		}
	} else if value, ok := body["dockerfile"].(string); ok && strings.TrimSpace(value) != "" {
		dockerfilePath = value
	}
	if !cmd.Flags().Changed("context") {
		if value, ok := body["context"].(string); ok {
			contextPath = value
		}
	}
	if dockerfilePath == "" {
		dockerfilePath = "Dockerfile"
	}
	if strings.TrimSpace(contextPath) == "" {
		return meta, "", "", cerr.Usage("--context is required")
	}
	return meta, dockerfilePath, contextPath, nil
}

func archiveUploadName(contextPath string) string {
	base := filepath.Base(filepath.Clean(contextPath))
	if base == "." || base == string(filepath.Separator) || base == "" {
		return "context.tar"
	}
	return base + ".tar"
}
