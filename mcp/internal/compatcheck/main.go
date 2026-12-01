// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

// Command compatcheck checks a released tools.json against the current contract.
// Usage: go run ./internal/compatcheck BASE.json CURRENT.json
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

var errUsage = errors.New("usage: compatcheck BASE.json CURRENT.json")

type compatibilityError struct {
	changes []string
}

func (e *compatibilityError) Error() string {
	return "incompatible tool contract:\n" + strings.Join(e.changes, "\n")
}

func run(args []string, output io.Writer) error {
	if len(args) != 2 {
		return errUsage
	}
	contracts := make([]contract, 0, 2)
	for _, path := range args {
		//nolint:gosec // This local CLI intentionally reads the two user-selected contract paths.
		file, err := os.Open(path)
		if err != nil {
			return fmt.Errorf("open contract: %w", err)
		}
		value, readErr := readContract(file)
		closeErr := file.Close()
		if ioErr := errors.Join(readErr, closeErr); ioErr != nil {
			return fmt.Errorf("read %s: %w", path, ioErr)
		}
		contracts = append(contracts, value)
	}
	changes, err := compareContracts(contracts[0], contracts[1])
	if err != nil {
		return err
	}
	if len(changes) > 0 {
		return &compatibilityError{changes: changes}
	}
	if _, writeErr := fmt.Fprintln(output, "tool contract is backward compatible"); writeErr != nil {
		return fmt.Errorf("write compatibility result: %w", writeErr)
	}
	return nil
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		if _, writeErr := fmt.Fprintln(os.Stderr, err); writeErr != nil {
			os.Exit(2)
		}
		os.Exit(1)
	}
}
