package proxmox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hazame-hub/accretion/provider"
)

// Backups are read from the storages that hold them, not from the task log:
// the log says that vzdump ran, and forgets; the storage says what is there.
//
// Two things make "there is none" hard to say, and both are answered here.
// Proxmox leaves out what the token may not see and still answers 200, so the
// token's privileges decide whether an empty list means anything. And a
// backup is filed under a VMID, which another guest may have had before: the
// guest's own config, which every backup carries, says whose it is.

// Privileges Proxmox checks before it shows one backup: Datastore.Allocate on
// the storage, or both of the others (PVE::Storage::check_volume_access).
const (
	privStorageAllocate = "Datastore.Allocate"
	privStorageSpace    = "Datastore.AllocateSpace"
	privGuestBackup     = "VM.Backup"
)

// maxBackupConfigs bounds how many backups are opened for one answer.
const maxBackupConfigs = 10

// Backups implements provider.Backups.
func (s *session) Backups(ctx context.Context, ref provider.Ref, id provider.Identity, limit int) (provider.BackupList, error) {
	return s.c.GuestBackups(ctx, ref.ID, id, limit)
}

type backupStorage struct{ node, name string }

type backupRow struct {
	backupStorage
	volid, notUsable string
	size             int64
	at               time.Time
}

// GuestBackups lists up to limit finished backups of the guest at ref
// ("node/qemu/vmid" or "node/lxc/vmid") that carry id, newest first. GET
// requests only.
func (c *Client) GuestBackups(ctx context.Context, ref string, id provider.Identity, limit int) (provider.BackupList, error) {
	out := provider.BackupList{Backups: []provider.Backup{}}
	_, kind, vmid, err := splitRef(ref)
	if err != nil {
		return out, err
	}
	if provider.UUIDForms(id.SMBIOSUUID) == nil && len(provider.NormalizeMACs(id.MACs)) == 0 {
		return out, provider.Refused("proxmox: %s has no recorded identity, so its backups cannot be told from another guest's", ref)
	}
	stores, err := c.backupStorages(ctx, &out)
	if err != nil {
		return out, err
	}
	var rows []backupRow
	for _, st := range stores {
		c.mayListBackups(ctx, st.name, vmid, &out)
		got, err := c.backupsOn(ctx, st, kind, vmid)
		if err != nil {
			out.Gaps = append(out.Gaps, fmt.Sprintf("storage %s on %s: %v", st.name, st.node, err))
			continue
		}
		rows = append(rows, got...)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].at.After(rows[j].at) })

	opened := 0
	for _, r := range rows {
		if len(out.Backups) >= limit {
			break
		}
		if r.notUsable != "" {
			out.Skipped = append(out.Skipped, fmt.Sprintf("%s %s", r.volid, r.notUsable))
			continue
		}
		if opened == maxBackupConfigs {
			out.Gaps = append(out.Gaps, fmt.Sprintf("only the %d newest backups under %s were opened", opened, vmid))
			break
		}
		opened++
		whose, err := c.backupIdentity(ctx, r, kind)
		if err != nil {
			out.Gaps = append(out.Gaps, fmt.Sprintf("whose backup %s is: %v", r.volid, err))
			continue
		}
		same, known := sameGuest(whose, id)
		switch {
		case !known:
			out.Gaps = append(out.Gaps, fmt.Sprintf("backup %s carries no identity to compare", r.volid))
		case !same:
			out.Skipped = append(out.Skipped, fmt.Sprintf("%s belongs to another guest that had number %s", r.volid, vmid))
		default:
			out.Backups = append(out.Backups, provider.Backup{At: r.at, Where: r.name, ID: r.volid, SizeBytes: r.size})
		}
	}
	return out, nil
}

// backupStorages is every storage that may hold backups, a shared one once.
// Local ones are read on every node: a guest that moved left its older
// backups where it was.
func (c *Client) backupStorages(ctx context.Context, out *provider.BackupList) ([]backupStorage, error) {
	var rows []struct {
		Node    string          `json:"node"`
		Storage string          `json:"storage"`
		Content string          `json:"content"`
		Status  string          `json:"status"`
		Shared  json.RawMessage `json:"shared"`
	}
	if err := c.Get(ctx, "/cluster/resources?type=storage", &rows); err != nil {
		return nil, err
	}
	if privs, err := c.EffectivePrivileges(ctx, "/storage"); err != nil {
		out.Gaps = append(out.Gaps, "could not read this token's privileges on /storage: "+err.Error())
	} else if !privs[PrivStorageAudit] && !privs[privStorageSpace] {
		out.Gaps = append(out.Gaps, needs(PrivStorageAudit, "/storage"))
	}
	var stores []backupStorage
	read, down := map[string]bool{}, map[string]string{}
	for _, r := range rows {
		if !slices.Contains(strings.Split(r.Content, ","), "backup") {
			continue
		}
		key := r.Storage
		if !flag(r.Shared) {
			key = r.Node + "/" + r.Storage
		}
		switch {
		case read[key]:
		case r.Status != "" && r.Status != "available":
			down[key] = fmt.Sprintf("storage %s on %s is %s", r.Storage, r.Node, r.Status)
		default:
			read[key] = true
			stores = append(stores, backupStorage{r.Node, r.Storage})
		}
	}
	for key, why := range down {
		if !read[key] { // a shared one that another node reaches was read there
			out.Gaps = append(out.Gaps, why)
		}
	}
	sort.Strings(out.Gaps)
	return stores, nil
}

