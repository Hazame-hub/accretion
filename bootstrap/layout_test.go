package bootstrap

import (
	"strings"
	"testing"

	"github.com/hazame-hub/accretion/disklayout"
)

func twoDisks(t *testing.T) *disklayout.Spec {
	t.Helper()
	s, err := disklayout.ParseSpec([]byte(`
disks:
  - name: os
    partitions:
      - {size: 1GiB, fs: xfs, mount: /boot}
      - {size: grow, fs: xfs, mount: /}
  - name: data
    partitions:
      - {size: grow, fs: xfs, mount: /data}
`))
	if err != nil {
		t.Fatal(err)
	}
	return &s
}

func TestInstallersUseTheLayout(t *testing.T) {
	o := InstallerKickstart{Disk: "vda", Finish: "reboot", Layout: twoDisks(t)}
	ks, err := RenderInstallerKickstart(o, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ks, "autopart") || !strings.Contains(ks, "part /data --fstype=xfs --size=1 --grow --ondisk=vdb") {
		t.Errorf("kickstart:\n%s", ks)
	}
	ps, err := RenderPreseed(o, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ps, "choose_recipe select atomic") || !strings.Contains(ps, "grub-installer/bootdev string /dev/vda") ||
		!strings.Contains(ps, "pkgsel/include string openssh-server fdisk xfsprogs") {
		t.Errorf("preseed:\n%s", ps)
	}
	post, err := PreseedPostScript(o, &Profile{Users: []User{{Name: "ops"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(post, "sfdisk --wipe always --label gpt /dev/vdb") || !strings.Contains(post, "useradd") {
		t.Errorf("preseed post script:\n%s", post)
	}
	ai, err := RenderAutoinstall(o, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ai, "name: direct") || !strings.Contains(ai, "path: /dev/vdb") {
		t.Errorf("autoinstall:\n%s", ai)
	}
	// No layout, no change: the post script is the profile's alone.
	o.Layout = nil
	if post, _ := PreseedPostScript(o, nil); post != "" {
		t.Errorf("post script with no layout and no profile: %q", post)
	}
}
