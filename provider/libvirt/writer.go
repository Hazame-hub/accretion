package libvirt

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hazame-hub/accretion/provider"
	"github.com/hazame-hub/accretion/provider/seediso"
)

// The libvirt Writer: provider.Writer and provider.SeedRemover.
//
// Clone makes the boot disk as a volume in a storage pool, copied from the
// template volume (a full copy) or backed by it (a linked qcow2 overlay),
// then defines the domain in one request carrying the minted UUID and the
// owner mark. There is no window in which the machine exists under another
// identity: a domain is either defined with both or not at all.
//
// GuestInit writes the NoCloud seed as an ISO volume and puts it in the
// domain's CD-ROM drive, as the Proxmox provider does. Power starts, shuts
// down (forcing off after a grace period) and resumes. Delete removes the
// domain's disk volumes, the seeds it is told to, and the definition.

var (
	domainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
	cpuModel   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
)

// noCloudTime is the seed ISO's timestamp: fixed, so the same seed is the
// same bytes.
var noCloudTime = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

// shutdownGrace is how long Power(stopped) waits for the guest to shut down
// on ACPI before it forces the machine off.
var shutdownGrace = 2 * time.Minute

// pollEvery is how often a wait reads the domain's state.
var pollEvery = 2 * time.Second

// dhcpNetworkConfig is the seed's network config when the recipe gives none:
// DHCP on the first Ethernet card.
const dhcpNetworkConfig = `version: 2
ethernets:
  primary:
    match:
      name: "e*"
    dhcp4: true
`

// readDomain reads the definition and power state of the domain with uuid.
// absent is true when libvirt has no such domain.
func (s *session) readDomain(ctx context.Context, uuid string) (d domainXML, state string, absent bool, err error) {
	raw, err := s.virsh(ctx, "dumpxml", "--domain", uuid)
	if errors.Is(err, errNotFound) {
		return d, "", true, nil
	}
	if err != nil {
		return d, "", false, err
	}
	ds, err := parseDomains(raw)
	if err != nil || len(ds) != 1 {
		return d, "", false, fmt.Errorf("libvirt: the definition of %s could not be read: %v", uuid, err)
	}
	st, err := s.state(ctx, uuid)
	if errors.Is(err, errNotFound) {
		return d, "", true, nil
	}
	return ds[0], st, false, err
}

// state is the domain's power state: running, stopped, suspended or unknown.
func (s *session) state(ctx context.Context, uuid string) (string, error) {
	out, err := s.virsh(ctx, "-q", "domstate", "--domain", uuid)
	if err != nil {
		return "", err
	}
	switch strings.TrimSpace(string(out)) {
	case "running", "in shutdown", "blocked", "idle":
		return "running", nil
	case "shut off", "crashed":
		return "stopped", nil
	case "paused", "pmsuspended":
		return "suspended", nil
	}
	return "unknown", nil
}

// guard reads the machine at m.Ref and checks it is the one m names. It
// refuses (*provider.RefusedError, nothing sent) when the identity is
// unusable or another machine is there; absent is true when nothing is.
func (s *session) guard(ctx context.Context, m provider.Target) (d domainXML, state string, absent bool, err error) {
	want := provider.UUIDForms(m.ExpectUUID)
	if want == nil {
		return d, "", false, provider.Refused("libvirt: no usable expected SMBIOS UUID for %s; refusing to touch it", m.Ref.ID)
	}
	if m.Ref.Kind != provider.KindVM || provider.UUIDForms(m.Ref.ID) == nil {
		return d, "", false, provider.Refused("libvirt: %q is not a domain ref (a domain UUID)", m.Ref.ID)
	}
	d, state, absent, err = s.readDomain(ctx, strings.ToLower(m.Ref.ID))
	if err != nil || absent {
		return d, state, absent, err
	}
	if !sameUUID(d.UUID, want) {
		return d, state, false, provider.Refused("libvirt: the domain at %s carries UUID %s, not the expected %s; refusing to touch it",
			m.Ref.ID, d.UUID, m.ExpectUUID)
	}
	if m.Name != "" && d.Name != m.Name {
		return d, state, false, provider.Refused("libvirt: the domain at %s is named %q, not %q; refusing to touch it", m.Ref.ID, d.Name, m.Name)
	}
	if m.OwnerMark != "" && d.ownerMark() != m.OwnerMark {
		return d, state, false, provider.Refused("libvirt: the domain at %s does not carry the expected owner mark; refusing to touch it", m.Ref.ID)
	}
	return d, state, false, nil
}

