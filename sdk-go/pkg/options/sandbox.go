// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package options

// CreateSnapshot holds optional parameters for [daytona.Sandbox.CreateSnapshot]
// and [daytona.Sandbox.CreateSnapshotWithTimeout].
type CreateSnapshot struct {
	IncludeMemory bool
}

// WithIncludeMemory controls whether the snapshot also captures the Sandbox's
// memory. Memory snapshots require a running Windows or Linux VM Sandbox
// without a GPU. It defaults to false: a filesystem-only snapshot, for which a
// VM Sandbox generally has to be stopped first.
func WithIncludeMemory(includeMemory bool) func(*CreateSnapshot) {
	return func(opts *CreateSnapshot) {
		opts.IncludeMemory = includeMemory
	}
}
