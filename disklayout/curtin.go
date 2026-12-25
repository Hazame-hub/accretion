package disklayout

import (
	"fmt"
	"sort"
	"strings"
)

// Autoinstall writes the storage section of an Ubuntu autoinstall for the
// layout (a curtin storage config, version 1), devs being each disk's guest
// name. It is indented to sit under "autoinstall:" (two spaces), starting
// with "  storage:".
//
// Every disk is wiped and given a GPT label. The bootloader goes on the
// first disk: grub_device on the disk for BIOS, on its EFI system partition
// for UEFI; for auto both partitions are made and grub_device is set on the
// disk, which curtin reads as the disk for BIOS and its ESP for UEFI. A
// growing partition is size -1 (subiquity gives it the rest of the disk) and
// a growing volume has no size (curtin gives it the rest of the group). No
// swap file is made: the layout's swap, if any, is the swap.
func (s Spec) Autoinstall(devs []string) (string, error) {
	if err := s.Validate(); err != nil {
		return "", err
	}
	if len(devs) != len(s.Disks) {
		return "", fmt.Errorf("disk layout: %d devices for %d disks", len(devs), len(s.Disks))
	}
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("  storage:")
	line("    swap:")
	line("      size: 0")
	line("    config:")
	item := func(kv ...string) {
		for i := 0; i < len(kv); i += 2 {
			prefix := "      - "
			if i > 0 {
				prefix = "        "
			}
			line("%s%s: %s", prefix, kv[i], kv[i+1])
		}
	}
	fw := s.FirmwareOrDefault()
	var formats [][]string // format items, then mounts, after the devices
	mountOf := func(id, fs, mount string) {
		formats = append(formats, []string{"type", "format", "id", "fmt-" + id, "volume", id, "fstype", map[string]string{FSXFS: "xfs", FSExt4: "ext4", FSSwap: "swap", "fat32": "fat32"}[fs], "preserve", "false"})
		path := mount
		if fs == FSSwap {
			path = "none"
		}
		formats = append(formats, []string{"type", "mount", "id", "mnt-" + id, "device", "fmt-" + id, "path", path})
	}
	pvIDs := map[string][]string{}
	for i, d := range s.Disks {
		diskID := "disk-" + d.Name
		kv := []string{"type", "disk", "id", diskID, "path", "/dev/" + devs[i], "ptable", "gpt", "wipe", "superblock-recursive", "preserve", "false"}
		if i == 0 && fw != FirmwareUEFI {
			kv = append(kv, "grub_device", "true")
		}
		item(kv...)
		n := 0
		part := func(id, sz string, extra ...string) {
			n++
			kv := append([]string{"type", "partition", "id", id, "device", diskID, "number", fmt.Sprint(n), "size", sz, "preserve", "false"}, extra...)
			item(kv...)
		}
		if i == 0 {
			if fw != FirmwareUEFI {
				part(diskID+"-biosboot", fmt.Sprintf("%dM", BIOSBootMiB), "flag", "bios_grub")
			}
			if fw != FirmwareBIOS {
				extra := []string{"flag", "boot"}
				if fw == FirmwareUEFI {
					extra = append(extra, "grub_device", "true")
				}
				part(diskID+"-esp", fmt.Sprintf("%dM", ESPMiB), extra...)
				mountOf(diskID+"-esp", "fat32", "/boot/efi")
			}
		}
		for j, p := range d.Partitions {
			sz, _ := parseSize(p.Size)
			sizeArg := fmt.Sprintf("%dM", sz.MiB)
			if sz.Grow {
				sizeArg = "-1"
			}
			id := fmt.Sprintf("%s-part%d", diskID, j+1)
			switch {
			case p.PV != "":
				part(id, sizeArg, "flag", "lvm")
				pvIDs[p.PV] = append(pvIDs[p.PV], id)
			case p.FS == FSSwap:
				part(id, sizeArg, "flag", "swap")
				mountOf(id, p.FS, "")
			default:
				part(id, sizeArg)
				mountOf(id, p.FS, p.Mount)
			}
		}
	}
	for _, vg := range s.VolumeGroups {
		vgID := "vg-" + vg.Name
		item("type", "lvm_volgroup", "id", vgID, "name", vg.Name, "devices", "["+strings.Join(pvIDs[vg.Name], ", ")+"]", "preserve", "false")
		for _, v := range vg.Volumes {
			sz, _ := parseSize(v.Size)
			id := fmt.Sprintf("lv-%s-%s", vg.Name, v.Name)
			kv := []string{"type", "lvm_partition", "id", id, "volgroup", vgID, "name", v.Name}
			if !sz.Grow {
				kv = append(kv, "size", fmt.Sprintf("%dM", sz.MiB))
			}
			item(append(kv, "preserve", "false")...)
			mountOf(id, v.FS, v.Mount)
		}
	}
	// Formats first, then mounts, so a mount's device exists when it is read.
	for _, f := range formats {
		if f[1] == "format" {
			item(f...)
		}
	}
	// Mounts parent first (/, then /boot, then /boot/efi), swap last.
	var mounts [][]string
	for _, f := range formats {
		if f[1] == "mount" {
			mounts = append(mounts, f)
		}
	}
	sort.SliceStable(mounts, func(a, b int) bool {
		pa, pb := mounts[a][7], mounts[b][7]
		if (pa == "none") != (pb == "none") {
			return pb == "none"
		}
		return pa < pb
	})
	for _, f := range mounts {
		item(f...)
	}
	return b.String(), nil
}
