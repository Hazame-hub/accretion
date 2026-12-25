package disklayout

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "golden", name)
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update)", err)
	}
	if string(want) != got {
		t.Errorf("%s differs from the golden file:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

func load(t *testing.T, name string) Layout {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	l, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestGolden(t *testing.T) {
	for _, name := range []string{"simple", "lvm-cis", "data-disk"} {
		l := load(t, name)
		for _, target := range []string{TargetProxmox, TargetLibvirt, TargetVSphere} {
			r, err := l.Spec.Render(target, l.Metadata.Name)
			if err != nil {
				t.Fatalf("%s/%s: %v", name, target, err)
			}
			golden(t, name+"."+target+".tf", r.Terraform)
			if target != TargetProxmox {
				continue
			}
			golden(t, name+".ks", r.Kickstart)
			golden(t, name+".autoinstall.yaml", r.Autoinstall)
			if r.PreseedError != "" {
				t.Fatalf("%s: preseed: %s", name, r.PreseedError)
			}
			golden(t, name+".preseed", r.Preseed)
			if r.PreseedDisksScript != "" {
				golden(t, name+".preseed-disks.sh", r.PreseedDisksScript)
			}
		}
	}
}

// The autoinstall section is YAML a subiquity reads: it must parse, and
// every device a format, mount or volume group names must be declared
// before it.
func TestAutoinstallIsOrderedYAML(t *testing.T) {
	for _, name := range []string{"simple", "lvm-cis", "data-disk"} {
		l := load(t, name)
		devs, _ := l.Spec.Devices("vda")
		out, err := l.Spec.Autoinstall(devs)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Storage struct {
				Config []map[string]any `yaml:"config"`
			} `yaml:"storage"`
		}
		if err := yaml.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		seen := map[string]bool{}
		for _, it := range doc.Storage.Config {
			for _, ref := range []string{"device", "volume", "volgroup"} {
				if r, ok := it[ref].(string); ok && !seen[r] {
					t.Errorf("%s: %s names %s before it is declared", name, it["id"], r)
				}
			}
			if ds, ok := it["devices"].([]any); ok {
				for _, d := range ds {
					if !seen[d.(string)] {
						t.Errorf("%s: %s names %s before it is declared", name, it["id"], d)
					}
				}
			}
			seen[it["id"].(string)] = true
		}
	}
}

func TestSizes(t *testing.T) {
	for in, want := range map[string]size{
		"512MiB": {MiB: 512}, "512M": {MiB: 512}, "1GiB": {MiB: 1024}, "1.5G": {MiB: 1536},
		"2tib": {MiB: 2 << 20}, "grow": {Grow: true}, "GROW": {Grow: true}, "20 GB": {MiB: 20480},
	} {
		got, err := parseSize(in)
		if err != nil || got != want {
			t.Errorf("parseSize(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "10", "1.0001M", "0M", "ten", "-1G", "10K"} {
		if _, err := parseSize(in); err == nil {
			t.Errorf("parseSize(%q) took it", in)
		}
	}
}

func TestDevices(t *testing.T) {
	s := Spec{Disks: []Disk{{Name: "a"}, {Name: "b"}, {Name: "c", Device: "sdx"}, {Name: "d"}}}
	got, err := s.Devices("vda")
	if err != nil || strings.Join(got, ",") != "vda,vdb,sdx,sdy" {
		t.Errorf("Devices = %v, %v", got, err)
	}
	got, _ = Spec{Disks: []Disk{{Name: "a"}, {Name: "b"}}}.Devices("nvme0n1")
	if strings.Join(got, ",") != "nvme0n1,nvme1n1" {
		t.Errorf("nvme Devices = %v", got)
	}
	if partDevice("nvme0n1", 2) != "nvme0n1p2" || partDevice("sdb", 1) != "sdb1" {
		t.Error("partDevice")
	}
	if _, err := (Spec{Disks: []Disk{{Name: "a"}, {Name: "b", Device: "vda"}}}).Devices("vda"); err == nil {
		t.Error("a device used twice was taken")
	}
}

func TestMinDiskGB(t *testing.T) {
	l := load(t, "simple")
	// 2 MiB alignment + 601 MiB firmware + 1 GiB /boot + 2 GiB swap + 1 GiB growing / = 4699 MiB.
	if got := l.Spec.MinDiskGB(); len(got) != 1 || got[0] != 5 {
		t.Errorf("MinDiskGB = %v, want [5]", got)
	}
	l = load(t, "lvm-cis")
	if got := l.Spec.MinDiskGB(); got[0] != 40 {
		t.Errorf("MinDiskGB = %v, want the declared 40", got)
	}
}

func TestRefused(t *testing.T) {
	base := func() Spec {
		return Spec{
			Disks: []Disk{{Name: "os", Partitions: []Partition{
				{Size: "1GiB", FS: "xfs", Mount: "/boot"},
				{Size: "grow", PV: "vg"},
			}}},
			VolumeGroups: []VolumeGroup{{Name: "vg", Volumes: []Volume{
				{Name: "root", Size: "10GiB", FS: "xfs", Mount: "/"},
				{Name: "var", Size: "grow", FS: "xfs", Mount: "/var"},
			}}},
		}
	}
	if err := base().Validate(); err != nil {
		t.Fatalf("base: %v", err)
	}
	for name, c := range map[string]struct {
		edit func(*Spec)
		want string
	}{
		"firmware":      {func(s *Spec) { s.Firmware = "coreboot" }, "is not auto, bios or uefi"},
		"no disks":      {func(s *Spec) { s.Disks = nil }, "no disks"},
		"no root":       {func(s *Spec) { s.VolumeGroups[0].Volumes[0].Mount = "/srv" }, "nothing is mounted at /"},
		"grow not last": {func(s *Spec) { s.VolumeGroups[0].Volumes[0].Size = "grow" }, "only the last volume"},
		"grow part":     {func(s *Spec) { s.Disks[0].Partitions[0].Size = "grow" }, "only the last partition"},
		"two roots":     {func(s *Spec) { s.Disks[0].Partitions[0].Mount = "/" }, "mount / is already"},
		"boot on lvm":   {func(s *Spec) { s.VolumeGroups[0].Volumes[1].Mount = "/boot" }, "/boot cannot be a logical volume"},
		"no boot":       {func(s *Spec) { s.Disks[0].Partitions[0].Mount = "/srv" }, "/boot must be a partition"},
		"efi":           {func(s *Spec) { s.Disks[0].Partitions[0].Mount = "/boot/efi" }, "added for the firmware"},
		"btrfs":         {func(s *Spec) { s.Disks[0].Partitions[0].FS = "btrfs" }, "is not xfs, ext4 or swap"},
		"swap mount":    {func(s *Spec) { s.VolumeGroups[0].Volumes[1].FS = "swap" }, "swap has no mount point"},
		"pv with fs":    {func(s *Spec) { s.Disks[0].Partitions[1].FS = "xfs" }, "has no fs or mount"},
		"unknown vg":    {func(s *Spec) { s.Disks[0].Partitions[1].PV = "nope" }, "names no volume group"},
		"empty vg": {func(s *Spec) {
			s.VolumeGroups = append(s.VolumeGroups, VolumeGroup{Name: "x", Volumes: []Volume{{Name: "a", Size: "1G", FS: "xfs", Mount: "/a"}}})
		}, "no partition is a physical volume"},
		"small disk":    {func(s *Spec) { s.Disks[0].SizeGB = 5 }, "below the"},
		"dirty mount":   {func(s *Spec) { s.VolumeGroups[0].Volumes[1].Mount = "/var/../etc" }, "not a clean absolute path"},
		"proc":          {func(s *Spec) { s.VolumeGroups[0].Volumes[1].Mount = "/proc" }, "virtual file system"},
		"bad disk name": {func(s *Spec) { s.Disks[0].Name = "OS disk" }, "is not a disk name"},
		"bad vg name":   {func(s *Spec) { s.VolumeGroups[0].Name = "vg-root"; s.Disks[0].Partitions[1].PV = "vg-root" }, "is not an LVM name"},
		"vg overfilled": {func(s *Spec) { s.Disks[0].Partitions[1].Size = "5GiB" }, "its physical volumes hold"},
		"boot elsewhere": {func(s *Spec) {
			s.Disks = append(s.Disks, Disk{Name: "b", Partitions: []Partition{{Size: "1G", FS: "xfs", Mount: "/boot"}}})
			s.Disks[0].Partitions[0].Mount = "/srv"
		}, "must be on the first disk"},
	} {
		s := base()
		c.edit(&s)
		err := s.Validate()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error with %q", name, err, c.want)
		}
	}
}

func TestPreseedRefusesWhatDebianCannotDo(t *testing.T) {
	span := Spec{
		Disks: []Disk{
			{Name: "os", Partitions: []Partition{{Size: "1G", FS: "xfs", Mount: "/boot"}, {Size: "grow", PV: "vg"}}},
			{Name: "more", Partitions: []Partition{{Size: "grow", PV: "vg"}}},
		},
		VolumeGroups: []VolumeGroup{{Name: "vg", Volumes: []Volume{{Name: "root", Size: "grow", FS: "xfs", Mount: "/"}}}},
	}
	devs, _ := span.Devices("sda")
	if _, err := span.Preseed(devs); err == nil || !strings.Contains(err.Error(), "spans the first disk") {
		t.Errorf("spanning volume group: %v", err)
	}
	// The other installers do it.
	if _, err := span.Kickstart(devs); err != nil {
		t.Error(err)
	}
	if _, err := span.Autoinstall(devs); err != nil {
		t.Error(err)
	}
	r, err := span.Render(TargetProxmox, "span")
	if err != nil || r.PreseedError == "" || r.Kickstart == "" {
		t.Errorf("Render keeps the others when Debian cannot: %v %q", err, r.PreseedError)
	}

	varElsewhere := Spec{Disks: []Disk{
		{Name: "os", Partitions: []Partition{{Size: "grow", FS: "xfs", Mount: "/"}}},
		{Name: "var", Partitions: []Partition{{Size: "grow", FS: "xfs", Mount: "/var"}}},
	}}
	devs, _ = varElsewhere.Devices("sda")
	if _, err := varElsewhere.Preseed(devs); err == nil || !strings.Contains(err.Error(), "/var is on disk var") {
		t.Errorf("/var on a second disk: %v", err)
	}
}

func TestParseSpecTakesBoth(t *testing.T) {
	file, _ := os.ReadFile("testdata/simple.yaml")
	if _, err := ParseSpec(file); err != nil {
		t.Fatal(err)
	}
	bare := "disks:\n  - name: os\n    partitions:\n      - {size: grow, fs: xfs, mount: /}\n"
	s, err := ParseSpec([]byte(bare))
	if err != nil || len(s.Disks) != 1 {
		t.Fatalf("bare spec: %v", err)
	}
	if _, err := ParseSpec([]byte(bare + "colour: blue\n")); err == nil {
		t.Error("an unknown field was taken")
	}
}

func TestTerraformTargets(t *testing.T) {
	l := load(t, "data-disk")
	if _, err := l.Spec.Terraform("hyperv", "x"); err == nil {
		t.Error("an unknown target was taken")
	}
	out, _ := l.Spec.Terraform(TargetVSphere, "x")
	if !strings.Contains(out, `firmware  = "efi"`) || !strings.Contains(out, "size             = 100") {
		t.Errorf("vsphere:\n%s", out)
	}
}
