package disklayout

import (
	"fmt"
	"strings"
)

// Kickstart writes the storage commands of a RHEL-family kickstart for the
// layout, devs being each disk's guest name (Devices): only those disks are
// used, all of them wiped and given a GPT label, the firmware partitions on
// the first (reqpart for auto, which adds what the booted firmware needs),
// then the partitions, volume groups and logical volumes, and the bootloader
// on the first disk.
func (s Spec) Kickstart(devs []string) (string, error) {
	if err := s.Validate(); err != nil {
		return "", err
	}
	if len(devs) != len(s.Disks) {
		return "", fmt.Errorf("disk layout: %d devices for %d disks", len(devs), len(s.Disks))
	}
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	all := strings.Join(devs, ",")
	line("ignoredisk --only-use=%s", all)
	line("zerombr")
	line("clearpart --all --initlabel --disklabel=gpt --drives=%s", all)
	switch s.FirmwareOrDefault() {
	case FirmwareAuto:
		line("reqpart")
	case FirmwareBIOS:
		line("part biosboot --fstype=biosboot --size=%d --ondisk=%s", BIOSBootMiB, devs[0])
	case FirmwareUEFI:
		line("part /boot/efi --fstype=efi --size=%d --ondisk=%s", ESPMiB, devs[0])
	}
	pvs := map[string][]string{}
	for i, d := range s.Disks {
		for _, p := range d.Partitions {
			sz, _ := parseSize(p.Size)
			sizeArg := fmt.Sprintf("--size=%d", sz.MiB)
			if sz.Grow {
				sizeArg = "--size=1 --grow"
			}
			switch {
			case p.PV != "":
				id := fmt.Sprintf("pv.%s.%d", p.PV, len(pvs[p.PV])+1)
				pvs[p.PV] = append(pvs[p.PV], id)
				line("part %s --fstype=lvmpv %s --ondisk=%s", id, sizeArg, devs[i])
			case p.FS == FSSwap:
				line("part swap --fstype=swap %s --ondisk=%s", sizeArg, devs[i])
			default:
				line("part %s --fstype=%s %s --ondisk=%s", p.Mount, p.FS, sizeArg, devs[i])
			}
		}
	}
	for _, vg := range s.VolumeGroups {
		line("volgroup %s %s", vg.Name, strings.Join(pvs[vg.Name], " "))
		for _, v := range vg.Volumes {
			sz, _ := parseSize(v.Size)
			sizeArg := fmt.Sprintf("--size=%d", sz.MiB)
			if sz.Grow {
				sizeArg = "--size=1 --grow"
			}
			mount := v.Mount
			if v.FS == FSSwap {
				mount = "swap"
			}
			line("logvol %s --vgname=%s --name=%s --fstype=%s %s", mount, vg.Name, v.Name, v.FS, sizeArg)
		}
	}
	line("bootloader --boot-drive=%s", devs[0])
	return b.String(), nil
}
