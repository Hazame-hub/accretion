package libvirt

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hazame-hub/accretion/provider"
)

// fakeVirsh answers virsh command lines from a table, keyed by the command
// line joined with spaces, and records every line it was given.
type fakeVirsh struct {
	answers map[string]string
	errs    map[string]string
	calls   []string
}

func (f *fakeVirsh) Run(_ context.Context, uri string, args ...string) ([]byte, error) {
	line := strings.Join(args, " ")
	f.calls = append(f.calls, line)
	if msg, ok := f.errs[line]; ok {
		return nil, &virshError{op: opName(args), msg: msg}
	}
	if out, ok := f.answers[line]; ok {
		return []byte(out), nil
	}
	if strings.Contains(line, "@@ACCRETE-XML") {
		return []byte(f.answers["batch"]), nil
	}
	return nil, &virshError{op: opName(args), msg: "error: unexpected command " + line}
}

const testUUID = "5a1f0c3e-8d2b-4f6a-9e7c-1b3d5f7a9c0e"

func sampleDomain(memMiB int) string {
	return newDomain{Type: "kvm", Name: "web-1", UUID: testUUID, Owner: "accrete:x", MemoryMiB: memMiB, Cores: 2,
		DiskPool: "default", DiskVol: "web-1.qcow2", DiskFmt: "qcow2",
		NICs: []nicSpec{{kind: "network", source: "default", model: "virtio", mac: "52:54:00:AA:BB:CC"}}}.xml()
}

func TestDiscoverReadsIdentityShapeAndPendingMemory(t *testing.T) {
	f := &fakeVirsh{answers: map[string]string{
		"-q hostname": "kvm-01\n",
		"echo @@ACCRETE-STATE all; list --uuid --all; echo @@ACCRETE-STATE running; list --uuid --state-running; echo @@ACCRETE-STATE paused; list --uuid --state-paused; echo @@ACCRETE-STATE other; list --uuid --state-other": "@@ACCRETE-STATE all\n" + testUUID + "\n\n@@ACCRETE-STATE running\n" + testUUID + "\n\n@@ACCRETE-STATE paused\n\n@@ACCRETE-STATE other\n\n",
		"batch":                     "@@ACCRETE-XML " + testUUID + "\n" + sampleDomain(1024) + "\n@@ACCRETE-BLK " + testUUID + "\n Target   Capacity      Allocation   Physical\n-----\n vda      10737418240   1   1\n sda      -             -   -\n\n@@ACCRETE-CFG " + testUUID + "\n" + sampleDomain(2048),
		"-q pool-list --all --name": "default\n",
		"-q net-list --all --name":  "default\n",
	}}
	s, _ := NewWithRunner(f).Connect(context.Background(), provider.Config{Endpoint: "qemu+ssh://ops@kvm-01/system"})
	rs, err := s.Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var vm *provider.Resource
	for i := range rs {
		if rs[i].Ref.Kind == provider.KindVM {
			vm = &rs[i]
		}
	}
	if vm == nil || vm.Ref.ID != testUUID || vm.Identity.SMBIOSUUID != testUUID || vm.State != "running" {
		t.Fatalf("vm = %+v", vm)
	}
	if vm.Facts.CPUCores != 2 || vm.Facts.RAMBytes != 1024<<20 || len(vm.Facts.Disks) != 1 || vm.Facts.Disks[0].Total != 10<<30 {
		t.Errorf("facts = %+v", vm.Facts)
	}
	if len(vm.Identity.MACs) != 1 || vm.Identity.MACs[0] != "52:54:00:aa:bb:cc" {
		t.Errorf("macs = %v", vm.Identity.MACs)
	}
	if vm.Pending == nil || vm.Pending.RAMBytes != 2048<<20 {
		t.Errorf("pending = %+v, want 2048 MiB at the next start", vm.Pending)
	}
	if vm.Parent == nil || vm.Parent.ID != "kvm-01" {
		t.Errorf("parent = %+v", vm.Parent)
	}
	if o, ok := ClaimFields(*vm); !ok || o.Fields["net0.source"] != "network=default" || o.Fields["memory_mib"] != "1024" {
		t.Errorf("observed = %+v", o)
	}
}

func TestVerbsRefuseAnotherIdentityBeforeSendingAChange(t *testing.T) {
	other := "7c2e1d4f-9a3b-4c5d-8e6f-2a4b6c8d0e1f"
	f := &fakeVirsh{answers: map[string]string{
		"dumpxml --domain " + testUUID:     sampleDomain(1024),
		"-q domstate --domain " + testUUID: "running\n",
	}}
	s, _ := NewWithRunner(f).Connect(context.Background(), provider.Config{Endpoint: "qemu:///system"})
	w := s.(provider.Writer)
	target := provider.Target{Ref: provider.Ref{Kind: provider.KindVM, ID: testUUID}, ExpectUUID: other}
	var refused *provider.RefusedError
	if _, err := w.Power(context.Background(), target, provider.PowerStopped); !errors.As(err, &refused) {
		t.Errorf("Power under another identity: %v", err)
	}
	if _, err := w.Delete(context.Background(), target, provider.DeleteOptions{StopFirst: true}); !errors.As(err, &refused) {
		t.Errorf("Delete under another identity: %v", err)
	}
	target.ExpectUUID = testUUID
	target.OwnerMark = "accrete:someone-else"
	if _, err := w.Delete(context.Background(), target, provider.DeleteOptions{StopFirst: true}); !errors.As(err, &refused) {
		t.Errorf("Delete under another owner mark: %v", err)
	}
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "dumpxml") && !strings.HasPrefix(c, "-q domstate") {
			t.Errorf("a refused verb sent %q", c)
		}
	}
}

