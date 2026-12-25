// Package disklayout is a disk partitioning layout written once and rendered
// for every installer accrete drives: a RHEL-family kickstart, a Debian
// preseed and an Ubuntu autoinstall (curtin storage config), plus the disks a
// Terraform resource on Proxmox, libvirt (KVM) or vSphere needs to match it.
//
// A layout names disks in order, not devices: the first disk is the boot disk
// and carries the bootloader and the firmware partitions (BIOS boot, EFI
// system partition), which are added for it and never written by hand. The
// device each disk has in the guest (sda, vda, nvme0n1) depends on the
// hypervisor's disk bus, so it is given when a layout is rendered, by
// Devices or by naming the first device.
//
// Every size is a fixed size or "grow" (the rest of the disk or the volume
// group). Only the last partition of a disk and the last volume of a volume
// group may grow, because that is what all three installers honour the same
// way. A layout the installers would read differently is refused by name
// rather than rendered: the evidence an install is accepted on must mean what
// the layout says.
package disklayout

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// APIVersion and Kind identify a layout file.
const (
	APIVersion = "accretion/v1alpha1"
	Kind       = "DiskLayout"
)

// The firmware a layout boots with.
const (
	// FirmwareAuto boots either way: BIOS boot and EFI system partitions
	// are both made on the boot disk. The default.
	FirmwareAuto = "auto"
	// FirmwareBIOS is legacy BIOS (SeaBIOS on Proxmox, the default there).
	FirmwareBIOS = "bios"
	// FirmwareUEFI is UEFI (OVMF on Proxmox and libvirt, EFI on vSphere).
	FirmwareUEFI = "uefi"
)

// The file systems a layout can make: the ones RHEL, Debian and Ubuntu all
// install onto and boot from.
const (
	FSXFS  = "xfs"
	FSExt4 = "ext4"
	FSSwap = "swap"
)

// Sizes of the partitions added for the firmware, in MiB.
const (
	BIOSBootMiB = 1
	ESPMiB      = 600
	// alignMiB is the gap a GPT disk keeps at its start and end.
	alignMiB = 2
	// pvOverheadMiB is what LVM keeps on each physical volume for its
	// metadata and extent rounding.
	pvOverheadMiB = 4
	// growMinMiB is the least a growing partition or volume is given when a
	// minimum disk size is worked out.
	growMinMiB = 1024
)

// Layout is one partitioning layout, as a file.
type Layout struct {
	APIVersion string   `json:"apiVersion" yaml:"apiVersion"`
	Kind       string   `json:"kind" yaml:"kind"`
	Metadata   Metadata `json:"metadata" yaml:"metadata"`
	Spec       Spec     `json:"spec" yaml:"spec"`
}

