package proxmox

import (
	"context"
	"testing"

	"github.com/hazame-hub/accretion/plan"
)

func TestListingCompletenessComesFromPrivileges(t *testing.T) {
	cases := map[string]struct {
		perms  string
		want   plan.Confidence
		reason string
	}{
		"granted":       {`{"/vms":{"VM.Audit":1}}`, plan.ConfidenceObserved, ""},
		"missing":       {`{"/vms":{}}`, plan.ConfidenceDenied, "VM.Audit missing on /vms"},
		"pool only":     {`{"/pool/sybil-lab":{"VM.Audit":1}}`, plan.ConfidenceDenied, "VM.Audit missing on /vms"},
		"zero is false": {`{"/vms":{"VM.Audit":0}}`, plan.ConfidenceDenied, "VM.Audit missing on /vms"},
	}
	for name, c := range cases {
		cl, _ := diagServer(t, map[string]string{"/access/permissions": c.perms})
		got, why := cl.ListingCompleteness(context.Background(), "/vms", PrivGuestAudit)
		if got != c.want || why != c.reason {
			t.Errorf("%s: got %s %q, want %s %q", name, got, why, c.want, c.reason)
		}
	}
}

func TestListingCompletenessUnknownWhenPrivilegesCannotBeRead(t *testing.T) {
	cl, _ := diagServer(t, map[string]string{})
	got, why := cl.ListingCompleteness(context.Background(), "/vms", PrivGuestAudit)
	if got != plan.ConfidenceUnknown || why == "" {
		t.Fatalf("got %s %q", got, why)
	}
}