// mayListBackups adds a gap when Proxmox would leave this guest's backups on
// the storage out of its listing.
func (c *Client) mayListBackups(ctx context.Context, storage, vmid string, out *provider.BackupList) {
	add := func(why string) { out.Gaps = appendOnce(out.Gaps, why) }
	path, guest := "/storage/"+storage, "/vms/"+vmid
	on, err := c.EffectivePrivileges(ctx, path)
	if err != nil {
		add("could not read this token's privileges on " + path + ": " + err.Error())
		return
	}
	if on[privStorageAllocate] {
		return
	}
	if !on[privStorageSpace] {
		add(needs(privStorageSpace, path))
	}
	of, err := c.EffectivePrivileges(ctx, guest)
	if err != nil {
		add("could not read this token's privileges on " + guest + ": " + err.Error())
	} else if !of[privGuestBackup] {
		add(needs(privGuestBackup, guest))
	}
}

func needs(privilege, path string) string {
	return "the token lacks " + privilege + " on " + path
}

func (c *Client) backupsOn(ctx context.Context, st backupStorage, kind, vmid string) ([]backupRow, error) {
	var rows []struct {
		VolID        string          `json:"volid"`
		Format       string          `json:"format"`
		Subtype      string          `json:"subtype"`
		VMID         json.RawMessage `json:"vmid"`
		CTime        json.RawMessage `json:"ctime"`
		Size         json.RawMessage `json:"size"`
		Verification struct {
			State string `json:"state"`
		} `json:"verification"`
	}
	q := url.Values{"content": {"backup"}, "vmid": {vmid}}
	if err := c.Get(ctx, fmt.Sprintf("/nodes/%s/storage/%s/content?%s", url.PathEscape(st.node), url.PathEscape(st.name), q.Encode()), &rows); err != nil {
		return nil, err
	}
	var out []backupRow
	for _, r := range rows {
		n, isNum := rrdNumber(r.VMID)
		if isNum && strconv.Itoa(int(n)) != vmid || r.Subtype != "" && r.Subtype != kind {
			continue
		}
		at, ok := rrdNumber(r.CTime)
		if !ok {
			continue // a file somebody renamed: Proxmox does not know when it is from
		}
		size, _ := rrdNumber(r.Size)
		row := backupRow{backupStorage: st, volid: r.VolID, size: int64(size), at: time.Unix(int64(at), 0).UTC()}
		switch {
		case strings.HasPrefix(r.Format, "pbs-") && size <= 1:
			// A Backup Server lists a snapshot while it is written; Proxmox
			// then gives it the size 1. vzdump files are renamed when done.
			row.notUsable = "is not finished"
		case r.Verification.State == "failed":
			row.notUsable = "failed its verification"
		}
		out = append(out, row)
	}
	return out, nil
}

// backupIdentity reads the guest's identity out of the config a backup holds.
func (c *Client) backupIdentity(ctx context.Context, r backupRow, kind string) (provider.Identity, error) {
	var text string
	q := url.Values{"volume": {r.volid}}
	if err := c.Get(ctx, fmt.Sprintf("/nodes/%s/vzdump/extractconfig?%s", url.PathEscape(r.node), q.Encode()), &text); err != nil {
		return provider.Identity{}, err
	}
	config := map[string]json.RawMessage{}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "[") {
			break // snapshots: the config they had then
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		config[strings.TrimSpace(k)], _ = json.Marshal(strings.TrimSpace(v))
	}
	var res provider.Resource
	applyConfig(&res, kind, config)
	return res.Identity, nil
}

// sameGuest compares by SMBIOS UUID, and by MAC where one side has none: a
// container has no SMBIOS. known is false when there is nothing to compare.
func sameGuest(a, b provider.Identity) (same, known bool) {
	if fa, fb := provider.UUIDForms(a.SMBIOSUUID), provider.UUIDForms(b.SMBIOSUUID); fa != nil && fb != nil {
		return slices.Contains(fa, fb[0]), true
	}
	ma, mb := provider.NormalizeMACs(a.MACs), provider.NormalizeMACs(b.MACs)
	if len(ma) == 0 || len(mb) == 0 {
		return false, false
	}
	for _, m := range ma {
		if slices.Contains(mb, m) {
			return true, true
		}
	}
	return false, true
}
