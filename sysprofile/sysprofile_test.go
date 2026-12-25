package sysprofile

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIC0ffee ops@example"

const full = `apiVersion: accretion/v1alpha1
kind: SystemProfile
metadata:
  name: base-hardened
spec:
  locale: fr_FR.UTF-8
  keyboard: ch-fr
  timezone: Europe/Paris
  packages:
    all: [vim, curl]
    redhat: ["@development"]
    debian: [chrony]
  groups:
    - name: ops
      gid: 2000
  users:
    - name: alice
      sudo: true
      groups: [ops]
      ssh_keys: ["` + key + `"]
  ssh:
    port: 2222
    allow_groups: [ops]
    banner: Authorized use only
  services:
    enable: {redhat: [chronyd], debian: [chrony]}
    disable: {debian: [exim4]}
  sysctl:
    net.ipv4.ip_forward: "1"
  hardening:
    kernel: true
    no_core_dumps: true
    automatic_security_updates: true
    audit: true
    unused_filesystems: true
    mandatory_access_control: true
`

func mustParse(t *testing.T, s string) *Document {
	t.Helper()
	d, err := Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func render(t *testing.T, d *Document, target string, o Options) Output {
	t.Helper()
	out, err := d.Render(target, o)
	if err != nil {
		t.Fatalf("%s: %v", target, err)
	}
	return out
}

func contains(t *testing.T, what, doc string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(doc, w) {
			t.Errorf("%s lacks %q:\n%s", what, w, doc)
		}
	}
}

func TestEveryTargetRendersTheProfile(t *testing.T) {
	d := mustParse(t, full)

	ks := render(t, d, TargetKickstart, Options{})
	contains(t, "kickstart", ks.Files[0].Content,
		"lang fr_FR.UTF-8\n", "keyboard --xlayouts='ch (fr)'\n", "timezone Europe/Paris --utc",
		"\n@development\n", "\npolicycoreutils-python-utils\n", "\naudit\n", "\ndnf-automatic\n",
		"user --name=alice", "getent group ops >/dev/null || groupadd -g 2000 ops", "usermod -aG ops alice",
		"semanage port -a -t ssh_port_t -p tcp 2222", "firewall-offline-cmd --add-port=2222/tcp",
		"systemctl enable 'auditd'\n", "dnf-automatic.timer")
	if !strings.HasSuffix(ks.Files[0].Content, "%end\n\nreboot\n") {
		t.Errorf("the finish must stay last:\n%s", ks.Files[0].Content)
	}
	if strings.Contains(ks.Files[0].Content, "--now") {
		t.Error("an install cannot start units")
	}

	ps := render(t, d, TargetPreseed, Options{})
	contains(t, "preseed", ps.Files[0].Content,
		"d-i debian-installer/locale string fr_FR.UTF-8\n", "xkb-keymap select ch(fr)\n",
		"pkgsel/include string openssh-server sudo vim curl chrony auditd unattended-upgrades apparmor\n", "preseed/late_command")
	if len(ps.Files) != 2 || ps.Files[1].Name != "accrete-post.sh" {
		t.Fatalf("preseed files: %+v", ps.Files)
	}
	contains(t, "preseed post script", ps.Files[1].Content, "useradd -m", "usermod -aG ops alice",
		"systemctl enable 'chrony' ||", "systemctl disable 'exim4'", "systemctl enable 'apparmor'\n")
	if strings.Count(ps.Files[1].Content, "set -eu") != 1 || !strings.HasPrefix(ps.Files[1].Content, "#!/bin/sh\n") {
		t.Errorf("one script, one header:\n%s", ps.Files[1].Content)
	}

	ai := render(t, d, TargetAutoinstall, Options{})
	contains(t, "autoinstall", ai.Files[0].Content, "  locale: fr_FR.UTF-8\n", "    layout: ch\n    variant: fr\n", "late-commands:")
	var auto map[string]any
	if err := yaml.Unmarshal([]byte(ai.Files[0].Content), &auto); err != nil {
		t.Fatalf("autoinstall is not YAML: %v", err)
	}
	if ai.Files[1].Name != "meta-data" || ai.Files[2].Name != "accrete-post.sh" {
		t.Errorf("autoinstall files: %+v", ai.Files)
	}

	for _, fam := range Families {
		ci := render(t, d, TargetCloudInit, Options{Family: fam})
		var doc map[string]any
		if err := yaml.Unmarshal([]byte(ci.Files[0].Content), &doc); err != nil {
			t.Fatalf("%s cloud-init is not YAML: %v", fam, err)
		}
		if _, ok := doc["hostname"]; ok {
			t.Errorf("%s: no hostname given, none written", fam)
		}
		if doc["locale"] != "fr_FR.UTF-8" || doc["timezone"] != "Europe/Paris" {
			t.Errorf("%s: locale and timezone: %v", fam, doc)
		}
		contains(t, fam+" cloud-init", ci.Files[0].Content, "systemctl enable --now", "sysctl --system", "systemctl restart sshd", "/etc/ssh/sshd_config.d/10-sybil.conf")
	}

	tf := render(t, d, TargetTerraform, Options{Family: FamilyRedHat})
	if tf.Files[0].Name != "base_hardened.tf" {
		t.Errorf("terraform file name %q", tf.Files[0].Name)
	}
	contains(t, "terraform", tf.Files[0].Content, `data "cloudinit_config" "base_hardened"`, "<<SYBIL_CLOUD_CONFIG\n#cloud-config\n", "\nSYBIL_CLOUD_CONFIG\n  }\n", "guestinfo.userdata")
}