// Metadata names the layout.
type Metadata struct {
	Name        string `json:"name" yaml:"name"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
}

// Spec is the layout itself. An install section embeds a Spec.
type Spec struct {
	// Firmware is auto (the default), bios or uefi.
	Firmware string `json:"firmware,omitempty" yaml:"firmware,omitempty"`
	// Disks in the order the machine has them. The first is the boot disk.
	Disks []Disk `json:"disks" yaml:"disks"`
	// VolumeGroups are LVM volume groups made of partitions whose pv names
	// them.
	VolumeGroups []VolumeGroup `json:"volume_groups,omitempty" yaml:"volume_groups,omitempty"`
}

// Disk is one disk of the machine.
type Disk struct {
	// Name is the disk's name in the layout (os, data). It is not a device.
	Name string `json:"name" yaml:"name"`
	// SizeGB is the size of the virtual disk to create, in GiB: what a
	// hypervisor is asked for. 0 leaves it to the machine; when set it must
	// hold every fixed partition.
	SizeGB int `json:"size_gb,omitempty" yaml:"size_gb,omitempty"`
	// Device, when set, is the guest's name for this disk and wins over the
	// one Devices works out.
	Device     string      `json:"device,omitempty" yaml:"device,omitempty"`
	Partitions []Partition `json:"partitions" yaml:"partitions"`
}

// Partition is a partition: a file system (FS, and Mount unless swap) or an
// LVM physical volume (PV).
type Partition struct {
	// Size is a size (512MiB, 20GiB, 1TiB; M, G and T mean the same) or
	// grow.
	Size  string `json:"size" yaml:"size"`
	FS    string `json:"fs,omitempty" yaml:"fs,omitempty"`
	Mount string `json:"mount,omitempty" yaml:"mount,omitempty"`
	// PV names the volume group this partition is a physical volume of.
	PV string `json:"pv,omitempty" yaml:"pv,omitempty"`
}

// VolumeGroup is an LVM volume group.
type VolumeGroup struct {
	Name    string   `json:"name" yaml:"name"`
	Volumes []Volume `json:"volumes" yaml:"volumes"`
}

// Volume is an LVM logical volume with its file system.
type Volume struct {
	Name  string `json:"name" yaml:"name"`
	Size  string `json:"size" yaml:"size"`
	FS    string `json:"fs" yaml:"fs"`
	Mount string `json:"mount,omitempty" yaml:"mount,omitempty"`
}

var (
	layoutName = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)
	diskLabel  = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	lvmName    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,62}$`)
	deviceName = regexp.MustCompile(`^[a-z]+[a-z0-9]*$`)
	sizeText   = regexp.MustCompile(`(?i)^([0-9]+(?:\.[0-9]+)?)\s*([mgt])(?:i?b)?$`)
	mountText  = regexp.MustCompile(`^/[A-Za-z0-9._/-]*$`)
)

// size is a parsed Size: MiB, or grow.
type size struct {
	MiB  int
	Grow bool
}

func parseSize(s string) (size, error) {
	t := strings.TrimSpace(s)
	if strings.EqualFold(t, "grow") {
		return size{Grow: true}, nil
	}
	m := sizeText.FindStringSubmatch(t)
	if m == nil {
		return size{}, fmt.Errorf("size %q is not a size (20GiB, 512MiB, 1TiB) or grow", s)
	}
	n, _ := strconv.ParseFloat(m[1], 64)
	mul := map[string]float64{"M": 1, "G": 1024, "T": 1024 * 1024}[strings.ToUpper(m[2])]
	mib := n * mul
	if mib != math.Trunc(mib) {
		return size{}, fmt.Errorf("size %q is not a whole number of MiB", s)
	}
	if mib < 1 {
		return size{}, fmt.Errorf("size %q is below 1MiB", s)
	}
	if mib > 1<<30 {
		return size{}, fmt.Errorf("size %q is too large", s)
	}
	return size{MiB: int(mib)}, nil
}

// Parse reads a layout file (YAML or JSON) and checks it.
func Parse(data []byte) (Layout, error) {
	var l Layout
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&l); err != nil {
		return Layout{}, fmt.Errorf("disk layout: %w", err)
	}
	if err := l.Validate(); err != nil {
		return Layout{}, err
	}
	return l, nil
}

// ParseSpec reads either a whole layout file or a bare spec (what an install
// section or a blueprint input carries) and checks it.
func ParseSpec(data []byte) (Spec, error) {
	var probe map[string]any
	if err := yaml.Unmarshal(data, &probe); err != nil {
		return Spec{}, fmt.Errorf("disk layout: %w", err)
	}
	if _, ok := probe["kind"]; ok {
		l, err := Parse(data)
		return l.Spec, err
	}
	var s Spec
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&s); err != nil {
		return Spec{}, fmt.Errorf("disk layout: %w", err)
	}
	return s, s.Validate()
}

// Validate checks a whole layout file.
func (l Layout) Validate() error {
	if l.APIVersion != APIVersion {
		return fmt.Errorf("disk layout: apiVersion %q is not %s", l.APIVersion, APIVersion)
	}
	if l.Kind != Kind {
		return fmt.Errorf("disk layout: kind %q is not %s", l.Kind, Kind)
	}
	if !layoutName.MatchString(l.Metadata.Name) {
		return fmt.Errorf("disk layout: metadata.name %q is not a name (lower case letters, digits, . _ -)", l.Metadata.Name)
	}
	return l.Spec.Validate()
}

