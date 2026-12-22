// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"context"
	"errors"
	"testing"

	"gotest.tools/v3/assert"
)

type fakeMemory struct {
	units      int
	releaseErr map[int]error
	released   []int

	idle     []int32
	attached [][]int32
}

func (f *fakeMemory) ReclaimableMemoryUnits() int { return f.units }

func (f *fakeMemory) ReleaseMemory(_ context.Context, unit int) error {
	if err := f.releaseErr[unit]; err != nil {
		return err
	}
	f.released = append(f.released, unit)
	return nil
}

func (f *fakeMemory) AttachMemory(_ context.Context, units []int32) ([]int32, error) {
	f.attached = append(f.attached, append([]int32{}, units...))
	return units, nil
}

func (f *fakeMemory) DetachIdleMemory(context.Context) ([]int32, error) {
	return f.idle, nil
}

func TestMemoryReclaimer(t *testing.T) {
	f := &fakeMemory{units: 3, releaseErr: map[int]error{1: errors.New("failed")}}
	m := newMemoryReclaimer(f)

	// Nothing is idle
	assert.NilError(t, m.reclaim(t.Context(), f))
	assert.DeepEqual(t, f.attached, [][]int32{{0, 1, 2}})
	assert.Equal(t, len(f.released), 0)

	// The unit that failed to be released must not be attached again
	f.attached = nil
	f.idle = []int32{2, 1}
	assert.NilError(t, m.reclaim(t.Context(), f))
	assert.DeepEqual(t, f.released, []int{2})
	assert.DeepEqual(t, f.attached, [][]int32{{0, 1, 2}, {0, 2}})
}
