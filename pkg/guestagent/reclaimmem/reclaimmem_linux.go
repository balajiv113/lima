// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package reclaimmem

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unsafe"

	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

const (
	// maxPriority is the swap priority of the unit 0. It is higher than the priority of ordinary swap devices.
	// The priority decreases with the unit number, so that the last units become idle first.
	maxPriority = 100

	swapFlagPrefer = 0x8000 // SWAP_FLAG_PREFER
	swapMagic      = "SWAPSPACE2"

	// minReclaim is the minimum size to be returned to the host by detaching a unit.
	minReclaim = 64 << 20
)

type unit struct {
	dev  string // e.g., "/dev/pmem0"
	size int64

	attached bool
	// baseWritten is the counter of the written bytes at the time of attaching.
	baseWritten int64
	// lastWritten is the counter at the time of the last DetachIdle.
	lastWritten int64
}

// Manager manages the units. The zero value is ready to use.
type Manager struct {
	mu    sync.Mutex
	units map[int32]*unit
}

// Attach starts using the units as swap. Units that are already attached are left as they are.
// Attach returns the units that are attached.
func (m *Manager) Attach(ids []int32) ([]int32, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.discover(ids); err != nil {
		return nil, err
	}
	swaps, err := readSwaps()
	if err != nil {
		return nil, err
	}
	var res []int32
	for _, id := range ids {
		u, ok := m.units[id]
		if !ok {
			continue
		}
		if _, ok := swaps[u.dev]; !ok {
			if err := m.attach(id, u); err != nil {
				logrus.WithError(err).Warnf("failed to attach the memory unit %d (%#q)", id, u.dev)
				continue
			}
		}
		u.attached = true
		res = append(res, id)
	}
	return res, nil
}

func (m *Manager) attach(id int32, u *unit) error {
	// The statistics are disabled by default for pmem devices, and are needed by writtenBytes.
	iostats := filepath.Join("/sys/class/block", filepath.Base(u.dev), "queue/iostats")
	if err := os.WriteFile(iostats, []byte("1"), 0o644); err != nil {
		return err
	}
	written, err := writtenBytes(u.dev)
	if err != nil {
		return err
	}
	released, err := writeSwapHeader(u.dev, id, u.size)
	if err != nil {
		return err
	}
	if err := swapon(u.dev, max(maxPriority-int(id), 0)); err != nil {
		return err
	}
	if released {
		u.baseWritten = written
	}
	u.lastWritten = written
	return nil
}

// discover finds the devices of the units. A device is opened only until its unit is known,
// as a unit that the host failed to release must not be accessed.
func (m *Manager) discover(ids []int32) error {
	if !slices.ContainsFunc(ids, func(id int32) bool { return m.units[id] == nil }) {
		return nil
	}
	devs, err := filepath.Glob("/dev/pmem*")
	if err != nil {
		return err
	}
	for _, dev := range devs {
		known := false
		for _, u := range m.units {
			known = known || u.dev == dev
		}
		if known {
			continue
		}
		id, size, err := identify(dev)
		if err != nil {
			logrus.WithError(err).Debugf("%#q is not a memory unit", dev)
			continue
		}
		if m.units == nil {
			m.units = make(map[int32]*unit)
		}
		m.units[id] = &unit{dev: dev, size: size}
	}
	return nil
}

// DetachIdle stops using the units that hold memory that is not used anymore. The remaining content of
// the units is moved to the RAM or to the other units.
func (m *Manager) DetachIdle() ([]int32, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	swaps, err := readSwaps()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return nil, err
	}
	mem, err := parseMeminfo(b)
	if err != nil {
		return nil, err
	}
	ids := make([]int32, 0, len(m.units))
	for id := range m.units {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	slices.Reverse(ids) // the last units have the lowest priority
	var res []int32
	for _, id := range ids {
		u := m.units[id]
		used, ok := swaps[u.dev]
		if !ok || !u.attached {
			continue
		}
		written, err := writtenBytes(u.dev)
		if err != nil {
			return res, err
		}
		quiet := written == u.lastWritten
		u.lastWritten = written
		touched := min(written-u.baseWritten, u.size)
		if !quiet || !worthDetaching(touched, used, mem) {
			continue
		}
		if err := swapoff(u.dev); err != nil {
			logrus.WithError(err).Warnf("failed to detach the memory unit %d (%#q)", id, u.dev)
			continue
		}
		logrus.Infof("detached the memory unit %d (touched: %d MiB, used: %d MiB)", id, touched>>20, used>>20)
		u.attached = false
		mem.available -= used
		res = append(res, id)
	}
	return res, nil
}

// worthDetaching returns whether a unit has enough memory to be returned to the host,
// and whether the RAM has enough room for the content that is still in use.
func worthDetaching(touched, used int64, mem meminfo) bool {
	return touched-used >= minReclaim && mem.available-used >= mem.total/4
}

