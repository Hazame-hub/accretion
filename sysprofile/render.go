package sysprofile

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"

	"github.com/hazame-hub/accretion/bootstrap"
	"gopkg.in/yaml.v3"
)

// The targets a profile renders to.
const (
	TargetKickstart   = "kickstart"
	TargetPreseed     = "preseed"
	TargetAutoinstall = "autoinstall"
	TargetCloudInit   = "cloud-init"
	TargetTerraform   = "terraform"
)

// Targets lists them in the order they are shown.
var Targets = []string{TargetKickstart, TargetPreseed, TargetAutoinstall, TargetCloudInit, TargetTerraform}

// Options is what a render needs besides the profile.
type Options struct {
	// Family picks the packages and services of a cloud-init or Terraform
	// render. The installer targets set it themselves.
	Family string
	// Hostname, when empty, is left to DHCP (one install, many machines).
	Hostname string
	// Disk is the one disk an install may touch (sda when empty). Its
	// partitions are a DiskLayout's business; without one the installer's
	// automatic layout is used.
	Disk string
	// Finish ends an install: reboot (the default) or poweroff.
	Finish string
	// GuestAgent installs and enables qemu-guest-agent.
	GuestAgent bool
}

// File is one rendered file.
type File struct {
	// Name is the file's name (ks.cfg, user-data).
	Name string `json:"name"`
	// Purpose says where it goes.
	Purpose string `json:"purpose"`
	Content string `json:"content"`
}

// Output is a render: its files, first the main one, and notes.
type Output struct {
	Target string   `json:"target"`
	Family string   `json:"family"`
	Files  []File   `json:"files"`
	Notes  []string `json:"notes,omitempty"`
	// Written are the files the profile puts on the machine, in clear: the
	// renders carry some of them encoded.
	Written []bootstrap.File `json:"written,omitempty"`
	// Script is the system script the render runs (groups, services).
	Script string `json:"script,omitempty"`
}

var hostLabel = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// Render writes the profile for one target.
func (d Document) Render(target string, o Options) (Output, error) {
	if err := d.Validate(); err != nil {
		return Output{}, err
	}
	if o.Hostname != "" && !hostLabel.MatchString(o.Hostname) {
		return Output{}, fmt.Errorf("sysprofile: hostname %q is not a DNS label", o.Hostname)
	}
	if o.Disk == "" {
		o.Disk = "sda"
	}
	if o.Finish == "" {
		o.Finish = "reboot"
	}
	switch target {
	case TargetKickstart:
		o.Family = FamilyRedHat
	case TargetPreseed:
		o.Family = FamilyDebian
	case TargetAutoinstall:
		o.Family = FamilyUbuntu
	case TargetCloudInit, TargetTerraform:
		if o.Family == "" {
			return Output{}, fmt.Errorf("sysprofile: a %s render needs a family: redhat, debian or ubuntu", target)
		}
	default:
		return Output{}, fmt.Errorf("sysprofile: target %q is not one of %s", target, strings.Join(Targets, ", "))
	}
	mode := Install
	if target == TargetCloudInit || target == TargetTerraform {
		mode = Boot
	}
	c, err := d.Spec.Compile(o.Family, mode)
	if err != nil {
		return Output{}, err
	}
	out := Output{Target: target, Family: o.Family, Notes: c.Notes, Written: c.Profile.Files, Script: c.Script}
	ik := bootstrap.InstallerKickstart{
		Hostname:   o.Hostname,
		Disk:       o.Disk,
		Finish:     o.Finish,
		GuestAgent: o.GuestAgent,
		Header:     fmt.Sprintf("System profile %s, rendered by accrete. Edit the profile, not this file.", d.Metadata.Name),
	}
	switch target {
	case TargetKickstart:
		ks, err := bootstrap.RenderInstallerKickstart(ik, &c.Profile)
		if err != nil {
			return Output{}, fmt.Errorf("sysprofile: %w", err)
		}
		if ks, err = d.Spec.kickstartLocale(ks); err != nil {
			return Output{}, err
		}
		if c.Script != "" {
			ks = insertBeforeFinish(ks, o.Finish, "%post --erroronfail\nset -eu\n"+body(c.Script)+"%end\n\n")
		}
		out.Files = []File{{Name: "ks.cfg", Purpose: "The kickstart: on a disc labelled OEMDRV, or served over HTTP with inst.ks=.", Content: ks}}
	case TargetPreseed, TargetAutoinstall:
		post, err := installerPost(c)
		if err != nil {
			return Output{}, err
		}
		if target == TargetPreseed {
			ps, err := bootstrap.RenderPreseed(ik, &c.Profile, post != "")
			if err != nil {
				return Output{}, fmt.Errorf("sysprofile: %w", err)
			}
			if ps, err = d.Spec.preseedLocale(ps); err != nil {
				return Output{}, err
			}
			out.Files = []File{{Name: "preseed.cfg", Purpose: "The Debian preseed, read with preseed/file= or auto url=.", Content: ps}}
			if post != "" {
				out.Files = append(out.Files, File{Name: "accrete-post.sh", Purpose: "Run in the installed system by the preseed's late command, which copies it from the root of the ISO (" + bootstrap.PreseedPostScriptPath + ").", Content: post})
			}
		} else {
			ai, err := bootstrap.RenderAutoinstall(ik, &c.Profile, post != "")
			if err != nil {
				return Output{}, fmt.Errorf("sysprofile: %w", err)
			}
			if ai, err = d.Spec.autoinstallLocale(ai); err != nil {
				return Output{}, err
			}
			out.Files = []File{
				{Name: "user-data", Purpose: "The Ubuntu autoinstall, as the user-data of a NoCloud seed (/nocloud on the ISO, booted with autoinstall ds=nocloud).", Content: ai},
				{Name: "meta-data", Purpose: "The NoCloud seed's meta-data, empty but required, beside user-data.", Content: ""},
			}
			if post != "" {
				out.Files = append(out.Files, File{Name: "accrete-post.sh", Purpose: "Run in the installed system by the late commands, which copy it from " + bootstrap.AutoinstallPostScriptPath + " on the ISO.", Content: post})
			}
		}
	case TargetCloudInit, TargetTerraform:
		ud, err := d.Spec.cloudConfig(c, o)
		if err != nil {
			return Output{}, err
		}
		if target == TargetCloudInit {
			out.Files = []File{{Name: "user-data", Purpose: "The cloud-init user-data, for a cloud image on Proxmox, KVM (libvirt) or vSphere.", Content: ud}}
		} else {
			tf, err := terraform(d.Metadata.Name, o.Family, ud)
			if err != nil {
				return Output{}, err
			}
			out.Files = []File{{Name: tfName(d.Metadata.Name) + ".tf", Purpose: "A Terraform cloudinit_config whose rendered value is the user-data for the hypervisor's provider.", Content: tf}}
		}
	}
	return out, nil
}

