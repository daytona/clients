// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"encoding/json"
	"net/http"
	"strconv"
)

const maxRequestBytes = 2 << 20

type failure struct {
	Status               int    `json:"-"`
	Code                 string `json:"code"`
	Message              string `json:"message"`
	Source               string `json:"source"`
	FirstAvailableCursor string `json:"firstAvailableCursor,omitempty"`
}

func (f *failure) Error() string { return f.Code + ": " + f.Message }

type infoResponse struct {
	Version     string `json:"version"`
	WorkDir     string `json:"workDir"`
	UserHomeDir string `json:"userHomeDir,omitempty"`
	BuildTime   string `json:"buildTime,omitempty"`
}

type response struct {
	status int
	media  string
	body   []byte
}

func (d *Daemon) serveHTTP(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	if _, pattern := d.extensions.Handler(r); pattern != "" {
		d.extensions.ServeHTTP(w, r)
		return
	}
	d.routes.ServeHTTP(w, r)
}

func (d *Daemon) registerRoutes() {
	d.handleBuiltin("GET /info", d.handshake)
	d.handleBuiltin("GET /files", d.listFiles)
	d.handleBuiltin("GET /files/download", d.download)
	d.handleBuiltin("POST /files/upload", d.upload)
	d.handleBuiltin("POST /files/folder", d.folder)
	d.handleBuiltin("POST /processes", d.createProcess)
	d.handleBuiltin("GET /processes", d.listProcesses)
	d.handleBuiltin("GET /processes/{id}", d.getProcess)
	d.handleBuiltin("DELETE /processes/{id}", d.deleteProcess)
	d.handleBuiltin("POST /processes/{id}/signals", d.signalProcess)
	d.handleBuiltin("GET /processes/{id}/wait", d.waitProcess)
	d.handleBuiltin("GET /processes/{id}/logs", d.processLogs)
	d.routes.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		d.writeFailure(w, r, &failure{Status: 404, Code: "NOT_FOUND", Message: "route not found"})
	})
}

func (d *Daemon) handleBuiltin(pattern string, handler http.HandlerFunc) {
	d.routes.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if err := d.contract.request(r); err != nil {
			d.writeFailure(w, r, err)
			return
		}
		handler(w, r)
	})
}

func (d *Daemon) handshake(w http.ResponseWriter, r *http.Request) {
	d.mu.RLock()
	info := d.info
	d.mu.RUnlock()
	body := encode(d, infoResponse{
		Version: "0.0.0-dev", WorkDir: info.WorkDir,
		UserHomeDir: info.UserHomeDir, BuildTime: info.BuildTime,
	})
	d.write(w, r, response{status: 200, media: "application/json", body: body})
}

func (d *Daemon) write(w http.ResponseWriter, r *http.Request, reply response) {
	if err := d.contract.response(r, reply); err != nil {
		d.t.Errorf("fake daemon response %s %s: %v", r.Method, r.URL.Path, err)
		http.Error(w, "fake daemon response violates contract", http.StatusInternalServerError)
		return
	}
	if reply.media != "" {
		w.Header().Set("Content-Type", reply.media)
	}
	w.WriteHeader(reply.status)
	if r.Method != http.MethodHead && len(reply.body) != 0 {
		if _, err := w.Write(reply.body); err != nil {
			// Readers may deliberately stop at a limit or cancel their context.
			return
		}
	}
}

func (d *Daemon) writeFailure(w http.ResponseWriter, r *http.Request, err *failure) {
	envelope := *err
	envelope.Source = "DAYTONA_DAEMON"
	d.write(w, r, response{status: err.Status, media: "application/json", body: encode(d, envelope)})
}

type wireValue interface {
	infoResponse | failure | []fileInfo | processDTO | processList | logPage | ExitResult |
		encodedFrame | streamState | streamEnd | streamError
}

func encode[T wireValue](d *Daemon, value T) []byte {
	body, err := json.Marshal(value)
	if err != nil {
		d.t.Errorf("encode fake daemon response: %v", err)
	}
	return body
}

func (d *Daemon) download(w http.ResponseWriter, r *http.Request) {
	d.mu.RLock()
	target, err := d.requestedPath(r.URL.Query())
	if err == nil {
		switch {
		case d.directories[target]:
			err = &failure{Status: 400, Code: "INVALID_FILE_PATH", Message: "not a regular file"}
		case d.files[target] == nil:
			err = &failure{Status: 404, Code: "FILE_NOT_FOUND", Message: "file not found"}
		}
	}
	var data []byte
	if err == nil {
		data = d.files[target].data
	}
	d.mu.RUnlock()
	if err != nil {
		d.writeFailure(w, r, err)
		return
	}
	// The daemon ignores Range and always starts at byte zero.
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	d.write(w, r, response{status: 200, media: "application/octet-stream", body: data})
}

func (d *Daemon) folder(w http.ResponseWriter, r *http.Request) {
	if mode := r.URL.Query().Get("mode"); mode != "" {
		if _, err := strconv.ParseUint(mode, 8, 32); err != nil {
			d.writeFailure(w, r, &failure{Status: 400, Code: "BAD_REQUEST", Message: "invalid octal mode"})
			return
		}
	}
	d.mu.Lock()
	target, err := d.requestedPath(r.URL.Query())
	if err == nil {
		err = d.makeDirectories(target)
	}
	d.mu.Unlock()
	if err != nil {
		d.writeFailure(w, r, err)
		return
	}
	d.write(w, r, response{status: 201})
}