func TestRecipe(t *testing.T) {
	rec, err := Recipe(BuildableBlueprint, map[string]any{"template": "images/debian.qcow2", "hostname": "web-1", "cores": 4,
		"memory_mb": "4096", "disk_gb": 20, "net1": "bridge=br0,model=e1000", "linked_clone": true})
	if err != nil {
		t.Fatal(err)
	}
	c := rec.Clone
	if c.Template.ID != "images/debian.qcow2" || c.Storage != "images" || c.Full || c.Shape.Cores != 4 || c.Shape.MemoryMB != 4096 ||
		c.Shape.DiskGB != 20 || strings.Join(c.Shape.NICs, " ") != "network=default bridge=br0,model=e1000" {
		t.Errorf("clone = %+v", c)
	}
	if rec.SeedStorage != "images" || rec.Seed(testUUID).Volume != "images/accrete-"+testUUID+".iso" {
		t.Errorf("seed = %q, %+v", rec.SeedStorage, rec.Seed(testUUID))
	}
	for name, in := range map[string]map[string]any{
		"no pool":      {"template": "debian.qcow2", "hostname": "a"},
		"bad hostname": {"template": "p/v", "hostname": "a b"},
		"bad card":     {"template": "p/v", "hostname": "a", "net0": "vmbr0"},
		"a gap":        {"template": "p/v", "hostname": "a", "net2": "network=x"},
		"injection":    {"template": "p/v", "hostname": "a", "net0": "network=x'/><evil/>"},
		"bad cores":    {"template": "p/v", "hostname": "a", "cores": "two"},
	} {
		if _, err := Recipe(BuildableBlueprint, in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestTerraformClaim(t *testing.T) {
	c, ok, err := FromTerraform(tfDomain, map[string]any{"id": strings.ToUpper(testUUID), "name": "web-1", "vcpu": float64(2), "memory": float64(1024),
		"running": true, "network_interface": []any{map[string]any{"network_name": "default", "mac": "52:54:00:AA:BB:CC"}},
		"cloudinit": "/var/lib/libvirt/images/commoninit.iso;secret-bearing"}, false)
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	if c.Key != "domain/"+testUUID {
		t.Errorf("key = %q", c.Key)
	}
	got := map[string]string{}
	for _, f := range c.Fields {
		got[f.Name] = f.Value
	}
	if got["cores"] != "2" || got["memory_mib"] != "1024" || got["net0.source"] != "network=default" || got["net0.mac"] != "52:54:00:aa:bb:cc" {
		t.Errorf("fields = %v", got)
	}
	if _, has := got["power"]; has {
		t.Error("power was claimed without --terraform-power")
	}
	for _, f := range c.Fields {
		if strings.Contains(f.Value, "secret-bearing") {
			t.Error("the claim copied the cloud-init attribute")
		}
	}
	if typ, id, ok := TerraformImport(provider.Ref{Kind: provider.KindVM, ID: testUUID}); !ok || typ != tfDomain || id != testUUID {
		t.Errorf("import = %s %s %v", typ, id, ok)
	}
}

func TestTheDomainXMLParsesBack(t *testing.T) {
	ds, err := parseDomains([]byte(sampleDomain(512)))
	if err != nil || len(ds) != 1 {
		t.Fatal(err)
	}
	d := ds[0]
	if d.UUID != testUUID || d.ownerMark() != "accrete:x" || d.Memory.bytes() != 512<<20 || d.VCPU != 2 || d.cdrom() == nil ||
		d.Devices.Interfaces[0].nic() != "network=default" {
		t.Errorf("parsed = %+v", d)
	}
	// An owner mark with markup in it stays text.
	x := newDomain{Type: "qemu", Name: "a", UUID: testUUID, Owner: "<x>&", MemoryMiB: 1, Cores: 1, DiskPool: "p", DiskVol: "v", DiskFmt: "raw"}.xml()
	if ds, err := parseDomains([]byte(x)); err != nil || ds[0].ownerMark() != "<x>&" {
		t.Errorf("owner mark = %v, %v", ds, err)
	}
}

func TestCheckTokenRefusesAToken(t *testing.T) {
	if CheckToken("") != nil || CheckToken("x") == nil {
		t.Error("a libvirt endpoint must take no token")
	}
}