// installerPost is the post-install script of a preseed or an autoinstall:
// the profile's users and files (bootstrap's), then the system script.
func installerPost(c Compiled) (string, error) {
	post, err := bootstrap.InstallerPostScript(&c.Profile)
	if err != nil {
		return "", fmt.Errorf("sysprofile: %w", err)
	}
	if c.Script == "" {
		return post, nil
	}
	if post == "" {
		return c.Script, nil
	}
	return post + body(c.Script), nil
}

// body is the script without its shebang and set line, to append to another.
func body(script string) string {
	var out []string
	for _, l := range strings.Split(strings.TrimSuffix(script, "\n"), "\n") {
		if strings.HasPrefix(l, "#!") || l == "set -eu" {
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n") + "\n"
}

func insertBeforeFinish(ks, finish, section string) string {
	tail := "\n" + finish + "\n"
	if strings.HasSuffix(ks, tail) {
		return strings.TrimSuffix(ks, tail) + "\n" + section + finish + "\n"
	}
	return ks + "\n" + section
}

// replaceLine swaps the one line that starts with prefix, and fails loudly
// when the renderer no longer writes it.
func replaceLine(doc, prefix, with, what string) (string, error) {
	lines := strings.Split(doc, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, prefix) {
			lines[i] = with
			return strings.Join(lines, "\n"), nil
		}
	}
	return "", fmt.Errorf("sysprofile: the %s has no %q line to set", what, strings.TrimSpace(prefix))
}

// layout splits ch-fr into ch and fr.
func layout(k string) (string, string) {
	l, v, _ := strings.Cut(k, "-")
	return l, v
}

func (s Spec) kickstartLocale(ks string) (string, error) {
	var err error
	if s.Locale != "" {
		if ks, err = replaceLine(ks, "lang ", "lang "+s.Locale, "kickstart"); err != nil {
			return "", err
		}
	}
	if s.Keyboard != "" {
		l, v := layout(s.Keyboard)
		x := l
		if v != "" {
			x = l + " (" + v + ")"
		}
		if ks, err = replaceLine(ks, "keyboard ", fmt.Sprintf("keyboard --xlayouts='%s'", x), "kickstart"); err != nil {
			return "", err
		}
	}
	return ks, nil
}

func (s Spec) preseedLocale(ps string) (string, error) {
	var err error
	if s.Locale != "" {
		if ps, err = replaceLine(ps, "d-i debian-installer/locale ", "d-i debian-installer/locale string "+s.Locale, "preseed"); err != nil {
			return "", err
		}
	}
	if s.Keyboard != "" {
		l, v := layout(s.Keyboard)
		km := l
		if v != "" {
			km = l + "(" + v + ")"
		}
		if ps, err = replaceLine(ps, "d-i keyboard-configuration/xkb-keymap ", "d-i keyboard-configuration/xkb-keymap select "+km, "preseed"); err != nil {
			return "", err
		}
	}
	return ps, nil
}

func (s Spec) autoinstallLocale(ai string) (string, error) {
	var err error
	if s.Locale != "" {
		if ai, err = replaceLine(ai, "  locale: ", "  locale: "+s.Locale, "autoinstall"); err != nil {
			return "", err
		}
	}
	if s.Keyboard != "" {
		l, v := layout(s.Keyboard)
		with := "    layout: " + l
		if v != "" {
			with += "\n    variant: " + v
		}
		if ai, err = replaceLine(ai, "    layout: ", with, "autoinstall"); err != nil {
			return "", err
		}
	}
	return ai, nil
}

// placeholderHost stands in for a hostname cloud-init is not given; its key
// is dropped from the result, so the hypervisor's metadata names the machine.
const placeholderHost = "accrete-placeholder"

func (s Spec) cloudConfig(c Compiled, o Options) (string, error) {
	p := c.Profile
	if c.Script != "" {
		p.Run = []string{c.Script}
	}
	host := o.Hostname
	if host == "" {
		host = placeholderHost
	}
	base := bootstrap.Base{Hostname: host}
	if o.GuestAgent {
		base.Packages = []string{"qemu-guest-agent"}
		base.Commands = [][]string{{"systemctl", "enable", "--now", "qemu-guest-agent"}}
	}
	ud, err := bootstrap.Render(base, &p)
	if err != nil {
		return "", fmt.Errorf("sysprofile: %w", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(ud), &doc); err != nil {
		return "", fmt.Errorf("sysprofile: %w", err)
	}
	if o.Hostname == "" {
		delete(doc, "hostname")
		delete(doc, "manage_etc_hosts")
	}
	if s.Locale != "" {
		doc["locale"] = s.Locale
	}
	if s.Keyboard != "" {
		l, v := layout(s.Keyboard)
		kb := map[string]any{"layout": l}
		if v != "" {
			kb["variant"] = v
		}
		doc["keyboard"] = kb
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "#cloud-config\n# Written by accrete for the %s family. Edit the profile, not this file.\n", o.Family)
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return "", fmt.Errorf("sysprofile: %w", err)
	}
	if err := enc.Close(); err != nil {
		return "", fmt.Errorf("sysprofile: %w", err)
	}
	return b.String(), nil
}

func tfName(name string) string {
	r := strings.NewReplacer("-", "_", ".", "_")
	n := r.Replace(name)
	if n[0] >= '0' && n[0] <= '9' {
		n = "p_" + n
	}
	return n
}

const tfMarker = "SYBIL_CLOUD_CONFIG"

// terraform wraps the user-data in a cloudinit_config (provider
// hashicorp/cloudinit), which any hypervisor's provider takes: the comments
// show where for Proxmox, libvirt and vSphere.
func terraform(name, family, ud string) (string, error) {
	for _, l := range strings.Split(ud, "\n") {
		if l == tfMarker {
			return "", fmt.Errorf("sysprofile: the user-data holds a line %s, which ends the Terraform heredoc", tfMarker)
		}
	}
	// A heredoc interpolates ${ and %{; doubling the sign keeps them.
	esc := strings.NewReplacer("${", "$${", "%{", "%%{").Replace(ud)
	n := tfName(name)
	var b strings.Builder
	fmt.Fprintf(&b, `# System profile %s for the %s family, rendered by accrete.
# Edit the profile, not this file.

terraform {
  required_providers {
    cloudinit = {
      source = "hashicorp/cloudinit"
    }
  }
}

data "cloudinit_config" "%s" {
  gzip          = false
  base64_encode = false

  part {
    filename     = "user-data"
    content_type = "text/cloud-config"
    content      = <<%s
%s%s
  }
}

output "%s_user_data" {
  value = data.cloudinit_config.%s.rendered
}

# Where the user-data goes:
#
# Proxmox (bpg/proxmox): a snippet, then the VM's initialization block.
#   resource "proxmox_virtual_environment_file" "%s" {
#     content_type = "snippets"
#     datastore_id = "local"
#     node_name    = "pve"
#     source_raw {
#       data      = data.cloudinit_config.%s.rendered
#       file_name = "%s-user-data.yaml"
#     }
#   }
#   initialization { user_data_file_id = proxmox_virtual_environment_file.%s.id }
#
# KVM (dmacvicar/libvirt):
#   resource "libvirt_cloudinit_disk" "%s" {
#     name      = "%s-seed.iso"
#     user_data = data.cloudinit_config.%s.rendered
#   }
#
# vSphere (hashicorp/vsphere), in the virtual machine's extra_config:
#   "guestinfo.userdata"          = base64encode(data.cloudinit_config.%s.rendered)
#   "guestinfo.userdata.encoding" = "base64"
`, name, family, n, tfMarker, esc, tfMarker, n, n, n, n, name, n, n, name, n, n)
	return b.String(), nil
}
