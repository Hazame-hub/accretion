package sysprofile

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/hazame-hub/accretion/bootstrap"
)

// Mode is where the system script runs.
type Mode int

const (
	// Install runs it in the installer, chrooted into the installed system:
	// nothing is running, so units are only enabled and settings only
	// written; they take effect on the first boot.
	Install Mode = iota
	// Boot runs it on the booted machine (cloud-init): units are started,
	// sysctls loaded and the SSH server restarted.
	Boot
)

// Compiled is a profile brought down to what the renderers take: a bootstrap
// profile (users, packages, timezone, files) and a shell script for the rest
// (groups, memberships, services, SELinux labels), run as root after the
// users and files exist.
type Compiled struct {
	Profile bootstrap.Profile
	// Script is empty when there is nothing for it to do.
	Script string
	// Notes are things the reader should know about the result: a setting
	// that locks everyone out, a port another document must open.
	Notes []string
}

// The files a profile writes itself; a profile's own file may not use them.
const (
	sshDropIn        = "/etc/ssh/sshd_config.d/10-sybil.conf"
	sshBanner        = "/etc/ssh/sybil-banner"
	sysctlHardening  = "/etc/sysctl.d/80-sybil-hardening.conf"
	sysctlProfile    = "/etc/sysctl.d/90-sybil-profile.conf"
	limitsNoCore     = "/etc/security/limits.d/90-sybil-no-core.conf"
	coredumpNoCore   = "/etc/systemd/coredump.conf.d/90-sybil.conf"
	modprobeUnusedFS = "/etc/modprobe.d/90-sybil-filesystems.conf"
	dnfAutomatic     = "/etc/dnf/automatic.conf"
	aptAutoUpgrades  = "/etc/apt/apt.conf.d/20auto-upgrades"
)

var hardeningSysctls = [][2]string{
	{"net.ipv4.conf.all.accept_redirects", "0"},
	{"net.ipv4.conf.default.accept_redirects", "0"},
	{"net.ipv4.conf.all.secure_redirects", "0"},
	{"net.ipv4.conf.default.secure_redirects", "0"},
	{"net.ipv4.conf.all.send_redirects", "0"},
	{"net.ipv4.conf.default.send_redirects", "0"},
	{"net.ipv4.conf.all.accept_source_route", "0"},
	{"net.ipv4.conf.default.accept_source_route", "0"},
	{"net.ipv4.conf.all.rp_filter", "1"},
	{"net.ipv4.conf.default.rp_filter", "1"},
	{"net.ipv4.conf.all.log_martians", "1"},
	{"net.ipv4.icmp_echo_ignore_broadcasts", "1"},
	{"net.ipv4.icmp_ignore_bogus_error_responses", "1"},
	{"net.ipv4.tcp_syncookies", "1"},
	{"net.ipv6.conf.all.accept_redirects", "0"},
	{"net.ipv6.conf.default.accept_redirects", "0"},
	{"net.ipv6.conf.all.accept_source_route", "0"},
	{"kernel.dmesg_restrict", "1"},
	{"kernel.kptr_restrict", "2"},
	{"kernel.randomize_va_space", "2"},
	{"kernel.yama.ptrace_scope", "1"},
	{"fs.protected_hardlinks", "1"},
	{"fs.protected_symlinks", "1"},
	{"fs.suid_dumpable", "0"},
}

var unusedFilesystems = []string{"cramfs", "freevxfs", "hfs", "hfsplus", "jffs2"}

