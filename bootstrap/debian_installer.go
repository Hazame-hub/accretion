package bootstrap

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/hazame-hub/accretion/disklayout"
)

// Unattended installs for the Debian family: a Debian preseed and an Ubuntu
// autoinstall, written from the same InstallerKickstart options and profile
// as RenderInstallerKickstart, so one recipe's install section means the same
// machine whichever installer reads it: only o.Disk partitioned (whole disk,
// one root file system), DHCP, root locked, OpenSSH server, the profile's
// packages, users and files, and o.Finish at the end.
//
// Neither installer creates the profile's users the way a kickstart does
// (preseed makes at most one, autoinstall one identity), so both run the same
// post-install script, InstallerPostScript, inside the installed system:
// users with their keys, password hashes and sudo, then the files.

// InstallerPostScript is the shell script run as root in the installed
// system. Empty when the profile asks for nothing it does.
func InstallerPostScript(p *Profile) (string, error) {
	if p == nil {
		return "", nil
	}
	if len(p.Run) > 0 {
		return "", errors.New("installer: bootstrap run is not supported by an install: its commands would run in the installer, not on the booted machine; use files")
	}
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("#!/bin/sh")
	line("# Written by accrete: the profile's users and files, run once in the installed system.")
	line("set -eu")
	for i, u := range p.Users {
		shell := u.Shell
		if shell == "" {
			shell = "/bin/bash"
		}
		n := shellQuote(u.Name)
		line("id -u %s >/dev/null 2>&1 || useradd -m -s %s %s", n, shellQuote(shell), n)
		if u.PasswordHash != "" {
			line("usermod -p %s %s", shellQuote(u.PasswordHash), n)
		} else {
			line("passwd -l %s >/dev/null", n)
		}
		if len(u.SSHKeys) > 0 {
			line("h=$(getent passwd %s | cut -d: -f6)", n)
			line(`mkdir -p "$h/.ssh"`)
			var keys []string
			for j, k := range u.SSHKeys {
				k = strings.TrimSpace(k)
				if strings.ContainsAny(k, "\r\n") {
					return "", fmt.Errorf("installer: users[%d].ssh_keys[%d] holds a line break", i, j)
				}
				keys = append(keys, k)
			}
			line(`base64 -d > "$h/.ssh/authorized_keys" <<'ACCRETE_KEYS'`)
			line("%s", wrap(base64.StdEncoding.EncodeToString([]byte(strings.Join(keys, "\n")+"\n")), 76))
			line("ACCRETE_KEYS")
			line(`chmod 700 "$h/.ssh"; chmod 600 "$h/.ssh/authorized_keys"; chown -R %s: "$h/.ssh"`, n)
		}
		if u.Sudo {
			file := "/etc/sudoers.d/90-accrete-" + u.Name
			line("mkdir -p /etc/sudoers.d")
			line("echo '%s ALL=(ALL) NOPASSWD: ALL' > %s", u.Name, file)
			line("chmod 0440 %s", file)
		}
	}
	for i, f := range p.Files {
		if strings.ContainsAny(f.Path, "\x00\r\n") {
			return "", fmt.Errorf("installer: files[%d]: the path holds a control character", i)
		}
		q := shellQuote(f.Path)
		mode := f.Permissions
		if mode == "" {
			mode = "0644"
		}
		line(`mkdir -p "$(dirname %s)"`, q)
		line("base64 -d > %s <<'ACCRETE_FILE'", q)
		line("%s", wrap(base64.StdEncoding.EncodeToString([]byte(f.Content)), 76))
		line("ACCRETE_FILE")
		line("chmod %s %s", mode, q)
		if f.Owner != "" {
			line("chown %s %s", f.Owner, q)
		}
	}
	if len(p.Users) == 0 && len(p.Files) == 0 {
		return "", nil
	}
	return b.String(), nil
}

func checkInstaller(o InstallerKickstart, p *Profile, what string) error {
	if o.Hostname != "" && !hostLabel.MatchString(o.Hostname) {
		return fmt.Errorf("%s: hostname %q is not a DNS label", what, o.Hostname)
	}
	if !diskName.MatchString(o.Disk) {
		return fmt.Errorf("%s: disk %q is not a device name", what, o.Disk)
	}
	if o.Finish != "poweroff" && o.Finish != "reboot" {
		return fmt.Errorf("%s: finish %q is not poweroff or reboot", what, o.Finish)
	}
	if strings.ContainsAny(o.Header, "\r\n") {
		return fmt.Errorf("%s: the header holds a line break", what)
	}
	if p != nil {
		for i, pkg := range p.Packages {
			if strings.HasPrefix(pkg, "@") {
				return fmt.Errorf("%s: packages[%d] %q is a kickstart group; Debian and Ubuntu take package names (a task is tasksel's business)", what, i, pkg)
			}
		}
	}
	return nil
}

