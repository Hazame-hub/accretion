package libvirt

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/hazame-hub/accretion/provider"
)

// Resize implements provider.Resizer. vCPUs and memory are set in the
// persistent definition, which a running machine takes at its next start;
// with want.Restart a running machine is shut down (forced off after the
// grace period) and started again. The boot disk only grows: live through
// QEMU when the machine runs, on the volume when it is stopped.
func (s *session) Resize(ctx context.Context, m provider.Target, want provider.Size) (provider.Resized, error) {
	d, state, absent, err := s.guard(ctx, m)
	if err != nil {
		return provider.Resized{}, err
	}
	if absent {
		return provider.Resized{}, provider.Refused("libvirt: nothing at %s", m.Ref.ID)
	}
	uuid := strings.ToLower(d.UUID)
	// Sizes are compared with the persistent definition, which is what a
	// set changes: a running domain's live size may already differ from it.
	live := d
	if raw, err := s.virsh(ctx, "dumpxml", "--domain", uuid, "--inactive"); err != nil {
		return provider.Resized{}, err
	} else if ds, err := parseDomains(raw); err != nil || len(ds) != 1 {
		return provider.Resized{}, fmt.Errorf("libvirt: the definition of %s could not be read: %v", d.Name, err)
	} else {
		d = ds[0]
	}
	var res provider.Resized
	needsRestart := false
	if state != "stopped" && (live.VCPU != d.VCPU || live.Memory.bytes() != d.Memory.bytes()) {
		// Already set and waiting for the next start.
		needsRestart = true
	}
	if want.Cores > 0 && int(d.VCPU) != want.Cores {
		n := strconv.Itoa(want.Cores)
		if _, err := s.virsh(ctx, "setvcpus", "--domain", uuid, "--count", n, "--config", "--maximum"); err != nil {
			return res, unknownAfter("libvirt: set vCPUs of "+d.Name, err)
		}
		if _, err := s.virsh(ctx, "setvcpus", "--domain", uuid, "--count", n, "--config"); err != nil {
			return res, unknownAfter("libvirt: set vCPUs of "+d.Name, err)
		}
		res.Applied, needsRestart = true, true
	}
	if want.MemoryMB > 0 && d.Memory.bytes() != int64(want.MemoryMB)<<20 {
		kib := strconv.FormatInt(int64(want.MemoryMB)<<10, 10)
		if _, err := s.virsh(ctx, "setmaxmem", "--domain", uuid, "--size", kib, "--config"); err != nil {
			return res, unknownAfter("libvirt: set memory of "+d.Name, err)
		}
		if _, err := s.virsh(ctx, "setmem", "--domain", uuid, "--size", kib, "--config"); err != nil {
			return res, unknownAfter("libvirt: set memory of "+d.Name, err)
		}
		res.Applied, needsRestart = true, true
	}
	if want.DiskGB > 0 {
		grew, err := s.growBootDisk(ctx, d, state, int64(want.DiskGB)<<30)
		if err != nil {
			return res, err
		}
		res.Applied = res.Applied || grew
	}
	if needsRestart && state != "stopped" {
		if !want.Restart {
			res.Pending = true
			return res, nil
		}
		if _, err := s.Power(ctx, m, provider.PowerStopped); err != nil {
			return res, err
		}
		if _, err := s.Power(ctx, m, provider.PowerRunning); err != nil {
			return res, err
		}
		res.Restarted = true
	}
	return res, nil
}

// growBootDisk grows the first disk to at least size bytes.
func (s *session) growBootDisk(ctx context.Context, d domainXML, state string, size int64) (bool, error) {
	var boot *diskXML
	for i := range d.Devices.Disks {
		if d.Devices.Disks[i].Device == "disk" {
			boot = &d.Devices.Disks[i]
			break
		}
	}
	if boot == nil || boot.Source == nil {
		return false, provider.Refused("libvirt: %s has no boot disk to grow", d.Name)
	}
	uuid := strings.ToLower(d.UUID)
	out, err := s.virsh(ctx, "domblkinfo", "--domain", uuid, boot.Target.Dev)
	if err != nil {
		return false, err
	}
	var have int64
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "Capacity" {
			have, _ = strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		}
	}
	if have >= size {
		return false, nil
	}
	if state == "running" {
		_, err = s.virsh(ctx, "blockresize", "--domain", uuid, "--path", boot.Target.Dev, "--size", strconv.FormatInt(size, 10)+"B")
	} else if boot.Source.Pool != "" {
		_, err = s.virsh(ctx, "vol-resize", "--pool", boot.Source.Pool, "--vol", boot.Source.Volume, "--capacity", strconv.FormatInt(size, 10))
	} else {
		_, err = s.virsh(ctx, "vol-resize", "--vol", boot.Source.File, "--capacity", strconv.FormatInt(size, 10))
	}
	if err != nil {
		return false, unknownAfter("libvirt: grow the disk of "+d.Name, err)
	}
	return true, nil
}