func sameUUID(got string, want []string) bool {
	for _, g := range provider.UUIDForms(got) {
		for _, w := range want {
			if g == w {
				return true
			}
		}
	}
	return false
}

// volume is the part of a storage volume's definition Clone reads.
type volume struct {
	Capacity sizeXML `xml:"capacity"`
	Target   struct {
		Path   string `xml:"path"`
		Format struct {
			Type string `xml:"type,attr"`
		} `xml:"format"`
	} `xml:"target"`
}

// readVolume reads pool/vol; absent is true when there is no such volume.
func (s *session) readVolume(ctx context.Context, pool, vol string) (v volume, absent bool, err error) {
	raw, err := s.virsh(ctx, "vol-dumpxml", "--pool", pool, "--vol", vol)
	if errors.Is(err, errNotFound) {
		return v, true, nil
	}
	if err != nil {
		return v, false, err
	}
	if err := xml.Unmarshal(raw, &v); err != nil {
		return v, false, fmt.Errorf("libvirt: read volume %s/%s: %w", pool, vol, err)
	}
	return v, false, nil
}

// splitVolume reads a template or placement written as pool/volume.
func splitVolume(s string) (pool, vol string, ok bool) {
	pool, vol, ok = strings.Cut(s, "/")
	return pool, vol, ok && xmlName(pool) && xmlName(vol)
}

// domainType is kvm when the host offers KVM for x86_64 guests, qemu (plain
// emulation, slow) otherwise.
func (s *session) hostDomainType(ctx context.Context) (string, error) {
	if s.domainType != "" {
		return s.domainType, nil
	}
	raw, err := s.virsh(ctx, "capabilities")
	if err != nil {
		return "", err
	}
	s.domainType = "qemu"
	if strings.Contains(string(raw), "<domain type='kvm'") || strings.Contains(string(raw), `<domain type="kvm"`) {
		s.domainType = "kvm"
	}
	return s.domainType, nil
}

// diskVolume is the boot disk's volume name: the machine's name and its
// minted UUID, so a retry finds the volume its earlier attempt made and no
// other machine's.
func diskVolume(name, uuid string) string { return name + "-" + strings.ToLower(uuid) + ".qcow2" }

