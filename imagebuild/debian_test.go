package imagebuild

import (
	"github.com/hazame-hub/accretion/disklayout"

	"os"
	"path/filepath"
	"strings"
	"testing"
)

const debianInstall = `apiVersion: accretion/v1alpha1
kind: ImageBuild
metadata:
  name: debian-13-web
spec:
  format: iso
  source:
    path: /srv/iso/debian-13.2.0-amd64-netinst.iso
    sha256: 0000000000000000000000000000000000000000000000000000000000000000
  iso:
    family: debian
    kernel_args: [console=ttyS0]
    install:
      disk: vda
      guest_agent: true
      timezone: Europe/Rome
      packages: [nginx]
      users:
        - name: ops
          sudo: true
          ssh_keys: ["ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExample ops@lab"]
      files:
        - path: /etc/motd
          content: "Built by accrete\n"
`

// debianMenus is what a Debian netinst carries: GRUB for UEFI, isolinux
// for BIOS, the installer's kernel under /install.amd.
var debianMenus = map[string]string{
	"/boot/grub/grub.cfg":    "set timeout=30\nmenuentry 'Install' {\n    linux    /install.amd/vmlinuz vga=788 --- quiet\n    initrd   /install.amd/initrd.gz\n}\nmenuentry 'Graphical install' {\n    linux    /install.amd/gtk/vmlinuz vga=788 --- quiet\n}\n",
	"/isolinux/isolinux.cfg": "include menu.cfg\nprompt 1\ntimeout 0\n",
	"/isolinux/txt.cfg":      "label install\n\tmenu label ^Install\n\tkernel /install.amd/vmlinuz\n\tappend vga=788 initrd=/install.amd/initrd.gz --- quiet\n",
	// As on debian-13.8.0-amd64-netinst.iso: the menu's own timeout starts
	// the speech installer, with none of the append line's arguments.
	"/isolinux/spkgtk.cfg": "label installspk\n\tmenu label Install with ^speech synthesis\n\tkernel /install.amd/vmlinuz\n\tappend vga=788 initrd=/install.amd/gtk/initrd.gz speakup.synth=soft --- quiet \n# timeout to speech-enabled install\ntimeout 300\nontimeout /install.amd/vmlinuz vga=788 initrd=/install.amd/gtk/initrd.gz speakup.synth=soft --- quiet \nmenu autoboot Press a key, otherwise speech synthesis will be started in # second{,s}...\n",
}

var ubuntuMenus = map[string]string{
	"/boot/grub/grub.cfg":     "set timeout=30\nmenuentry \"Try or Install Ubuntu Server\" {\n\tset gfxpayload=keep\n\tlinux\t/casper/vmlinuz  ---\n\tinitrd\t/casper/initrd\n}\nmenuentry \"Ubuntu Server with the HWE kernel\" {\n\tlinux\t/casper/hwe-vmlinuz  ---\n}\n",
	"/boot/grub/loopback.cfg": "menuentry \"Try or Install Ubuntu Server\" {\n\tlinux\t/casper/vmlinuz iso-scan/filename=${iso_path} ---\n}\n",
}