func installPackages(o InstallerKickstart, p *Profile) []string {
	pk := []string{"openssh-server"}
	if o.GuestAgent {
		pk = append(pk, "qemu-guest-agent")
	}
	if p != nil {
		// Debian installs sudo only when root has no password; say it
		// whenever a user is given sudo, whatever the installer decides.
		for _, u := range p.Users {
			if u.Sudo {
				pk = append(pk, "sudo")
				break
			}
		}
		pk = append(pk, p.Packages...)
	}
	return dedupe(pk)
}

func dedupe(pk []string) []string {
	seen := map[string]bool{}
	out := pk[:0]
	for _, x := range pk {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// PreseedPostScript is the script a Debian ISO carries at
// PreseedPostScriptPath: the layout's disks after the first (the Debian
// installer partitions only the first), then InstallerPostScript. Empty when
// neither has anything to do.
func PreseedPostScript(o InstallerKickstart, p *Profile) (string, error) {
	post, err := InstallerPostScript(p)
	if err != nil {
		return "", err
	}
	if o.Layout == nil {
		return post, nil
	}
	devs, err := o.layoutDevices()
	if err != nil {
		return "", fmt.Errorf("preseed: %w", err)
	}
	lp, err := o.Layout.Preseed(devs)
	if err != nil {
		return "", fmt.Errorf("preseed: %w", err)
	}
	switch {
	case lp.DisksScript == "":
		return post, nil
	case post == "":
		return lp.DisksScript, nil
	}
	return lp.DisksScript + "\n" + post, nil
}

// PreseedPostScriptPath is where on the ISO the preseed expects the
// post-install script (InstallerPostScript), when there is one.
const PreseedPostScriptPath = "/accrete-post.sh"

// RenderPreseed writes a Debian installer preseed. With hasPost, the late
// command runs the post-install script the ISO carries at
// PreseedPostScriptPath.
func RenderPreseed(o InstallerKickstart, p *Profile, hasPost bool) (string, error) {
	if err := checkInstaller(o, p, "preseed"); err != nil {
		return "", err
	}
	if p != nil && len(p.Run) > 0 {
		return "", errors.New("preseed: bootstrap run is not supported by an install; use files")
	}
	tz := "Etc/UTC"
	if p != nil && p.Timezone != "" {
		tz = p.Timezone
	}
	var layoutPreseed disklayout.Preseed
	bootDisk := o.Disk
	if o.Layout != nil {
		devs, err := o.layoutDevices()
		if err != nil {
			return "", fmt.Errorf("preseed: %w", err)
		}
		bootDisk = devs[0]
		if layoutPreseed, err = o.Layout.Preseed(devs); err != nil {
			return "", fmt.Errorf("preseed: %w", err)
		}
	}
	host := o.Hostname
	if host == "" {
		host = "debian"
	}
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	if o.Header != "" {
		line("# %s", o.Header)
	}
	line("d-i debian-installer/locale string en_US.UTF-8")
	line("d-i keyboard-configuration/xkb-keymap select us")
	line("d-i netcfg/choose_interface select auto")
	// The DHCP answer wins when there is one; this is the name otherwise.
	line("d-i netcfg/get_hostname string %s", host)
	line("d-i netcfg/get_domain string")
	if o.Hostname != "" {
		line("d-i netcfg/hostname string %s", o.Hostname)
	}
	line("d-i mirror/country string manual")
	line("d-i mirror/http/hostname string deb.debian.org")
	line("d-i mirror/http/directory string /debian")
	line("d-i mirror/http/proxy string")
	// No password works for root; the profile's users are made by the
	// post-install script. root-login false would lock root too, but then the
	// installer ignores make-user false and asks for a user. The guide's "!"
	// does not work either: user-setup-ask reads it as no password given.
	line("d-i passwd/root-login boolean true")
	line("d-i passwd/root-password-crypted password *")
	line("d-i passwd/make-user boolean false")
	line("d-i clock-setup/utc boolean true")
	line("d-i time/zone string %s", tz)
	line("d-i clock-setup/ntp boolean true")
	if o.Layout != nil {
		b.WriteString(layoutPreseed.Lines)
	} else {
		line("d-i partman-auto/disk string /dev/%s", o.Disk)
		line("d-i partman-auto/method string regular")
		line("d-i partman-auto/choose_recipe select atomic")
		line("d-i partman-lvm/device_remove_lvm boolean true")
		line("d-i partman-md/device_remove_md boolean true")
		line("d-i partman-lvm/confirm boolean true")
		line("d-i partman-lvm/confirm_nooverwrite boolean true")
		line("d-i partman-efi/non_efi_system boolean true")
		line("d-i partman-partitioning/confirm_write_new_label boolean true")
		line("d-i partman/choose_partition select finish")
		line("d-i partman/confirm boolean true")
		line("d-i partman/confirm_nooverwrite boolean true")
	}
	line("d-i apt-setup/cdrom/set-first boolean false")
	line("d-i apt-setup/disable-cdrom-entries boolean true")
	line("tasksel tasksel/first multiselect standard, ssh-server")
	pk := installPackages(o, p)
	if o.Layout != nil {
		pk = dedupe(append(pk, layoutPreseed.Packages...))
	}
	line("d-i pkgsel/include string %s", strings.Join(pk, " "))
	line("d-i pkgsel/upgrade select none")
	line("popularity-contest popularity-contest/participate boolean false")
	line("d-i grub-installer/only_debian boolean true")
	line("d-i grub-installer/bootdev string /dev/%s", bootDisk)
	if hasPost {
		line("d-i preseed/late_command string cp /cdrom%s /target/root/accrete-post.sh; in-target sh /root/accrete-post.sh; rm -f /target/root/accrete-post.sh", PreseedPostScriptPath)
	}
	line("d-i finish-install/reboot_in_progress note")
	if o.Finish == "poweroff" {
		line("d-i debian-installer/exit/poweroff boolean true")
	}
	return b.String(), nil
}

// AutoinstallPostScriptPath is where on the ISO the autoinstall expects the
// post-install script.
const AutoinstallPostScriptPath = "/nocloud/accrete-post.sh"

// RenderAutoinstall writes an Ubuntu autoinstall, as the user-data of the
// NoCloud seed the ISO carries in /nocloud.
func RenderAutoinstall(o InstallerKickstart, p *Profile, hasPost bool) (string, error) {
	if err := checkInstaller(o, p, "autoinstall"); err != nil {
		return "", err
	}
	if p != nil && len(p.Run) > 0 {
		return "", errors.New("autoinstall: bootstrap run is not supported by an install; use files")
	}
	tz := "Etc/UTC"
	if p != nil && p.Timezone != "" {
		tz = p.Timezone
	}
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("#cloud-config")
	if o.Header != "" {
		line("# %s", o.Header)
	}
	line("autoinstall:")
	line("  version: 1")
	line("  locale: en_US.UTF-8")
	line("  keyboard:")
	line("    layout: us")
	line("  timezone: %s", tz)
	line("  network:")
	line("    version: 2")
	line("    ethernets:")
	line("      any:")
	line("        match:")
	line("          name: \"e*\"")
	line("        dhcp4: true")
	if o.Layout != nil {
		devs, err := o.layoutDevices()
		if err != nil {
			return "", fmt.Errorf("autoinstall: %w", err)
		}
		storage, err := o.Layout.Autoinstall(devs)
		if err != nil {
			return "", fmt.Errorf("autoinstall: %w", err)
		}
		b.WriteString(storage)
	} else {
		line("  storage:")
		line("    layout:")
		line("      name: direct")
		line("      match:")
		line("        path: /dev/%s", o.Disk)
	}
	line("  ssh:")
	line("    install-server: true")
	line("    allow-pw: false")
	pk := installPackages(o, p)[1:] // openssh-server comes with ssh.install-server
	if len(pk) > 0 {
		line("  packages:")
		for _, x := range pk {
			line("    - %s", x)
		}
	}
	// No identity: root locked and no default user. The profile's users are
	// made by the post-install script; cloud-init on the machine creates none.
	line("  user-data:")
	line("    disable_root: true")
	line("    users: []")
	if o.Hostname != "" {
		line("    hostname: %s", o.Hostname)
	}
	if hasPost {
		line("  late-commands:")
		line("    - cp /cdrom%s /target/root/accrete-post.sh", AutoinstallPostScriptPath)
		line("    - curtin in-target --target=/target -- sh /root/accrete-post.sh")
		line("    - rm -f /target/root/accrete-post.sh")
	}
	line("  shutdown: %s", o.Finish)
	return b.String(), nil
}
