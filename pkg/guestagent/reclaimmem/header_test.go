// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package reclaimmem

import (
	"testing"

	"gotest.tools/v3/assert"
)

func TestHeader(t *testing.T) {
	b := Header(7)
	assert.Equal(t, len(b), HeaderSize)
	id, ok := ParseHeader(append(b, 0xff, 0xff))
	assert.Assert(t, ok)
	assert.Equal(t, id, int32(7))

	for _, b := range [][]byte{nil, make([]byte, 4096), b[:HeaderSize-1]} {
		_, ok := ParseHeader(b)
		assert.Assert(t, !ok)
	}
}
