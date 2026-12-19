package libvirt

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/hazame-hub/accretion/provider"
	"github.com/hazame-hub/accretion/provider/providertest"
)

// The contract suites against a real libvirt host. Set ACCRETE_LIBVIRT_URI
// (qemu:///system on a machine with libvirtd running) to run them; they
// make a storage pool accrete-test under ACCRETE_LIBVIRT_POOL_DIR (default
// /var/tmp/accrete-libvirt-test), a blank template volume and a running
// foreign domain, and remove all of it afterwards. No guest OS is needed:
// the domains boot into firmware with an empty disk, which is enough to
// prove identity, seed, power and delete.

const (
	livePool    = "accrete-test"
	liveForeign = "accrete-test-foreign"
	foreignUUID = "0b8f3a52-6c1d-4e7f-9a2b-3c4d5e6f7a8b"
)

func liveURI(t *testing.T) string {
	t.Helper()
	uri := os.Getenv("ACCRETE_LIBVIRT_URI")
	if uri == "" {
		t.Skip("ACCRETE_LIBVIRT_URI is not set; the libvirt suites need a real libvirt host")
	}
	return uri
}

func sh(t *testing.T, uri string, args ...string) string {
	t.Helper()
	out, err := exec.Command("virsh", append([]string{"-c", uri}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("virsh %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func shQuiet(uri string, args ...string) {
	_ = exec.Command("virsh", append([]string{"-c", uri}, args...)...).Run()
}

// liveFixture stands up the pool, the template and the foreign domain.
func liveFixture(t *testing.T, uri string) {
	t.Helper()
	dir := os.Getenv("ACCRETE_LIBVIRT_POOL_DIR")
	if dir == "" {
		dir = "/var/tmp/accrete-libvirt-test"
	}
	cleanup := func() {
		for _, name := range []string{liveForeign, "wc-one", "wc-two", "wc-three"} {
			shQuiet(uri, "destroy", name)
			shQuiet(uri, "undefine", name, "--nvram")
		}
		shQuiet(uri, "pool-destroy", livePool)
		shQuiet(uri, "pool-delete", livePool)
		shQuiet(uri, "pool-undefine", livePool)
		_ = os.RemoveAll(dir)
	}
	cleanup()
	t.Cleanup(cleanup)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	sh(t, uri, "pool-define-as", livePool, "dir", "--target", dir)
	sh(t, uri, "pool-build", livePool)
	sh(t, uri, "pool-start", livePool)
	sh(t, uri, "vol-create-as", livePool, "template.qcow2", "1G", "--format", "qcow2")
	sh(t, uri, "vol-create-as", livePool, "foreign.qcow2", "1G", "--format", "qcow2")
	typ := "qemu"
	if strings.Contains(sh(t, uri, "capabilities"), "<domain type='kvm'") {
		typ = "kvm"
	}
	xml := newDomain{Type: typ, Name: liveForeign, UUID: foreignUUID, Owner: "somebody-else", MemoryMiB: 128, Cores: 1,
		DiskPool: livePool, DiskVol: "foreign.qcow2", DiskFmt: "qcow2"}.xml()
	f := t.TempDir() + "/foreign.xml"
	if err := os.WriteFile(f, []byte(xml), 0o600); err != nil {
		t.Fatal(err)
	}
	sh(t, uri, "define", f)
	sh(t, uri, "start", liveForeign)
}

func TestLiveContract(t *testing.T) {
	uri := liveURI(t)
	liveFixture(t, uri)
	providertest.Contract(t, New(), provider.Config{Endpoint: uri}, "no-secret-is-used-here")
}

func TestLiveWriteContract(t *testing.T) {
	uri := liveURI(t)
	liveFixture(t, uri)
	h := &hooks{}
	p := Provider{runner: Virsh{}, hooks: h}
	providertest.WriteContract(t, p, provider.Config{Endpoint: uri}, "no-secret-is-used-here", providertest.WriteFixture{
		Template:            provider.Ref{Kind: provider.KindTemplate, ID: livePool + "/template.qcow2"},
		SeedStorage:         livePool,
		Foreign:             provider.Ref{Kind: provider.KindVM, ID: foreignUUID},
		ForeignUUID:         foreignUUID,
		InterruptNextClone:  func() { h.interruptNext = true },
		LoseNextCloneAnswer: func() { h.loseNext = true },
	})
	// Nothing the suite made is left behind.
	vols := sh(t, uri, "vol-list", livePool)
	for _, name := range []string{"wc-one", "wc-two", "wc-three", " accrete-5", " accrete-7"} {
		if strings.Contains(vols, name) {
			t.Errorf("volume %s* left in the pool:\n%s", name, vols)
		}
	}
}