// FirmwareOrDefault is Firmware, auto when empty.
func (s Spec) FirmwareOrDefault() string {
	if s.Firmware == "" {
		return FirmwareAuto
	}
	return s.Firmware
}

func checkFS(where, fs, mount string, lvm bool) error {
	switch fs {
	case FSXFS, FSExt4:
		if mount == "" {
			return fmt.Errorf("%s: a %s file system needs a mount point", where, fs)
		}
	case FSSwap:
		if mount != "" {
			return fmt.Errorf("%s: swap has no mount point (got %q)", where, mount)
		}
		return nil
	case "":
		return fmt.Errorf("%s: fs is missing (xfs, ext4 or swap)", where)
	default:
		return fmt.Errorf("%s: fs %q is not xfs, ext4 or swap, the file systems RHEL, Debian and Ubuntu all install onto", where, fs)
	}
	if !mountText.MatchString(mount) || path.Clean(mount) != mount {
		return fmt.Errorf("%s: mount %q is not a clean absolute path", where, mount)
	}
	switch {
	case mount == "/boot/efi" || strings.HasPrefix(mount, "/boot/efi/"):
		return fmt.Errorf("%s: /boot/efi is added for the firmware; leave it out", where)
	case lvm && mount == "/boot":
		return fmt.Errorf("%s: /boot cannot be a logical volume: the installers want it on a partition", where)
	case mount == "/proc" || mount == "/sys" || mount == "/dev" || mount == "/run" ||
		strings.HasPrefix(mount, "/proc/") || strings.HasPrefix(mount, "/sys/") || strings.HasPrefix(mount, "/dev/") || strings.HasPrefix(mount, "/run/"):
		return fmt.Errorf("%s: %s is a virtual file system and cannot be a mount point here", where, mount)
	}
	return nil
}

