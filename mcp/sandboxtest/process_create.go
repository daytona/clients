// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type createProcessRequest struct {
	Process
	Env         map[string]string `json:"env"`
	settingsSet bool
}

func (r *createProcessRequest) UnmarshalJSON(data []byte) error {
	type request createProcessRequest
	var decoded request
	if err := json.Unmarshal(data, &decoded); err != nil {
		return fmt.Errorf("process create: %w", err)
	}
	var settings struct {
		Cwd, Shell, User, Tag *string
		Argv                  *[]string
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return fmt.Errorf("process settings: %w", err)
	}
	*r = createProcessRequest(decoded)
	r.settingsSet = settings.Cwd != nil || settings.Shell != nil || settings.User != nil ||
		settings.Tag != nil || settings.Argv != nil
	return nil
}

var processNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

func (d *Daemon) createProcess(w http.ResponseWriter, r *http.Request) {
	var request createProcessRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		d.writeFailure(w, r, &failure{Status: 422, Code: "UNPROCESSABLE_ENTITY", Message: "invalid process body"})
		return
	}
	if err := validateProcessRequest(request); err != nil {
		d.writeFailure(w, r, err)
		return
	}
	hold, queryErr := processCreateQuery(r.URL.Query())
	if queryErr != nil {
		d.writeFailure(w, r, queryErr)
		return
	}
	now := d.currentTime()
	d.mu.Lock()
	entry, createErr := d.startProcess(request.Process, now)
	var id string
	if createErr == nil {
		id = entry.record.ID
	}
	d.mu.Unlock()
	if createErr != nil {
		d.writeFailure(w, r, createErr)
		return
	}
	if r.URL.Query().Has("waitMs") {
		if _, waitErr := d.awaitProcess(r.Context(), id, hold); waitErr != nil {
			d.writeFailure(w, r, waitErr)
			return
		}
	}
	if r.Context().Err() != nil {
		return
	}
	now = d.currentTime()
	d.mu.Lock()
	entry = d.lookupProcess(id, now)
	var snapshot processDTO
	if entry != nil {
		snapshot = entry.snapshot()
		if encoding := r.URL.Query().Get("logs"); encoding != "" {
			page := entry.logPage(logOptions{limit: 1000, encoding: encoding, urlSafeBase64: d.urlSafeLogBase64})
			snapshot.Logs = &page
		}
	}
	d.mu.Unlock()
	if entry == nil {
		d.writeFailure(w, r, processMissing())
		return
	}
	d.write(w, r, response{status: 201, media: "application/json", body: encode(d, snapshot)})
}

func validateProcessRequest(request createProcessRequest) *failure {
	if err := request.validateSettings(); err != nil {
		return err
	}
	p := request.Process
	if p.Kind == "session" && p.TimeoutMS != nil {
		return &failure{Status: 400, Code: "UNSUPPORTED_OPERATION", Message: "shell sessions take no execution timeout"}
	}
	if p.SessionID == "" || p.Kind == "code" || p.Code != "" {
		return nil
	}
	if p.Kind != "" && p.Kind != "exec" {
		return &failure{
			Status: 400, Code: "UNSUPPORTED_OPERATION", Message: "session commands require exec shellCommand",
		}
	}
	if request.settingsSet || len(request.Env) > 0 || p.Login {
		return &failure{
			Status: 400, Code: "UNSUPPORTED_OPERATION", Message: "session commands inherit session settings",
		}
	}
	return nil
}

func (r createProcessRequest) validateSettings() *failure {
	if name := r.Name; name != "" && (!processNamePattern.MatchString(name) || name == "." || name == "..") {
		return &failure{Status: 400, Code: "BAD_REQUEST", Message: "name must be a safe identifier"}
	}
	for key, value := range r.Env {
		if key == "" || strings.ContainsAny(key, "=\x00") || strings.ContainsRune(value, '\x00') {
			return &failure{Status: 400, Code: "BAD_REQUEST", Message: "invalid process environment"}
		}
	}
	return nil
}

func processCreateQuery(query url.Values) (time.Duration, *failure) {
	if encoding := query.Get("logs"); encoding != "" {
		if !query.Has("waitMs") || (encoding != "text" && encoding != "base64") {
			return 0, &failure{
				Status: 400, Code: "BAD_REQUEST", Message: "inline logs require waitMs and text or base64",
			}
		}
	}
	return milliseconds(query, "waitMs", 0)
}

func (d *Daemon) startProcess(input Process, now time.Time) (*processEntry, *failure) {
	p := cloneProcess(input)
	if p.Kind == "" {
		p.Kind = "exec"
		if p.Code != "" {
			p.Kind = "code"
		}
	}
	if err := validateCommand(p); err != nil {
		return nil, err
	}
	if p.Kind == "code" {
		if err := validateCode(p); err != nil {
			return nil, err
		}
	}
	if p.Name != "" && d.lookupProcess(p.Name, now) != nil {
		return nil, &failure{Status: 409, Code: "NAME_CONFLICT", Message: "process name is already in use"}
	}
	if p.Cwd == "" {
		p.Cwd = d.info.UserHomeDir
		home, homeErr := d.resolvePath(p.Cwd)
		if homeErr != nil || !d.directories[home] || p.Kind == "code" || p.User != "" {
			p.Cwd = d.info.WorkDir
		}
	}
	target, pathErr := d.resolvePath(p.Cwd)
	if pathErr != nil || !d.directories[target] {
		return nil, &failure{Status: 400, Code: "PROCESS_START_FAILED", Message: "cwd " + p.Cwd + " does not exist"}
	}
	return d.putProcess(p, now), nil
}

func validateCommand(p Process) *failure {
	if p.Terminal != nil && p.Kind != "pty" {
		return &failure{Status: 400, Code: "BAD_REQUEST", Message: "terminal geometry requires a pty process"}
	}
	count := 0
	for _, present := range []bool{len(p.Argv) > 0, p.ShellCommand != "", p.Code != ""} {
		if present {
			count++
		}
	}
	validShape := false
	switch p.Kind {
	case "session":
		validShape = count == 0
	case "pty":
		validShape = count <= 1 && p.Code == "" && p.Language == ""
	case "exec":
		validShape = count == 1 && p.Code == "" && p.Language == ""
	case "code":
		validShape = count == 1 && p.Code != ""
	}
	if !validShape {
		return &failure{Status: 400, Code: "BAD_REQUEST", Message: "invalid command shape"}
	}
	return nil
}

func validateCode(p Process) *failure {
	if p.User != "" || p.Tag != "" || p.TimeoutMS != nil {
		return &failure{
			Status: 400, Code: "UNSUPPORTED_OPERATION", Message: "code does not support user, tag or timeoutMs",
		}
	}
	switch p.Language {
	case "":
		if p.SessionID == "" {
			return &failure{
				Status: 400, Code: "BAD_REQUEST", Message: "code language is required without sessionId",
			}
		}
	case "python", "typescript", "javascript":
	default:
		return &failure{Status: 400, Code: "UNSUPPORTED_OPERATION", Message: "unsupported code language"}
	}
	return nil
}
