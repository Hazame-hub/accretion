package libvirt

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/hazame-hub/accretion/plan"
	"github.com/hazame-hub/accretion/provider"
)

// Declare implements provider.Declarer: every domain on the host described
// as provision-libvirt-vm inputs, for accrete init --from-cluster. It sends
// reads only.
//
// The cloud image a machine came from is read where the disk still shows
// it: a qcow2 overlay names its backing volume, which is then the template,
// with linked_clone set. A full copy keeps no link, so template is left for
// the operator to fill in, never guessed.
func (s *session) Declare(ctx context.Context) ([]provider.Declared, error) {
	resources, err := s.Discover(ctx)
	if err != nil && len(resources) == 0 {
		return nil, err
	}
	var out []provider.Declared
	for _, r := range resources {
		if r.Ref.Kind != provider.KindVM {
			continue
		}
		out = append(out, s.declare(ctx, r))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, err
}

func (s *session) declare(ctx context.Context, r provider.Resource) provider.Declared {
	d := provider.Declared{Ref: r.Ref, Name: r.Name, State: r.State, SMBIOSUUID: r.Identity.SMBIOSUUID, Blueprint: BuildableBlueprint}
	switch {
	case provider.UUIDForms(d.SMBIOSUUID) == nil:
		d.Skip = "it carries no usable UUID, so a record could not tell it from another domain later"
		return d
	case !domainName.MatchString(r.Name):
		d.Skip = fmt.Sprintf("its name %q is not one the blueprint's hostname takes (letters, digits, '.', '_', '-')", r.Name)
		return d
	}
	var raw rawDomain
	_ = json.Unmarshal(r.Raw, &raw)

	obsRaw, _ := json.Marshal(provider.Observation{Facts: r.Facts, Memory: r.Memory, State: r.State})
	obs, _ := plan.ObservedFromProvider(obsRaw)
	in := map[string]any{"hostname": r.Name}
	if v, ok := obs.Values[plan.ObservedCPUCores]; ok {
		in["cores"] = int(math.Round(v))
	}
	if v, ok := obs.Values[plan.ObservedMemoryMiB]; ok {
		in["memory_mb"] = int(math.Round(v))
	}
	if v, ok := obs.Values[plan.ObservedBootDiskGiB]; ok {
		in["disk_gb"] = int(math.Floor(v))
	} else if len(r.Facts.Disks) > 1 {
		d.Notes = append(d.Notes, "it has several disks; only the boot disk is declared, and a rebuild would make that one only")
	}
	if raw.CPUMode == "custom" && raw.CPUModel != "" {
		in["cpu"] = raw.CPUModel
	} else if raw.CPUMode != "" && raw.CPUMode != "host-model" {
		d.Notes = append(d.Notes, fmt.Sprintf("its CPU mode is %s; a rebuild would use host-model", raw.CPUMode))
	}
	for i, nic := range raw.NICs {
		if i > 3 {
			d.Notes = append(d.Notes, "it has more than four cards; only the first four are declared")
			break
		}
		in[fmt.Sprintf("net%d", i)] = nic
	}
	if len(raw.NICs) == 0 {
		in["net0"] = ""
		d.Notes = append(d.Notes, "it has no network card")
	}

	var boot *rawDisk
	for i := range raw.Disks {
		if raw.Disks[i].Device == "disk" {
			boot = &raw.Disks[i]
			break
		}
	}
	d.Unread = map[string]string{}
	switch {
	case boot == nil:
		d.Unread["template"] = "it has no disk"
	default:
		pool, vol, inPool := s.poolVolume(ctx, boot.Source)
		if inPool {
			in["storage_pool"] = pool
		} else {
			d.Notes = append(d.Notes, fmt.Sprintf("its boot disk %s is in no storage pool, so accrete could not delete it on destroy", boot.Source))
		}
		backing := ""
		if inPool {
			backing = s.backingOf(ctx, pool, vol)
		}
		if backing != "" {
			in["template"] = backing
			in["linked_clone"] = true
		} else {
			d.Unread["template"] = "its boot disk is a full copy, which keeps no link to the image it came from"
		}
	}
	if len(d.Unread) == 0 {
		d.Unread = nil
	}
	d.Inputs = in
	return d
}

// poolVolume finds the pool and volume name of a disk source written as
// pool/volume or as a path.
func (s *session) poolVolume(ctx context.Context, source string) (pool, vol string, ok bool) {
	if p, v, ok := splitVolume(source); ok && !strings.HasPrefix(source, "/") {
		return p, v, true
	}
	if source == "" {
		return "", "", false
	}
	out, err := s.virsh(ctx, "-q", "vol-pool", "--vol", source)
	if err != nil {
		return "", "", false
	}
	name, err := s.virsh(ctx, "-q", "vol-name", "--vol", source)
	if err != nil {
		return "", "", false
	}
	pool, vol = strings.TrimSpace(string(out)), strings.TrimSpace(string(name))
	return pool, vol, xmlName(pool) && vol != ""
}

// backingOf is the pool/volume a qcow2 volume is an overlay of, "" when it
// is none or the backing file is in no pool.
func (s *session) backingOf(ctx context.Context, pool, vol string) string {
	raw, err := s.virsh(ctx, "vol-dumpxml", "--pool", pool, "--vol", vol)
	if err != nil {
		return ""
	}
	var v struct {
		Backing struct {
			Path string `xml:"path"`
		} `xml:"backingStore"`
	}
	if xml.Unmarshal(raw, &v) != nil || v.Backing.Path == "" {
		return ""
	}
	bp, bv, ok := s.poolVolume(ctx, v.Backing.Path)
	if !ok || !xmlName(bv) {
		return ""
	}
	return bp + "/" + bv
}
