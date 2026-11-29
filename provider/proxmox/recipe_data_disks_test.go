package proxmox

import (
	"strings"
	"testing"
)

// accrete does not add extra disks yet, so it refuses a manifest that asks
// for them instead of building the machine without them.
func TestRecipeRefusesExtraDisks(t *testing.T) {
	for _, bp := range []string{BuildableBlueprint, ISOBlueprint} {
		_, err := Recipe(bp, map[string]any{"data_disks": "50", "hostname": "web-01", "template_vmid": "9000", "iso": "local:iso/x.iso"})
		if err == nil || !strings.Contains(err.Error(), "data_disks") {
			t.Fatalf("%s: err = %v", bp, err)
		}
	}
	if _, err := Recipe(BuildableBlueprint, map[string]any{"data_disks": "", "hostname": "web-01", "template_vmid": "9000"}); err != nil && strings.Contains(err.Error(), "data_disks") {
		t.Fatalf("empty data_disks refused: %v", err)
	}
}
