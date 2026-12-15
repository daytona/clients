// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"math"
	"strconv"
)

func prepareLinuxResources(body *createBody, resources *Resources) error {
	if resources == nil {
		return nil
	}
	for _, axis := range []struct {
		name string
		cpu  float64
		set  bool
	}{
		{"CPU", resources.CPU, resources.CPU != 0},
		{"CPUMax", valueOrZero(resources.CPUMax), resources.CPUMax != nil},
	} {
		if !axis.set {
			continue
		}
		if err := createCPU(axis.name, axis.cpu); err != nil {
			return err
		}
	}
	body.CPU, body.CPUMax = resources.CPU, clonePointer(resources.CPUMax)
	for _, axis := range []struct {
		resourceAxis
		target *int64
	}{
		{
			resourceAxis{"Memory", nonzeroCapacity(resources.MemoryGiB), nonzeroCapacity(resources.MemoryMiB), 1},
			&body.Memory,
		},
		{resourceAxis{"Disk", nonzeroCapacity(resources.DiskGiB), nonzeroCapacity(resources.DiskMiB), 1}, &body.Disk},
	} {
		mib, err := axis.miB()
		if err != nil {
			return err
		}
		if mib != nil {
			*axis.target = *mib
		}
		axis.markDeprecated(body)
	}
	for _, axis := range []struct {
		resourceAxis
		target **int64
	}{
		{resourceAxis{"MemoryMax", resources.MemoryMaxGiB, resources.MemoryMaxMiB, 1}, &body.MemoryMax},
		{resourceAxis{"DiskMax", resources.DiskMaxGiB, resources.DiskMaxMiB, 1}, &body.DiskMax},
	} {
		mib, err := axis.miB()
		if err != nil {
			return err
		}
		*axis.target = mib
		axis.markDeprecated(body)
	}
	return nil
}

func createCPU(name string, cores float64) error {
	if math.IsNaN(cores) || math.IsInf(cores, 0) || cores <= 0 {
		return badRequest("Resources." + name + " must be positive finite cores")
	}
	if name == "CPUMax" && (math.IsInf(cores*2, 0) || math.Trunc(cores*2) != cores*2) {
		return badRequest("Resources.CPUMax must be a multiple of 0.5 cores")
	}
	return nil
}

func prepareMacOSResources(body *createBody, resources *MacOSResources) error {
	if resources == nil {
		return nil
	}
	if resources.CPU != 0 && (resources.CPU < 4 || resources.CPU > math.MaxInt32) {
		return badRequest("Resources.CPU must be an integer in 4..2147483647")
	}
	body.Cores = resources.CPU
	for _, axis := range []struct {
		resourceAxis
		target *int64
	}{
		{
			resourceAxis{"Memory", nonzeroCapacity(resources.MemoryGiB), nonzeroCapacity(resources.MemoryMiB), 4096},
			&body.Memory,
		},
		{
			resourceAxis{"Disk", nonzeroCapacity(resources.DiskGiB), nonzeroCapacity(resources.DiskMiB), 81920},
			&body.Disk,
		},
	} {
		mib, err := axis.miB()
		if err != nil {
			return err
		}
		if mib != nil {
			*axis.target = *mib
		}
		axis.markDeprecated(body)
	}
	return nil
}

// resourceAxis resolves one capacity's units at the create boundary.
type resourceAxis struct {
	name    string
	gib     *float64
	mib     *int64
	minimum int64
}

// deprecatedResourcesGiB marks a create that sized an axis in GiB only. An axis
// with both units set (a Resources read back from a sandbox) is not marked: it
// keeps working once the GiB fields are removed.
const deprecatedResourcesGiB = "resources-gib"

func (axis resourceAxis) markDeprecated(body *createBody) {
	if axis.gib != nil && axis.mib == nil {
		body.Deprecated = deprecatedResourcesGiB
	}
}

func (axis resourceAxis) miB() (*int64, error) {
	var converted *int64
	if axis.gib != nil {
		value, err := createMiB(*axis.gib, axis.minimum, axis.name+"GiB")
		if err != nil {
			return nil, err
		}
		converted = &value
	}
	if axis.mib == nil {
		return converted, nil
	}
	name := "Resources." + axis.name
	if *axis.mib < axis.minimum || *axis.mib > math.MaxInt32 {
		return nil, badRequest(name + "MiB must be an integer number of MiB between " +
			strconv.FormatInt(axis.minimum, 10) + " and 2147483647")
	}
	if converted != nil && *converted != *axis.mib {
		return nil, badRequest(name + "GiB and " + name + "MiB disagree; set only " + name + "MiB")
	}
	return clonePointer(axis.mib), nil
}

func nonzeroCapacity[T int64 | float64](value T) *T {
	if value == 0 {
		return nil
	}
	return &value
}

func createMiB(gib float64, floor int64, name string) (int64, error) {
	mib := gib * 1024
	if math.IsNaN(mib) || math.IsInf(mib, 0) || math.Trunc(mib) != mib || mib < float64(floor) || mib > math.MaxInt32 {
		return 0, badRequest("Resources." + name + " must convert to whole MiB within its supported range")
	}
	return int64(mib), nil
}

func valueOrZero(value *float64) float64 {
	if value == nil {
		return 0
	}
	return *value
}