// remasterStub is an xorriso that extracts from a directory standing in for
// the ISO and, when writing, keeps every file mapped into it under
// $LOG.iso/, so a test reads the ISO it would have made.
func remasterStub(t *testing.T, bin string, menus map[string]string) {
	t.Helper()
	fix := t.TempDir()
	for p, c := range menus {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(fix, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fix, p), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	body := `#!/usr/bin/env bash
set -eu
echo "xorriso $*" >> "$LOG"
out=""
while [ $# -gt 0 ]; do
  case "$1" in
    -extract) [ -e "` + fix + `$2" ] || exit 1; mkdir -p "$(dirname "$3")"; cp -r "` + fix + `$2" "$3"; shift 2 ;;
    -outdev) out="$2"; shift ;;
    -map) mkdir -p "$(dirname "$LOG.iso$3")"; cp "$2" "$LOG.iso$3"; shift 2 ;;
  esac
  shift
done
[ -z "$out" ] || echo "remastered" > "$out"
`
	if err := os.WriteFile(filepath.Join(bin, "xorriso"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func buildFamily(t *testing.T, recipe, family string, menus map[string]string) (Result, string, string) {
	t.Helper()
	needBash(t)
	src := filepath.Join(t.TempDir(), "netinst.iso")
	data := []byte("pretend this is an installer")
	if err := os.WriteFile(src, data, 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := Parse([]byte(recipe))
	if err != nil {
		t.Fatal(err)
	}
	r.Spec.ISO.Family = family
	r.Spec.Source.Path = src
	r.Spec.Source.SHA256 = sum(data)
	s, err := Script(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s, "mkksiso") {
		t.Errorf("a %s build needs mkksiso", family)
	}
	bin, logf := stubs(t)
	remasterStub(t, bin, menus)
	out, code := run(t, s, bin, logf)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	res, err := ParseResult(out, r.Digest())
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return res, logf + ".iso", out
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDebianISOBuildRuns(t *testing.T) {
	res, iso, _ := buildFamily(t, debianInstall, FamilyDebian, debianMenus)
	if res.Format != "iso" || !strings.HasPrefix(res.Tool, "xorriso") {
		t.Errorf("result: %+v", res)
	}
	preseed := read(t, iso+"/preseed.cfg")
	for _, want := range []string{"d-i partman-auto/disk string /dev/vda", "nginx", "qemu-guest-agent", "Europe/Rome", "/cdrom/accrete-post.sh"} {
		if !strings.Contains(preseed, want) {
			t.Errorf("the preseed lacks %q:\n%s", want, preseed)
		}
	}
	post := read(t, iso+"/accrete-post.sh")
	if !strings.Contains(post, "useradd") || !strings.Contains(post, "/etc/sudoers.d/90-accrete-ops") {
		t.Errorf("the post-install script does not make the user:\n%s", post)
	}
	grub := read(t, iso+"/boot/grub/grub.cfg")
	args := "auto=true priority=critical preseed/file=/cdrom/preseed.cfg console=ttyS0 --- quiet"
	if strings.Count(grub, args) != 2 || !strings.Contains(grub, "set timeout=3\n") || strings.Contains(grub, "timeout=30") {
		t.Errorf("GRUB does not install unattended:\n%s", grub)
	}
	txt := read(t, iso+"/isolinux/txt.cfg")
	if !strings.Contains(txt, "initrd=/install.amd/initrd.gz "+args) || strings.Contains(txt, "vmlinuz auto=") {
		t.Errorf("isolinux does not install unattended (or the kernel line was changed):\n%s", txt)
	}
	if isl := read(t, iso+"/isolinux/isolinux.cfg"); !strings.Contains(isl, "prompt 0") || !strings.Contains(isl, "timeout 30") {
		t.Errorf("isolinux still waits:\n%s", isl)
	}
	// The last timeout read wins, so one left in an included file would start
	// the speech installer, which stops at "Press enter to continue".
	spk := read(t, iso+"/isolinux/spkgtk.cfg")
	for _, gone := range []string{"\ntimeout ", "ontimeout", "menu autoboot"} {
		if strings.Contains(spk, gone) {
			t.Errorf("isolinux still starts the speech installer on its own (%q):\n%s", strings.TrimSpace(gone), spk)
		}
	}
	if !strings.Contains(spk, "label installspk") || !strings.Contains(spk, "speakup.synth=soft "+args) {
		t.Errorf("the speech entry is gone or not unattended:\n%s", spk)
	}
	if got := read(t, strings.TrimSuffix(res.Artifact, ".iso")+".preseed.cfg"); got != preseed {
		t.Error("the preseed beside the ISO is not the one on it")
	}
}

func TestUbuntuISOBuildRuns(t *testing.T) {
	recipe := strings.Replace(debianInstall, "debian-13-web", "ubuntu-24-web", 1)
	res, iso, _ := buildFamily(t, recipe, FamilyUbuntu, ubuntuMenus)
	ud := read(t, iso+"/nocloud/user-data")
	for _, want := range []string{"#cloud-config", "autoinstall:", "path: /dev/vda", "nginx", "/cdrom/nocloud/accrete-post.sh", "shutdown: reboot"} {
		if !strings.Contains(ud, want) {
			t.Errorf("the autoinstall lacks %q:\n%s", want, ud)
		}
	}
	if read(t, iso+"/nocloud/meta-data") != "" {
		t.Error("meta-data should be empty")
	}
	read(t, iso+"/nocloud/accrete-post.sh")
	grub := read(t, iso+"/boot/grub/grub.cfg")
	if strings.Count(grub, `autoinstall ds=nocloud\;s=/cdrom/nocloud/ console=ttyS0 ---`) != 2 {
		t.Errorf("GRUB does not autoinstall:\n%s", grub)
	}
	if lb := read(t, iso+"/boot/grub/loopback.cfg"); !strings.Contains(lb, `autoinstall ds=nocloud\;s=`) {
		t.Errorf("loopback.cfg does not autoinstall:\n%s", lb)
	}
	if got := read(t, strings.TrimSuffix(res.Artifact, ".iso")+".user-data"); got != ud {
		t.Error("the user-data beside the ISO is not the one on it")
	}
}

// A Red Hat DVD handed to a debian recipe is refused, not remastered into an
// ISO that boots to the installer's questions.
func TestWrongFamilyISOIsRefused(t *testing.T) {
	needBash(t)
	src := filepath.Join(t.TempDir(), "rhel.iso")
	data := []byte("pretend")
	_ = os.WriteFile(src, data, 0o644)
	r, _ := Parse([]byte(debianInstall))
	r.Spec.Source.Path = src
	r.Spec.Source.SHA256 = sum(data)
	s, _ := Script(r)
	bin, logf := stubs(t)
	remasterStub(t, bin, map[string]string{"/isolinux/isolinux.cfg": "label linux\n  kernel vmlinuz\n  append initrd=initrd.img inst.stage2=hd:LABEL=RHEL quiet\n"})
	out, code := run(t, s, bin, logf)
	if code == 0 || !strings.Contains(out, "does not look like a debian installer ISO") || strings.Contains(out, ResultPrefix) {
		t.Errorf("a non-Debian ISO was remastered (exit %d):\n%s", code, out)
	}
}

func TestFamilyValidation(t *testing.T) {
	base := func() Recipe {
		r, err := Parse([]byte(debianInstall))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	cases := map[string]func(*Recipe){
		"unknown family":      func(r *Recipe) { r.Spec.ISO.Family = "arch" },
		"kickstart on debian": func(r *Recipe) { r.Spec.ISO.Kickstart = "text\n"; r.Spec.ISO.Install = nil },
		"group on debian":     func(r *Recipe) { r.Spec.ISO.Install.Packages = []string{"@core"} },
		"preseed arg":         func(r *Recipe) { r.Spec.ISO.KernelArgs = []string{"preseed/file=/x"} },
		"triple dash":         func(r *Recipe) { r.Spec.ISO.KernelArgs = []string{"---"} },
		"ds on ubuntu":        func(r *Recipe) { r.Spec.ISO.Family = FamilyUbuntu; r.Spec.ISO.KernelArgs = []string{"ds=nocloud"} },
		"ks on redhat":        func(r *Recipe) { r.Spec.ISO.Family = FamilyRedHat; r.Spec.ISO.KernelArgs = []string{"inst.ks=hd:x"} },
	}
	for name, mutate := range cases {
		r := base()
		mutate(&r)
		if err := r.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := base().Validate(); err != nil {
		t.Errorf("the debian recipe is refused: %v", err)
	}
}

func TestAnISORecipeTakesADiskLayout(t *testing.T) {
	r, err := Parse([]byte(debianInstall))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := disklayout.ParseSpec([]byte("disks:\n  - name: os\n    partitions:\n      - {size: 1GiB, fs: ext4, mount: /boot}\n      - {size: grow, fs: ext4, mount: /}\n  - name: data\n    partitions:\n      - {size: grow, fs: xfs, mount: /data}\n"))
	if err != nil {
		t.Fatal(err)
	}
	r.Spec.ISO.Install.Partitioning = &spec
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	answer, post, err := InstallFiles(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(answer, "choose_recipe select accrete") || !strings.Contains(post, "/data") {
		t.Errorf("answer:\n%s\npost:\n%s", answer, post)
	}
	spec.Disks[1].Partitions[0].Mount = "/var"
	if err := r.Validate(); err == nil || !strings.Contains(err.Error(), "partitioning") {
		t.Errorf("/var on a second disk on Debian: %v", err)
	}
	r.Spec.ISO.Family = FamilyUbuntu
	if err := r.Validate(); err != nil {
		t.Errorf("ubuntu takes it: %v", err)
	}
}
