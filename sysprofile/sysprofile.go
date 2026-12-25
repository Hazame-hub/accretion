// Package sysprofile is a system profile: what an installed machine is set up
// with besides its disks and its network. Locale, keyboard and timezone,
// packages, groups and users, the SSH server, services, kernel settings, a
// small set of named hardening controls, and files.
//
// One profile is written once and rendered for every way a machine gets
// installed: a RHEL-family kickstart, a Debian preseed, an Ubuntu
// autoinstall, a cloud-init user-data for a cloud image on any hypervisor,
// and a Terraform cloudinit_config that carries that user-data to the
// hypervisor's own Terraform provider. What differs between the families
// (package and service names, the update tool, the access control module) is
// said once in the profile or decided here, never left to the reader.
//
// Disks are a DiskLayout (package disklayout) and firewall rules a network
// document: an ISO recipe puts them together. A profile never holds a
// secret: a password is a crypt hash, and everything rendered from it can be
// read by everyone who has the image.
package sysprofile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/hazame-hub/accretion/bootstrap"
	"gopkg.in/yaml.v3"
)

const (
	APIVersion = "accretion/v1alpha1"
	Kind       = "SystemProfile"
)

// The installer families a profile is rendered for.
const (
	FamilyRedHat = "redhat"
	FamilyDebian = "debian"
	FamilyUbuntu = "ubuntu"
)

// Families lists them in the order they are shown.
var Families = []string{FamilyRedHat, FamilyDebian, FamilyUbuntu}

// Document is a profile as it is written in YAML.
type Document struct {
	APIVersion string   `json:"apiVersion" yaml:"apiVersion"`
	Kind       string   `json:"kind" yaml:"kind"`
	Metadata   Metadata `json:"metadata" yaml:"metadata"`
	Spec       Spec     `json:"spec" yaml:"spec"`
}

