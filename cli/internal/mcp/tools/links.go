// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	tbgen "github.com/daytona/clients/cli/gen/toolbox"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type previewInput struct {
	Sandbox          string `json:"sandbox,omitempty" jsonschema:"Sandbox ID."`
	Port             int32  `json:"port" jsonschema:"TCP port except 2280, 2281, 22220."`
	ExpiresInSeconds int64  `json:"expires_in_seconds,omitempty" jsonschema:"Link TTL; default 3600."`
}
type previewOutput struct {
	URL       string     `json:"url"`
	Access    string     `json:"access"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Listening *bool      `json:"listening"`
	Note      string     `json:"note,omitempty"`
}
type fileLinkInput struct {
	Sandbox          string `json:"sandbox,omitempty" jsonschema:"Sandbox ID."`
	Path             string `json:"path" jsonschema:"File path; relative to workdir only when running; no control, format or line-break characters."`
	ExpiresInSeconds int64  `json:"expires_in_seconds,omitempty" jsonschema:"Link TTL; default 900."`
}
type fileLinkOutput struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
	Command   string    `json:"command"`
	Note      string    `json:"note,omitempty"`
}

func registerLinks(s *mcp.Server, r *Runtime) error {
	// The link tools are open-world: anyone holding a link can use it.
	preview := definition("sandbox_preview_url", "App link anyone holding it can open until expiry. Keeps existing port visibility.")
	preview.Annotations = annotations(false, false, false, true)
	if err := add(s, preview, r.preview, r.Sandbox != ""); err != nil {
		return err
	}
	upload := definition("sandbox_upload_url", "Upload one file: curl command for POSIX shells or PowerShell (as curl.exe; not cmd.exe); empty, with a note, when the file name or link is unsafe: then POST the file to url as form field file. Needs local shell; without one use sandbox_write_file for text.")
	// Destructive because an upload replaces an existing file.
	upload.Annotations = annotations(false, true, false, true)
	if err := add(s, upload, r.uploadURL, r.Sandbox != ""); err != nil {
		return err
	}
	download := definition("sandbox_download_url", "Download one file: curl command for POSIX shells or PowerShell (as curl.exe; not cmd.exe); empty, with a note, when the file name or link is unsafe: then use url. url also opens in a browser. Archive directories first with sandbox_exec.")
	download.Annotations = annotations(false, false, false, true)
	return add(s, download, r.downloadURL, r.Sandbox != "")
}

func (r *Runtime) preview(ctx context.Context, _ *mcp.CallToolRequest, in previewInput) (*mcp.CallToolResult, previewOutput, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if in.Port < 1 || in.Port > 65535 || in.Port == 2280 || in.Port == 2281 || in.Port == 22220 {
		return failure[previewOutput](invalid("port must be 1 to 65535, except 2280, 2281 and 22220"))
	}
	if in.ExpiresInSeconds == 0 {
		in.ExpiresInSeconds = 3600
	}
	if in.ExpiresInSeconds < 60 || in.ExpiresInSeconds > 86400 {
		return failure[previewOutput](invalid("expires_in_seconds must be 60 to 86400"))
	}
	id := r.sandboxID(in.Sandbox)
	resolved, err := r.Resolve(ctx, id)
	if err != nil {
		return failure[previewOutput](err)
	}
	endpoint := sandboxPath(id) + "/ports/" + strconv.Itoa(int(in.Port))
	var port gen.SandboxPort
	err = resolved.Client.Do(ctx, http.MethodGet, endpoint, nil, nil, &port)
	if err != nil && !apiStatus(err, 404) {
		return failure[previewOutput](err)
	}
	out := previewOutput{Access: "public", URL: port.Url, Note: "Anyone with this URL can open the app."}
	if !port.Public {
		var link gen.SignedPreviewUrl
		body := gen.CreateSandboxSignedPreviewUrlRequest{ExpiresInSeconds: &in.ExpiresInSeconds}
		if err := resolved.Client.Do(ctx, http.MethodPost, endpoint+"/signed-preview-urls", nil, body, &link); err != nil {
			var ae *api.APIError
			if errors.As(err, &ae) && ae.Status == 409 {
				copy := *ae
				copy.Message = "sandbox " + id + " is " + resolved.Detail.Status + "; " + ae.Message
				return failure[previewOutput](&copy)
			}
			return failure[previewOutput](err)
		}
		out.URL, out.Access, out.ExpiresAt = link.Url, "link", &link.ExpiresAt
		out.Note = "Anyone holding this link can open the app until it expires."
	}
	switch {
	case resolved.Detail.Status != "running":
		out.Note += " Listening is unknown because the sandbox is " + resolved.Detail.Status + "."
	case in.Port < 3000 || in.Port > 9999:
		out.Note += " Listening can only be checked for ports 3000 to 9999."
	default:
		listening, err := metadata[tbgen.IsPortInUseResponse](ctx, r, metadataRequest{Sandbox: id, Path: "/port/" + strconv.Itoa(int(in.Port)) + "/in-use"})
		if err == nil {
			out.Listening = &listening.IsInUse
			if !listening.IsInUse {
				out.Note += " Nothing is listening on this port yet."
			}
		} else {
			out.Note += " Listening could not be checked."
		}
	}
	return boundedJSON(out)
}

func (r *Runtime) uploadURL(ctx context.Context, _ *mcp.CallToolRequest, in fileLinkInput) (*mcp.CallToolResult, fileLinkOutput, error) {
	return r.fileURL(ctx, in, http.MethodPost)
}
func (r *Runtime) downloadURL(ctx context.Context, _ *mcp.CallToolRequest, in fileLinkInput) (*mcp.CallToolResult, fileLinkOutput, error) {
	return r.fileURL(ctx, in, http.MethodGet)
}