// Clone implements provider.Writer.
func (s *session) Clone(ctx context.Context, req provider.CloneRequest) (provider.Machine, error) {
	uuid := strings.ToLower(strings.TrimSpace(req.MintUUID))
	if provider.UUIDForms(uuid) == nil {
		return provider.Machine{}, provider.Refused("libvirt: clone needs a usable SMBIOS UUID to mint, got %q", req.MintUUID)
	}
	if strings.TrimSpace(req.OwnerMark) == "" {
		return provider.Machine{}, provider.Refused("libvirt: clone needs an owner mark")
	}
	if !domainName.MatchString(req.Name) {
		return provider.Machine{}, provider.Refused("libvirt: %q is not a domain name accrete makes: letters, digits, '.', '_' and '-', 63 at most", req.Name)
	}
	tpool, tvol, ok := splitVolume(req.Template.ID)
	if !ok {
		return provider.Machine{}, provider.Refused("libvirt: the template %q is not a volume written as POOL/VOLUME", req.Template.ID)
	}
	pool := req.Storage
	if pool == "" {
		pool = tpool
	}
	if !xmlName(pool) {
		return provider.Machine{}, provider.Refused("libvirt: %q is not a storage pool name", pool)
	}
	cores, mem := req.Shape.Cores, req.Shape.MemoryMB
	if cores <= 0 {
		cores = 1
	}
	if mem <= 0 {
		mem = 1024
	}
	if req.Shape.CPU != "" && !cpuModel.MatchString(req.Shape.CPU) {
		return provider.Machine{}, provider.Refused("libvirt: %q is not a CPU model name", req.Shape.CPU)
	}
	nicLines := req.Shape.NICs
	if len(nicLines) == 0 {
		nicLines = []string{"network=default"}
	}
	var nics []nicSpec
	for _, l := range nicLines {
		n, err := parseNIC(l)
		if err != nil {
			return provider.Machine{}, provider.Refused("libvirt: %v", err)
		}
		nics = append(nics, n)
	}

	// Made already, by an earlier attempt whose answer was lost?
	d, _, absent, err := s.readDomain(ctx, uuid)
	if err != nil {
		return provider.Machine{}, fmt.Errorf("libvirt: look for a domain with UUID %s: %w", uuid, err)
	}
	if !absent {
		if d.Name != req.Name || d.ownerMark() != req.OwnerMark {
			return provider.Machine{}, provider.Refused("libvirt: UUID %s is already the domain %q, which does not carry this clone's name and owner mark", uuid, d.Name)
		}
		return provider.Machine{Ref: provider.Ref{Kind: provider.KindVM, ID: uuid}, Identity: identityOf(d), Found: true}, nil
	}
	// A domain of the same name is somebody else's, or a machine this name
	// was built as before under another identity: never re-stamped.
	if out, err := s.virsh(ctx, "-q", "domuuid", "--domain", req.Name); err == nil {
		return provider.Machine{}, provider.Refused("libvirt: a domain named %q already exists, carrying UUID %s; refusing to define another",
			req.Name, strings.TrimSpace(string(out)))
	} else if !errors.Is(err, errNotFound) {
		return provider.Machine{}, fmt.Errorf("libvirt: look for a domain named %q: %w", req.Name, err)
	}

	tv, tabsent, err := s.readVolume(ctx, tpool, tvol)
	if err != nil {
		return provider.Machine{}, err
	}
	if tabsent {
		return provider.Machine{}, provider.Refused("libvirt: the template volume %s/%s does not exist", tpool, tvol)
	}
	format := tv.Target.Format.Type
	if format == "" {
		format = "raw"
	}
	vol := diskVolume(req.Name, uuid)
	have, vabsent, err := s.readVolume(ctx, pool, vol)
	if err != nil {
		return provider.Machine{}, err
	}
	diskFmt := format
	if !req.Full {
		diskFmt = "qcow2"
	}
	if vabsent {
		if err := s.makeDisk(ctx, req.Full, tpool, tvol, tv, pool, vol, format); err != nil {
			return provider.Machine{}, err
		}
		have, _, err = s.readVolume(ctx, pool, vol)
		if err != nil {
			return provider.Machine{}, err
		}
	} else if have.Target.Format.Type != "" {
		diskFmt = have.Target.Format.Type
	}
	if want := int64(req.Shape.DiskGB) << 30; want > have.Capacity.bytes() {
		if _, err := s.virsh(ctx, "vol-resize", "--pool", pool, "--vol", vol, "--capacity", strconv.FormatInt(want, 10)); err != nil {
			return provider.Machine{}, unknownAfter("libvirt: grow "+vol, err)
		}
	}
	if s.hooks.interruptNext {
		s.hooks.interruptNext = false
		return provider.Machine{}, &provider.OutcomeUnknownError{Op: "libvirt: define " + req.Name, Err: errors.New("interrupted (test)")}
	}

	typ, err := s.hostDomainType(ctx)
	if err != nil {
		return provider.Machine{}, err
	}
	def := newDomain{Type: typ, Name: req.Name, UUID: uuid, Owner: req.OwnerMark, MemoryMiB: mem, Cores: cores, CPU: req.Shape.CPU,
		DiskPool: pool, DiskVol: vol, DiskFmt: diskFmt, NICs: nics}
	if err := s.withFile(def.xml(), func(path string) error {
		_, err := s.virsh(ctx, "define", "--file", path)
		return err
	}); err != nil {
		return provider.Machine{}, unknownAfter("libvirt: define "+req.Name, err)
	}
	if s.hooks.loseNext {
		s.hooks.loseNext = false
		return provider.Machine{}, &provider.OutcomeUnknownError{Op: "libvirt: define " + req.Name, Err: errors.New("answer lost (test)")}
	}
	d, _, _, err = s.readDomain(ctx, uuid)
	if err != nil {
		return provider.Machine{}, unknownAfter("libvirt: read back "+req.Name, err)
	}
	return provider.Machine{Ref: provider.Ref{Kind: provider.KindVM, ID: uuid}, Identity: identityOf(d), Applied: true}, nil
}

