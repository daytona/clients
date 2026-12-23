// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	clitoolbox "github.com/daytona/clients/cli/internal/toolbox"
)

// POSIXQuote emits one literal shell argument, including newlines and substitutions.
func POSIXQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

// FileCommand quotes both the POSIX shell and curl's multipart filename grammar.
// -g keeps curl from reading [ ] { } in the URL as a range pattern. The
// quoting is also literal in PowerShell, as long as nothing holds `'`. It
// returns "" when the file name or the URL cannot be given safely on every
// client: a name that is not one plain local file name under the strictest
// (Windows) rules, or a name or URL holding a single quote or a control
// character. The tool result then carries an empty command and a note.
func FileCommand(method, remotePath, signedURL string) string {
	name := path.Base(remotePath)
	if !clitoolbox.PlainLocalName(name, true) || !commandSafe(name) || !commandSafe(signedURL) {
		return ""
	}
	// A basename beginning with '-' must not become a curl option or stdin.
	if strings.HasPrefix(name, "-") {
		name = "./" + name
	}
	if method == http.MethodPost {
		escaped := strings.NewReplacer("\\", "\\\\", "\"", "\\\"").Replace(name)
		return "curl -gfsS -F " + POSIXQuote("file=@\""+escaped+"\"") + " " + POSIXQuote(signedURL)
	}
	return "curl -gfsSL -o " + POSIXQuote(name) + " " + POSIXQuote(signedURL)
}

// noCommandNote explains a link returned without a command.
func noCommandNote(method string) string {
	const why = "No command: the file name is not a plain local file name on every client, or cannot be quoted for every shell. "
	if method == http.MethodPost {
		return why + "Send a local file you choose to url as the multipart form field file."
	}
	return why + "Download url to a local file name you choose."
}

// commandSafe reports whether value stays one literal single-quoted word in
// both POSIX shells and PowerShell, which also reads U+2018 to U+201B as
// single quotes.
func commandSafe(value string) bool {
	return !strings.ContainsFunc(value, func(r rune) bool {
		return r == '\'' || (r >= '\u2018' && r <= '\u201b') || unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
	})
}

func (r *Runtime) fileURL(ctx context.Context, in fileLinkInput, method string) (*mcp.CallToolResult, fileLinkOutput, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if !validLinkPath(in.Path, 4096) {
		return failure[fileLinkOutput](invalid(
			"path must be nonempty, at most 4096 characters, with no control, format or line-break characters"))
	}
	maximum := int64(86400)
	if method == http.MethodPost {
		maximum = 3600
	}
	if in.ExpiresInSeconds == 0 {
		in.ExpiresInSeconds = 900
	}
	if in.ExpiresInSeconds < 60 || in.ExpiresInSeconds > maximum {
		return failure[fileLinkOutput](invalid(fmt.Sprintf("expires_in_seconds must be 60 to %d", maximum)))
	}
	id := r.sandboxID(in.Sandbox)
	resolved, err := r.Resolve(ctx, id)
	if err != nil {
		return failure[fileLinkOutput](err)
	}
	if resolved.Detail.Class == "windows" {
		return failure[fileLinkOutput](&ToolError{Code: "NOT_SUPPORTED", Message: "file links are not available for Windows sandboxes; use sandbox_read_file and sandbox_write_file"})
	}
	filePath := in.Path
	if !path.IsAbs(filePath) {
		if resolved.Detail.Status != "running" {
			return failure[fileLinkOutput](invalid("give an absolute path, or call sandbox_exec to start or resume the sandbox first"))
		}
		workdir, err := r.workingDirectory(ctx, resolved.Detail)
		if err != nil {
			return failure[fileLinkOutput](err)
		}
		filePath = path.Join(workdir, filePath)
		if !validLinkPath(filePath, 4096) {
			return failure[fileLinkOutput](invalid("resolved path exceeds 4096 characters"))
		}
	}
	expires := time.Now().Add(time.Duration(in.ExpiresInSeconds) * time.Second)
	request := gen.SignSandboxFileUrlRequest{Method: method, Path: filePath, ExpiresAt: expires}
	var link gen.SignedFileUrl
	if err := resolved.Client.Do(ctx, http.MethodPost, sandboxPath(id)+"/files/sign", nil, request, &link); err != nil {
		var ae *api.APIError
		if errors.As(err, &ae) && ae.Status == 404 {
			copy := *ae
			copy.Message = "sandbox " + id + " is " + resolved.Detail.Status + "; file links need a sandbox that is running, paused, or stopped and persistent"
			return failure[fileLinkOutput](&copy)
		}
		return failure[fileLinkOutput](err)
	}
	signedURL, err := clitoolbox.ValidateSignedFileURL(link, resolved.Client.ConfiguredURL)
	if err != nil {
		return failure[fileLinkOutput](err)
	}
	out := fileLinkOutput{URL: signedURL, ExpiresAt: link.ExpiresAt, Command: FileCommand(method, filePath, signedURL)}
	var notes []string
	if out.Command == "" {
		notes = append(notes, noCommandNote(method))
	}
	if resolved.Detail.Status != "running" {
		notes = append(notes, "The sandbox must be running when the link is used; call sandbox_exec to start or resume it first.")
	}
	out.Note = strings.Join(notes, " ")
	return boundedJSON(out)
}

func validLinkPath(value string, limit int) bool {
	if value == "" || !utf8.ValidString(value) || utf8.RuneCountInString(value) > limit {
		return false
	}
	return !strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
	})
}
