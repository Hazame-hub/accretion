package proxmox

import (
	"strings"
	"testing"
)

func TestAnInstallTakesADiskLayout(t *testing.T) {
	layout := "disks:\n  - name: os\n    partitions:\n      - {size: 1GiB, fs: xfs, mount: /boot}\n      - {size: grow, fs: xfs, mount: /}\n"
	r, err := Recipe(InstallBlueprint, installInputs("partitioning", layout))
	if err != nil {
		t.Fatal(err)
	}
	if r.Install.Layout == nil || len(r.Install.Layout.Disks) != 1 {
		t.Fatalf("layout = %+v", r.Install.Layout)
	}
	// As a manifest object too.
	obj := map[string]any{"disks": []any{map[string]any{"name": "os", "partitions": []any{
		map[string]any{"size": "grow", "fs": "ext4", "mount": "/"}}}}}
	if _, err := Recipe(InstallBlueprint, installInputs("partitioning", obj)); err != nil {
		t.Fatal(err)
	}
	if r, err := Recipe(InstallBlueprint, installInputs("partitioning", "")); err != nil || r.Install.Layout != nil {
		t.Errorf("blank partitioning: %v %+v", err, r.Install)
	}
	for name, c := range map[string]struct{ layout, want string }{
		"two disks": {layout + "  - name: data\n    partitions:\n      - {size: grow, fs: xfs, mount: /data}\n", "this blueprint makes one"},
		"uefi":      {"firmware: uefi\n" + layout, "SeaBIOS"},
		"too big":   {"disks:\n  - name: os\n    size_gb: 64\n    partitions:\n      - {size: grow, fs: xfs, mount: /}\n", "needs a 64 GiB disk"},
		"invalid":   {"disks: []\n", "no disks"},
	} {
		if _, err := Recipe(InstallBlueprint, installInputs("partitioning", c.layout)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}
