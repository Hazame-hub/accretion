package libvirt

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/hazame-hub/accretion/plan"
	"github.com/hazame-hub/accretion/provider"
)

// BuildableBlueprint is the blueprint accrete builds libvirt machines with:
// a disk copied from (or backed by) a cloud image volume, a cloud-init seed,
// and the shape the manifest declares.
const BuildableBlueprint = "provision-libvirt-vm"

// The lifecycle blueprints the planner names for a machine
// provision-libvirt-vm built. accrete carries them out with the Writer; they
// are declared so the plan can say which one a line would run.
const (
	reconfigureBlueprint = "reconfigure-libvirt-vm"
	destroyBlueprint     = "destroy-libvirt-vm"
	startBlueprint       = "start-libvirt-vm"
	shutdownBlueprint    = "shutdown-libvirt-vm"
)

func connectorInput() plan.BlueprintInput {
	return plan.BlueprintInput{Name: "integration", Type: "string", Required: true, Label: "libvirt connection",
		Help: "Which libvirt host to build on", Source: "integrations", Filter: map[string]string{"type": "libvirt"}}
}

func guardInputs() []plan.BlueprintInput {
	return []plan.BlueprintInput{
		connectorInput(),
		{Name: "ref", Type: "string", Required: true, Label: "Machine", Help: "The domain UUID accrete recorded when it built the machine."},
		{Name: "expected_uuid", Type: "string", Required: true, Label: "Identity", Help: "The SMBIOS UUID the machine was built with."},
	}
}

// Blueprints is every blueprint the libvirt provider ships.
func Blueprints() []plan.Blueprint {
	return []plan.Blueprint{
		{
			ID:   BuildableBlueprint,
			Name: "Provision a VM on libvirt (KVM/QEMU)",
			Description: "Copy a cloud image volume into the machine's boot disk (or back a qcow2 overlay with it), define the domain " +
				"under a minted SMBIOS UUID with accrete's owner mark, put a cloud-init seed in its CD-ROM drive and start it.",
			Role:           "create_machine",
			ReconfiguredBy: reconfigureBlueprint,
			DestroyedBy:    destroyBlueprint,
			PoweredOnBy:    startBlueprint,
			PoweredOffBy:   shutdownBlueprint,
			Inputs: []plan.BlueprintInput{
				connectorInput(),
				{Name: "template", Type: "string", Required: true, Label: "Cloud image volume", TakesImage: true,
					Help: "POOL/VOLUME of a cloud image that runs cloud-init, e.g. default/debian-12-genericcloud-amd64.qcow2. accrete never changes it."},
				{Name: "hostname", Type: "string", Required: true, Label: "Hostname", Observes: plan.ObservedName,
					Help: "The domain's name and the hostname cloud-init sets. Its identity is the SMBIOS UUID accrete mints, which a rename cannot change."},
				{Name: "storage_pool", Type: "string", Label: "Disk pool",
					Help: "The storage pool the boot disk is made in; empty for the cloud image's own pool."},
				{Name: "seed_pool", Type: "string", Label: "Seed pool",
					Help: "The storage pool the cloud-init seed ISO is kept in; empty for the disk pool."},
				{Name: "linked_clone", Type: "bool", Default: false, Label: "Linked clone",
					Help: "Back the boot disk with the cloud image (a qcow2 overlay) instead of copying it: fast and small, but the image must then never change or go."},
				{Name: "cores", Type: "int", Default: 2, Label: "vCPUs", Observes: plan.ObservedCPUCores, InPlace: true},
				{Name: "memory_mb", Type: "int", Default: 2048, Label: "Memory (MiB)", Observes: plan.ObservedMemoryMiB, InPlace: true},
				{Name: "disk_gb", Type: "int", Default: 0, Label: "Boot disk (GiB)", Observes: plan.ObservedBootDiskGiB, GrowOnly: true, InPlace: true,
					Help: "Grows the boot disk to at least this; 0 keeps the cloud image's size. cloud-init grows the root filesystem at first boot."},
				{Name: "cpu", Type: "string", Label: "CPU model",
					Help: "A libvirt CPU model name (e.g. EPYC, Skylake-Server-IBRS); empty for host-model under KVM."},
				{Name: "net0", Type: "string", Default: "network=default", Label: "First card",
					Help: "network=NAME (a libvirt network), bridge=NAME (a host bridge) or direct=DEV (macvtap), then optional ,model=e1000 or ,mac=52:54:00:…"},
				{Name: "net1", Type: "string", Label: "Second card"},
				{Name: "net2", Type: "string", Label: "Third card"},
				{Name: "net3", Type: "string", Label: "Fourth card"},
				{Name: "bootstrap", Type: "bootstrap", Label: "Bootstrap profile",
					Help: "Users with their SSH keys, packages, timezone, files and commands for the first boot. Secrets are referenced as {{secret.name}}, never written in."},
			},
		},
		{
			ID:          reconfigureBlueprint,
			Name:        "Change a VM's size in place (libvirt)",
			Description: "Set the vCPUs and memory of a VM accrete built, grow its boot disk and restart it when the change needs that — guarded by the identity it was built with.",
			Inputs: append(guardInputs(),
				plan.BlueprintInput{Name: "cores", Type: "int", Label: "vCPUs"},
				plan.BlueprintInput{Name: "memory_mb", Type: "int", Label: "Memory (MiB)"},
				plan.BlueprintInput{Name: "disk_gb", Type: "int", Label: "Boot disk (GiB)"}),
		},
		{
			ID: destroyBlueprint, Name: "Remove a VM accrete built (libvirt)",
			Description: "Force off and undefine a VM its Environment no longer declares, with its disk volumes and seed, guarded by the identity it was built with.",
			Inputs:      guardInputs(),
		},
		{
			ID: startBlueprint, Name: "Start a VM accrete built (libvirt)",
			Description: "Start a VM accrete built, as its Environment declares, guarded by the identity it was built with.",
			Inputs:      guardInputs(),
		},
		{
			ID: shutdownBlueprint, Name: "Shut down a VM accrete built (libvirt)",
			Description: "Shut a VM down over ACPI, forcing it off after two minutes, guarded by the identity it was built with.",
			Inputs:      guardInputs(),
		},
	}
}

