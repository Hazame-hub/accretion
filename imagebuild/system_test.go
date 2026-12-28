package imagebuild

import (
	"strings"
	"testing"

	"github.com/hazame-hub/accretion/sysprofile"
	"gopkg.in/yaml.v3"
)

const systemSpec = `apiVersion: accretion/v1alpha1
kind: SystemProfile
metadata:
  name: base
spec:
  locale: fr_FR.UTF-8
  keyboard: ch-fr
  packages:
    all: [chrony]
  groups:
    - name: ops
  users:
    - name: deploy
      groups: [ops]
      ssh_keys: ["ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExample deploy@lab"]
  ssh:
    port: 2222
    permit_root_login: "no"
  hardening:
    kernel: true
`

func withSystem(t *testing.T, recipe string) Recipe {
	t.Helper()
	r, err := Parse([]byte(recipe))
	if err != nil {
		t.Fatal(err)
	}
	d, err := sysprofile.Parse([]byte(systemSpec))
	if err != nil {
		t.Fatal(err)
	}
	r.Spec.ISO.Install.System = &d.Spec
	return r
}

func TestAKickstartRecipeTakesASystemProfile(t *testing.T) {
	r := withSystem(t, isoInstall)
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	ks, err := Kickstart(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"lang fr_FR.UTF-8", "keyboard --xlayouts='ch (fr)'", "groupadd", "semanage port", "sshd_config.d/10-sybil.conf", "chrony", "%post --erroronfail\nset -eu\n"} {
		if !strings.Contains(ks, want) {
			t.Errorf("kickstart lacks %q:\n%s", want, ks)
		}
	}
	// The system script runs before the install ends, not after it.
	if strings.LastIndex(ks, "groupadd") > strings.LastIndex(ks, "\nreboot") {
		t.Errorf("system %%post after the finish line:\n%s", ks)
	}
}

func TestDebianAndUbuntuRecipesTakeASystemProfile(t *testing.T) {
	for _, family := range []string{FamilyDebian, FamilyUbuntu} {
		r := withSystem(t, debianInstall)
		r.Spec.ISO.Family = family
		if err := r.Validate(); err != nil {
			t.Fatalf("%s: %v", family, err)
		}
		answer, post, err := InstallFiles(r)
		if err != nil {
			t.Fatalf("%s: %v", family, err)
		}
		if !strings.Contains(answer, "fr_FR.UTF-8") {
			t.Errorf("%s: answer has no locale:\n%s", family, answer)
		}
		// The recipe's own user and file stay, beside the profile's.
		for _, want := range []string{"deploy", "ops", "/etc/motd", "usermod -aG", "10-sybil.conf"} {
			if !strings.Contains(post, want) {
				t.Errorf("%s: post lacks %q:\n%s", family, want, post)
			}
		}
		if strings.Count(post, "#!/bin/sh") > 1 {
			t.Errorf("%s: two shebangs in the post script:\n%s", family, post)
		}
	}
}

func TestASystemProfileClashIsRefused(t *testing.T) {
	r := withSystem(t, debianInstall)
	r.Spec.ISO.Install.Users[0].Name = "deploy"
	if err := r.Validate(); err == nil || !strings.Contains(err.Error(), "spec.iso.install.system") {
		t.Errorf("a user on both sides: %v", err)
	}
	r = withSystem(t, debianInstall)
	r.Spec.ISO.Install.System.Timezone = "Europe/Paris"
	if err := r.Validate(); err == nil || !strings.Contains(err.Error(), "timezone") {
		t.Errorf("two timezones: %v", err)
	}
	r = withSystem(t, debianInstall)
	r.Spec.ISO.Install.Files[0].Path = "/etc/ssh/sshd_config.d/10-sybil.conf"
	if err := r.Validate(); err == nil {
		t.Error("a recipe file over the profile's sshd drop-in was accepted")
	}
}

func TestARecipeWithASystemProfileRoundTrips(t *testing.T) {
	r := withSystem(t, isoInstall)
	y, err := yaml.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Parse(y)
	if err != nil {
		t.Fatalf("%v\n%s", err, y)
	}
	if back.Digest() != r.Digest() || back.Spec.ISO.Install.System == nil || back.Spec.ISO.Install.System.SSH == nil {
		t.Errorf("lost in the round trip:\n%s", y)
	}
}
