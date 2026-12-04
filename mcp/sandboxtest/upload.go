// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"errors"
	"io"
	"mime/multipart"
	"net/http"
)

func (d *Daemon) upload(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	target, err := d.requestedPath(r.URL.Query())
	atomic := r.URL.Query().Get("atomic") == "true"
	if err == nil && atomic && d.atomicFailure != nil {
		err = d.atomicFailure
		d.atomicFailure = nil
	}
	d.mu.Unlock()
	if err != nil {
		d.writeFailure(w, r, err)
		return
	}
	data, parseErr := readUpload(r)
	if parseErr != nil {
		d.writeFailure(w, r, parseErr)
		return
	}
	d.mu.Lock()
	err = d.putFile(target, data, atomic)
	d.mu.Unlock()
	if err != nil {
		d.writeFailure(w, r, err)
		return
	}
	d.write(w, r, response{status: 200})
}

func readUpload(r *http.Request) (data []byte, uploadErr *failure) {
	bad := &failure{Status: 400, Code: "BAD_REQUEST", Message: "expected one complete multipart file part named file"}
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, bad
	}
	part, err := nextNamedPart(reader)
	if err != nil {
		return nil, bad
	}
	defer func() {
		if closeErr := part.Close(); closeErr != nil {
			data, uploadErr = nil, bad
		}
	}()
	if part.FormName() != "file" || part.FileName() == "" {
		return nil, bad
	}
	// The server caps the entire request, including multipart headers.
	payload, err := io.ReadAll(io.LimitReader(part, maxRequestBytes+1))
	if err != nil || len(payload) > maxRequestBytes {
		return nil, bad
	}
	next, err := nextNamedPart(reader)
	if err == nil {
		if closeErr := next.Close(); closeErr != nil {
			bad.Message = "multipart trailer could not be read"
		}
		return nil, bad
	}
	if !errors.Is(err, io.EOF) {
		return nil, bad
	}
	return payload, nil
}

func nextNamedPart(reader *multipart.Reader) (*multipart.Part, error) {
	for {
		part, err := reader.NextPart()
		if err != nil {
			return nil, err
		}
		if part.FormName() != "" {
			return part, nil
		}
		if closeErr := part.Close(); closeErr != nil {
			return nil, closeErr
		}
	}
}
