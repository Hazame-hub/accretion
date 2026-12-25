package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/hazame-hub/accretion/sysprofile"
)

// accrete profile: a SystemProfile checked, or rendered for one installer or
// for cloud-init. It contacts nothing.

const profileUsage = `Usage:
  accrete profile check  -f profile.yaml
  accrete profile render -f profile.yaml --target TARGET [--family redhat|debian|ubuntu]
                         [--hostname NAME] [--disk sda] [--finish reboot|poweroff] [--guest-agent]
                         [-o DIR | --json]

A SystemProfile (apiVersion accretion/v1alpha1) is what an installed machine
is set up with besides its disks and network: locale, keyboard, timezone,
packages per family, groups, users, the SSH server, services, sysctls,
hardening controls and files.

TARGET is kickstart (RHEL family), preseed (Debian), autoinstall (Ubuntu),
cloud-init (a cloud image on Proxmox, KVM or vSphere) or terraform (a
cloudinit_config for the hypervisor's provider). cloud-init and terraform
need --family.

render prints the main file; -o DIR writes every file of the render there
(a preseed or an autoinstall also has its post-install script), --json
prints the whole render with the files the profile writes in clear. Notes
go to stderr.
`

func runProfile(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "check" && args[0] != "render") {
		_, _ = fmt.Fprint(stderr, profileUsage)
		return 2
	}
	cmd := args[0]
	fs := flag.NewFlagSet("accrete profile "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String("f", "", "the SystemProfile (YAML)")
	target := fs.String("target", "", "kickstart, preseed, autoinstall, cloud-init or terraform")
	var o sysprofile.Options
	fs.StringVar(&o.Family, "family", "", "redhat, debian or ubuntu (cloud-init and terraform)")
	fs.StringVar(&o.Hostname, "hostname", "", "the machine's hostname (default: left to DHCP or the hypervisor)")
	fs.StringVar(&o.Disk, "disk", "", "the one disk an install may touch (default sda)")
	fs.StringVar(&o.Finish, "finish", "", "how an install ends: reboot (default) or poweroff")
	fs.BoolVar(&o.GuestAgent, "guest-agent", false, "install and enable qemu-guest-agent")
	outDir := fs.String("o", "", "write every file of the render into this directory")
	asJSON := fs.Bool("json", false, "print the whole render as JSON")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *file == "" || fs.NArg() > 0 || (cmd == "render" && *target == "") || (*outDir != "" && *asJSON) {
		_, _ = fmt.Fprint(stderr, profileUsage)
		return 2
	}
	data, err := os.ReadFile(*file)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "accrete: %v\n", err)
		return 2
	}
	doc, err := sysprofile.Parse(data)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "accrete: %s: %v\n", *file, err)
		return 1
	}
	if cmd == "check" {
		for _, t := range sysprofile.Targets {
			if _, err := doc.Render(t, sysprofile.Options{Family: sysprofile.FamilyRedHat}); err != nil {
				_, _ = fmt.Fprintf(stderr, "accrete: %s: %s: %v\n", *file, t, err)
				return 1
			}
		}
		_, _ = fmt.Fprintf(stdout, "%s: system profile %s is valid\n", *file, doc.Metadata.Name)
		return 0
	}
	out, err := doc.Render(*target, o)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "accrete: %s: %v\n", *file, err)
		return 1
	}
	for _, n := range out.Notes {
		_, _ = fmt.Fprintf(stderr, "note: %s\n", n)
	}
	switch {
	case *asJSON:
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			return 2
		}
	case *outDir != "":
		if err := os.MkdirAll(*outDir, 0o755); err != nil {
			_, _ = fmt.Fprintf(stderr, "accrete: %v\n", err)
			return 2
		}
		for _, f := range out.Files {
			p := filepath.Join(*outDir, f.Name)
			if err := os.WriteFile(p, []byte(f.Content), 0o644); err != nil {
				_, _ = fmt.Fprintf(stderr, "accrete: %v\n", err)
				return 2
			}
			_, _ = fmt.Fprintf(stdout, "%s\t%s\n", p, f.Purpose)
		}
	default:
		_, _ = fmt.Fprint(stdout, out.Files[0].Content)
	}
	return 0
}
