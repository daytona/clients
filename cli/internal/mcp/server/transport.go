// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// IOTransport retains the SDK's native connection, including its private
// protocol-negotiation and cancellation hooks. Release at the actual IO write:
// a Connection.Write may only buffer a legacy JSON-RPC batch response.
func (r *ResultReleases) IOTransport(reader io.ReadCloser, writer io.WriteCloser) mcp.Transport {
	calls := newOpenCalls()
	return &mcp.IOTransport{
		Reader:        &resultReader{ReadCloser: reader, results: r, calls: calls},
		Writer:        &resultWriter{WriteCloser: writer, results: r, calls: calls},
		MaxLineLength: 4 << 20,
	}
}

type resultReader struct {
	io.ReadCloser
	results *ResultReleases
	calls   *openCalls
	ended   bool
}

// Read reports the end of the input only after the requests read before it
// are answered (openCalls); data that arrives with the end is returned first.
func (r *resultReader) Read(p []byte) (int, error) {
	if r.ended {
		r.calls.wait()
		return 0, io.EOF
	}
	n, err := r.ReadCloser.Read(p)
	r.calls.read(p[:n])
	if errors.Is(err, io.EOF) {
		r.calls.end()
		r.ended = true
		if n > 0 {
			return n, nil
		}
		r.calls.wait()
	}
	return n, err
}

func (r *resultReader) Close() error {
	r.calls.stop()
	err := r.ReadCloser.Close()
	r.results.Close()
	return err
}

type resultWriter struct {
	io.WriteCloser
	results *ResultReleases
	calls   *openCalls
}

func (w *resultWriter) Write(data []byte) (int, error) {
	ids, err := responseIDs(data)
	if err != nil {
		return 0, fmt.Errorf("decode outbound response IDs: %w", err)
	}
	for _, id := range ids {
		if pending := w.results.take(id); pending != nil {
			defer pending.release()
		}
	}
	n, err := w.WriteCloser.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err != nil {
		w.calls.stop() // Answers can no longer reach the client.
	} else {
		w.calls.answered(ids)
	}
	return n, err
}

func (w *resultWriter) Close() error {
	w.calls.stop()
	err := w.WriteCloser.Close()
	w.results.Close()
	return err
}

// Only IDs are retained from SDK-generated output. In particular, large image
// and tool result bodies are skipped, never copied into a second RawMessage.
func responseIDs(data []byte) ([]jsonrpc.ID, error) {
	type envelope struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	var envelopes []envelope
	if trimmed := bytes.TrimSpace(data); len(trimmed) > 0 && trimmed[0] == '[' {
		if err := json.Unmarshal(data, &envelopes); err != nil {
			return nil, err
		}
	} else {
		var item envelope
		if err := json.Unmarshal(data, &item); err != nil {
			return nil, err
		}
		envelopes = []envelope{item}
	}
	var ids []jsonrpc.ID
	for _, item := range envelopes {
		if item.Method != "" || len(item.ID) == 0 {
			continue
		}
		id, err := decodeID(item.ID)
		if err != nil {
			return nil, err
		}
		if id.IsValid() {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// decodeID keeps a numeric ID's exact value. JSON-RPC permits only a string,
// number or null ID.
func decodeID(raw json.RawMessage) (jsonrpc.ID, error) {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return jsonrpc.ID{}, err
	}
	return jsonrpc.MakeID(value)
}
