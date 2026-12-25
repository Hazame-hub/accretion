# Disk layouts

A disk layout (`apiVersion: accretion/v1alpha1`, `kind: DiskLayout`) says how
a machine's disks are partitioned, once, for every installer accrete drives:

| Installer | What is written |
| --- | --- |
| RHEL family (kickstart) | `ignoredisk`, `clearpart`, `reqpart` or the firmware partition, `part`, `volgroup`, `logvol`, `bootloader` |
| Debian (preseed) | the partman answers with an expert recipe for the first disk, plus a script run in the installed system for the other disks |
| Ubuntu (autoinstall) | the `storage:` section, as a curtin storage config |
| Terraform | the disks and firmware of a `proxmox_virtual_environment_vm` (bpg/proxmox), `libvirt_volume` + `libvirt_domain` disks (dmacvicar/libvirt 0.7/0.8) or `vsphere_virtual_machine` (hashicorp/vsphere) |

```yaml
apiVersion: accretion/v1alpha1
kind: DiskLayout
metadata:
  name: lvm-cis
spec:
  firmware: auto          # auto (default), bios or uefi
  disks:
    - name: os            # disks are named, not given devices
      size_gb: 40         # optional: the virtual disk to create
      partitions:
        - {size: 1GiB, fs: xfs, mount: /boot}
        - {size: grow, pv: vg_root}
  volume_groups:
    - name: vg_root
      volumes:
        - {name: root, size: 12GiB, fs: xfs, mount: /}
        - {name: swap, size: 2GiB, fs: swap}
        - {name: var, size: grow, fs: xfs, mount: /var}
```

More in `examples/disk-layouts/`.

## Rules

- The first disk is the boot disk. Its firmware partitions (BIOS boot 1 MiB,
  EFI system partition 600 MiB at `/boot/efi`) are added, never written.
- Sizes are `512MiB`, `20GiB`, `1TiB` (M, G, T mean the same) or `grow`. Only
  the last partition of a disk and the last volume of a group may grow.
- File systems: xfs, ext4, swap: what RHEL, Debian and Ubuntu all install on.
- `/` on LVM needs a `/boot` partition on the first disk.
- Debian's installer partitions one disk. Other disks are partitioned by a
  script run in the installed system and mounted from `/etc/fstab` at first
  boot, so on Debian a volume group cannot span the first disk and another,
  and a mount the install writes into (`/var`, `/home`, `/usr`, `/opt`, `/srv`...)
  cannot be on another disk. Both are refused by name; the other installers
  take them.

## Devices

Disk names in the guest depend on the hypervisor's bus: `sda, sdb...` on
Proxmox (VirtIO SCSI) and vSphere (PVSCSI), `vda, vdb...` on libvirt
(virtio-blk). An install section gives the first (`disk: sda`) and the others
follow; a disk's `device:` overrides it.

## Using it

- `accrete layout check -f layout.yaml` and
  `accrete layout render -f layout.yaml --target libvirt [--as kickstart|preseed|preseed-disks|autoinstall|terraform|json]`.
- An ISO recipe (`kind: ImageBuild`) takes the spec under
  `spec.iso.install.partitioning`, for any family.
- The `install-proxmox-vm` blueprint takes it in its `partitioning` input
  (one disk, bios or auto firmware).

## What is checked

The kickstarts pass `ksvalidator` (pykickstart) for RHEL 9 and RHEL 10, the
autoinstall storage configs pass curtin's own schema, the preseeds pass
`debconf-set-selections -c`, and the Terraform snippets pass `terraform validate`
with bpg/proxmox 0.109.0, hashicorp/vsphere 2.10.0 and dmacvicar/libvirt 0.8.3. The Debian other-disks script was run on a loop
device for partitions, swap and ext4. No installer has been booted on these
layouts yet.
