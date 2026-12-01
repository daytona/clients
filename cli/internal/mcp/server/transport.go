// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// IOTransport retains the SDK's native connection, including its private
// protocol-negotiation and cancellation hooks. Release at the actual IO write:
// a Connection.Write may only buffer a legacy JSON-RPC batch response.
func (r *ResultReleases) IOTransport(reader io.ReadCloser, writer io.WriteCloser) mcp.Transport {
	return &mcp.IOTransport{
		Reader:        &resultReader{ReadCloser: reader, results: r},
		Writer:        &resultWriter{WriteCloser: writer, results: r},
		MaxLineLength: 4 << 20,
	}
}

type resultReader struct {
	io.ReadCloser
	results *ResultReleases
}

func (r *resultReader) Close() error {
	err := r.ReadCloser.Close()
	r.results.Close()
	return err
}

type resultWriter struct {
	io.WriteCloser
	results *ResultReleases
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
	return n, err
}

func (w *resultWriter) Close() error {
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
		var raw any // JSON-RPC permits only a string, number or null ID.
		idDecoder := json.NewDecoder(bytes.NewReader(item.ID))
		idDecoder.UseNumber()
		if err := idDecoder.Decode(&raw); err != nil {
			return nil, err
		}
		id, err := jsonrpc.MakeID(raw)
		if err != nil {
			return nil, err
		}
		if id.IsValid() {
			ids = append(ids, id)
		}
	}
	return ids, nil
}
