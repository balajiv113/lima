//go:build darwin && !no_vz

// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package vz

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"github.com/Code-Hex/vz/v4"
	"github.com/coreos/go-semver/semver"
	"github.com/docker/go-units"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"

	"github.com/lima-vm/lima/v2/pkg/guestagent/reclaimmem"
	"github.com/lima-vm/lima/v2/pkg/limatype"
)

const (
	// memoryUnitAlign is the alignment of the size of a unit.
	memoryUnitAlign = 128 << 20
	// maxMemoryUnits is limited, as each unit consumes a PCI device and a swap device.
	maxMemoryUnits = 8
	// maxReclaimableMemory is limited by the 64-bit PCI window (16 GiB) of Virtualization.framework, as the size of
	// each unit is rounded up to a power of two in the window. The VM stops immediately when the window is exceeded.
	maxReclaimableMemory = 8 << 30

	virtioDeviceIDPmem = 27
	// virtioPmemFShmemRegion is VIRTIO_PMEM_F_SHMEM_REGION.
	virtioPmemFShmemRegion = 1 << 0
)

// reclaimableMemorySize returns the parsed vmOpts.vz.reclaimableMemory, or 0 when it is not set.
func reclaimableMemorySize(cfg *limatype.LimaYAML, vzOpts *limatype.VZOpts, macOSProductVersion *semver.Version) (int64, error) {
	if vzOpts.ReclaimableMemory == nil || *vzOpts.ReclaimableMemory == "" {
		return 0, nil
	}
	size, err := units.RAMInBytes(*vzOpts.ReclaimableMemory)
	if err != nil {
		return 0, fmt.Errorf("field `vmOpts.vz.reclaimableMemory` has an invalid value: %w", err)
	}
	if size == 0 {
		return 0, nil
	}
	if size < 0 || size%memoryUnitAlign != 0 {
		return 0, fmt.Errorf("field `vmOpts.vz.reclaimableMemory` must be a multiple of 128MiB, got %#q", *vzOpts.ReclaimableMemory)
	}
	if size > maxReclaimableMemory {
		return 0, fmt.Errorf("field `vmOpts.vz.reclaimableMemory` must not exceed 8GiB, got %#q", *vzOpts.ReclaimableMemory)
	}
	if macOSProductVersion.LessThan(*semver.New("27.0.0")) {
		return 0, fmt.Errorf("field `vmOpts.vz.reclaimableMemory` requires macOS 27 or higher to run, got %q", macOSProductVersion)
	}
	if cfg.OS != nil && *cfg.OS != limatype.LINUX {
		return 0, fmt.Errorf("field `vmOpts.vz.reclaimableMemory` is only supported for Linux guests, got %#q", *cfg.OS)
	}
	if cfg.Plain != nil && *cfg.Plain {
		return 0, errors.New("field `vmOpts.vz.reclaimableMemory` is not supported in the plain mode")
	}
	return size, nil
}

// memoryUnitSizes divides the size into up to maxMemoryUnits units.
func memoryUnitSizes(size int64) []int64 {
	blocks := size / memoryUnitAlign
	n := min(blocks, maxMemoryUnits)
	res := make([]int64, n)
	for i := range res {
		res[i] = blocks / n * memoryUnitAlign
		if int64(i) < blocks%n {
			res[i] += memoryUnitAlign
		}
	}
	return res
}

// memoryUnit is a virtio-pmem device that is backed by the memory of this process.
//
// The RAM of the VM belongs to a process of Virtualization.framework, and is never returned to the host until
// the VM stops, even when the guest uses the memory balloon. The memory of this process can be freed.
type memoryUnit struct {
	id   int32
	size int64

	// provider has to be kept while the VM is running.
	provider *vz.CustomVirtioDeviceDelegateProvider

	// opMu serializes the map operations of start and release.
	opMu   sync.Mutex
	mu     sync.Mutex
	region *vz.VirtioSharedMemoryRegion
	mem    []byte
}

