package sysprofile

import (
	"fmt"

	"github.com/hazame-hub/accretion/bootstrap"
)

// Installer is a system profile applied to an installer whose answer file
// someone else renders, such as an ISO recipe of package imagebuild: the
// recipe keeps its disk, partitioning and finish, the profile brings the
// system.
type Installer struct {
	// Compiled is the profile for the install's family, with the recipe's
	// own users, packages, timezone and files merged into its Profile.
	Compiled
	spec   Spec
	family string
}

// ForInstaller compiles the spec for an install of family and merges extra,
// the installer's own users, packages, timezone and files, into its
// profile. A user or a file named on both sides, or two different
// timezones, is refused rather than one silently winning.
func (s Spec) ForInstaller(family string, extra bootstrap.Profile) (Installer, error) {
	if err := s.Validate(); err != nil {
		return Installer{}, err
	}
	if len(extra.Run) > 0 {
		return Installer{}, fmt.Errorf("sysprofile: run commands cannot be merged into an install")
	}
	c, err := s.Compile(family, Install)
	if err != nil {
		return Installer{}, err
	}
	p := &c.Profile
	switch {
	case extra.Timezone == "":
	case p.Timezone == "":
		p.Timezone = extra.Timezone
	case p.Timezone != extra.Timezone:
		return Installer{}, fmt.Errorf("sysprofile: timezone %q is set both by the system profile and, as %q, by the install", p.Timezone, extra.Timezone)
	}
	users := map[string]bool{}
	for _, u := range p.Users {
		users[u.Name] = true
	}
	for _, u := range extra.Users {
		if users[u.Name] {
			return Installer{}, fmt.Errorf("sysprofile: user %s is in both the system profile and the install; keep it in one", u.Name)
		}
		users[u.Name] = true
		p.Users = append(p.Users, u)
	}
	files := map[string]bool{}
	for _, f := range p.Files {
		files[f.Path] = true
	}
	for _, f := range extra.Files {
		if files[f.Path] {
			return Installer{}, fmt.Errorf("sysprofile: file %s is written by both the system profile and the install; keep it in one", f.Path)
		}
		files[f.Path] = true
		p.Files = append(p.Files, f)
	}
	have := map[string]bool{}
	for _, pk := range p.Packages {
		have[pk] = true
	}
	for _, pk := range extra.Packages {
		if !have[pk] {
			have[pk] = true
			p.Packages = append(p.Packages, pk)
		}
	}
	return Installer{Compiled: c, spec: s, family: family}, nil
}

// Answer finishes the answer file rendered from the merged Profile: it sets
// the locale and keyboard and, in a kickstart, runs the system script in a
// %post placed before the finish line (reboot or poweroff).
func (i Installer) Answer(answer, finish string) (string, error) {
	switch i.family {
	case FamilyDebian:
		return i.spec.preseedLocale(answer)
	case FamilyUbuntu:
		return i.spec.autoinstallLocale(answer)
	}
	ks, err := i.spec.kickstartLocale(answer)
	if err != nil {
		return "", err
	}
	if i.Script != "" {
		ks = insertBeforeFinish(ks, finish, "%post --erroronfail\nset -eu\n"+body(i.Script)+"%end\n\n")
	}
	return ks, nil
}

// Post appends the system script to the post-install script of a preseed
// or an autoinstall (empty when the installer had nothing to run).
func (i Installer) Post(post string) string {
	switch {
	case i.Script == "":
		return post
	case post == "":
		return i.Script
	}
	return post + body(i.Script)
}
