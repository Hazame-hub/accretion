package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/hazame-hub/accretion/disklayout"
)

// accrete layout: check a DiskLayout file and print what it renders to.

const layoutUsage = `Usage:
  accrete layout check -f layout.yaml
  accrete layout render -f layout.yaml [--target proxmox|libvirt|vsphere]
                        [--as kickstart|preseed|preseed-disks|autoinstall|terraform|json]

A disk layout (apiVersion accretion/v1alpha1, kind DiskLayout) is written
once and rendered for each installer: the storage commands of a RHEL-family
kickstart, the partman answers of a Debian preseed (and, when it has more
than one disk, the script that partitions the others in the installed
system), the storage section of an Ubuntu autoinstall, and the Terraform
disks and firmware of a machine on the target. The target names the guest's
disks: sda on proxmox and vsphere, vda on libvirt.

render prints every file, each under a header, unless --as picks one; json
prints them all as one object.

Exit status: 0 done, 2 the layout is not valid or --as cannot be rendered.
`

func runLayout(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "check" && args[0] != "render") {
		_, _ = fmt.Fprint(stderr, layoutUsage)
		return 2
	}
	verb := args[0]
	fs := flag.NewFlagSet("accrete layout "+verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String("f", "", "the DiskLayout file")
	target := fs.String("target", disklayout.TargetProxmox, "proxmox, libvirt or vsphere")
	as := fs.String("as", "", "print one file: kickstart, preseed, preseed-disks, autoinstall, terraform or json")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *file == "" {
		_, _ = fmt.Fprint(stderr, layoutUsage)
		return 2
	}
	data, err := os.ReadFile(*file)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	l, err := disklayout.Parse(data)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	r, err := l.Spec.Render(*target, l.Metadata.Name)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	if verb == "check" {
		_, _ = fmt.Fprintf(stdout, "%s: valid. Disks %v GiB, mounts %v.\n", l.Metadata.Name, r.MinDiskGB, r.Mounts)
		if r.PreseedError != "" {
			_, _ = fmt.Fprintf(stdout, "Debian preseed: not possible: %s\n", r.PreseedError)
		}
		return 0
	}
	preseed := func() (string, bool) {
		if r.PreseedError != "" {
			_, _ = fmt.Fprintln(stderr, r.PreseedError)
			return "", false
		}
		return r.Preseed, true
	}
	switch *as {
	case "kickstart":
		_, _ = fmt.Fprint(stdout, r.Kickstart)
	case "preseed":
		p, ok := preseed()
		if !ok {
			return 2
		}
		_, _ = fmt.Fprint(stdout, p)
	case "preseed-disks":
		if _, ok := preseed(); !ok {
			return 2
		}
		_, _ = fmt.Fprint(stdout, r.PreseedDisksScript)
	case "autoinstall":
		_, _ = fmt.Fprint(stdout, r.Autoinstall)
	case "terraform":
		_, _ = fmt.Fprint(stdout, r.Terraform)
	case "json":
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(r)
	case "":
		_, _ = fmt.Fprintf(stdout, "# --- kickstart (storage)\n%s\n", r.Kickstart)
		if r.PreseedError != "" {
			_, _ = fmt.Fprintf(stdout, "# --- preseed: not possible: %s\n\n", r.PreseedError)
		} else {
			_, _ = fmt.Fprintf(stdout, "# --- preseed (partman)\n%s\n", r.Preseed)
			if r.PreseedDisksScript != "" {
				_, _ = fmt.Fprintf(stdout, "# --- preseed: other disks, run in the installed system\n%s\n", r.PreseedDisksScript)
			}
		}
		_, _ = fmt.Fprintf(stdout, "# --- autoinstall (under autoinstall:)\n%s\n", r.Autoinstall)
		_, _ = fmt.Fprintf(stdout, "# --- terraform (%s)\n%s", r.Target, r.Terraform)
	default:
		_, _ = fmt.Fprintf(stderr, "--as %q is not kickstart, preseed, preseed-disks, autoinstall, terraform or json\n", *as)
		return 2
	}
	return 0
}
