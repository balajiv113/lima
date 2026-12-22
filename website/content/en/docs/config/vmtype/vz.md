---
title: VZ
weight: 2
---

| ⚡ Requirement | Lima >= 0.14, macOS >= 13.0 |
|-------------------|-----------------------------|

"vz" option makes use of native virtualization support provided by macOS Virtualization.Framework.

"vz" has been the default driver for macOS hosts since Lima v1.0.

An example configuration (no need to be specified manually):
{{< tabpane text=true >}}
{{% tab header="CLI" %}}
```bash
limactl start --vm-type=vz
```
{{% /tab %}}
{{% tab header="YAML" %}}
```yaml
vmType: "vz"

base:
- template:_images/ubuntu
- template:_default/mounts
```
{{% /tab %}}
{{< /tabpane >}}
### Caveats
- "vz" option is only supported on macOS 13 or above
- Virtualization.framework doesn't support running "intel guest on arm" and vice versa

### Known Issues
- "vz" doesn't support `legacyBIOS: true` option.
- When running lima using "vz", `${LIMA_HOME}/<INSTANCE>/serial.log` will not contain kernel boot logs
- On Intel Mac with macOS prior to 13.5, Linux kernel v6.2 (used by Ubuntu 23.04, Fedora 38, etc.) is known to be unbootable on vz.
  kernel v6.3 and later should boot, as long as it is booted via GRUB.
  https://github.com/lima-vm/lima/issues/1577#issuecomment-1565625668
  The issue is fixed in macOS 13.5.

### Reclaimable memory

| ⚡ Requirement | Lima >= 2.4, macOS >= 27.0, Linux guest |
|---------------|------------------------------------------|

The memory specified in `memory` is never returned to macOS while the VM is running, once the guest has touched it.
`vmOpts.vz.reclaimableMemory` adds memory that is returned to macOS when the guest does not need it anymore:

```yaml
vmType: vz
memory: 2GiB
vmOpts:
  vz:
    reclaimableMemory: 4GiB
```

- The guest uses the additional memory as swap space that is backed by the RAM of the host.
  `free` in the guest shows it as swap, not as memory.
- The memory is divided into up to 8 units. Lima checks for idle units every 10 seconds, and returns them to macOS.
- The guest kernel needs the `virtio_pmem` and `nd_pmem` modules.
- `reclaimableMemory` must be a multiple of `128MiB`, up to `8GiB`, and is not supported in the plain mode.
- The content is not encrypted by the guest, and may be swapped out by macOS like the memory of other processes.
