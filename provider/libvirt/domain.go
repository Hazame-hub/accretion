package libvirt

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// metaNS is the XML namespace of the metadata accrete writes into a domain
// it builds: its owner mark, read back by a retried Clone and checked by
// every verb that is given one.
const metaNS = "https://github.com/hazame-hub/accretion/libvirt/1"

// domainXML is the part of a libvirt domain definition accrete reads.
type domainXML struct {
	XMLName       xml.Name    `xml:"domain"`
	Type          string      `xml:"type,attr"`
	Name          string      `xml:"name"`
	UUID          string      `xml:"uuid"`
	Title         string      `xml:"title"`
	Description   string      `xml:"description"`
	Metadata      metadataXML `xml:"metadata"`
	Memory        sizeXML     `xml:"memory"`
	CurrentMemory sizeXML     `xml:"currentMemory"`
	VCPU          int32       `xml:"vcpu"`
	CPU           cpuXML      `xml:"cpu"`
	OS            osXML       `xml:"os"`
	Devices       devicesXML  `xml:"devices"`
}

type metadataXML struct {
	Accretion *accretionMeta `xml:"https://github.com/hazame-hub/accretion/libvirt/1 machine"`
}

// accretionMeta is accrete's own element in a domain's metadata.
type accretionMeta struct {
	Owner string `xml:"owner"`
}

type sizeXML struct {
	Unit  string `xml:"unit,attr"`
	Value int64  `xml:",chardata"`
}

// bytes is the size in bytes. libvirt's default unit is KiB.
func (s sizeXML) bytes() int64 {
	mult := int64(1024)
	switch strings.ToLower(s.Unit) {
	case "b", "bytes":
		mult = 1
	case "", "k", "kib":
		mult = 1024
	case "kb":
		mult = 1000
	case "m", "mib":
		mult = 1 << 20
	case "mb":
		mult = 1000 * 1000
	case "g", "gib":
		mult = 1 << 30
	case "gb":
		mult = 1000 * 1000 * 1000
	}
	return s.Value * mult
}

type cpuXML struct {
	Mode     string `xml:"mode,attr"`
	Model    string `xml:"model"`
	Topology *struct {
		Sockets int `xml:"sockets,attr"`
		Cores   int `xml:"cores,attr"`
		Threads int `xml:"threads,attr"`
	} `xml:"topology"`
}

type osXML struct {
	Type struct {
		Arch    string `xml:"arch,attr"`
		Machine string `xml:"machine,attr"`
		Value   string `xml:",chardata"`
	} `xml:"type"`
	Firmware string `xml:"firmware,attr"`
}

type devicesXML struct {
	Disks      []diskXML      `xml:"disk"`
	Interfaces []interfaceXML `xml:"interface"`
	MemBalloon *struct {
		Model string `xml:"model,attr"`
	} `xml:"memballoon"`
}

type diskXML struct {
	Type   string `xml:"type,attr"`
	Device string `xml:"device,attr"`
	Driver struct {
		Type string `xml:"type,attr"`
	} `xml:"driver"`
	Source *struct {
		File   string `xml:"file,attr"`
		Dev    string `xml:"dev,attr"`
		Pool   string `xml:"pool,attr"`
		Volume string `xml:"volume,attr"`
	} `xml:"source"`
	Target struct {
		Dev string `xml:"dev,attr"`
		Bus string `xml:"bus,attr"`
	} `xml:"target"`
	ReadOnly  *struct{} `xml:"readonly"`
	Shareable *struct{} `xml:"shareable"`
}

// source is where the disk's data is: pool/volume, a file or a device; ""
// for an empty drive.
func (d diskXML) source() string {
	if d.Source == nil {
		return ""
	}
	switch {
	case d.Source.Pool != "" && d.Source.Volume != "":
		return d.Source.Pool + "/" + d.Source.Volume
	case d.Source.File != "":
		return d.Source.File
	}
	return d.Source.Dev
}

type interfaceXML struct {
	Type string `xml:"type,attr"`
	MAC  struct {
		Address string `xml:"address,attr"`
	} `xml:"mac"`
	Source struct {
		Network string `xml:"network,attr"`
		Bridge  string `xml:"bridge,attr"`
		Dev     string `xml:"dev,attr"`
	} `xml:"source"`
	Model struct {
		Type string `xml:"type,attr"`
	} `xml:"model"`
	Target struct {
		Dev string `xml:"dev,attr"`
	} `xml:"target"`
}

// nic is the card in accrete's notation: network=NAME or bridge=NAME, then
// model=… when it is not virtio. No MAC: it is the machine's, not its
// declaration's.
func (i interfaceXML) nic() string {
	var s string
	switch {
	case i.Source.Network != "":
		s = "network=" + i.Source.Network
	case i.Source.Bridge != "":
		s = "bridge=" + i.Source.Bridge
	case i.Source.Dev != "":
		s = "direct=" + i.Source.Dev
	default:
		s = i.Type
	}
	if i.Model.Type != "" && i.Model.Type != "virtio" {
		s += ",model=" + i.Model.Type
	}
	return s
}

// ownerMark is the owner mark accrete wrote, "" for none.
func (d domainXML) ownerMark() string {
	if d.Metadata.Accretion == nil {
		return ""
	}
	return strings.TrimSpace(d.Metadata.Accretion.Owner)
}

// parseDomains reads one or more domain documents, as one virsh batch of
// dumpxml commands prints them back to back.
func parseDomains(b []byte) ([]domainXML, error) {
	dec := xml.NewDecoder(bytes.NewReader(b))
	var out []domainXML
	for {
		var d domainXML
		err := dec.Decode(&d)
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, fmt.Errorf("read the domain XML: %w", err)
		}
		out = append(out, d)
	}
}

