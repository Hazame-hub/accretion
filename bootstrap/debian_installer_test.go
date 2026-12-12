package bootstrap

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func debOpts() InstallerKickstart {
	return InstallerKickstart{Disk: "vda", Finish: "poweroff", GuestAgent: true, Header: "test"}
}

func TestPreseedIsUnattended(t *testing.T) {
	p := &Profile{Packages: []string{"nginx", "nginx"}, Timezone: "Europe/Rome"}
	got, err := RenderPreseed(debOpts(), p, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"d-i partman-auto/disk string /dev/vda\n",
		"d-i pkgsel/include string openssh-server qemu-guest-agent nginx\n",
		"d-i time/zone string Europe/Rome\n",
		// With root-login false the installer forces make-user to true and
		// asks for a name; with the hash "!" it asks for a root password.
		"d-i passwd/root-login boolean true\n",
		"d-i passwd/root-password-crypted password *\n",
		"d-i passwd/make-user boolean false\n",
		"d-i debian-installer/exit/poweroff boolean true\n",
		"d-i mirror/http/directory string /debian\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("preseed lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "late_command") {
		t.Error("a late_command with no post-install script")
	}
	for i, l := range strings.Split(strings.TrimSpace(got), "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		// owner question type [value]: every line names a type.
		if f := strings.Fields(l); len(f) < 3 {
			t.Errorf("line %d has no type: %q", i, l)
		}
	}
}

func TestAutoinstallIsYAML(t *testing.T) {
	o := debOpts()
	o.Hostname = "web-01"
	got, err := RenderAutoinstall(o, &Profile{Packages: []string{"nginx"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "#cloud-config\n") {
		t.Error("no #cloud-config line")
	}
	var doc struct {
		Autoinstall struct {
			Version  int      `yaml:"version"`
			Packages []string `yaml:"packages"`
			Storage  struct {
				Layout struct {
					Match struct{ Path string } `yaml:"match"`
				} `yaml:"layout"`
			} `yaml:"storage"`
			LateCommands []string       `yaml:"late-commands"`
			Shutdown     string         `yaml:"shutdown"`
			UserData     map[string]any `yaml:"user-data"`
		} `yaml:"autoinstall"`
	}
	if err := yaml.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatalf("%v:\n%s", err, got)
	}
	a := doc.Autoinstall
	if a.Version != 1 || a.Storage.Layout.Match.Path != "/dev/vda" || a.Shutdown != "poweroff" || len(a.LateCommands) != 3 || a.UserData["hostname"] != "web-01" {
		t.Errorf("autoinstall: %+v\n%s", a, got)
	}
	if strings.Join(a.Packages, ",") != "qemu-guest-agent,nginx" {
		t.Errorf("packages %v", a.Packages)
	}
}

func TestDebianInstallerRefuses(t *testing.T) {
	cases := map[string]struct {
		o InstallerKickstart
		p Profile
	}{
		"group":    {debOpts(), Profile{Packages: []string{"@core"}}},
		"run":      {debOpts(), Profile{Run: []string{"true"}}},
		"disk":     {InstallerKickstart{Disk: "/dev/vda", Finish: "reboot"}, Profile{}},
		"finish":   {InstallerKickstart{Disk: "vda", Finish: "halt"}, Profile{}},
		"hostname": {InstallerKickstart{Disk: "vda", Finish: "reboot", Hostname: "a_b"}, Profile{}},
	}
	for name, c := range cases {
		p := c.p
		if _, err := RenderPreseed(c.o, &p, false); err == nil {
			t.Errorf("preseed %s: accepted", name)
		}
		if _, err := RenderAutoinstall(c.o, &p, false); err == nil {
			t.Errorf("autoinstall %s: accepted", name)
		}
	}
}

// The post-install script runs under sh and makes the users and files it
// says, in a root it is pointed at through stub commands.
func TestInstallerPostScriptRuns(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	empty, err := InstallerPostScript(&Profile{Packages: []string{"nginx"}})
	if err != nil || empty != "" {
		t.Fatalf("a profile with no users or files has a script: %q %v", empty, err)
	}
	p := &Profile{
		Users: []User{{Name: "ops", Sudo: true, SSHKeys: []string{"ssh-ed25519 AAAA ops@lab"}, PasswordHash: "$6$salt$hash"}},
		Files: []File{{Path: "/etc/motd", Content: "hi\n", Permissions: "0600"}},
	}
	s, err := InstallerPostScript(p)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := t.TempDir()
	home := filepath.Join(root, "home/ops")
	for name, body := range map[string]string{
		"id":      `exit 1`,
		"useradd": `echo "useradd $*" >> "$LOG"`,
		"usermod": `echo "usermod $*" >> "$LOG"`,
		"passwd":  `echo "passwd $*" >> "$LOG"`,
		"getent":  `echo "ops:x:1000:1000::` + home + `:/bin/bash"`,
		"chown":   `true`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Point the absolute paths it writes at the test root.
	s = strings.ReplaceAll(s, "/etc/", root+"/etc/")
	logf := filepath.Join(root, "log")
	cmd := exec.Command("sh", "-c", s)
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "LOG=" + logf}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v:\n%s\n%s", err, out, s)
	}
	log, _ := os.ReadFile(logf)
	if !strings.Contains(string(log), "useradd -m") || !strings.Contains(string(log), "usermod -p $6$salt$hash ops") {
		t.Errorf("calls: %s", log)
	}
	keys, _ := os.ReadFile(filepath.Join(home, ".ssh/authorized_keys"))
	if string(keys) != "ssh-ed25519 AAAA ops@lab\n" {
		t.Errorf("authorized_keys %q", keys)
	}
	sudo, _ := os.ReadFile(filepath.Join(root, "etc/sudoers.d/90-accrete-ops"))
	motd, _ := os.ReadFile(filepath.Join(root, "etc/motd"))
	if !strings.Contains(string(sudo), "ops ALL=(ALL) NOPASSWD: ALL") || string(motd) != "hi\n" {
		t.Errorf("sudoers %q motd %q", sudo, motd)
	}
	if fi, _ := os.Stat(filepath.Join(root, "etc/motd")); fi == nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("motd mode %v", fi)
	}
}