func TestSSHDropInIsSafeByDefault(t *testing.T) {
	d := mustParse(t, `apiVersion: accretion/v1alpha1
kind: SystemProfile
metadata: {name: ssh-only}
spec:
  ssh: {}
`)
	out := render(t, d, TargetCloudInit, Options{Family: FamilyUbuntu})
	var drop string
	for _, f := range out.Written {
		if f.Path == sshDropIn {
			drop = f.Content
		}
	}
	contains(t, "drop-in", drop, "PermitRootLogin no\n", "PasswordAuthentication no\n", "KbdInteractiveAuthentication no\n")
	if strings.Contains(drop, "Port ") {
		t.Error("port 22 is not written")
	}
	if len(out.Notes) == 0 || !strings.Contains(out.Notes[0], "nobody can sign in") {
		t.Errorf("no key and no password must be pointed out: %v", out.Notes)
	}
}

func TestAnEmptyProfileRendersTheDistributionDefaults(t *testing.T) {
	d := mustParse(t, "apiVersion: accretion/v1alpha1\nkind: SystemProfile\nmetadata: {name: empty}\nspec: {}\n")
	for _, target := range Targets {
		out := render(t, d, target, Options{Family: FamilyDebian})
		if out.Script != "" || len(out.Written) != 0 {
			t.Errorf("%s: an empty profile writes nothing: %+v", target, out)
		}
	}
	ks := render(t, d, TargetKickstart, Options{})
	contains(t, "kickstart", ks.Files[0].Content, "lang en_US.UTF-8\n", "keyboard us\n")
}

func TestRefused(t *testing.T) {
	head := "apiVersion: accretion/v1alpha1\nkind: SystemProfile\nmetadata: {name: x}\n"
	for name, c := range map[string]struct{ spec, want string }{
		"unknown field":       {"spec: {locales: fr}", "locales"},
		"group on debian":     {"spec: {packages: {all: ['@core']}}", "kickstart group"},
		"bad locale":          {"spec: {locale: french}", "not a locale"},
		"bad keyboard":        {"spec: {keyboard: 'fr fr'}", "keyboard layout"},
		"group twice":         {"spec: {groups: [{name: a}, {name: a}]}", "declared twice"},
		"gid twice":           {"spec: {groups: [{name: a, gid: 5}, {name: b, gid: 5}]}", "used twice"},
		"root":                {"spec: {users: [{name: root}]}", "cannot be redefined"},
		"clear password":      {"spec: {users: [{name: a, password_hash: hunter2}]}", "crypt hash"},
		"bad user group":      {"spec: {users: [{name: a, groups: ['Bad Group']}]}", "not a group name"},
		"root by password":    {"spec: {ssh: {permit_root_login: 'yes'}}", "prohibit-password"},
		"port":                {"spec: {ssh: {port: 70000}}", "1 to 65535"},
		"enabled and disable": {"spec: {services: {enable: {all: [cups]}, disable: {debian: [cups]}}}", "both enabled and disabled"},
		"unit":                {"spec: {services: {enable: {all: ['cups; rm']}}}", "systemd unit"},
		"sysctl key":          {"spec: {sysctl: {'rm -rf': '1'}}", "sysctl key"},
		"sysctl value":        {"spec: {sysctl: {net.ipv4.ip_forward: \"1\\n2\"}}", "one line"},
		"secret":              {"spec: {files: [{path: /etc/x, content: '{{secret.db}}'}]}", "secret"},
		"own file":            {"spec: {ssh: {}, files: [{path: /etc/ssh/sshd_config.d/10-sybil.conf, content: x}]}", "profile's own settings"},
	} {
		t.Run(name, func(t *testing.T) {
			d, err := Parse([]byte(head + c.spec))
			if err == nil {
				_, err = d.Render(TargetKickstart, Options{})
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want an error with %q, got %v", c.want, err)
			}
		})
	}
	if _, err := Parse([]byte("apiVersion: accretion/v1alpha1\nkind: ImageBuild\nmetadata: {name: x}\nspec: {}\n")); err == nil {
		t.Error("another kind is refused")
	}
	d := mustParse(t, head+"spec: {}")
	if _, err := d.Render(TargetCloudInit, Options{}); err == nil {
		t.Error("cloud-init needs a family")
	}
	if _, err := d.Render("ansible", Options{}); err == nil {
		t.Error("an unknown target is refused")
	}
}

func TestTerraformKeepsDollarsLiteral(t *testing.T) {
	d := mustParse(t, `apiVersion: accretion/v1alpha1
kind: SystemProfile
metadata: {name: "9tf"}
spec:
  files: [{path: /etc/motd, content: "home is ${HOME} and %{x}\n"}]
`)
	out := render(t, d, TargetTerraform, Options{Family: FamilyDebian})
	contains(t, "terraform", out.Files[0].Content, "$${HOME}", "%%{x}", `"p_9tf"`)
}

func TestJSONRoundTrip(t *testing.T) {
	d := mustParse(t, full)
	y, err := d.YAML()
	if err != nil {
		t.Fatal(err)
	}
	again := mustParse(t, y)
	a, _ := d.Render(TargetKickstart, Options{})
	b, _ := again.Render(TargetKickstart, Options{})
	if a.Files[0].Content != b.Files[0].Content {
		t.Error("YAML() must keep every setting")
	}
	if _, err := ParseJSON([]byte(`{"apiVersion":"accretion/v1alpha1","kind":"SystemProfile","metadata":{"name":"j"},"spec":{"users":[{"name":"bob","groups":["wheel"],"sudo":true}]}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseJSON([]byte(`{"apiVersion":"accretion/v1alpha1","kind":"SystemProfile","metadata":{"name":"j"},"spec":{"nope":1}}`)); err == nil {
		t.Error("an unknown JSON field is refused")
	}
}
