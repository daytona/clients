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

// FileCommand returns a curl command for one file transfer, or "" when the
// file name or the link could be read differently by a supported client;
// the tool result then carries an empty command and a note. The name must be
// one plain local file name under the strictest (Windows) rules made only of
// ASCII letters, digits and `.`, `_`, `+`, `-`, not ending in `.`
// (commandName), and the link only of URL characters and braces, without
// `'` (commandURL). Each argument
// then stays one literal word in POSIX shells and in PowerShell, Windows
// PowerShell 5.1 included, whose native argument passing neither escapes nor
// keeps quotes inside an argument, and curl's multipart grammar sees no
// separator in the name. The command is not meant for cmd.exe. -g keeps curl
// from reading [ ] { } in the URL as a range pattern.
func FileCommand(method, remotePath, signedURL string) string {
	name := path.Base(remotePath)
	if !commandName(name) || !commandURL(signedURL) {
		return ""
	}
	// A basename beginning with '-' must not become a curl option or stdin.
	if strings.HasPrefix(name, "-") {
		name = "./" + name
	}
	if method == http.MethodPost {
		return "curl -gfsS -F " + POSIXQuote("file=@"+name) + " " + POSIXQuote(signedURL)
	}
	return "curl -gfsSL -o " + POSIXQuote(name) + " " + POSIXQuote(signedURL)
}

// noCommandNote explains a link returned without a command.
func noCommandNote(method string) string {
	const why = "No command: the file name or link holds characters some shell or file system reads differently. "
	if method == http.MethodPost {
		return why + "Send a local file you choose to url as the multipart form field file."
	}
	return why + "Download url to a local file name you choose."
}

// commandName reports whether name may be written into a command. A name
// ending in `.` is refused too: Windows drops the trailing dot, so the file
// written would have another name.
func commandName(name string) bool {
	return clitoolbox.PlainLocalName(name, true) && !strings.HasSuffix(name, ".") && !strings.ContainsFunc(name, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._+-", r))
	})
}

func commandURL(url string) bool {
	return url != "" && !strings.ContainsFunc(url, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-._~:/?#[]@!$&()*+,;=%{}", r))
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
