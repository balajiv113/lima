// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"context"
	"slices"
	"time"

	"github.com/sirupsen/logrus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lima-vm/lima/v2/pkg/driver"
)

const (
	memoryReclaimInterval = 10 * time.Second
	// memoryReclaimTimeout is long, as detaching a unit moves its content.
	memoryReclaimTimeout = time.Minute
)

type memoryUnitsClient interface {
	AttachMemory(ctx context.Context, units []int32) ([]int32, error)
	DetachIdleMemory(ctx context.Context) ([]int32, error)
}

// startMemoryReclaim lets the guest use the reclaimable memory of the driver, and periodically returns
// the idle units to the host.
func (a *HostAgent) startMemoryReclaim(ctx context.Context) {
	r, ok := a.concreteDriver().(driver.MemoryReclaimer)
	if !ok || r.ReclaimableMemoryUnits() == 0 {
		return
	}
	select {
	case <-a.guestAgentAliveCh:
	case <-ctx.Done():
		return
	}
	m := newMemoryReclaimer(r)
	ticker := time.NewTicker(memoryReclaimInterval)
	defer ticker.Stop()
	for {
		client, err := a.getOrCreateClient(ctx)
		if err == nil {
			err = m.reclaim(ctx, client)
		}
		if status.Code(err) == codes.Unimplemented {
			logrus.Warn("Reclaimable memory: disabled, as the guest agent is too old")
			return
		}
		if err != nil {
			logrus.WithError(err).Debug("Reclaimable memory: failed to communicate with the guest agent")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type memoryReclaimer struct {
	driver driver.MemoryReclaimer
	// units are the units that the guest may use.
	units    []int32
	attached int
}

func newMemoryReclaimer(r driver.MemoryReclaimer) *memoryReclaimer {
	m := &memoryReclaimer{driver: r, attached: -1}
	for i := range r.ReclaimableMemoryUnits() {
		m.units = append(m.units, int32(i))
	}
	return m
}

func (m *memoryReclaimer) reclaim(ctx context.Context, client memoryUnitsClient) error {
	ctx, cancel := context.WithTimeout(ctx, memoryReclaimTimeout)
	defer cancel()
	// Attach first, so that the units are attached again after a guest reboot, or after a failure of the last call.
	if err := m.attach(ctx, client); err != nil {
		return err
	}
	detached, err := client.DetachIdleMemory(ctx)
	if err != nil {
		return err
	}
	if len(detached) == 0 {
		return nil
	}
	released := 0
	for _, unit := range detached {
		if err := m.driver.ReleaseMemory(ctx, int(unit)); err != nil {
			logrus.WithError(err).Warnf("Reclaimable memory: failed to release the unit %d, not using it anymore", unit)
			m.units = slices.DeleteFunc(m.units, func(u int32) bool { return u == unit })
			continue
		}
		released++
	}
	logrus.Infof("Reclaimable memory: returned %d unit(s) to the host", released)
	return m.attach(ctx, client)
}

func (m *memoryReclaimer) attach(ctx context.Context, client memoryUnitsClient) error {
	attached, err := client.AttachMemory(ctx, m.units)
	if err != nil {
		return err
	}
	if len(attached) != m.attached {
		m.attached = len(attached)
		if len(attached) == len(m.units) {
			logrus.Infof("Reclaimable memory: attached %d unit(s)", len(attached))
		} else {
			logrus.Warnf("Reclaimable memory: attached only %d of %d unit(s) (hint: the guest kernel needs the `virtio_pmem` and `nd_pmem` modules)",
				len(attached), len(m.units))
		}
	}
	return nil
}
