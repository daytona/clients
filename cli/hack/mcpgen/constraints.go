// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package main

// constraints projects scalar metadata before request nesting is truncated.
func constraints(raw *wireSchema) *Schema {
	return &Schema{
		Minimum: raw.Minimum, Maximum: raw.Maximum,
		ExclusiveMinimum: raw.ExclusiveMinimum, ExclusiveMaximum: raw.ExclusiveMaximum,
		MinLength: raw.MinLength, MaxLength: raw.MaxLength,
		MinItems: raw.MinItems, MaxItems: raw.MaxItems,
		MinProperties: raw.MinProperties, MaxProperties: raw.MaxProperties,
		Pattern: raw.Pattern, UniqueItems: raw.UniqueItems,
		Default: raw.Default, ReadOnly: raw.ReadOnly, OpenEnum: raw.OpenEnum,
	}
}

func hasBounds(schema *Schema) bool {
	return schema.Minimum != nil || schema.Maximum != nil ||
		len(schema.ExclusiveMinimum) > 0 || len(schema.ExclusiveMaximum) > 0 ||
		schema.MinLength != nil || schema.MaxLength != nil ||
		schema.MinItems != nil || schema.MaxItems != nil ||
		schema.MinProperties != nil || schema.MaxProperties != nil ||
		schema.Pattern != "" || schema.UniqueItems
}