// Compile brings the spec down for one family. It refuses a family it does
// not know; everything else was checked by Validate.
func (s Spec) Compile(family string, mode Mode) (Compiled, error) {
	if family != FamilyRedHat && family != FamilyDebian && family != FamilyUbuntu {
		return Compiled{}, fmt.Errorf("sysprofile: family %q is not redhat, debian or ubuntu", family)
	}
	if err := s.Validate(); err != nil {
		return Compiled{}, err
	}
	redhat := family == FamilyRedHat
	h := s.Hardening
	var c Compiled
	note := func(format string, args ...any) { c.Notes = append(c.Notes, fmt.Sprintf(format, args...)) }

	// Packages: the profile's, then what its settings need.
	pk := s.Packages.For(family)
	port := 22
	if s.SSH != nil && s.SSH.Port != 0 {
		port = s.SSH.Port
	}
	if redhat && port != 22 {
		pk = append(pk, "policycoreutils-python-utils") // semanage
	}
	if h.Audit {
		pk = append(pk, map[bool]string{true: "audit", false: "auditd"}[redhat])
	}
	if h.AutomaticSecurityUpdates {
		pk = append(pk, map[bool]string{true: "dnf-automatic", false: "unattended-upgrades"}[redhat])
	}
	if h.MandatoryAccessControl && !redhat {
		pk = append(pk, "apparmor")
	}
	c.Profile.Packages = uniq(pk)
	c.Profile.Timezone = s.Timezone
	for _, u := range s.Users {
		c.Profile.Users = append(c.Profile.Users, u.User)
	}

	// Files: the settings', then the profile's own.
	var files []bootstrap.File
	add := func(path, mode, content string) {
		files = append(files, bootstrap.File{Path: path, Permissions: mode, Content: content})
	}
	if s.SSH != nil {
		add(sshDropIn, "0600", s.SSH.dropIn())
		if s.SSH.Banner != "" {
			banner := s.SSH.Banner
			if !strings.HasSuffix(banner, "\n") {
				banner += "\n"
			}
			add(sshBanner, "0644", banner)
		}
		if !s.SSH.PasswordAuthentication && !anyKey(s.Users) {
			note("No user in the profile has an SSH key and password sign-in is off: nobody can sign in over SSH unless the image adds a key.")
		}
		if port != 22 && !redhat {
			note("The SSH server listens on port %d: open it in the machine's firewall rules.", port)
		}
		if redhat {
			note("The SSH settings are a drop-in in /etc/ssh/sshd_config.d, which RHEL reads from version 9 on (Debian 11 and Ubuntu 20.04 on).")
		}
	}
	if h.Kernel {
		var b strings.Builder
		b.WriteString("# Written by accrete: kernel and network hardening.\n")
		for _, kv := range hardeningSysctls {
			fmt.Fprintf(&b, "%s = %s\n", kv[0], kv[1])
		}
		add(sysctlHardening, "0644", b.String())
	}
	if len(s.Sysctl) > 0 {
		var b strings.Builder
		b.WriteString("# Written by accrete: the profile's kernel settings.\n")
		for _, k := range sortedKeys(s.Sysctl) {
			fmt.Fprintf(&b, "%s = %s\n", k, s.Sysctl[k])
		}
		add(sysctlProfile, "0644", b.String())
	}
	if h.NoCoreDumps {
		add(limitsNoCore, "0644", "# Written by accrete: no core dumps.\n* hard core 0\n")
		add(coredumpNoCore, "0644", "# Written by accrete: no core dumps.\n[Coredump]\nStorage=none\nProcessSizeMax=0\n")
		if !h.Kernel {
			add("/etc/sysctl.d/80-sybil-no-core.conf", "0644", "# Written by accrete: no core dumps for setuid programs.\nfs.suid_dumpable = 0\n")
		}
	}
	if h.UnusedFilesystems {
		var b strings.Builder
		b.WriteString("# Written by accrete: file systems the kernel will not load.\n")
		for _, fs := range unusedFilesystems {
			fmt.Fprintf(&b, "install %s /bin/false\nblacklist %s\n", fs, fs)
		}
		add(modprobeUnusedFS, "0644", b.String())
	}
	if h.AutomaticSecurityUpdates {
		if redhat {
			add(dnfAutomatic, "0644", "# Written by accrete: install security updates every day.\n[commands]\nupgrade_type = security\ndownload_updates = yes\napply_updates = yes\n\n[emitters]\nemit_via = stdio\n")
		} else {
			add(aptAutoUpgrades, "0644", "// Written by accrete: install security updates every day.\nAPT::Periodic::Update-Package-Lists \"1\";\nAPT::Periodic::Unattended-Upgrade \"1\";\n")
		}
	}
	own := map[string]bool{}
	for _, f := range files {
		own[f.Path] = true
	}
	for i, f := range s.Files {
		if own[f.Path] {
			return Compiled{}, fmt.Errorf("sysprofile: spec.files[%d]: %s is written by the profile's own settings; change the setting instead", i, f.Path)
		}
	}
	c.Profile.Files = append(files, s.Files...)

	// The script: groups and memberships, then labels, then services.
	var sc []string
	line := func(format string, args ...any) { sc = append(sc, fmt.Sprintf(format, args...)) }
	for _, g := range s.Groups {
		opts := ""
		if g.GID != 0 {
			opts += " -g " + strconv.Itoa(g.GID)
		}
		if g.System {
			opts += " -r"
		}
		line("getent group %s >/dev/null || groupadd%s %s", g.Name, opts, g.Name)
	}
	for _, u := range s.Users {
		if len(u.Groups) > 0 {
			line("usermod -aG %s %s", strings.Join(uniq(u.Groups), ","), u.Name)
		}
	}
	if redhat && port != 22 {
		p := strconv.Itoa(port)
		line("semanage port -a -t ssh_port_t -p tcp %s 2>/dev/null || semanage port -m -t ssh_port_t -p tcp %s", p, p)
		if mode == Boot {
			line("if firewall-cmd --state >/dev/null 2>&1; then firewall-cmd --permanent --add-port=%s/tcp && firewall-cmd --reload; fi", p)
		} else {
			line("if command -v firewall-offline-cmd >/dev/null 2>&1; then firewall-offline-cmd --add-port=%s/tcp; fi", p)
		}
	}
	if h.MandatoryAccessControl && redhat {
		line("if [ -f /etc/selinux/config ]; then sed -i 's/^SELINUX=.*/SELINUX=enforcing/' /etc/selinux/config; fi")
		if mode == Boot {
			line("setenforce 1 2>/dev/null || true")
			note("SELinux is set to enforcing; a machine where it was disabled needs a relabel and a reboot before it enforces.")
		}
	}
	enable := s.Services.Enable.For(family)
	if h.Audit {
		enable = append(enable, "auditd")
	}
	if h.MandatoryAccessControl && !redhat {
		enable = append(enable, "apparmor")
	}
	enable = uniq(enable)
	now := ""
	if mode == Boot {
		now = " --now"
	}
	implied := map[string]bool{"auditd": h.Audit, "apparmor": h.MandatoryAccessControl && !redhat}
	for _, u := range enable {
		if implied[u] {
			line("systemctl enable%s %s", now, shellQuote(u))
			continue
		}
		// A unit the distribution does not have (chronyd is chrony on
		// Debian) is reported and skipped rather than failing the install.
		line("systemctl enable%s %s || echo 'accrete: could not enable %s' >&2", now, shellQuote(u), u)
	}
	if h.AutomaticSecurityUpdates && redhat {
		// dnf 4 names the timer dnf-automatic, dnf 5 (RHEL 10) dnf5-automatic.
		line("systemctl enable%s dnf-automatic.timer 2>/dev/null || systemctl enable%s dnf5-automatic.timer", now, now)
	}
	for _, u := range s.Services.Disable.For(family) {
		line("systemctl disable%s %s 2>/dev/null || true", now, shellQuote(u))
	}
	if mode == Boot {
		if h.Kernel || h.NoCoreDumps || len(s.Sysctl) > 0 {
			line("sysctl --system >/dev/null")
		}
		if s.SSH != nil {
			// Ubuntu 22.10 and later start sshd from ssh.socket, whose port
			// a generator reads from the configuration.
			line("systemctl daemon-reload")
			line("systemctl restart ssh.socket 2>/dev/null || true")
			line("systemctl restart sshd 2>/dev/null || systemctl restart ssh")
		}
	}
	if len(sc) > 0 {
		var b strings.Builder
		b.WriteString("#!/bin/sh\n")
		b.WriteString("# Written by accrete: the system profile's groups, services and settings.\n")
		b.WriteString("set -eu\n")
		for _, l := range sc {
			b.WriteString(l)
			b.WriteByte('\n')
		}
		c.Script = b.String()
	}
	// Packages were checked by Validate, which also takes kickstart groups.
	rest := c.Profile
	rest.Packages = nil
	if err := rest.Validate(); err != nil {
		return Compiled{}, fmt.Errorf("sysprofile: %w", err)
	}
	return c, nil
}