// makeDisk makes the boot disk: a full copy of the template, or a qcow2
// overlay backed by it.
func (s *session) makeDisk(ctx context.Context, full bool, tpool, tvol string, tv volume, pool, vol, format string) error {
	switch {
	case full && pool == tpool:
		if _, err := s.virsh(ctx, "vol-clone", "--pool", tpool, "--vol", tvol, "--newname", vol); err != nil {
			return unknownAfter("libvirt: copy "+tvol, err)
		}
	case full:
		spec := fmt.Sprintf("<volume><name>%s</name><capacity unit='bytes'>%d</capacity><target><format type='%s'/></target></volume>",
			esc(vol), tv.Capacity.bytes(), esc(format))
		if err := s.withFile(spec, func(path string) error {
			_, err := s.virsh(ctx, "vol-create-from", "--pool", pool, "--file", path, "--inputpool", tpool, "--vol", tvol)
			return err
		}); err != nil {
			return unknownAfter("libvirt: copy "+tvol, err)
		}
	default:
		if tv.Target.Path == "" {
			return provider.Refused("libvirt: the template %s/%s has no path to back a linked clone with; clone it in full", tpool, tvol)
		}
		if _, err := s.virsh(ctx, "vol-create-as", "--pool", pool, "--name", vol, "--capacity", strconv.FormatInt(tv.Capacity.bytes(), 10),
			"--format", "qcow2", "--backing-vol", tv.Target.Path, "--backing-vol-format", format); err != nil {
			return unknownAfter("libvirt: make "+vol, err)
		}
	}
	return nil
}

