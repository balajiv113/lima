// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !linux

package reclaimmem

import "errors"

var errNotSupported = errors.New("reclaimmem: not supported on this platform")

// Manager manages the units.
type Manager struct{}

// Attach is not supported.
func (*Manager) Attach([]int32) ([]int32, error) {
	return nil, errNotSupported
}

// DetachIdle is not supported.
func (*Manager) DetachIdle() ([]int32, error) {
	return nil, errNotSupported
}
