package proxmox

import (
	"context"

	"github.com/hazame-hub/accretion/plan"
)

// Listing privileges. Proxmox filters what a list returns by the caller's
// privileges and answers 200 either way, so an empty list from a token that
// may not look is indistinguishable from an empty cluster. Each listing
// names the privilege it is filtered by, and the path it is checked on.
const (
	// PrivGuestAudit filters guests and templates (/nodes/{node}/qemu,
	// /cluster/resources?type=vm), checked on /vms.
	PrivGuestAudit = "VM.Audit"
	// PrivStorageAudit filters storages, checked on /storage.
	PrivStorageAudit = "Datastore.Audit"
	// PrivSDNAudit filters zones and vnets, checked on /sdn.
	PrivSDNAudit = "SDN.Audit"
	// PrivNodeAudit filters nodes, checked on /nodes.
	PrivNodeAudit = "Sys.Audit"
)

// ListingCompleteness says whether a listing under path, filtered by
// privilege, shows everything there is: observed when the token holds the
// privilege on the path itself, denied (with the privilege and path named)
// when it does not, unknown when Proxmox would not say. It decides from the
// privileges, never from the answer: a fresh cluster really has no
// templates, and "the list is empty, so it was probably hidden" is wrong in
// exactly the case a new user meets first.
//
// A token granted the privilege on a pool only is denied here: it sees that
// pool's members, and nothing says what is outside it. What it does see is
// still real, so a caller that found what it looked for can trust the find.
func (c *Client) ListingCompleteness(ctx context.Context, path, privilege string) (plan.Confidence, string) {
	privs, err := c.EffectivePrivileges(ctx, path)
	if err != nil {
		return plan.ConfidenceUnknown, "could not read this token's privileges on " + path + ": " + err.Error()
	}
	return Completeness(privs, path, privilege)
}

// Completeness is ListingCompleteness over privileges already read.
func Completeness(privs Privileges, path, privilege string) (plan.Confidence, string) {
	if privs[privilege] {
		return plan.ConfidenceObserved, ""
	}
	return plan.ConfidenceDenied, plan.Denied(privilege, path)
}
