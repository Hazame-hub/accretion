// Package all is every provider Accretion ships, by the type a manifest's
// spec.provider names. A command wires providers through here, so a
// provider's name stays in its own package.
package all

import (
	"context"

	"github.com/hazame-hub/accretion/plan"
	"github.com/hazame-hub/accretion/provider"
	"github.com/hazame-hub/accretion/provider/libvirt"
	"github.com/hazame-hub/accretion/provider/proxmox"
)

// Driver is one provider with what the planner needs from it besides a
// session: the blueprints it ships, and how it checks and explains its
// credential.
type Driver struct {
	Provider provider.Provider
	// Blueprints returns a fresh copy of the provider's blueprints.
	Blueprints func() []plan.Blueprint
	// CheckToken refuses a token whose shape the provider cannot use,
	// before any call, without quoting it.
	CheckToken func(token string) error
	// Explain says what to check for an error the provider answered with,
	// or "" when the error says it all.
	Explain func(err error) string
	// Recipe says how a Writer builds an instance of a blueprint from its
	// inputs, or why it cannot.
	Recipe func(blueprint string, inputs map[string]any) (provider.Recipe, error)
	// Permissions says what a credential needs to apply the recipes, as one
	// role and the paths to grant it on; with a live session, also what the
	// session's own credential lacks there now.
	Permissions func(ctx context.Context, s provider.Session, role string, recipes []provider.Recipe, networks []provider.NetworkSpec) provider.Permissions
	// Terraform maps the Terraform resources that describe this provider's
	// machines; nil when the provider maps none.
	Terraform *Terraform
}

// Terraform is how a provider reads a Terraform state's resources, so accrete
// can verify them against what the provider reports and leave them to their
// owner.
type Terraform struct {
	// Types lists the resource types Claim maps.
	Types func() []string
	// Claim maps one resource instance's attributes to what it claims; ok is
	// false for a type the provider does not map. withPower also claims the
	// power state.
	Claim func(typ string, attrs map[string]any, withPower bool) (claim provider.Claim, ok bool, err error)
	// Observe reads the same fields off a discovered resource; ok is false
	// for a resource no claim is about.
	Observe func(res provider.Resource) (provider.Observed, bool)
	// Key is the claim key of the machine at ref, "" when no claim can be
	// about it.
	Key func(ref provider.Ref) string
	// Import is the Terraform resource type and import ID of the machine at
	// ref, for an import block; ok is false when Terraform cannot take it.
	Import func(ref provider.Ref) (typ, id string, ok bool)
}

var drivers = map[string]Driver{
	"proxmox": {Provider: proxmox.New(), Blueprints: proxmox.AccreteBlueprints, CheckToken: proxmox.CheckToken, Explain: proxmox.Explain, Recipe: proxmox.Recipe,
		Permissions: proxmox.Permissions,
		Terraform: &Terraform{Types: proxmox.TerraformTypes, Claim: proxmox.FromTerraform, Observe: proxmox.ClaimFields, Key: proxmox.ClaimKey,
			Import: proxmox.TerraformImport}},
	// libvirt has no Permissions: its credential is an SSH key or a socket,
	// which grants everything or nothing.
	"libvirt": {Provider: libvirt.New(), Blueprints: libvirt.Blueprints, CheckToken: libvirt.CheckToken, Explain: libvirt.Explain, Recipe: libvirt.Recipe,
		Terraform: &Terraform{Types: libvirt.TerraformTypes, Claim: libvirt.FromTerraform, Observe: libvirt.ClaimFields, Key: libvirt.ClaimKey,
			Import: libvirt.TerraformImport}},
}

// TakesImage reports whether input is, in any blueprint of any provider,
// the input a machine's image goes in (Proxmox's template_vmid, libvirt's
// template).
func TakesImage(input string) bool {
	for _, d := range drivers {
		for _, b := range d.Blueprints() {
			for _, in := range b.Inputs {
				if in.Name == input && in.TakesImage {
					return true
				}
			}
		}
	}
	return false
}

// Lookup returns the driver for a provider type.
func Lookup(kind string) (Driver, bool) {
	d, ok := drivers[kind]
	return d, ok
}

// Types lists the provider types Accretion ships, for an error message.
func Types() []string {
	out := make([]string, 0, len(drivers))
	for k := range drivers {
		out = append(out, k)
	}
	return out
}
