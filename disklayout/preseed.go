package disklayout

import (
	"fmt"
	"strings"
)

// Preseed is the storage part of a Debian preseed for a layout.
type Preseed struct {
	// Lines are the partman answers: the first disk, partitioned by an
	// expert recipe written from the layout.
	Lines string
	// DisksScript, when not empty, is a shell script to run as root in the
	// installed system (in-target, from the late command) that partitions
	// and formats every disk after the first and adds them to /etc/fstab:
	// the Debian installer's automatic partitioning only does one disk.
	DisksScript string
	// Packages are what DisksScript needs installed in the target.
	Packages []string
}

// systemOnInstall are mount points the base install writes into: a file
// system made after the install and mounted over one would hide it.
var systemOnInstall = []string{"/usr", "/var", "/etc", "/home", "/root", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/srv", "/opt"}

func hidesInstall(m string) bool {
	for _, p := range systemOnInstall {
		if m == p || strings.HasPrefix(m, p+"/") {
			return true
		}
	}
	return false
}

// mb converts MiB to the decimal megabytes a partman recipe counts in,
// rounding up so a partition is never smaller than the layout says.
func mb(mib int) int {
	return int((int64(mib)*1048576 + 999999) / 1000000)
}

// growMax and growPriority make a recipe entry take the rest of the disk.
const (
	growMax      = 1000000000
	growPriority = 1000000
)

// Preseed writes the preseed storage answers for the layout, devs being
// each disk's guest name.
//
// Debian's installer partitions the first disk from an expert recipe:
// firmware partitions, its partitions, and the volume groups whose physical
// volumes are all on it. Every other disk is done by DisksScript in the
// installed system and mounted from /etc/fstab at first boot, so a volume
// group cannot span the first disk and another, and a disk after the first
// cannot hold a mount point the install writes into (/var, /home, /usr...):
// both are refused by name.
func (s Spec) Preseed(devs []string) (Preseed, error) {
	if err := s.Validate(); err != nil {
		return Preseed{}, err
	}
	if len(devs) != len(s.Disks) {
		return Preseed{}, fmt.Errorf("disk layout: %d devices for %d disks", len(devs), len(s.Disks))
	}
	for _, vg := range s.VolumeGroups {
		on := s.vgDisks(vg.Name)
		if len(on) > 1 && on[0] == 0 {
			return Preseed{}, fmt.Errorf("disk layout: Debian: volume group %s spans the first disk and %s; the Debian installer partitions the first disk alone, so keep its volume groups on it", vg.Name, s.Disks[on[1]].Name)
		}
		if on[0] != 0 {
			for _, v := range vg.Volumes {
				if v.Mount != "" && hidesInstall(v.Mount) {
					return Preseed{}, fmt.Errorf("disk layout: Debian: %s (volume %s/%s) is not on the first disk; the Debian installer partitions only that one, and the others are mounted at first boot, over what the install wrote. Move it to the first disk or mount it elsewhere (/data)", v.Mount, vg.Name, v.Name)
				}
			}
		}
	}
	for i := 1; i < len(s.Disks); i++ {
		for _, p := range s.Disks[i].Partitions {
			if p.Mount != "" && (p.Mount == "/" || p.Mount == "/boot" || hidesInstall(p.Mount)) {
				return Preseed{}, fmt.Errorf("disk layout: Debian: %s is on disk %s; the Debian installer partitions only the first disk, and the others are mounted at first boot, over what the install wrote. Move it to the first disk or mount it elsewhere (/data)", p.Mount, s.Disks[i].Name)
			}
		}
	}

	var recipe []string
	entry := func(min, prio, max int, fstype string, opts ...string) {
		recipe = append(recipe, fmt.Sprintf("%d %d %d %s %s .", min, prio, max, fstype, strings.Join(opts, " ")))
	}
	fixedOrGrow := func(sz size, growMinMiB int) (int, int, int) {
		if sz.Grow {
			return mb(growMinMiB), growPriority, growMax
		}
		n := mb(sz.MiB)
		return n, n, n
	}
	fw := s.FirmwareOrDefault()
	if fw == FirmwareBIOS || fw == FirmwareAuto {
		entry(1, 1, 1, "free", "$iflabel{ gpt }", "$reusemethod{ }", "method{ biosgrub }")
	}
	if fw == FirmwareUEFI || fw == FirmwareAuto {
		n := mb(ESPMiB)
		entry(n, n, n, "free", "$iflabel{ gpt }", "$reusemethod{ }", "method{ efi }", "format{ }")
	}
	lvm := false
	for _, p := range s.Disks[0].Partitions {
		sz, _ := parseSize(p.Size)
		lo, pr, hi := fixedOrGrow(sz, s.growMin(p))
		switch {
		case p.PV != "":
			lvm = true
			entry(lo, pr, hi, "ext4", "method{ lvm }", fmt.Sprintf("vg_name{ %s }", p.PV))
		case p.FS == FSSwap:
			entry(lo, pr, hi, "linux-swap", "method{ swap }", "format{ }")
		default:
			entry(lo, pr, hi, p.FS, "method{ format }", "format{ }", "use_filesystem{ }",
				fmt.Sprintf("filesystem{ %s }", p.FS), fmt.Sprintf("mountpoint{ %s }", p.Mount))
		}
	}
	for _, vg := range s.VolumeGroups {
		if on := s.vgDisks(vg.Name); on[0] != 0 {
			continue
		}
		for _, v := range vg.Volumes {
			sz, _ := parseSize(v.Size)
			lo, pr, hi := fixedOrGrow(sz, growMinMiB)
			base := []string{"$lvmok{ }", fmt.Sprintf("in_vg{ %s }", vg.Name), fmt.Sprintf("lv_name{ %s }", v.Name)}
			if v.FS == FSSwap {
				entry(lo, pr, hi, "linux-swap", append(base, "method{ swap }", "format{ }")...)
				continue
			}
			entry(lo, pr, hi, v.FS, append(base, "method{ format }", "format{ }", "use_filesystem{ }",
				fmt.Sprintf("filesystem{ %s }", v.FS), fmt.Sprintf("mountpoint{ %s }", v.Mount))...)
		}
	}

	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("d-i partman-auto/disk string /dev/%s", devs[0])
	if lvm {
		line("d-i partman-auto/method string lvm")
		line("d-i partman-auto-lvm/guided_size string max")
	} else {
		line("d-i partman-auto/method string regular")
	}
	line("d-i partman-partitioning/choose_label select gpt")
	line("d-i partman-partitioning/default_label string gpt")
	line("d-i partman-auto/expert_recipe string \\")
	line("    accrete :: \\")
	for i, r := range recipe {
		if i == len(recipe)-1 {
			line("    %s", r)
		} else {
			line("    %s \\", r)
		}
	}
	line("d-i partman-auto/choose_recipe select accrete")
	line("d-i partman-lvm/device_remove_lvm boolean true")
	line("d-i partman-md/device_remove_md boolean true")
	line("d-i partman-lvm/confirm boolean true")
	line("d-i partman-lvm/confirm_nooverwrite boolean true")
	line("d-i partman-efi/non_efi_system boolean true")
	line("d-i partman-basicfilesystems/no_swap boolean false")
	line("d-i partman/mount_style select uuid")
	line("d-i partman-partitioning/confirm_write_new_label boolean true")
	line("d-i partman/choose_partition select finish")
	line("d-i partman/confirm boolean true")
	line("d-i partman/confirm_nooverwrite boolean true")

	script, pkgs := s.extraDisksScript(devs)
	return Preseed{Lines: b.String(), DisksScript: script, Packages: pkgs}, nil
}

// extraDisksScript partitions, formats and adds to fstab every disk after
// the first, in the installed system. DM_DISABLE_UDEV lets LVM make its
// device nodes itself: no udev runs in the installer's chroot.
func (s Spec) extraDisksScript(devs []string) (string, []string) {
	if len(s.Disks) < 2 {
		return "", nil
	}
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("#!/bin/sh")
	line("# Written by accrete from the disk layout: the disks after the first, which")
	line("# the Debian installer does not partition. Run once, as root, in the installed system.")
	line("set -eu")
	line("export DM_DISABLE_UDEV=1")
	// Without udev nothing makes a new partition's node: make it from sysfs.
	line("waitdev() { i=0; while [ ! -b \"$1\" ]; do n=/sys/class/block/${1##*/}/dev; [ -r \"$n\" ] && mknod \"$1\" b $(tr : ' ' < \"$n\") 2>/dev/null && break; i=$((i+1)); [ $i -gt 30 ] && { echo \"accrete: $1 did not appear\" >&2; exit 1; }; sleep 1; done; }")
	line("addfstab() { u=$(blkid -p -s UUID -o value \"$1\"); echo \"UUID=$u $2 $3 $4 0 $5\" >> /etc/fstab; }")
	pkgs := []string{"fdisk"}
	needLVM, needXFS := false, false
	format := func(dev, fs, mount string) {
		switch fs {
		case FSSwap:
			line("mkswap %s", dev)
			line("addfstab %s none swap sw 0", dev)
		case FSXFS:
			needXFS = true
			line("mkfs.xfs -f %s", dev)
			line("mkdir -p %s", shellQuote(mount))
			line("addfstab %s %s xfs defaults 2", dev, shellQuote(mount))
		default:
			line("mkfs.ext4 -F %s", dev)
			line("mkdir -p %s", shellQuote(mount))
			line("addfstab %s %s ext4 defaults 2", dev, shellQuote(mount))
		}
	}
	pvDevs := map[string][]string{}
	for i := 1; i < len(s.Disks); i++ {
		d, dev := s.Disks[i], "/dev/"+devs[i]
		line("# disk %s", d.Name)
		line("waitdev %s", dev)
		line("wipefs -a %s", dev)
		line("sfdisk --wipe always --label gpt %s <<'ACCRETE_PARTITIONS'", dev)
		for _, p := range d.Partitions {
			sz, _ := parseSize(p.Size)
			typ := "L"
			switch {
			case p.PV != "":
				typ = "V"
			case p.FS == FSSwap:
				typ = "S"
			}
			if sz.Grow {
				line("size=+, type=%s", typ)
			} else {
				line("size=%dMiB, type=%s", sz.MiB, typ)
			}
		}
		line("ACCRETE_PARTITIONS")
		line("partx -u %s 2>/dev/null || true", dev)
		for j, p := range d.Partitions {
			pdev := "/dev/" + partDevice(devs[i], j+1)
			line("waitdev %s", pdev)
			if p.PV != "" {
				needLVM = true
				line("pvcreate -ff -y %s", pdev)
				pvDevs[p.PV] = append(pvDevs[p.PV], pdev)
				continue
			}
			format(pdev, p.FS, p.Mount)
		}
	}
	for _, vg := range s.VolumeGroups {
		if on := s.vgDisks(vg.Name); on[0] == 0 {
			continue
		}
		line("# volume group %s", vg.Name)
		line("vgcreate %s %s", vg.Name, strings.Join(pvDevs[vg.Name], " "))
		for _, v := range vg.Volumes {
			sz, _ := parseSize(v.Size)
			if sz.Grow {
				line("lvcreate -y -n %s -l 100%%FREE %s", v.Name, vg.Name)
			} else {
				line("lvcreate -y -n %s -L %dm %s", v.Name, sz.MiB, vg.Name)
			}
			format(fmt.Sprintf("/dev/%s/%s", vg.Name, v.Name), v.FS, v.Mount)
		}
	}
	if needLVM {
		pkgs = append(pkgs, "lvm2")
	}
	if needXFS {
		pkgs = append(pkgs, "xfsprogs")
	}
	return b.String(), pkgs
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
