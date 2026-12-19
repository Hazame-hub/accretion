// Package libvirt is Accretion's second provider: KVM/QEMU machines on a
// libvirt host, reached with virsh over a local socket (qemu:///system) or
// SSH (qemu+ssh://user@host/system).
//
// It exists to prove the engine is not tied to Proxmox: the planner, the
// manifest, the state and the apply loop are unchanged, and everything this
// package knows about libvirt stays in this package.
//
// Identity works as on Proxmox. A machine accrete builds is defined with the
// minted UUID as its domain UUID, which QEMU hands the guest as its SMBIOS
// system UUID, and with accrete's owner mark in the domain's metadata. Every
// verb checks the UUID at the ref before it sends a change.
package libvirt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/hazame-hub/accretion/provider"
)

// Provider is the libvirt provider.
type Provider struct {
	runner Runner
	// hooks lets a test interrupt a clone; nil outside tests.
	hooks *hooks
}

// hooks are the faults the write contract asks a provider's test to inject.
type hooks struct {
	interruptNext, loseNext bool
}

// New returns the provider that drives the virsh on PATH.
func New() Provider { return Provider{runner: Virsh{}} }

// NewWithRunner returns a provider that runs virsh commands through r: a
// test's fake, or a virsh at another path.
func NewWithRunner(r Runner) Provider { return Provider{runner: r} }

// Connect implements provider.Provider. It does not dial: the first call
// finds out whether the host answers. The endpoint is the libvirt URI. The
// token is unused: libvirt's credential is the operator's SSH key or the
// socket's permissions.
func (p Provider) Connect(_ context.Context, cfg provider.Config) (provider.Session, error) {
	uri := strings.TrimSpace(cfg.Endpoint)
	if uri == "" {
		return nil, errors.New("the endpoint is required: a libvirt URI such as qemu:///system or qemu+ssh://user@host/system")
	}
	if strings.ContainsAny(uri, " \t\n'\";") {
		return nil, errors.New("the endpoint is not a libvirt URI")
	}
	r := p.runner
	if r == nil {
		r = Virsh{}
	}
	h := p.hooks
	if h == nil {
		h = &hooks{}
	}
	return &session{uri: uri, run: r, hooks: h}, nil
}

type session struct {
	uri string
	run Runner
	// domainType is kvm or qemu, read once from the host's capabilities.
	domainType string
	hooks      *hooks
}

func (s *session) virsh(ctx context.Context, args ...string) ([]byte, error) {
	return s.run.Run(ctx, s.uri, args...)
}

var capabilities = provider.Capabilities{
	Kinds:      []provider.Kind{provider.KindHost, provider.KindVM, provider.KindStorage, provider.KindNetwork},
	GuestUUID:  true,
	GuestMACs:  true,
	Hierarchy:  true,
	PowerState: true,
	Memory:     true,
	Write: provider.WriteCapabilities{Clone: true, GuestInit: true, Power: true, Delete: true,
		MintUUID: true, OwnerMark: true, GracefulShutdown: true, GrowDisk: true},
}

// Capabilities implements provider.Session.
func (s *session) Capabilities(context.Context) (provider.Capabilities, error) {
	return capabilities, nil
}

// Close implements provider.Session. Every virsh call is its own connection,
// so there is nothing to close.
func (s *session) Close() error { return nil }

// Describe implements provider.Session: the Discover row's facts.
func (s *session) Describe(ctx context.Context, ref provider.Ref) (provider.Facts, error) {
	rs, err := s.Discover(ctx)
	for _, r := range rs {
		if r.Ref == ref {
			return r.Facts, nil
		}
	}
	if err != nil {
		return provider.Facts{}, err
	}
	return provider.Facts{}, fmt.Errorf("%s %s is not on the host", ref.Kind, ref.ID)
}