type meminfo struct {
	total, available int64
}

func parseMeminfo(b []byte) (meminfo, error) {
	var m meminfo
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), ":")
		var dst *int64
		switch k {
		case "MemTotal":
			dst = &m.total
		case "MemAvailable":
			dst = &m.available
		default:
			continue
		}
		kib, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(v), " kB"), 10, 64)
		if err != nil {
			return m, fmt.Errorf("failed to parse %#q: %w", sc.Text(), err)
		}
		*dst = kib << 10
	}
	if m.total == 0 {
		return m, errors.New("MemTotal not found in /proc/meminfo")
	}
	return m, sc.Err()
}

// readSwaps returns the used bytes of each swap device.
func readSwaps() (map[string]int64, error) {
	b, err := os.ReadFile("/proc/swaps")
	if err != nil {
		return nil, err
	}
	return parseSwaps(b)
}

func parseSwaps(b []byte) (map[string]int64, error) {
	res := make(map[string]int64)
	for i, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		f := strings.Fields(line)
		if i == 0 || len(f) < 5 {
			continue
		}
		used, err := strconv.ParseInt(f[len(f)-2], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("failed to parse %#q: %w", line, err)
		}
		res[f[0]] = used << 10
	}
	return res, nil
}

// writtenBytes returns the counter of the bytes that were written to the device since the boot.
func writtenBytes(dev string) (int64, error) {
	b, err := os.ReadFile(filepath.Join("/sys/class/block", filepath.Base(dev), "stat"))
	if err != nil {
		return 0, err
	}
	return parseWrittenBytes(b)
}

func parseWrittenBytes(b []byte) (int64, error) {
	f := strings.Fields(string(b))
	if len(f) < 7 {
		return 0, fmt.Errorf("unexpected block device statistics %#q", string(b))
	}
	sectors, err := strconv.ParseInt(f[6], 10, 64)
	return sectors * 512, err
}

// withPage opens the device with O_DIRECT, as the page cache does not know that the host changes the content.
func withPage(dev string, flag int, fn func(f *os.File, page []byte) error) error {
	f, err := os.OpenFile(dev, flag|unix.O_DIRECT, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	page, err := unix.Mmap(-1, 0, os.Getpagesize(), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_ANON|unix.MAP_PRIVATE)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Munmap(page) }()
	return fn(f, page)
}

func identify(dev string) (id int32, size int64, err error) {
	err = withPage(dev, os.O_RDONLY, func(f *os.File, page []byte) error {
		if _, err := f.ReadAt(page, 0); err != nil {
			return err
		}
		var ok bool
		if id, ok = ParseHeader(page); !ok {
			return errors.New("no header")
		}
		size, err = f.Seek(0, 2)
		return err
	})
	return id, size, err
}

// writeSwapHeader returns whether the host has released the unit since the last call. The unit is not released
// when the host did not receive the result of DetachIdle.
func writeSwapHeader(dev string, id int32, size int64) (released bool, err error) {
	err = withPage(dev, os.O_RDWR, func(f *os.File, page []byte) error {
		if _, err := f.ReadAt(page, 0); err != nil {
			return err
		}
		if got, ok := ParseHeader(page); !ok || got != id {
			return errors.New("the header of the unit is broken")
		}
		released = !bytes.HasSuffix(page, []byte(swapMagic))
		fillSwapHeader(page, id, size)
		_, err := f.WriteAt(page, 0)
		return err
	})
	return released, err
}

// fillSwapHeader fills the first page, see `union swap_header` in include/linux/swap.h .
func fillSwapHeader(page []byte, id int32, size int64) {
	clear(page)
	copy(page, Header(id))
	binary.NativeEndian.PutUint32(page[1024:], 1)                               // version
	binary.NativeEndian.PutUint32(page[1028:], uint32(size/int64(len(page))-1)) // last_page
	copy(page[len(page)-len(swapMagic):], swapMagic)
}

func swapon(dev string, priority int) error {
	p, err := unix.BytePtrFromString(dev)
	if err != nil {
		return err
	}
	if _, _, errno := unix.Syscall(unix.SYS_SWAPON, uintptr(unsafe.Pointer(p)), uintptr(swapFlagPrefer|priority), 0); errno != 0 {
		return fmt.Errorf("swapon %#q: %w", dev, errno)
	}
	return nil
}

func swapoff(dev string) error {
	p, err := unix.BytePtrFromString(dev)
	if err != nil {
		return err
	}
	if _, _, errno := unix.Syscall(unix.SYS_SWAPOFF, uintptr(unsafe.Pointer(p)), 0, 0); errno != 0 {
		return fmt.Errorf("swapoff %#q: %w", dev, errno)
	}
	return nil
}