// dropIn is the sshd configuration the settings make.
func (s SSH) dropIn() string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("# Written by accrete from the system profile. sshd keeps the first value it")
	line("# reads, and this file is read before the distribution's own.")
	if s.Port != 0 && s.Port != 22 {
		line("Port %d", s.Port)
	}
	root := s.PermitRootLogin
	if root == "" {
		root = "no"
	}
	line("PermitRootLogin %s", root)
	line("PasswordAuthentication %s", yesNo(s.PasswordAuthentication))
	line("KbdInteractiveAuthentication %s", yesNo(s.PasswordAuthentication))
	line("PermitEmptyPasswords no")
	line("PubkeyAuthentication yes")
	line("X11Forwarding no")
	if s.MaxAuthTries > 0 {
		line("MaxAuthTries %d", s.MaxAuthTries)
	}
	if len(s.AllowUsers) > 0 {
		line("AllowUsers %s", strings.Join(s.AllowUsers, " "))
	}
	if len(s.AllowGroups) > 0 {
		line("AllowGroups %s", strings.Join(s.AllowGroups, " "))
	}
	if s.Banner != "" {
		line("Banner %s", sshBanner)
	}
	return b.String()
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func anyKey(users []User) bool {
	for _, u := range users {
		if len(u.SSHKeys) > 0 {
			return true
		}
	}
	return false
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
