//go:build darwin && !no_vz

// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package vz

import (
	"testing"

	"github.com/coreos/go-semver/semver"
	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype"
)

func TestReclaimableMemorySize(t *testing.T) {
	for _, tc := range []struct {
		name, macOS string
		os          limatype.OS
		plain       bool
		value       *string
		want        int64
		wantErr     string
	}{
		{"unset", "26.0.0", limatype.LINUX, false, nil, 0, ""},
		{"zero", "26.0.0", limatype.LINUX, false, new("0"), 0, ""},
		{"valid", "27.0.0", limatype.LINUX, false, new("1GiB"), 1 << 30, ""},
		{"invalid", "27.0.0", limatype.LINUX, false, new("foo"), 0, "invalid value"},
		{"unaligned", "27.0.0", limatype.LINUX, false, new("100MiB"), 0, "multiple of 128MiB"},
		{"max", "27.0.0", limatype.LINUX, false, new("8GiB"), 8 << 30, ""},
		{"too large", "27.0.0", limatype.LINUX, false, new("8320MiB"), 0, "must not exceed 8GiB"},
		{"old macOS", "26.6.2", limatype.LINUX, false, new("1GiB"), 0, "requires macOS 27"},
		{"macOS guest", "27.0.0", limatype.DARWIN, false, new("1GiB"), 0, "only supported for Linux"},
		{"plain", "27.0.0", limatype.LINUX, true, new("1GiB"), 0, "plain mode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &limatype.LimaYAML{OS: &tc.os, Plain: &tc.plain}
			got, err := reclaimableMemorySize(cfg, &limatype.VZOpts{ReclaimableMemory: tc.value}, semver.New(tc.macOS))
			if tc.wantErr != "" {
				assert.ErrorContains(t, err, tc.wantErr)
				return
			}
			assert.NilError(t, err)
			assert.Equal(t, got, tc.want)
		})
	}
}

func TestMemoryUnitSizes(t *testing.T) {
	const mib = int64(1 << 20)
	assert.DeepEqual(t, memoryUnitSizes(128*mib), []int64{128 * mib})
	assert.DeepEqual(t, memoryUnitSizes(384*mib), []int64{128 * mib, 128 * mib, 128 * mib})
	sizes := memoryUnitSizes(1280 * mib) // 10 blocks
	assert.DeepEqual(t, sizes, []int64{256 * mib, 256 * mib, 128 * mib, 128 * mib, 128 * mib, 128 * mib, 128 * mib, 128 * mib})
}
