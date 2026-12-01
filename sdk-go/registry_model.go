// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import "time"

// RegistryKind is how a registry credential authenticates.
type RegistryKind string

const (
	// RegistryKindUnknown denotes a kind this release does not know; see Registry.RawKind.
	RegistryKindUnknown RegistryKind = "unknown"
	// RegistryKindBasic is a username and password.
	RegistryKindBasic RegistryKind = "basic"
	// RegistryKindGHCR is a GitHub Container Registry token.
	RegistryKindGHCR RegistryKind = "ghcr"
	// RegistryKindGCR is a Google Container Registry or Artifact Registry key.
	RegistryKindGCR RegistryKind = "gcr"
	// RegistryKindECR is an Amazon ECR access key pair.
	RegistryKindECR RegistryKind = "ecr"
	// RegistryKindECRRole is an IAM role the platform assumes; the username is
	// the role ARN and no password is needed.
	RegistryKindECRRole RegistryKind = "ecr_role"
)

// Registry is caller-owned metadata of a project registry credential. The
// password is write-only and never returned.
type Registry struct {
	// Host is the normalized registry host (Docker Hub aliases read index.docker.io).
	Host string
	// Kind is the normalized authentication kind.
	Kind RegistryKind
	// RawKind is the server kind verbatim.
	RawKind string
	// Username is the registry username (the role ARN for ecr_role).
	Username string
	// Description is nil when absent.
	Description *string
	// CreatedAt is the creation timestamp.
	CreatedAt time.Time
	// UpdatedAt is the update timestamp.
	UpdatedAt time.Time
}

func registryKind(raw string) RegistryKind {
	switch kind := RegistryKind(raw); kind {
	case RegistryKindBasic, RegistryKindGHCR, RegistryKindGCR, RegistryKindECR, RegistryKindECRRole:
		return kind
	case RegistryKindUnknown:
		return RegistryKindUnknown
	default:
		return RegistryKindUnknown
	}
}

func parseRegistry(raw JSONValue) (Registry, error) {
	var result Registry
	object, err := parseObject(raw, "registry")
	if err != nil {
		return result, err
	}
	for _, entry := range []struct {
		name   string
		target *string
	}{{"host", &result.Host}, {"kind", &result.RawKind}, {"username", &result.Username}} {
		if *entry.target, err = field[string](object, entry.name, true); err != nil {
			return result, err
		}
	}
	result.Kind = registryKind(result.RawKind)
	if present(object["description"]) {
		description, parseErr := field[string](object, "description", true)
		if parseErr != nil {
			return result, parseErr
		}
		result.Description = &description
	}
	for _, entry := range []struct {
		name   string
		target *time.Time
	}{{"created_at", &result.CreatedAt}, {"updated_at", &result.UpdatedAt}} {
		if !present(object[entry.name]) {
			return result, badRequest("response field " + entry.name + " is required")
		}
		stamp, parseErr := timestampField(object, entry.name)
		if parseErr != nil {
			return result, parseErr
		}
		*entry.target = stamp
	}
	return result, nil
}