var _ vz.CustomVirtioDeviceDelegate = (*memoryUnit)(nil)

func newMemoryUnits(size int64) ([]*memoryUnit, []*vz.CustomVirtioDeviceConfiguration, error) {
	var (
		memUnits []*memoryUnit
		configs  []*vz.CustomVirtioDeviceConfiguration
	)
	for i, unitSize := range memoryUnitSizes(size) {
		u := &memoryUnit{id: int32(i), size: unitSize}
		config, err := u.configuration()
		if err != nil {
			return nil, nil, fmt.Errorf("failed to create the reclaimable memory device: %w", err)
		}
		memUnits = append(memUnits, u)
		configs = append(configs, config)
	}
	return memUnits, configs, nil
}

func (u *memoryUnit) configuration() (*vz.CustomVirtioDeviceConfiguration, error) {
	provider, err := vz.NewCustomVirtioDeviceDelegateProvider(u)
	if err != nil {
		return nil, err
	}
	u.provider = provider
	// struct virtio_pmem_config { __le64 start; __le64 size; }
	// The start address is ignored with VIRTIO_PMEM_F_SHMEM_REGION.
	specific, err := vz.NewVirtioDeviceSpecificConfiguration(binary.LittleEndian.AppendUint64(make([]byte, 8), uint64(u.size)))
	if err != nil {
		return nil, err
	}
	region, err := vz.NewVirtioSharedMemoryRegionConfiguration(0, uint64(u.size))
	if err != nil {
		return nil, err
	}
	const pciClassMemory, pciSubclassOther = 0x05, 0x80
	return vz.NewCustomVirtioDeviceConfiguration(virtioDeviceIDPmem, pciClassMemory, pciSubclassOther, 1,
		vz.WithCustomVirtioProvider(provider),
		vz.WithCustomVirtioDeviceSpecificConfiguration(specific),
		vz.WithCustomVirtioMandatoryFeatures(vz.VirtioFeatureSet{Subset0: virtioPmemFShmemRegion}),
		vz.WithCustomVirtioSharedMemoryRegions(region))
}

// allocate returns memory that does not consume the host memory until it is touched, except for the header.
func (u *memoryUnit) allocate() ([]byte, error) {
	mem, err := unix.Mmap(-1, 0, int(u.size), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_ANON|unix.MAP_PRIVATE)
	if err != nil {
		return nil, fmt.Errorf("failed to allocate the memory unit %d: %w", u.id, err)
	}
	copy(mem, reclaimmem.Header(u.id))
	return mem, nil
}

// mapNew maps newly allocated memory. done is called once, possibly on the device queue.
func (u *memoryUnit) mapNew(done func(error)) {
	mem, err := u.allocate()
	if err != nil {
		done(err)
		return
	}
	if err := u.region.MapMemory(unsafe.Pointer(&mem[0]), 0, uint64(u.size), func(err error) {
		if err != nil {
			_ = unix.Munmap(mem)
			done(err)
			return
		}
		u.mu.Lock()
		u.mem = mem
		u.mu.Unlock()
		done(nil)
	}); err != nil {
		_ = unix.Munmap(mem)
		done(err)
	}
}

func (u *memoryUnit) free() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.mem == nil {
		return nil
	}
	mem := u.mem
	u.mem = nil
	return unix.Munmap(mem)
}

