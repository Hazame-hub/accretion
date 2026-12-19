package libvirt

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/hazame-hub/accretion/provider"
)

// tfDomain is the domain resource of the dmacvicar/libvirt Terraform
// provider, the one most libvirt Terraform configurations use. Its state
// records what libvirt reported at the last refresh.
const tfDomain = "libvirt_domain"

// TerraformTypes lists the Terraform resource types FromTerraform maps.
func TerraformTypes() []string { return []string{tfDomain} }

// claimKey is the key of the domain with uuid: a domain UUID is unique on
// a host and never changes.
func claimKey(uuid string) string { return "domain/" + strings.ToLower(uuid) }

// FromTerraform maps one libvirt_domain instance to the claim it makes. ok
// is false for another type. It reads only the attributes it names, so
// nothing else the state keeps (a cloud-init disk's user data) travels
// through it.
//
// The 0.7 and 0.8 schema is read: id is the domain UUID, memory is MiB,
// vcpu, running, network_interface blocks with network_name, bridge, macvtap
// and mac. Power is claimed only with withPower: `running` is what the
// configuration asks for.
func FromTerraform(typ string, a map[string]any, withPower bool) (provider.Claim, bool, error) {
	if typ != tfDomain {
		return provider.Claim{}, false, nil
	}
	id := tfString(a["id"])
	if id == "" {
		id = tfString(a["uuid"])
	}
	forms := provider.UUIDForms(id)
	if forms == nil {
		return provider.Claim{}, true, fmt.Errorf("the state records no domain UUID (id)")
	}
	c := provider.Claim{Key: claimKey(forms[0]), Kind: provider.KindVM, Name: tfString(a["name"])}
	add := func(name, value, change string) {
		c.Fields = append(c.Fields, provider.Field{Name: name, Value: value, Change: change})
	}
	if c.Name != "" {
		add("name", c.Name, provider.ChangeConfig)
	}
	c.Fields = append(c.Fields, provider.Field{Name: "smbios_uuid", Value: forms[0], Identity: true})
	if !withPower {
		c.Notes = append(c.Notes, "power is not compared: libvirt_domain records `running` as the configuration asks, not what runs (--terraform-power compares it)")
	} else if v, ok := a["running"].(bool); ok {
		add("power", map[bool]string{true: "running", false: "stopped"}[v], provider.ChangePower)
	}
	if n, ok := tfInt(a["vcpu"]); ok && n > 0 {
		add("cores", strconv.FormatInt(n, 10), provider.ChangeConfig)
	}
	if n, ok := tfInt(a["memory"]); ok && n > 0 {
		add("memory_mib", strconv.FormatInt(n, 10), provider.ChangeConfig)
	}
	if nics, ok := a["network_interface"].([]any); ok {
		var members []string
		for i, n := range nics {
			m, _ := n.(map[string]any)
			slot := fmt.Sprintf("net%d", i)
			members = append(members, slot)
			switch {
			case tfString(m["network_name"]) != "":
				add(slot+".source", "network="+tfString(m["network_name"]), provider.ChangeConfig)
			case tfString(m["bridge"]) != "":
				add(slot+".source", "bridge="+tfString(m["bridge"]), provider.ChangeConfig)
			case tfString(m["macvtap"]) != "":
				add(slot+".source", "direct="+tfString(m["macvtap"]), provider.ChangeConfig)
			}
			if mac := strings.ToLower(tfString(m["mac"])); mac != "" {
				add(slot+".mac", mac, provider.ChangeConfig)
			}
		}
		add("nics", strings.Join(members, ","), provider.ChangeConfig)
		c.Open = append(c.Open, "nics")
	}
	return c, true, nil
}

// ClaimFields reads off a discovered domain the fields FromTerraform claims,
// under the same key.
func ClaimFields(res provider.Resource) (provider.Observed, bool) {
	if res.Ref.Kind != provider.KindVM || provider.UUIDForms(res.Ref.ID) == nil {
		return provider.Observed{}, false
	}
	o := provider.Observed{Key: claimKey(res.Ref.ID), Fields: map[string]string{"name": res.Name}, Members: map[string][]string{}}
	if res.Identity.SMBIOSUUID != "" {
		o.Fields["smbios_uuid"] = res.Identity.SMBIOSUUID
	}
	switch res.State {
	case "running", "stopped":
		o.Fields["power"] = res.State
	}
	if res.Facts.CPUCores > 0 {
		o.Fields["cores"] = strconv.Itoa(int(res.Facts.CPUCores))
	}
	if res.Facts.RAMBytes > 0 {
		o.Fields["memory_mib"] = strconv.FormatInt(res.Facts.RAMBytes>>20, 10)
	}
	var raw rawDomain
	_ = json.Unmarshal(res.Raw, &raw)
	var nics []string
	for i, n := range raw.NICs {
		slot := fmt.Sprintf("net%d", i)
		nics = append(nics, slot)
		src, _, _ := strings.Cut(n, ",")
		o.Fields[slot+".source"] = src
		if i < len(res.Facts.NetworkInterfaces) {
			o.Fields[slot+".mac"] = res.Facts.NetworkInterfaces[i].HardwareAddr
		}
	}
	o.Fields["nics"] = strings.Join(nics, ",")
	o.Members["nics"] = nics
	return o, true
}

// ClaimKey is the claim key of the machine at ref, "" when none can be.
func ClaimKey(ref provider.Ref) string {
	if ref.Kind != provider.KindVM || provider.UUIDForms(ref.ID) == nil {
		return ""
	}
	return claimKey(ref.ID)
}

// TerraformImport is the resource type and import ID of the machine at ref:
// libvirt_domain imports by domain UUID.
func TerraformImport(ref provider.Ref) (typ, id string, ok bool) {
	if ref.Kind != provider.KindVM || provider.UUIDForms(ref.ID) == nil {
		return "", "", false
	}
	return tfDomain, strings.ToLower(ref.ID), true
}

func tfString(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func tfInt(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int:
		return int64(n), true
	case int64:
		return n, true
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	case string:
		i, err := strconv.ParseInt(n, 10, 64)
		return i, err == nil
	}
	return 0, false
}