// Validate checks a spec: names, sizes, mounts and volume groups.
func (s Spec) Validate() error {
	switch s.FirmwareOrDefault() {
	case FirmwareAuto, FirmwareBIOS, FirmwareUEFI:
	default:
		return fmt.Errorf("disk layout: firmware %q is not auto, bios or uefi", s.Firmware)
	}
	if len(s.Disks) == 0 {
		return errors.New("disk layout: no disks")
	}
	if len(s.Disks) > 16 {
		return errors.New("disk layout: more than 16 disks")
	}
	vgs := map[string]*VolumeGroup{}
	for i := range s.VolumeGroups {
		vg := &s.VolumeGroups[i]
		where := fmt.Sprintf("volume_groups[%d]", i)
		if !lvmName.MatchString(vg.Name) {
			return fmt.Errorf("disk layout: %s: name %q is not an LVM name (a letter, then letters, digits, _)", where, vg.Name)
		}
		if vgs[vg.Name] != nil {
			return fmt.Errorf("disk layout: %s: volume group %q is declared twice", where, vg.Name)
		}
		vgs[vg.Name] = vg
	}
	mounts := map[string]string{}
	addMount := func(where, m string) error {
		if m == "" {
			return nil
		}
		if prev, ok := mounts[m]; ok {
			return fmt.Errorf("disk layout: %s: mount %s is already %s", where, m, prev)
		}
		mounts[m] = where
		return nil
	}
	pvs := map[string]int{}
	names := map[string]bool{}
	devices := map[string]bool{}
	for i, d := range s.Disks {
		where := fmt.Sprintf("disks[%d]", i)
		if !diskLabel.MatchString(d.Name) {
			return fmt.Errorf("disk layout: %s: name %q is not a disk name (a letter, then letters, digits, _ -)", where, d.Name)
		}
		if names[d.Name] {
			return fmt.Errorf("disk layout: %s: disk %q is declared twice", where, d.Name)
		}
		names[d.Name] = true
		if d.Device != "" {
			if !deviceName.MatchString(d.Device) {
				return fmt.Errorf("disk layout: %s: device %q is not a device name (sdb, vdb, nvme1n1)", where, d.Device)
			}
			if devices[d.Device] {
				return fmt.Errorf("disk layout: %s: device %s is given twice", where, d.Device)
			}
			devices[d.Device] = true
		}
		if d.SizeGB < 0 {
			return fmt.Errorf("disk layout: %s: size_gb %d is negative", where, d.SizeGB)
		}
		if len(d.Partitions) == 0 {
			return fmt.Errorf("disk layout: %s (%s): no partitions", where, d.Name)
		}
		if len(d.Partitions) > 64 {
			return fmt.Errorf("disk layout: %s (%s): more than 64 partitions", where, d.Name)
		}
		for j, p := range d.Partitions {
			pw := fmt.Sprintf("%s (%s).partitions[%d]", where, d.Name, j)
			sz, err := parseSize(p.Size)
			if err != nil {
				return fmt.Errorf("disk layout: %s: %w", pw, err)
			}
			if sz.Grow && j != len(d.Partitions)-1 {
				return fmt.Errorf("disk layout: %s: only the last partition of a disk can grow", pw)
			}
			if p.PV != "" {
				if p.FS != "" || p.Mount != "" {
					return fmt.Errorf("disk layout: %s: a physical volume (pv) has no fs or mount: its volumes do", pw)
				}
				if vgs[p.PV] == nil {
					return fmt.Errorf("disk layout: %s: pv %q names no volume group; declare it under volume_groups", pw, p.PV)
				}
				pvs[p.PV]++
				continue
			}
			if err := checkFS("disk layout: "+pw, p.FS, p.Mount, false); err != nil {
				return err
			}
			if err := addMount(pw, p.Mount); err != nil {
				return err
			}
		}
		if d.SizeGB > 0 {
			need := s.diskMinMiB(i)
			if have := d.SizeGB * 1024; have < need {
				return fmt.Errorf("disk layout: %s (%s): size_gb %d is %d MiB, below the %d MiB its partitions need", where, d.Name, d.SizeGB, have, need)
			}
		}
	}
	for i, vg := range s.VolumeGroups {
		where := fmt.Sprintf("volume_groups[%d] (%s)", i, vg.Name)
		if pvs[vg.Name] == 0 {
			return fmt.Errorf("disk layout: %s: no partition is a physical volume of it (pv: %s)", where, vg.Name)
		}
		if len(vg.Volumes) == 0 {
			return fmt.Errorf("disk layout: %s: no volumes", where)
		}
		lvs := map[string]bool{}
		fixed := 0
		for j, v := range vg.Volumes {
			vw := fmt.Sprintf("%s.volumes[%d]", where, j)
			if !lvmName.MatchString(v.Name) {
				return fmt.Errorf("disk layout: %s: name %q is not an LVM name", vw, v.Name)
			}
			if lvs[v.Name] {
				return fmt.Errorf("disk layout: %s: volume %q is declared twice", vw, v.Name)
			}
			lvs[v.Name] = true
			sz, err := parseSize(v.Size)
			if err != nil {
				return fmt.Errorf("disk layout: %s: %w", vw, err)
			}
			if sz.Grow && j != len(vg.Volumes)-1 {
				return fmt.Errorf("disk layout: %s: only the last volume of a volume group can grow", vw)
			}
			fixed += sz.MiB
			if err := checkFS("disk layout: "+vw, v.FS, v.Mount, true); err != nil {
				return err
			}
			if err := addMount(vw, v.Mount); err != nil {
				return err
			}
		}
		if capMiB, known := s.vgCapacityMiB(vg.Name); known && fixed > capMiB {
			return fmt.Errorf("disk layout: %s: its fixed volumes need %d MiB, its physical volumes hold %d MiB", where, fixed, capMiB)
		}
	}
	root, ok := mounts["/"]
	if !ok {
		return errors.New("disk layout: nothing is mounted at /")
	}
	if strings.HasPrefix(root, "volume_groups") {
		if _, ok := mounts["/boot"]; !ok {
			return errors.New("disk layout: / is a logical volume, so /boot must be a partition: add one (1GiB, xfs or ext4) on the first disk")
		}
	}
	if b, ok := mounts["/boot"]; ok && !strings.HasPrefix(b, "disks[0]") {
		return fmt.Errorf("disk layout: /boot is on %s; it must be on the first disk, which carries the bootloader", b)
	}
	if !strings.HasPrefix(root, "disks[0]") && !strings.HasPrefix(root, "volume_groups") {
		if _, ok := mounts["/boot"]; !ok {
			return fmt.Errorf("disk layout: / is on %s, not the first disk, so /boot must be a partition on the first disk", root)
		}
	}
	return nil
}