func (u *memoryUnit) release(ctx context.Context) error {
	u.opMu.Lock()
	defer u.opMu.Unlock()
	u.mu.Lock()
	mapped := u.mem != nil
	u.mu.Unlock()
	if !mapped {
		return errors.New("the memory unit is not mapped")
	}
	ch := make(chan error, 1)
	wait := func() error {
		select {
		case err := <-ch:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := u.region.UnmapMemory(0, uint64(u.size), func(err error) { ch <- err }); err != nil {
		return err
	}
	if err := wait(); err != nil {
		return fmt.Errorf("failed to unmap the memory unit %d: %w", u.id, err)
	}
	if err := u.free(); err != nil {
		return err
	}
	// Map the new memory immediately, as the guest may read the device at any time (e.g., blkid).
	u.mapNew(func(err error) { ch <- err })
	if err := wait(); err != nil {
		return fmt.Errorf("failed to map the memory unit %d: %w", u.id, err)
	}
	return nil
}

// DidCreateDevice implements vz.CustomVirtioDeviceDelegate.
func (u *memoryUnit) DidCreateDevice(_ vz.CustomVirtioContext, device *vz.CustomVirtioDevice) {
	u.region = device.SharedMemoryRegions()[0]
}

// DidAcceptDriverOK implements vz.CustomVirtioDeviceDelegate.
// The memory cannot be mapped before the VM is running.
func (u *memoryUnit) DidAcceptDriverOK(vz.CustomVirtioContext, *vz.CustomVirtioDevice) {
	// The device queue must not be blocked. A running release also results in new memory.
	if !u.opMu.TryLock() {
		return
	}
	done := func(err error) {
		u.opMu.Unlock()
		if err != nil {
			logrus.WithError(err).Errorf("Failed to map the memory unit %d", u.id)
		}
	}
	u.mu.Lock()
	mapped := u.mem != nil
	u.mu.Unlock()
	if !mapped {
		u.mapNew(done)
		return
	}
	// The guest was rebooted, so the old content is not needed anymore.
	if err := u.region.UnmapMemory(0, uint64(u.size), func(err error) {
		if err == nil {
			err = u.free()
		}
		if err != nil {
			done(err)
			return
		}
		u.mapNew(done)
	}); err != nil {
		done(err)
	}
}

// DidReceiveNotificationForQueue implements vz.CustomVirtioDeviceDelegate.
// The only request is VIRTIO_PMEM_REQ_TYPE_FLUSH, which has nothing to do for volatile memory.
func (u *memoryUnit) DidReceiveNotificationForQueue(_ vz.CustomVirtioContext, _ *vz.CustomVirtioDevice, queue *vz.VirtioQueue) {
	for e := range queue.Elements() {
		if err := e.WriteBytes(make([]byte, 4)); err != nil { // struct virtio_pmem_resp { __le32 ret; }
			logrus.WithError(err).Debugf("Failed to respond to the memory unit %d", u.id)
		}
		if err := e.ReturnToQueue(); err != nil {
			logrus.WithError(err).Debugf("Failed to respond to the memory unit %d", u.id)
		}
	}
}

// WillStop implements vz.CustomVirtioDeviceDelegate.
func (u *memoryUnit) WillStop(vz.CustomVirtioContext, *vz.CustomVirtioDevice) {}

// WillPause implements vz.CustomVirtioDeviceDelegate.
func (u *memoryUnit) WillPause(vz.CustomVirtioContext, *vz.CustomVirtioDevice) {}

// WillResume implements vz.CustomVirtioDeviceDelegate.
func (u *memoryUnit) WillResume(vz.CustomVirtioContext, *vz.CustomVirtioDevice) {}

// WillReset implements vz.CustomVirtioDeviceDelegate.
func (u *memoryUnit) WillReset(vz.CustomVirtioContext, *vz.CustomVirtioDevice) {}

// ReclaimableMemoryUnits implements driver.MemoryReclaimer.
func (l *LimaVzDriver) ReclaimableMemoryUnits() int {
	if l.machine == nil {
		return 0
	}
	return len(l.machine.memoryUnits)
}

// ReleaseMemory implements driver.MemoryReclaimer.
func (l *LimaVzDriver) ReleaseMemory(ctx context.Context, unit int) error {
	if unit < 0 || unit >= l.ReclaimableMemoryUnits() {
		return fmt.Errorf("unknown memory unit %d", unit)
	}
	return l.machine.memoryUnits[unit].release(ctx)
}