// Discover implements provider.Session: the host, its domains, its storage
// pools and its networks. A domain that could not be read is left out and
// named in the error, which a caller treats as an incomplete listing.
func (s *session) Discover(ctx context.Context) ([]provider.Resource, error) {
	hostOut, err := s.virsh(ctx, "-q", "hostname")
	if err != nil {
		return nil, err
	}
	host := strings.TrimSpace(string(hostOut))
	hostRef := provider.Ref{Kind: provider.KindHost, ID: host}
	out := []provider.Resource{{Ref: hostRef, Name: host, State: "running", Tags: []string{}, Identity: emptyIdentity(),
		Facts: emptyFacts(), Raw: json.RawMessage(`{}`)}}

	states, err := s.states(ctx)
	if err != nil {
		return out, err
	}
	var errs []string
	uuids := make([]string, 0, len(states))
	for u := range states {
		uuids = append(uuids, u)
	}
	sort.Strings(uuids)
	domains, err := s.domains(ctx, uuids)
	if err != nil {
		errs = append(errs, err.Error())
	}
	for _, u := range uuids {
		d, ok := domains[u]
		if !ok {
			errs = append(errs, fmt.Sprintf("domain %s could not be read", u))
			continue
		}
		out = append(out, d.resource(hostRef, states[u]))
	}

	for _, kind := range []struct {
		cmd  string
		kind provider.Kind
	}{{"pool-list", provider.KindStorage}, {"net-list", provider.KindNetwork}} {
		names, err := s.virsh(ctx, "-q", kind.cmd, "--all", "--name")
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		for _, n := range strings.Fields(string(names)) {
			out = append(out, provider.Resource{Ref: provider.Ref{Kind: kind.kind, ID: n}, Name: n, Parent: &hostRef,
				State: "unknown", Tags: []string{}, Identity: emptyIdentity(), Facts: emptyFacts(), Raw: json.RawMessage(`{}`)})
		}
	}
	if len(errs) > 0 {
		return out, fmt.Errorf("the listing is incomplete: %s", strings.Join(errs, "; "))
	}
	return out, nil
}

func emptyIdentity() provider.Identity {
	return provider.Identity{MACs: []string{}, IPs: []string{}}
}

func emptyFacts() provider.Facts {
	return provider.Facts{Disks: []provider.Disk{}, NetworkInterfaces: []provider.Interface{}}
}

// states lists every domain's UUID with its power state, in one virsh call.
func (s *session) states(ctx context.Context) (map[string]string, error) {
	const mark = "@@ACCRETE-STATE "
	batch := []string{}
	for _, st := range []string{"all", "running", "paused", "other"} {
		flag := "--state-" + st
		if st == "all" {
			flag = "--all"
		}
		batch = append(batch, "echo "+mark+st, "list --uuid "+flag)
	}
	raw, err := s.virsh(ctx, strings.Join(batch, "; "))
	if err != nil {
		return nil, err
	}
	states := map[string]string{}
	cur := ""
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, mark) {
			cur = strings.TrimPrefix(line, mark)
			continue
		}
		u := strings.ToLower(line)
		if provider.UUIDForms(u) == nil && u != "" {
			continue
		}
		if u == "" {
			continue
		}
		switch cur {
		case "all":
			states[u] = "stopped"
		case "running":
			states[u] = "running"
		case "paused":
			states[u] = "suspended"
		case "other":
			states[u] = "unknown"
		}
	}
	if _, ok := states[""]; ok {
		delete(states, "")
	}
	return states, nil
}

// domain is one domain's definition with its disk sizes.
type domain struct {
	domainXML
	sizes map[string]uint64
	// next is the persistent definition, which a running domain takes at
	// its next start; nil when it could not be read.
	next *domainXML
}

// domains reads the definitions and disk sizes of uuids in one virsh call.
func (s *session) domains(ctx context.Context, uuids []string) (map[string]domain, error) {
	out := map[string]domain{}
	if len(uuids) == 0 {
		return out, nil
	}
	const xmlMark, blkMark, cfgMark = "@@ACCRETE-XML ", "@@ACCRETE-BLK ", "@@ACCRETE-CFG "
	var batch []string
	for _, u := range uuids {
		batch = append(batch, "echo "+xmlMark+u, "dumpxml --domain "+u, "echo "+blkMark+u, "domblkinfo --domain "+u+" --all",
			"echo "+cfgMark+u, "dumpxml --domain "+u+" --inactive")
	}
	raw, err := s.virsh(ctx, strings.Join(batch, "; "))
	if err != nil && len(raw) == 0 {
		return out, err
	}
	sections := map[string]*strings.Builder{}
	key := ""
	for _, line := range strings.SplitAfter(string(raw), "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, xmlMark) || strings.HasPrefix(t, blkMark) || strings.HasPrefix(t, cfgMark) {
			key = t
			sections[key] = &strings.Builder{}
			continue
		}
		if key != "" {
			sections[key].WriteString(line)
		}
	}
	for _, u := range uuids {
		x, ok := sections[xmlMark+u]
		if !ok {
			continue
		}
		ds, perr := parseDomains([]byte(x.String()))
		if perr != nil || len(ds) != 1 || !strings.EqualFold(ds[0].UUID, u) {
			continue
		}
		d := domain{domainXML: ds[0]}
		if b, ok := sections[blkMark+u]; ok {
			d.sizes = blkSizes(b.String())
		}
		if c, ok := sections[cfgMark+u]; ok {
			if cs, err := parseDomains([]byte(c.String())); err == nil && len(cs) == 1 {
				d.next = &cs[0]
			}
		}
		out[u] = d
	}
	return out, nil
}

