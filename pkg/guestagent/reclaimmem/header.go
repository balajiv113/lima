// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

// Package reclaimmem manages the memory that is attached to the guest as virtio-pmem devices.
//
// The memory is divided into units, and each unit is a separate device that is used as swap space.
// Swap is used rather than hot-plugged RAM, because a unit can be detached at any time,
// and because the guest kernel never passes the addresses in a unit to the other virtio devices.
package reclaimmem

import (
	"bytes"
	"encoding/binary"
)

// HeaderSize is the size of the header at the beginning of each unit.
// The swap header of Linux leaves the first 1024 bytes unused.
const HeaderSize = 16

var magic = []byte("LIMA-MEM")

// Header returns the header that the host writes to the unit, so that the guest can identify the device.
func Header(unit int32) []byte {
	return binary.LittleEndian.AppendUint64(bytes.Clone(magic), uint64(unit))
}

// ParseHeader returns the unit, or false when b does not begin with a header.
func ParseHeader(b []byte) (int32, bool) {
	if len(b) < HeaderSize || !bytes.HasPrefix(b, magic) {
		return 0, false
	}
	return int32(binary.LittleEndian.Uint64(b[len(magic):])), true
}
