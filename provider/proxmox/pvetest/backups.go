package pvetest

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// BackupStore is a storage with backup content, as /cluster/resources lists it.
type BackupStore struct {
	Name   string
	Shared bool
	// Status is "available" when empty.
	Status string
}

// Backup is one backup on a BackupStore.
type Backup struct {
	Store string
	VMID  int
	Kind  string // "qemu" when empty
	At    time.Time
	// Config is the guest's config as the backup carries it.
	Config string
	// Unfinished is a Backup Server snapshot that is still being written.
	Unfinished bool
	// BadVerify is one whose verification failed.
	BadVerify bool
}

// VolID is the backup's name, on a Proxmox Backup Server.
func (b Backup) VolID() string {
	return fmt.Sprintf("%s:backup/%s/%d/%s", b.Store, map[bool]string{true: "ct", false: "vm"}[b.Kind == "lxc"], b.VMID, b.At.UTC().Format(time.RFC3339))
}

// AddBackup puts a backup on its store.
func (s *Server) AddBackup(b Backup) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Backups = append(s.Backups, b)
}

// may is what Proxmox checks before it shows a backup. A server whose
// Privileges are not set lets the token do everything.
func (s *Server) may(path string, any ...string) bool {
	if s.Privileges == nil {
		return true
	}
	for _, p := range any {
		if slices.Contains(s.Privileges[path], p) {
			return true
		}
	}
	return false
}

func (s *Server) mayReadBackup(b Backup) bool {
	store := "/storage/" + b.Store
	return s.may(store, "Datastore.Allocate") ||
		s.may(store, "Datastore.AllocateSpace") && s.may(fmt.Sprintf("/vms/%d", b.VMID), "VM.Backup")
}

// backup answers the reads of backups; false when p is not one of them.
func (s *Server) backup(r *http.Request, p string, data func(any), fail func(int, string)) bool {
	if r.Method != http.MethodGet {
		return false
	}
	q := r.URL.Query()
	if p == "/cluster/resources" && q.Get("type") == "storage" {
		rows := []map[string]any{}
		for _, st := range s.BackupStores {
			if !s.may("/storage/"+st.Name, "Datastore.Audit", "Datastore.AllocateSpace") {
				continue
			}
			status := st.Status
			if status == "" {
				status = "available"
			}
			rows = append(rows, map[string]any{"type": "storage", "node": "pve1", "storage": st.Name,
				"content": "backup", "shared": boolInt(st.Shared), "status": status})
		}
		data(rows)
		return true
	}
	if p == "/nodes/pve1/vzdump/extractconfig" {
		for _, b := range s.Backups {
			if b.VolID() == q.Get("volume") && s.mayReadBackup(b) {
				data(b.Config)
				return true
			}
		}
		fail(http.StatusForbidden, "Permission check failed")
		return true
	}
	for _, st := range s.BackupStores {
		if p != "/nodes/pve1/storage/"+url.PathEscape(st.Name)+"/content" {
			continue
		}
		rows := []map[string]any{}
		for _, b := range s.Backups {
			// What the token may not see is left out, and the answer is 200.
			if b.Store != st.Name || !s.mayReadBackup(b) || q.Get("vmid") != "" && q.Get("vmid") != strconv.Itoa(b.VMID) {
				continue
			}
			kind := "qemu"
			if b.Kind != "" {
				kind = b.Kind
			}
			row := map[string]any{"volid": b.VolID(), "content": "backup", "format": "pbs-" + strings.Split(b.VolID(), "/")[1],
				"subtype": kind, "vmid": b.VMID, "ctime": b.At.Unix(), "size": 5 << 30}
			if b.Unfinished {
				row["size"] = 1
			}
			if b.BadVerify {
				row["verification"] = map[string]any{"state": "failed"}
			}
			rows = append(rows, row)
		}
		data(rows)
		return true
	}
	return false
}