// Metadata names the profile.
type Metadata struct {
	Name        string `json:"name" yaml:"name"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
}

// Spec is the profile itself. Every field is optional: an empty spec is the
// distribution's own defaults.
type Spec struct {
	// Locale is a glibc locale (en_US.UTF-8, fr_FR.UTF-8).
	Locale string `json:"locale,omitempty" yaml:"locale,omitempty"`
	// Keyboard is an X keyboard layout (us, fr, de, ch-fr).
	Keyboard string `json:"keyboard,omitempty" yaml:"keyboard,omitempty"`
	// Timezone is an IANA zone (Europe/Paris). Etc/UTC when empty.
	Timezone string `json:"timezone,omitempty" yaml:"timezone,omitempty"`
	// Packages to install, for every family and for one.
	Packages PerFamily `json:"packages,omitempty" yaml:"packages,omitempty"`
	Groups   []Group   `json:"groups,omitempty" yaml:"groups,omitempty"`
	Users    []User    `json:"users,omitempty" yaml:"users,omitempty"`
	// SSH configures the SSH server. Nil leaves the distribution's.
	SSH      *SSH     `json:"ssh,omitempty" yaml:"ssh,omitempty"`
	Services Services `json:"services,omitempty" yaml:"services,omitempty"`
	// Sysctl are kernel settings, written to /etc/sysctl.d after the
	// hardening ones, so a value here wins.
	Sysctl    map[string]string `json:"sysctl,omitempty" yaml:"sysctl,omitempty"`
	Hardening Hardening         `json:"hardening,omitempty" yaml:"hardening,omitempty"`
	Files     []bootstrap.File  `json:"files,omitempty" yaml:"files,omitempty"`
}

// PerFamily is a list for every family (All) plus one per family, for what
// is named differently (policycoreutils-python-utils on RHEL).
type PerFamily struct {
	All    []string `json:"all,omitempty" yaml:"all,omitempty"`
	RedHat []string `json:"redhat,omitempty" yaml:"redhat,omitempty"`
	Debian []string `json:"debian,omitempty" yaml:"debian,omitempty"`
	Ubuntu []string `json:"ubuntu,omitempty" yaml:"ubuntu,omitempty"`
}

// For is All then the family's own, without repeats.
func (p PerFamily) For(family string) []string {
	var own []string
	switch family {
	case FamilyRedHat:
		own = p.RedHat
	case FamilyDebian:
		own = p.Debian
	case FamilyUbuntu:
		own = p.Ubuntu
	}
	return uniq(append(append([]string{}, p.All...), own...))
}

func (p PerFamily) each(fn func(where string, v string) error) error {
	for _, l := range []struct {
		where string
		list  []string
	}{{"all", p.All}, {FamilyRedHat, p.RedHat}, {FamilyDebian, p.Debian}, {FamilyUbuntu, p.Ubuntu}} {
		for i, v := range l.list {
			if err := fn(fmt.Sprintf("%s[%d]", l.where, i), v); err != nil {
				return err
			}
		}
	}
	return nil
}

// Group is a local group.
type Group struct {
	Name string `json:"name" yaml:"name"`
	// GID, when 0, is chosen by the system.
	GID int `json:"gid,omitempty" yaml:"gid,omitempty"`
	// System makes a system group (a GID below 1000).
	System bool `json:"system,omitempty" yaml:"system,omitempty"`
}

// User is a local account: the bootstrap user (keys, crypt hash, sudo, shell)
// plus the groups it is added to.
type User struct {
	bootstrap.User `yaml:",inline"`
	// Groups the user is added to, besides its own. A group the profile does
	// not declare must exist on the distribution (wheel, adm, docker once
	// installed).
	Groups []string `json:"groups,omitempty" yaml:"groups,omitempty"`
}

// SSH is the SSH server's configuration, written as a drop-in that comes
// before the distribution's own, so it wins (sshd keeps the first value it
// reads). The zero value is the safe one: no root login, no passwords.
type SSH struct {
	// Port is 22 when 0. Another port is also labelled for SELinux and
	// opened in firewalld on RHEL.
	Port int `json:"port,omitempty" yaml:"port,omitempty"`
	// PermitRootLogin is no (the default) or prohibit-password (keys only).
	PermitRootLogin string `json:"permit_root_login,omitempty" yaml:"permit_root_login,omitempty"`
	// PasswordAuthentication lets users sign in with a password.
	PasswordAuthentication bool `json:"password_authentication,omitempty" yaml:"password_authentication,omitempty"`
	// AllowUsers and AllowGroups, when set, are the only ones let in.
	AllowUsers  []string `json:"allow_users,omitempty" yaml:"allow_users,omitempty"`
	AllowGroups []string `json:"allow_groups,omitempty" yaml:"allow_groups,omitempty"`
	// MaxAuthTries is sshd's default (6) when 0.
	MaxAuthTries int `json:"max_auth_tries,omitempty" yaml:"max_auth_tries,omitempty"`
	// Banner is shown before sign-in.
	Banner string `json:"banner,omitempty" yaml:"banner,omitempty"`
}

// Services are systemd units enabled or disabled at boot.
type Services struct {
	Enable  PerFamily `json:"enable,omitempty" yaml:"enable,omitempty"`
	Disable PerFamily `json:"disable,omitempty" yaml:"disable,omitempty"`
}

// Hardening is a set of named controls. Each one is rendered the same way on
// every family, with that family's tools; see Controls for what each does.
type Hardening struct {
	// Kernel sets network and kernel sysctls: no ICMP redirects or source
	// routing, SYN cookies, reverse-path filtering, restricted dmesg and
	// kernel pointers, protected links, full ASLR.
	Kernel bool `json:"kernel,omitempty" yaml:"kernel,omitempty"`
	// NoCoreDumps: no core files, for setuid programs either.
	NoCoreDumps bool `json:"no_core_dumps,omitempty" yaml:"no_core_dumps,omitempty"`
	// AutomaticSecurityUpdates installs security updates every day:
	// dnf-automatic on RHEL, unattended-upgrades on Debian and Ubuntu.
	AutomaticSecurityUpdates bool `json:"automatic_security_updates,omitempty" yaml:"automatic_security_updates,omitempty"`
	// Audit runs auditd.
	Audit bool `json:"audit,omitempty" yaml:"audit,omitempty"`
	// UnusedFilesystems stops the kernel from loading rarely used file
	// system modules (cramfs, freevxfs, hfs, hfsplus, jffs2).
	UnusedFilesystems bool `json:"unused_filesystems,omitempty" yaml:"unused_filesystems,omitempty"`
	// MandatoryAccessControl keeps SELinux enforcing on RHEL and turns
	// AppArmor on on Debian and Ubuntu.
	MandatoryAccessControl bool `json:"mandatory_access_control,omitempty" yaml:"mandatory_access_control,omitempty"`
}

// Control describes one hardening control, for a UI to list them.
type Control struct {
	Key         string `json:"key"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

// Controls lists the hardening controls, in the order they are shown.
var Controls = []Control{
	{"kernel", "Kernel and network settings", "No ICMP redirects or source routing, SYN cookies, reverse-path filtering, restricted dmesg and kernel pointers, protected links, full ASLR."},
	{"no_core_dumps", "No core dumps", "No core files are written, for setuid programs either, so a crash cannot leave memory on disk."},
	{"automatic_security_updates", "Automatic security updates", "Security updates are installed every day: dnf-automatic on RHEL, unattended-upgrades on Debian and Ubuntu."},
	{"audit", "Audit daemon", "auditd records security events (logins, privilege changes) to /var/log/audit."},
	{"unused_filesystems", "Block unused file systems", "The kernel will not load cramfs, freevxfs, hfs, hfsplus or jffs2."},
	{"mandatory_access_control", "Mandatory access control", "SELinux stays enforcing on RHEL; AppArmor is installed and enabled on Debian and Ubuntu."},
}

var (
	profileName = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)
	localeName  = regexp.MustCompile(`^[a-z]{2,3}_[A-Z]{2}(\.UTF-8)?$`)
	keymapName  = regexp.MustCompile(`^[a-z]{2,8}(-[a-z0-9]{1,16})?$`)
	timezone    = regexp.MustCompile(`^[A-Za-z_]+(/[A-Za-z0-9_+-]+){0,2}$`)
	packageName = regexp.MustCompile(`^@?\^?[A-Za-z0-9][A-Za-z0-9.+_:-]{0,127}$`)
	groupName   = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	unitName    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._-]{0,254}$`)
	sysctlKey   = regexp.MustCompile(`^[a-z0-9_]+(\.[A-Za-z0-9_*-]+)+$`)
	sysctlValue = regexp.MustCompile(`^[ -~]{1,256}$`)
)

// Parse reads a profile document from YAML (or JSON, which is YAML) and
// validates it. An unknown field is an error, so a typo is not a setting
// silently ignored.
func Parse(data []byte) (*Document, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var d Document
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("sysprofile: %w", err)
	}
	if err := d.Validate(); err != nil {
		return nil, err
	}
	return &d, nil
}

// ParseJSON is Parse for a JSON body, as an API receives it.
func ParseJSON(data []byte) (*Document, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var d Document
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("sysprofile: %w", err)
	}
	if err := d.Validate(); err != nil {
		return nil, err
	}
	return &d, nil
}

// YAML writes the document as YAML, the form it is kept in.
func (d Document) YAML() (string, error) {
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(d); err != nil {
		return "", fmt.Errorf("sysprofile: %w", err)
	}
	if err := enc.Close(); err != nil {
		return "", fmt.Errorf("sysprofile: %w", err)
	}
	return b.String(), nil
}

// Validate reports the first thing wrong with the document.
func (d Document) Validate() error {
	if d.APIVersion != APIVersion || d.Kind != Kind {
		return fmt.Errorf("sysprofile: want apiVersion %s and kind %s, got %q %q", APIVersion, Kind, d.APIVersion, d.Kind)
	}
	if !profileName.MatchString(d.Metadata.Name) {
		return fmt.Errorf("sysprofile: metadata.name %q is not a name (lower case, digits, . _ -, at most 64)", d.Metadata.Name)
	}
	if strings.ContainsAny(d.Metadata.Description, "\r\n") {
		return errors.New("sysprofile: metadata.description holds a line break")
	}
	return d.Spec.Validate()
}

// Validate reports the first thing wrong with the spec.
func (s Spec) Validate() error {
	switch {
	case s.Locale != "" && !localeName.MatchString(s.Locale):
		return fmt.Errorf("sysprofile: spec.locale %q is not a locale (en_US.UTF-8)", s.Locale)
	case s.Keyboard != "" && !keymapName.MatchString(s.Keyboard):
		return fmt.Errorf("sysprofile: spec.keyboard %q is not a keyboard layout (us, fr, ch-fr)", s.Keyboard)
	case s.Timezone != "" && !timezone.MatchString(s.Timezone):
		return fmt.Errorf("sysprofile: spec.timezone %q is not a timezone (Europe/Paris)", s.Timezone)
	}
	if err := s.Packages.each(func(where, p string) error {
		if !packageName.MatchString(p) {
			return fmt.Errorf("sysprofile: spec.packages.%s %q is not a package name", where, p)
		}
		if strings.HasPrefix(p, "@") && !strings.HasPrefix(where, FamilyRedHat) {
			return fmt.Errorf("sysprofile: spec.packages.%s %q is a kickstart group; put it under redhat, Debian and Ubuntu take package names", where, p)
		}
		return nil
	}); err != nil {
		return err
	}
	groups := map[string]bool{}
	gids := map[int]bool{}
	for i, g := range s.Groups {
		switch {
		case !groupName.MatchString(g.Name):
			return fmt.Errorf("sysprofile: spec.groups[%d]: %q is not a group name", i, g.Name)
		case groups[g.Name]:
			return fmt.Errorf("sysprofile: spec.groups[%d]: %s is declared twice", i, g.Name)
		case g.GID < 0 || g.GID > 60000:
			return fmt.Errorf("sysprofile: spec.groups[%d]: gid %d is not 1 to 60000", i, g.GID)
		case g.GID != 0 && gids[g.GID]:
			return fmt.Errorf("sysprofile: spec.groups[%d]: gid %d is used twice", i, g.GID)
		}
		groups[g.Name] = true
		if g.GID != 0 {
			gids[g.GID] = true
		}
	}
	users := make([]bootstrap.User, 0, len(s.Users))
	for i, u := range s.Users {
		for j, g := range u.Groups {
			if !groupName.MatchString(g) {
				return fmt.Errorf("sysprofile: spec.users[%d].groups[%d]: %q is not a group name", i, j, g)
			}
		}
		users = append(users, u.User)
	}
	if err := (bootstrap.Profile{Users: users, Files: s.Files}).Validate(); err != nil {
		return fmt.Errorf("sysprofile: spec.%s", strings.TrimPrefix(err.Error(), "bootstrap: "))
	}
	for i, f := range s.Files {
		if strings.Contains(f.Content, "{{secret.") {
			return fmt.Errorf("sysprofile: spec.files[%d] holds a {{secret.*}} reference; a profile is rendered into files everyone with the image can read", i)
		}
	}
	if s.SSH != nil {
		if err := s.SSH.validate(); err != nil {
			return err
		}
	}
	enable := map[string]bool{}
	if err := s.Services.Enable.each(func(where, u string) error {
		if !unitName.MatchString(u) {
			return fmt.Errorf("sysprofile: spec.services.enable.%s %q is not a systemd unit name", where, u)
		}
		enable[u] = true
		return nil
	}); err != nil {
		return err
	}
	if err := s.Services.Disable.each(func(where, u string) error {
		if !unitName.MatchString(u) {
			return fmt.Errorf("sysprofile: spec.services.disable.%s %q is not a systemd unit name", where, u)
		}
		if enable[u] {
			return fmt.Errorf("sysprofile: spec.services: %s is both enabled and disabled", u)
		}
		return nil
	}); err != nil {
		return err
	}
	for _, k := range sortedKeys(s.Sysctl) {
		if !sysctlKey.MatchString(k) {
			return fmt.Errorf("sysprofile: spec.sysctl: %q is not a sysctl key (net.ipv4.ip_forward)", k)
		}
		if v := s.Sysctl[k]; !sysctlValue.MatchString(v) || strings.TrimSpace(v) != v {
			return fmt.Errorf("sysprofile: spec.sysctl.%s: %q is not a value on one line", k, v)
		}
	}
	return nil
}

func (s SSH) validate() error {
	switch {
	case s.Port != 0 && (s.Port < 1 || s.Port > 65535):
		return fmt.Errorf("sysprofile: spec.ssh.port %d is not 1 to 65535", s.Port)
	case s.PermitRootLogin != "" && s.PermitRootLogin != "no" && s.PermitRootLogin != "prohibit-password":
		return fmt.Errorf("sysprofile: spec.ssh.permit_root_login %q is not no or prohibit-password (a root password over SSH is never offered)", s.PermitRootLogin)
	case s.MaxAuthTries < 0 || s.MaxAuthTries > 100:
		return fmt.Errorf("sysprofile: spec.ssh.max_auth_tries %d is not 0 to 100", s.MaxAuthTries)
	case strings.ContainsRune(s.Banner, 0):
		return errors.New("sysprofile: spec.ssh.banner holds a NUL")
	case len(s.Banner) > 4096:
		return errors.New("sysprofile: spec.ssh.banner is longer than 4096 bytes")
	}
	for i, u := range s.AllowUsers {
		if !groupName.MatchString(u) {
			return fmt.Errorf("sysprofile: spec.ssh.allow_users[%d]: %q is not a user name", i, u)
		}
	}
	for i, g := range s.AllowGroups {
		if !groupName.MatchString(g) {
			return fmt.Errorf("sysprofile: spec.ssh.allow_groups[%d]: %q is not a group name", i, g)
		}
	}
	return nil
}

func uniq(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, v := range in {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
