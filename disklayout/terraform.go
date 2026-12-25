package disklayout

import (
	"fmt"
	"regexp"
	"strings"
)

var tfUnsafe = regexp.MustCompile(`[^A-Za-z0-9_]`)

func tfName(parts ...string) string {
	n := tfUnsafe.ReplaceAllString(strings.Join(parts, "_"), "_")
	if n == "" || (n[0] >= '0' && n[0] <= '9') {
		n = "l_" + n
	}
	return n
}

// Terraform writes the Terraform a machine needs to match the layout on a
// target: its disks, in order and sized (SizeGB, or the least the layout
// needs), and its firmware. The installer's answer file then partitions
// them. It is a snippet to paste, not a whole configuration:
//
//   - proxmox: lines for a bpg/proxmox proxmox_virtual_environment_vm,
//     disks on VirtIO SCSI (guest sda, sdb...);
//   - libvirt: libvirt_volume resources for the dmacvicar/libvirt provider
//     (0.7 and 0.8 schema) and the disk blocks of its libvirt_domain
//     (guest vda, vdb...);
//   - vsphere: lines for a hashicorp/vsphere vsphere_virtual_machine, disks
//     on PVSCSI (guest sda, sdb...).
//
// Storage names are left to variables (datastore_id, pool, ovmf_code).
func (s Spec) Terraform(target, name string) (string, error) {
	if err := s.Validate(); err != nil {
		return "", err
	}
	if name == "" {
		name = "layout"
	}
	sizes := s.MinDiskGB()
	fw := s.FirmwareOrDefault()
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	first, err := FirstDevice(target)
	if err != nil {
		return "", err
	}
	devs, err := s.Devices(first)
	if err != nil {
		return "", err
	}
	line("# Disk layout %q, written by accrete. Guest devices: %s.", name, strings.Join(devs, ", "))
	line("# The installer's answer file (kickstart, preseed or autoinstall) partitions these disks.")
	switch target {
	case TargetProxmox:
		line("# Paste inside resource \"proxmox_virtual_environment_vm\" (bpg/proxmox).")
		if fw == FirmwareUEFI {
			line("  bios          = \"ovmf\"")
		} else {
			line("  bios          = \"seabios\"")
		}
		line("  scsi_hardware = \"virtio-scsi-single\"")
		if fw == FirmwareUEFI {
			line("")
			line("  efi_disk {")
			line("    datastore_id = var.datastore_id")
			line("    type         = \"4m\"")
			line("  }")
		}
		for i, d := range s.Disks {
			line("")
			line("  # %s (%s)", d.Name, devs[i])
			line("  disk {")
			line("    datastore_id = var.datastore_id")
			line("    interface    = \"scsi%d\"", i)
			line("    size         = %d", sizes[i])
			line("    discard      = \"on\"")
			line("    iothread     = true")
			line("  }")
		}
	case TargetLibvirt:
		line("# For the dmacvicar/libvirt provider, 0.7 and 0.8 schema.")
		for i, d := range s.Disks {
			line("")
			line("resource \"libvirt_volume\" %q {", tfName(name, d.Name))
			line("  name   = %q", fmt.Sprintf("%s-%s.qcow2", name, d.Name))
			line("  pool   = var.pool")
			line("  format = \"qcow2\"")
			line("  size   = %d # %d GiB", int64(sizes[i])<<30, sizes[i])
			line("}")
		}
		line("")
		line("# Paste inside resource \"libvirt_domain\".")
		if fw == FirmwareUEFI {
			line("  firmware = var.ovmf_code # /usr/share/OVMF/OVMF_CODE.fd on most hosts")
		}
		for i, d := range s.Disks {
			line("")
			line("  # %s (%s)", d.Name, devs[i])
			line("  disk {")
			line("    volume_id = libvirt_volume.%s.id", tfName(name, d.Name))
			line("  }")
		}
	case TargetVSphere:
		line("# Paste inside resource \"vsphere_virtual_machine\" (hashicorp/vsphere).")
		if fw == FirmwareUEFI {
			line("  firmware  = \"efi\"")
		} else {
			line("  firmware  = \"bios\"")
		}
		line("  scsi_type = \"pvscsi\"")
		for i, d := range s.Disks {
			line("")
			line("  # %s (%s)", d.Name, devs[i])
			line("  disk {")
			line("    label            = %q", fmt.Sprintf("disk%d", i))
			line("    size             = %d", sizes[i])
			line("    unit_number      = %d", i)
			line("    thin_provisioned = true")
			line("  }")
		}
	}
	return b.String(), nil
}