// firmwareMiB is what the firmware partitions take on the boot disk.
func (s Spec) firmwareMiB() int {
	switch s.FirmwareOrDefault() {
	case FirmwareBIOS:
		return BIOSBootMiB
	case FirmwareUEFI:
		return ESPMiB
	default:
		return BIOSBootMiB + ESPMiB
	}
}

// diskMinMiB is the least disk i can be: its fixed partitions, growMinMiB
// for a growing one, the firmware partitions on the boot disk and the GPT
// alignment.
func (s Spec) diskMinMiB(i int) int {
	n := alignMiB
	if i == 0 {
		n += s.firmwareMiB()
	}
	for _, p := range s.Disks[i].Partitions {
		sz, _ := parseSize(p.Size)
		if sz.Grow {
			n += s.growMin(p)
		} else {
			n += sz.MiB
		}
	}
	return n
}

// growMin is the least a growing partition must get: growMinMiB, or what
// its volume group's fixed volumes need when it is a physical volume.
func (s Spec) growMin(p Partition) int {
	if p.PV == "" {
		return growMinMiB
	}
	fixed, others := 0, 0
	for _, vg := range s.VolumeGroups {
		if vg.Name != p.PV {
			continue
		}
		for _, v := range vg.Volumes {
			sz, _ := parseSize(v.Size)
			if sz.Grow {
				fixed += growMinMiB
			} else {
				fixed += sz.MiB
			}
		}
	}
	for _, d := range s.Disks {
		for _, q := range d.Partitions {
			if q.PV == p.PV {
				if sz, _ := parseSize(q.Size); !sz.Grow {
					others += sz.MiB - pvOverheadMiB
				}
			}
		}
	}
	need := fixed - others + pvOverheadMiB
	if need < growMinMiB {
		return growMinMiB
	}
	return need
}

// vgCapacityMiB is what a volume group holds, when all its physical volumes
// have a fixed size or sit on a disk whose size is given.
func (s Spec) vgCapacityMiB(name string) (int, bool) {
	total := 0
	for i, d := range s.Disks {
		for _, p := range d.Partitions {
			if p.PV != name {
				continue
			}
			sz, _ := parseSize(p.Size)
			if !sz.Grow {
				total += sz.MiB - pvOverheadMiB
				continue
			}
			if d.SizeGB == 0 {
				return 0, false
			}
			rest := d.SizeGB*1024 - alignMiB
			if i == 0 {
				rest -= s.firmwareMiB()
			}
			for _, q := range d.Partitions {
				if qs, _ := parseSize(q.Size); !qs.Grow {
					rest -= qs.MiB
				}
			}
			total += rest - pvOverheadMiB
		}
	}
	return total, true
}

// MinDiskGB is the least size in GiB each disk can be: its SizeGB when set,
// otherwise what its partitions need, rounded up.
func (s Spec) MinDiskGB() []int {
	out := make([]int, len(s.Disks))
	for i, d := range s.Disks {
		if d.SizeGB > 0 {
			out[i] = d.SizeGB
			continue
		}
		out[i] = (s.diskMinMiB(i) + 1023) / 1024
	}
	return out
}

// The hypervisors whose guest disk names Devices knows.
const (
	TargetProxmox = "proxmox"
	TargetLibvirt = "libvirt"
	TargetVSphere = "vsphere"
)