// resource normalises a domain.
func (d domain) resource(host provider.Ref, state string) provider.Resource {
	uuid := strings.ToLower(d.UUID)
	macs := []string{}
	ifaces := []provider.Interface{}
	for i, n := range d.Devices.Interfaces {
		mac := strings.ToLower(n.MAC.Address)
		macs = append(macs, mac)
		name := n.Target.Dev
		if name == "" {
			name = fmt.Sprintf("net%d", i)
		}
		ifaces = append(ifaces, provider.Interface{Name: name, HardwareAddr: mac, Addresses: []string{}})
	}
	disks := []provider.Disk{}
	for _, dk := range d.Devices.Disks {
		if dk.Device != "" && dk.Device != "disk" {
			continue
		}
		disks = append(disks, provider.Disk{Total: d.sizes[dk.Target.Dev]})
	}
	mem := provider.MemoryAllocation{MaxBytes: d.Memory.bytes(), CurrentBytes: d.CurrentMemory.bytes(),
		Balloon: d.Devices.MemBalloon != nil && d.Devices.MemBalloon.Model != "none"}
	if mem.CurrentBytes == 0 {
		mem.CurrentBytes = mem.MaxBytes
	}
	var pending *provider.Pending
	if state == "running" && d.next != nil && d.next.Memory.bytes() != d.Memory.bytes() && d.next.Memory.bytes() > 0 {
		pending = &provider.Pending{RAMBytes: d.next.Memory.bytes()}
	}
	raw, _ := json.Marshal(rawDomain{Name: d.Name, UUID: uuid, Type: d.Type, Machine: d.OS.Type.Machine, CPUMode: d.CPU.Mode,
		CPUModel: d.CPU.Model, Owner: d.ownerMark(), Disks: d.rawDisks(), NICs: d.rawNICs()})
	return provider.Resource{
		Ref:    provider.Ref{Kind: provider.KindVM, ID: uuid},
		Name:   d.Name,
		Parent: &host,
		Tags:   []string{},
		State:  state,
		Identity: provider.Identity{
			SMBIOSUUID: uuid,
			MACs:       provider.NormalizeMACs(macs),
			IPs:        []string{},
		},
		Facts: provider.Facts{
			CPUCores:          d.VCPU,
			RAMBytes:          d.Memory.bytes(),
			Disks:             disks,
			NetworkInterfaces: ifaces,
		},
		Memory:  mem,
		Pending: pending,
		Raw:     raw,
	}
}

// rawDomain is Resource.Raw: what the definition says, in a form a reader
// (Declare, the Terraform mapping) can use without the XML.
type rawDomain struct {
	Name     string    `json:"name"`
	UUID     string    `json:"uuid"`
	Type     string    `json:"type"`
	Machine  string    `json:"machine,omitempty"`
	CPUMode  string    `json:"cpu_mode,omitempty"`
	CPUModel string    `json:"cpu_model,omitempty"`
	Owner    string    `json:"owner_mark,omitempty"`
	Disks    []rawDisk `json:"disks"`
	NICs     []string  `json:"nics"`
}

type rawDisk struct {
	Device string `json:"device"`
	Target string `json:"target"`
	Source string `json:"source,omitempty"`
	Format string `json:"format,omitempty"`
	Bytes  uint64 `json:"bytes,omitempty"`
}

func (d domain) rawDisks() []rawDisk {
	out := []rawDisk{}
	for _, dk := range d.Devices.Disks {
		out = append(out, rawDisk{Device: dk.Device, Target: dk.Target.Dev, Source: dk.source(), Format: dk.Driver.Type, Bytes: d.sizes[dk.Target.Dev]})
	}
	return out
}

func (d domain) rawNICs() []string {
	out := []string{}
	for _, n := range d.Devices.Interfaces {
		out = append(out, n.nic())
	}
	return out
}
