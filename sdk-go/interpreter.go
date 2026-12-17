// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Interpreter runs code in stateful language kernels. Obtain it from
// Sandbox.Interpreter. Its handles and execution queues are concurrency-safe.
type Interpreter struct {
	sandbox *Sandbox
	mu      sync.Mutex
	queues  map[string]*interpreterQueue
	now     func() time.Time
}

// Interpreter returns the sandbox's shared interpreter service.
func (s *Sandbox) Interpreter() *Interpreter {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.interpreter == nil {
		s.interpreter = &Interpreter{
			sandbox: s, queues: make(map[string]*interpreterQueue), now: time.Now,
		}
	}
	return s.interpreter
}

// logger is the client's logger for SDK diagnostics.
func (s *Interpreter) logger() *slog.Logger {
	if s.sandbox.client == nil {
		return nil
	}
	return s.sandbox.client.config.logger
}

// InterpreterContext is an independent kernel's concurrency-safe handle.
// Obtain it from CreateContext, ConnectContext, ConnectContextJSON or ListContexts.
type InterpreterContext struct {
	service  *Interpreter
	id       string
	language string
}

// ID returns the context's stable ID.
func (c *InterpreterContext) ID() string { return c.id }

// Language returns the context's language, an open server-defined vocabulary.
func (c *InterpreterContext) Language() string { return c.language }

// SandboxID returns the sandbox containing the context.
func (c *InterpreterContext) SandboxID() string { return c.service.sandbox.ID() }

// Identity returns a credential-free identity suitable for ConnectContextJSON.
func (c *InterpreterContext) Identity() InterpreterContextJSON {
	return InterpreterContextJSON{SandboxID: c.SandboxID(), ContextID: c.id, Language: c.language}
}

// Close deletes the context and its kernel state. ErrSessionNotFound is returned
// unchanged when the context has already disappeared.
func (c *InterpreterContext) Close(ctx context.Context) error {
	return c.service.DeleteContext(ctx, c.id)
}

// Run executes code in this context. A lost context returns ErrSessionNotFound,
// and once its kernel exited (the run that was executing ends with
// ProcessReasonLost) every later run returns ErrSessionEnded until the context
// is deleted and created again; the SDK never recreates it or reruns the code
// automatically. A run the sandbox ended before the code reached a kernel
// returns ErrKernelUnavailable, or ErrSessionEnded when the context ended while
// the run waited, as on Sandbox.RunCode.
func (c *InterpreterContext) Run(
	ctx context.Context, code string, opts *InterpreterContextRunOptions,
) (*RunCodeResult, error) {
	options := RunCodeOptions{Context: c}
	if opts != nil {
		options.Cwd, options.Timeout = opts.Cwd, opts.Timeout
		options.Stdout, options.Stderr = opts.Stdout, opts.Stderr
		options.OnOutput, options.OnError, options.OnLog = opts.OnOutput, opts.OnError, opts.OnLog
	}
	return c.service.Run(ctx, code, &options)
}