// FirstDevice is the guest's name for a machine's first disk on a target:
// sda on Proxmox (VirtIO SCSI, its default) and vSphere (PVSCSI or LSI
// Logic), vda on libvirt (virtio-blk).
func FirstDevice(target string) (string, error) {
	switch target {
	case TargetProxmox, TargetVSphere:
		return "sda", nil
	case TargetLibvirt:
		return "vda", nil
	}
	return "", fmt.Errorf("disk layout: target %q is not proxmox, libvirt or vsphere", target)
}

var (
	letterDevice = regexp.MustCompile(`^([a-z]*d)([a-z])$`)
	nvmeDevice   = regexp.MustCompile(`^nvme([0-9]+)n([0-9]+)$`)
)

// Devices is the guest's name for each disk, the first named first: a disk's
// own Device when set, otherwise the next name after the disk before it
// (sda, sdb...; vda, vdb...; nvme0n1, nvme1n1...).
func (s Spec) Devices(first string) ([]string, error) {
	if !deviceName.MatchString(first) {
		return nil, fmt.Errorf("disk layout: device %q is not a device name", first)
	}
	out := make([]string, len(s.Disks))
	seen := map[string]bool{}
	prev := ""
	for i, d := range s.Disks {
		switch {
		case d.Device != "":
			out[i] = d.Device
		case i == 0:
			out[i] = first
		default:
			next, err := nextDevice(prev)
			if err != nil {
				return nil, fmt.Errorf("disk layout: disks[%d] (%s): %w; give it a device", i, d.Name, err)
			}
			out[i] = next
		}
		if seen[out[i]] {
			return nil, fmt.Errorf("disk layout: disks[%d] (%s): device %s is used twice", i, d.Name, out[i])
		}
		seen[out[i]] = true
		prev = out[i]
	}
	return out, nil
}

func nextDevice(d string) (string, error) {
	if m := letterDevice.FindStringSubmatch(d); m != nil {
		if m[2] == "z" {
			return "", fmt.Errorf("no device name follows %s", d)
		}
		return m[1] + string(m[2][0]+1), nil
	}
	if m := nvmeDevice.FindStringSubmatch(d); m != nil {
		n, _ := strconv.Atoi(m[1])
		return fmt.Sprintf("nvme%dn%s", n+1, m[2]), nil
	}
	return "", fmt.Errorf("no device name follows %s", d)
}

// partDevice is the name of partition n of disk dev: sda1, nvme0n1p1.
func partDevice(dev string, n int) string {
	if dev != "" && dev[len(dev)-1] >= '0' && dev[len(dev)-1] <= '9' {
		return fmt.Sprintf("%sp%d", dev, n)
	}
	return fmt.Sprintf("%s%d", dev, n)
}

// Mounts lists every mount point of the layout, sorted, for a summary.
func (s Spec) Mounts() []string {
	var out []string
	for _, d := range s.Disks {
		for _, p := range d.Partitions {
			if p.Mount != "" {
				out = append(out, p.Mount)
			}
		}
	}
	for _, vg := range s.VolumeGroups {
		for _, v := range vg.Volumes {
			if v.Mount != "" {
				out = append(out, v.Mount)
			}
		}
	}
	sort.Strings(out)
	return out
}

// usesFS reports whether any partition or volume uses fs.
func (s Spec) usesFS(fs string) bool {
	for _, d := range s.Disks {
		for _, p := range d.Partitions {
			if p.FS == fs {
				return true
			}
		}
	}
	for _, vg := range s.VolumeGroups {
		for _, v := range vg.Volumes {
			if v.FS == fs {
				return true
			}
		}
	}
	return false
}

// vgDisks lists the disk indexes a volume group's physical volumes are on.
func (s Spec) vgDisks(name string) []int {
	var out []int
	for i, d := range s.Disks {
		for _, p := range d.Partitions {
			if p.PV == name {
				out = append(out, i)
				break
			}
		}
	}
	return out
}