// Recipe turns a provision-libvirt-vm instance's inputs into what the Writer
// builds. Unset inputs take the blueprint's defaults; anything malformed is
// refused here, before anything is sent.
func Recipe(blueprint string, inputs map[string]any) (provider.Recipe, error) {
	if blueprint != BuildableBlueprint {
		return provider.Recipe{}, fmt.Errorf("blueprint %q is not one accrete builds on libvirt; it builds %s", blueprint, BuildableBlueprint)
	}
	str := func(key, def string) string {
		v, ok := inputs[key]
		if !ok || v == nil {
			return def
		}
		s := strings.TrimSpace(fmt.Sprint(v))
		if s == "" {
			return def
		}
		return s
	}
	num := func(key string, def int) (int, error) {
		s := str(key, "")
		if s == "" {
			return def, nil
		}
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("input %s: %q is not a whole number", key, s)
		}
		return n, nil
	}
	tmpl := str("template", "")
	tpool, _, ok := splitVolume(tmpl)
	if !ok {
		return provider.Recipe{}, fmt.Errorf("input template: %q is not a volume written as POOL/VOLUME", tmpl)
	}
	host := str("hostname", "")
	if !domainName.MatchString(host) {
		return provider.Recipe{}, fmt.Errorf("input hostname: %q is not a name accrete gives a domain: letters, digits, '.', '_' and '-'", host)
	}
	pool := str("storage_pool", tpool)
	seedPool := str("seed_pool", pool)
	for key, v := range map[string]string{"storage_pool": pool, "seed_pool": seedPool} {
		if !xmlName(v) {
			return provider.Recipe{}, fmt.Errorf("input %s: %q is not a storage pool name", key, v)
		}
	}
	linked, err := strconv.ParseBool(str("linked_clone", "false"))
	if err != nil {
		return provider.Recipe{}, fmt.Errorf("input linked_clone: %q is not true or false", str("linked_clone", ""))
	}
	cores, err := num("cores", 2)
	if err != nil {
		return provider.Recipe{}, err
	}
	mem, err := num("memory_mb", 2048)
	if err != nil {
		return provider.Recipe{}, err
	}
	disk, err := num("disk_gb", 0)
	if err != nil {
		return provider.Recipe{}, err
	}
	cpu := str("cpu", "")
	if cpu != "" && !cpuModel.MatchString(cpu) {
		return provider.Recipe{}, fmt.Errorf("input cpu: %q is not a CPU model name", cpu)
	}
	var nics []string
	for i := 0; i <= 3; i++ {
		key := fmt.Sprintf("net%d", i)
		def := ""
		if i == 0 {
			def = "network=default"
		}
		v := str(key, def)
		if v == "" {
			continue
		}
		if len(nics) != i {
			return provider.Recipe{}, fmt.Errorf("input %s: net%d is empty; cards are declared in order", key, len(nics))
		}
		if _, err := parseNIC(v); err != nil {
			return provider.Recipe{}, fmt.Errorf("input %s: %v", key, err)
		}
		nics = append(nics, v)
	}
	return provider.Recipe{
		Clone: provider.CloneRequest{
			Template: provider.Ref{Kind: provider.KindTemplate, ID: tmpl},
			Storage:  pool,
			Full:     !linked,
			Shape:    provider.Shape{Cores: cores, MemoryMB: mem, CPU: cpu, DiskGB: disk, NICs: nics},
		},
		Hostname:    host,
		SeedStorage: seedPool,
		Bootstrap:   inputs["bootstrap"],
		Seed: func(instanceID string) provider.Placement {
			return provider.Placement{Volume: seedPool + "/" + seedVolume(instanceID), Storage: seedPool}
		},
	}, nil
}

// CheckToken refuses a token: a libvirt URI's credential is SSH's or the
// socket's, and a token given anyway would be silently unused.
func CheckToken(token string) error {
	if token != "" {
		return fmt.Errorf("a libvirt endpoint takes no token (SSH keys or the socket's permissions are its credential); remove token_env or token_file")
	}
	return nil
}
