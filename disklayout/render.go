package disklayout

import "fmt"

// Rendering is every file a layout renders to, for one target: what a
// designer previews and what `accrete layout render` prints.
type Rendering struct {
	Target  string   `json:"target"`
	Devices []string `json:"devices"`
	// MinDiskGB is each disk's size in GiB: SizeGB, or the least the layout
	// needs.
	MinDiskGB []int    `json:"min_disk_gb"`
	Mounts    []string `json:"mounts"`
	Kickstart string   `json:"kickstart"`
	// Preseed holds the partman answers; PreseedError says why a layout has
	// none (Debian partitions only its first disk itself).
	Preseed            string   `json:"preseed,omitempty"`
	PreseedDisksScript string   `json:"preseed_disks_script,omitempty"`
	PreseedPackages    []string `json:"preseed_packages,omitempty"`
	PreseedError       string   `json:"preseed_error,omitempty"`
	Autoinstall        string   `json:"autoinstall"`
	Terraform          string   `json:"terraform"`
}

// Render renders the layout for a target (proxmox, libvirt or vsphere). A
// layout the Debian installer cannot do is still rendered for the others,
// with PreseedError saying why.
func (s Spec) Render(target, name string) (Rendering, error) {
	if err := s.Validate(); err != nil {
		return Rendering{}, err
	}
	first, err := FirstDevice(target)
	if err != nil {
		return Rendering{}, err
	}
	devs, err := s.Devices(first)
	if err != nil {
		return Rendering{}, err
	}
	r := Rendering{Target: target, Devices: devs, MinDiskGB: s.MinDiskGB(), Mounts: s.Mounts()}
	if r.Kickstart, err = s.Kickstart(devs); err != nil {
		return Rendering{}, fmt.Errorf("kickstart: %w", err)
	}
	if p, err := s.Preseed(devs); err != nil {
		r.PreseedError = err.Error()
	} else {
		r.Preseed, r.PreseedDisksScript, r.PreseedPackages = p.Lines, p.DisksScript, p.Packages
	}
	if r.Autoinstall, err = s.Autoinstall(devs); err != nil {
		return Rendering{}, fmt.Errorf("autoinstall: %w", err)
	}
	if r.Terraform, err = s.Terraform(target, name); err != nil {
		return Rendering{}, fmt.Errorf("terraform: %w", err)
	}
	return r, nil
}
