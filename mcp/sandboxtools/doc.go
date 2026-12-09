// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

// Package sandboxtools implements Daytona's shared sandbox MCP tool contract.
//
// Servers supply a Daemon, whose requests are relative to one sandbox, and an
// Env containing trusted operating-system and grant information. NewState
// creates the process-wide caches and concurrency limits. Definitions supplies
// the same tools to both servers; Register checks that every definition has an
// implementation before registering any tools. The server's handler resolves an
// Env, removes the optional sandbox input, applies CallDeadline, and calls Run.
//
// Result separates server-determined codes from guest-controlled errors.
// Delivered means a mutating request reached, or may have reached, the daemon:
// only an OutcomeError explicitly marked NotDelivered permits safe replay.
// Servers must call Result.Release after transmitting a result; this additional
// lifecycle method keeps image slots reserved through response serialization,
// rather than merely through the download. It is safe to call more than once.
//
// Instructions renders only built-in text. InputsFor makes a quiet metadata
// read when supported; with QuietReads false it never performs network I/O.
// One-sandbox servers that cannot make quiet reads provide InstructionInputs
// directly from their own trusted sandbox metadata.
//
// Servers set ServerOptions.SetCacheable to a private scope with a 60,000 ms
// TTL. Initialize and discover instructions vary by credential and belong in
// receiving middleware, not the SDK's static Instructions option. Raw SDK tool
// handlers delegate argument validation to Run and return tool errors with a
// nil Go error; unknown tool names remain the SDK's protocol errors.
// ResultCharacters measures the content budget using compact UTF-8 JSON,
// independent of transport HTML escaping.
//
// The MCP tool contract is stable within 2.x; this Go API is not.
package sandboxtools