// nicSpec is one card of a Shape, parsed from accrete's notation:
// network=NAME | bridge=NAME | direct=DEV, then optional model=… and mac=….
type nicSpec struct {
	kind, source, model, mac string
}

func parseNIC(s string) (nicSpec, error) {
	n := nicSpec{model: "virtio"}
	for i, part := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || v == "" {
			return n, fmt.Errorf("card %q: %q is not key=value", s, part)
		}
		switch {
		case i == 0 && (k == "network" || k == "bridge" || k == "direct"):
			n.kind, n.source = k, v
		case i > 0 && k == "model":
			n.model = v
		case i > 0 && k == "mac":
			n.mac = strings.ToLower(v)
		default:
			return n, fmt.Errorf("card %q: want network=NAME, bridge=NAME or direct=DEV first, then model= or mac=", s)
		}
	}
	if !xmlName(n.source) || !xmlName(n.model) {
		return n, fmt.Errorf("card %q: names are letters, digits, '.', '_' and '-'", s)
	}
	return n, nil
}

// xmlName is the characters a pool, volume, network, bridge or model name
// may have here: enough for every real one, nothing that needs escaping.
func xmlName(s string) bool {
	if s == "" || len(s) > 200 {
		return false
	}
	for _, r := range s {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-'
		if !ok {
			return false
		}
	}
	return true
}

// newDomain is what Clone defines.
type newDomain struct {
	Type      string // kvm, or qemu where the host has no KVM
	Name      string
	UUID      string
	Owner     string
	MemoryMiB int
	Cores     int
	CPU       string // "" host-model under kvm, the emulator's default under qemu
	DiskPool  string
	DiskVol   string
	DiskFmt   string
	NICs      []nicSpec
}

func esc(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// xml renders the domain: q35, a virtio boot disk on a pool volume, an
// empty SATA CD-ROM the cloud-init seed goes in, the cards, a serial
// console, the guest agent's channel and a random-number device. No
// graphics: the console is `virsh console`.
func (d newDomain) xml() string {
	var b strings.Builder
	fmt.Fprintf(&b, "<domain type='%s'>\n", d.Type)
	fmt.Fprintf(&b, "  <name>%s</name>\n  <uuid>%s</uuid>\n", esc(d.Name), esc(d.UUID))
	fmt.Fprintf(&b, "  <metadata>\n    <accretion:machine xmlns:accretion='%s'><owner>%s</owner></accretion:machine>\n  </metadata>\n", metaNS, esc(d.Owner))
	fmt.Fprintf(&b, "  <memory unit='MiB'>%d</memory>\n  <currentMemory unit='MiB'>%d</currentMemory>\n", d.MemoryMiB, d.MemoryMiB)
	fmt.Fprintf(&b, "  <vcpu placement='static'>%d</vcpu>\n", d.Cores)
	b.WriteString("  <os>\n    <type arch='x86_64' machine='q35'>hvm</type>\n    <boot dev='hd'/>\n  </os>\n")
	b.WriteString("  <features><acpi/><apic/></features>\n")
	switch {
	case d.CPU != "":
		fmt.Fprintf(&b, "  <cpu mode='custom' match='exact' check='none'><model fallback='forbid'>%s</model></cpu>\n", esc(d.CPU))
	case d.Type == "kvm":
		b.WriteString("  <cpu mode='host-model' check='none'/>\n")
	}
	b.WriteString("  <clock offset='utc'/>\n  <on_poweroff>destroy</on_poweroff>\n  <on_reboot>restart</on_reboot>\n  <on_crash>destroy</on_crash>\n")
	b.WriteString("  <devices>\n")
	fmt.Fprintf(&b, "    <disk type='volume' device='disk'>\n      <driver name='qemu' type='%s' discard='unmap'/>\n      <source pool='%s' volume='%s'/>\n      <target dev='vda' bus='virtio'/>\n    </disk>\n",
		esc(d.DiskFmt), esc(d.DiskPool), esc(d.DiskVol))
	b.WriteString("    <disk type='file' device='cdrom'>\n      <driver name='qemu' type='raw'/>\n      <target dev='sda' bus='sata'/>\n      <readonly/>\n    </disk>\n")
	for _, n := range d.NICs {
		switch n.kind {
		case "network":
			fmt.Fprintf(&b, "    <interface type='network'>\n      <source network='%s'/>\n", esc(n.source))
		case "bridge":
			fmt.Fprintf(&b, "    <interface type='bridge'>\n      <source bridge='%s'/>\n", esc(n.source))
		case "direct":
			fmt.Fprintf(&b, "    <interface type='direct'>\n      <source dev='%s' mode='bridge'/>\n", esc(n.source))
		}
		if n.mac != "" {
			fmt.Fprintf(&b, "      <mac address='%s'/>\n", esc(n.mac))
		}
		fmt.Fprintf(&b, "      <model type='%s'/>\n    </interface>\n", esc(n.model))
	}
	b.WriteString("    <serial type='pty'><target port='0'/></serial>\n    <console type='pty'><target type='serial' port='0'/></console>\n")
	b.WriteString("    <channel type='unix'><target type='virtio' name='org.qemu.guest_agent.0'/></channel>\n")
	b.WriteString("    <rng model='virtio'><backend model='random'>/dev/urandom</backend></rng>\n")
	b.WriteString("    <memballoon model='virtio'/>\n")
	b.WriteString("  </devices>\n</domain>\n")
	return b.String()
}

// blkSizes reads `domblkinfo --all`: target to capacity in bytes. A drive
// with no medium prints "-" and is left out.
func blkSizes(out string) map[string]uint64 {
	sizes := map[string]uint64{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		if n, err := strconv.ParseUint(f[1], 10, 64); err == nil {
			sizes[f[0]] = n
		}
	}
	return sizes
}