// withFile writes content to a temporary file that is removed afterwards:
// virsh reads definitions and uploads from local files and sends them over
// its connection, so this works for a remote host too.
func (s *session) withFile(content string, do func(path string) error) error {
	f, err := os.CreateTemp("", "accrete-libvirt-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return do(f.Name())
}

func identityOf(d domainXML) provider.Identity {
	var macs []string
	for _, n := range d.Devices.Interfaces {
		macs = append(macs, n.MAC.Address)
	}
	return provider.Identity{SMBIOSUUID: strings.ToLower(d.UUID), MACs: provider.NormalizeMACs(macs), IPs: []string{}}
}

// seedVolume is the volume a seed is kept as: a function of the instance
// id, so a retry and a removal name the same seed.
func seedVolume(instanceID string) string {
	return "accrete-" + strings.ToLower(instanceID) + ".iso"
}

// cdrom is the domain's first CD-ROM drive, nil when it has none.
func (d domainXML) cdrom() *diskXML {
	for i := range d.Devices.Disks {
		if d.Devices.Disks[i].Device == "cdrom" {
			return &d.Devices.Disks[i]
		}
	}
	return nil
}

// GuestInit implements provider.Writer.
func (s *session) GuestInit(ctx context.Context, m provider.Target, seed provider.Seed) (provider.Placement, error) {
	d, _, absent, err := s.guard(ctx, m)
	if err != nil {
		return provider.Placement{}, err
	}
	if absent {
		return provider.Placement{}, provider.Refused("libvirt: nothing at %s", m.Ref.ID)
	}
	pool := seed.Storage
	if pool == "" {
		pool = "default"
	}
	if provider.UUIDForms(seed.InstanceID) == nil && !xmlName(seed.InstanceID) || !xmlName(pool) {
		return provider.Placement{}, provider.Refused("libvirt: a seed needs a storage pool and an instance id that make a plain volume name")
	}
	vol := seedVolume(seed.InstanceID)
	pl := provider.Placement{Volume: pool + "/" + vol, Storage: pool}
	cd := d.cdrom()
	if cd == nil {
		return provider.Placement{}, provider.Refused("libvirt: %s has no CD-ROM drive to carry its seed", d.Name)
	}
	pl.Drive = cd.Target.Dev

	v, vabsent, err := s.readVolume(ctx, pool, vol)
	if err != nil {
		return provider.Placement{}, err
	}
	if vabsent {
		network := seed.NetworkConfig
		if network == nil {
			network = []byte(dhcpNetworkConfig)
		} else if network, err = fillMACs(network, d); err != nil {
			return provider.Placement{}, provider.Refused("%v", err)
		}
		iso, err := seediso.BuildNoCloudISO(map[string][]byte{
			"user-data": seed.UserData, "meta-data": seed.MetaData, "network-config": network,
		}, noCloudTime)
		if err != nil {
			return provider.Placement{}, err
		}
		if _, err := s.virsh(ctx, "vol-create-as", "--pool", pool, "--name", vol, "--capacity", strconv.Itoa(len(iso)), "--format", "raw"); err != nil {
			return provider.Placement{}, unknownAfter("libvirt: make seed "+vol, err)
		}
		if err := s.withFile(string(iso), func(path string) error {
			_, err := s.virsh(ctx, "vol-upload", "--pool", pool, "--vol", vol, "--file", path)
			return err
		}); err != nil {
			return provider.Placement{}, unknownAfter("libvirt: upload seed "+vol, err)
		}
		if v, _, err = s.readVolume(ctx, pool, vol); err != nil {
			return provider.Placement{}, err
		}
		pl.Applied = true
	}
	if v.Target.Path == "" {
		return provider.Placement{}, fmt.Errorf("libvirt: the seed %s/%s has no path to put in the drive", pool, vol)
	}
	if cd.source() != v.Target.Path {
		args := []string{"change-media", "--domain", strings.ToLower(d.UUID), "--path", cd.Target.Dev, "--source", v.Target.Path, "--config"}
		if cd.source() == "" {
			args = append(args, "--insert")
		} else {
			args = append(args, "--update", "--force")
		}
		if _, err := s.virsh(ctx, args...); err != nil {
			return provider.Placement{}, unknownAfter("libvirt: insert seed "+vol, err)
		}
		pl.Applied = true
	}
	return pl, nil
}

// fillMACs puts each card's MAC where the network config names it as
// {{accrete.mac.netN}}, so the config can match cards by MAC.
func fillMACs(network []byte, d domainXML) ([]byte, error) {
	out := string(network)
	for i := 0; i <= 3; i++ {
		ph := fmt.Sprintf("{{accrete.mac.net%d}}", i)
		if !strings.Contains(out, ph) {
			continue
		}
		if i >= len(d.Devices.Interfaces) || d.Devices.Interfaces[i].MAC.Address == "" {
			return nil, fmt.Errorf("libvirt: card net%d has no MAC on the domain, so its network config cannot name it", i)
		}
		out = strings.ReplaceAll(out, ph, strings.ToLower(d.Devices.Interfaces[i].MAC.Address))
	}
	return []byte(out), nil
}

// Power implements provider.Writer. Stopping asks the guest over ACPI and
// forces the machine off when it has not stopped after shutdownGrace.
func (s *session) Power(ctx context.Context, m provider.Target, want provider.PowerState) (provider.PowerResult, error) {
	d, state, absent, err := s.guard(ctx, m)
	if err != nil {
		return provider.PowerResult{}, err
	}
	if absent {
		return provider.PowerResult{}, provider.Refused("libvirt: nothing at %s", m.Ref.ID)
	}
	uuid := strings.ToLower(d.UUID)
	switch want {
	case provider.PowerRunning:
		switch state {
		case "running":
			return provider.PowerResult{State: provider.PowerRunning}, nil
		case "suspended":
			_, err = s.virsh(ctx, "resume", "--domain", uuid)
		default:
			_, err = s.virsh(ctx, "start", "--domain", uuid)
		}
		if err != nil {
			return provider.PowerResult{}, unknownAfter("libvirt: start "+d.Name, err)
		}
		return provider.PowerResult{State: provider.PowerRunning, Applied: true}, nil
	case provider.PowerStopped:
		if state == "stopped" {
			return provider.PowerResult{State: provider.PowerStopped}, nil
		}
		if state == "running" {
			if _, err := s.virsh(ctx, "shutdown", "--domain", uuid); err != nil && !errors.Is(err, errNotRunning) {
				return provider.PowerResult{}, unknownAfter("libvirt: shut down "+d.Name, err)
			}
			if stopped, err := s.awaitStopped(ctx, uuid, shutdownGrace); err != nil {
				return provider.PowerResult{}, unknownAfter("libvirt: shut down "+d.Name, err)
			} else if stopped {
				return provider.PowerResult{State: provider.PowerStopped, Applied: true}, nil
			}
		}
		if err := s.forceOff(ctx, uuid); err != nil {
			return provider.PowerResult{}, unknownAfter("libvirt: force off "+d.Name, err)
		}
		return provider.PowerResult{State: provider.PowerStopped, Applied: true}, nil
	}
	return provider.PowerResult{}, provider.Refused("libvirt: power state %q is not running or stopped", want)
}

// errNotRunning matches virsh refusing a shutdown or destroy of a domain
// that already stopped.
var errNotRunning = notRunning{}

type notRunning struct{}

func (notRunning) Error() string { return "domain is not running" }

func (e *virshError) notRunning() bool {
	return strings.Contains(strings.ToLower(e.msg), "domain is not running")
}

func (s *session) forceOff(ctx context.Context, uuid string) error {
	_, err := s.virsh(ctx, "destroy", "--domain", uuid)
	var ve *virshError
	if errors.As(err, &ve) && ve.notRunning() {
		return nil
	}
	return err
}

// awaitStopped polls until the domain is stopped or the wait is over.
func (s *session) awaitStopped(ctx context.Context, uuid string, wait time.Duration) (bool, error) {
	deadline := time.Now().Add(wait)
	for {
		st, err := s.state(ctx, uuid)
		if err != nil {
			return false, err
		}
		if st == "stopped" {
			return true, nil
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

// checkPlacements refuses a placement that is not the seed of the machine
// minted uuid.
func checkPlacements(pls []provider.Placement, uuid string) error {
	want := "/" + seedVolume(uuid)
	for _, p := range pls {
		if _, _, ok := splitVolume(p.Volume); !ok || !strings.HasSuffix(p.Volume, want) {
			return provider.Refused("libvirt: %q is not the seed of the machine minted %s; refusing to remove it", p.Volume, uuid)
		}
	}
	return nil
}

func (s *session) deleteVolume(ctx context.Context, pool, vol string) error {
	_, err := s.virsh(ctx, "vol-delete", "--pool", pool, "--vol", vol)
	if errors.Is(err, errNotFound) {
		return nil
	}
	return unknownAfter("libvirt: delete volume "+pool+"/"+vol, err)
}

// Delete implements provider.Writer. It removes the domain's disks (its
// device="disk" drives, never a CD-ROM or a shareable disk), the placements
// it is given, and the definition with its NVRAM, managed save and snapshot
// metadata. Disks go first, so an interrupted delete leaves a definition a
// retry finds, never disks nobody can trace.
func (s *session) Delete(ctx context.Context, m provider.Target, opts provider.DeleteOptions) (provider.Deleted, error) {
	if err := checkPlacements(opts.RemovePlacements, strings.ToLower(m.ExpectUUID)); err != nil {
		return provider.Deleted{}, err
	}
	d, state, absent, err := s.guard(ctx, m)
	if err != nil {
		return provider.Deleted{}, err
	}
	removeSeeds := func() error {
		for _, p := range opts.RemovePlacements {
			pool, vol, _ := splitVolume(p.Volume)
			if err := s.deleteVolume(ctx, pool, vol); err != nil {
				return err
			}
		}
		return nil
	}
	if absent {
		if err := removeSeeds(); err != nil {
			return provider.Deleted{}, err
		}
		return provider.Deleted{AlreadyAbsent: true, RemovedRef: m.Ref}, nil
	}
	uuid := strings.ToLower(d.UUID)
	// Every disk is resolved to a pool volume before anything is sent: a
	// disk outside every pool is not deleted behind the operator's back.
	type pv struct{ pool, vol string }
	var disks []pv
	for _, dk := range d.Devices.Disks {
		if dk.Device != "disk" || dk.Shareable != nil || dk.ReadOnly != nil || dk.Source == nil {
			continue
		}
		switch {
		case dk.Source.Pool != "" && dk.Source.Volume != "":
			disks = append(disks, pv{dk.Source.Pool, dk.Source.Volume})
		case dk.Source.File != "":
			out, err := s.virsh(ctx, "-q", "vol-pool", "--vol", dk.Source.File)
			if err != nil {
				return provider.Deleted{}, provider.Refused("libvirt: %s's disk %s is in no storage pool, so accrete cannot delete it; "+
					"add its directory as a pool or remove the disk first", d.Name, dk.Source.File)
			}
			disks = append(disks, pv{strings.TrimSpace(string(out)), dk.Source.File})
		default:
			return provider.Deleted{}, provider.Refused("libvirt: %s's disk %s is a device, which accrete does not delete", d.Name, dk.Target.Dev)
		}
	}
	if state != "stopped" {
		if !opts.StopFirst {
			return provider.Deleted{}, provider.Refused("libvirt: %s is %s; a running machine is not deleted", d.Name, state)
		}
		if err := s.forceOff(ctx, uuid); err != nil {
			return provider.Deleted{}, unknownAfter("libvirt: force off "+d.Name, err)
		}
	}
	for _, v := range disks {
		if err := s.deleteVolume(ctx, v.pool, v.vol); err != nil {
			return provider.Deleted{}, err
		}
	}
	if err := removeSeeds(); err != nil {
		return provider.Deleted{}, err
	}
	_, err = s.virsh(ctx, "undefine", "--domain", uuid, "--nvram", "--managed-save", "--snapshots-metadata", "--checkpoints-metadata")
	if errors.Is(err, errNotFound) {
		err = nil
	}
	if err != nil {
		return provider.Deleted{}, unknownAfter("libvirt: undefine "+d.Name, err)
	}
	return provider.Deleted{RemovedRef: m.Ref}, nil
}

// RemoveSeed implements provider.SeedRemover: the seed is ejected from the
// machine's drive and its volume deleted. Idempotent.
func (s *session) RemoveSeed(ctx context.Context, m provider.Target, pl provider.Placement) error {
	if err := checkPlacements([]provider.Placement{pl}, strings.ToLower(m.ExpectUUID)); err != nil {
		return err
	}
	d, state, absent, err := s.guard(ctx, m)
	if err != nil {
		return err
	}
	pool, vol, _ := splitVolume(pl.Volume)
	if !absent {
		v, vabsent, err := s.readVolume(ctx, pool, vol)
		if err != nil {
			return err
		}
		for _, dk := range d.Devices.Disks {
			if dk.Device != "cdrom" || dk.source() == "" || vabsent || dk.source() != v.Target.Path {
				continue
			}
			args := []string{"change-media", "--domain", strings.ToLower(d.UUID), "--path", dk.Target.Dev, "--eject", "--config"}
			if state == "running" {
				args = append(args, "--live", "--force")
			}
			if _, err := s.virsh(ctx, args...); err != nil {
				return unknownAfter("libvirt: eject seed "+vol, err)
			}
		}
	}
	return s.deleteVolume(ctx, pool, vol)
}
