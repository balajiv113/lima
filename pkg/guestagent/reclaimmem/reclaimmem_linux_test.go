// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package reclaimmem

import (
	"testing"

	"gotest.tools/v3/assert"
)

func TestParseMeminfo(t *testing.T) {
	m, err := parseMeminfo([]byte("MemTotal:  1000 kB\nMemFree:  1 kB\nMemAvailable:  600 kB\nHugePages_Total:  0\n"))
	assert.NilError(t, err)
	assert.Equal(t, m, meminfo{total: 1000 << 10, available: 600 << 10})
	_, err = parseMeminfo([]byte("MemTotal: x kB\n"))
	assert.ErrorContains(t, err, "failed to parse")
	_, err = parseMeminfo(nil)
	assert.ErrorContains(t, err, "not found")
}

func TestParseSwaps(t *testing.T) {
	swaps, err := parseSwaps([]byte("Filename\t\t\t\tType\t\tSize\t\tUsed\t\tPriority\n/dev/pmem0  partition\t1048572\t\t1024\t\t100\n/swap.img  file\t4194300\t\t0\t\t-2\n"))
	assert.NilError(t, err)
	assert.DeepEqual(t, swaps, map[string]int64{"/dev/pmem0": 1 << 20, "/swap.img": 0})
	swaps, err = parseSwaps([]byte("Filename Type Size Used Priority\n"))
	assert.NilError(t, err)
	assert.Equal(t, len(swaps), 0)
}

func TestParseWrittenBytes(t *testing.T) {
	n, err := parseWrittenBytes([]byte("     101        0     1000        1       20        0      160        2        0        3        3\n"))
	assert.NilError(t, err)
	assert.Equal(t, n, int64(160*512))
	_, err = parseWrittenBytes([]byte("1 2 3"))
	assert.ErrorContains(t, err, "unexpected")
}

func TestWorthDetaching(t *testing.T) {
	const mib = int64(1 << 20)
	mem := meminfo{total: 1024 * mib, available: 600 * mib}
	assert.Assert(t, worthDetaching(512*mib, 0, mem))
	assert.Assert(t, worthDetaching(512*mib, 300*mib, mem))
	assert.Assert(t, !worthDetaching(0, 0, mem), "nothing to return")
	assert.Assert(t, !worthDetaching(512*mib, 500*mib, mem), "too little to return")
	assert.Assert(t, !worthDetaching(1024*mib, 400*mib, mem), "no room in RAM")
}

func TestFillSwapHeader(t *testing.T) {
	page := make([]byte, 4096)
	page[2000] = 0xff
	fillSwapHeader(page, 3, 128<<20)
	id, ok := ParseHeader(page)
	assert.Assert(t, ok)
	assert.Equal(t, id, int32(3))
	assert.Equal(t, string(page[4086:]), "SWAPSPACE2")
	assert.DeepEqual(t, page[1024:1032], []byte{1, 0, 0, 0, 0xff, 0x7f, 0, 0})
	assert.Equal(t, page[2000], byte(0))
}
