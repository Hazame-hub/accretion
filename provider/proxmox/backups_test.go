package proxmox_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hazame-hub/accretion/provider"
	"github.com/hazame-hub/accretion/provider/proxmox"
	"github.com/hazame-hub/accretion/provider/proxmox/pvetest"
)

const (
	mine   = "4c4c4544-0044-4a10-8048-b2c04f4d3132"
	theirs = "11111111-2222-4333-8444-555555555555"
	myMAC  = "bc:24:11:aa:bb:cc"
)

var night = time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)

func vmConfig(uuid string) string {
	return "#a note: with a colon\nname: docker-01\nsmbios1: uuid=" + uuid + "\nnet0: virtio=BC:24:11:AA:BB:CC,bridge=vmbr0\n[before-upgrade]\nsmbios1: uuid=" + theirs + "\n"
}

func backups(t *testing.T, s *pvetest.Server, ref string, id provider.Identity) provider.BackupList {
	t.Helper()
	c, err := proxmox.NewClient(s.URL, pvetest.Token, false)
	if err != nil {
		t.Fatal(err)
	}
	lister, ok := proxmox.NewSession(c).(provider.Backups)
	if !ok {
		t.Fatal("a Proxmox session does not list backups")
	}
	got, err := lister.Backups(context.Background(), provider.Ref{Kind: provider.KindVM, ID: ref}, id, 1)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func cluster(t *testing.T, bs ...pvetest.Backup) *pvetest.Server {
	s := pvetest.New(t)
	s.BackupStores = []pvetest.BackupStore{{Name: "pbs", Shared: true}, {Name: "nas"}}
	s.Privileges = map[string][]string{"/storage": {"Datastore.Audit"},
		"/storage/pbs": {"Datastore.Audit", "Datastore.Allocate"}, "/storage/nas": {"Datastore.Audit", "Datastore.Allocate"}}
	for _, b := range bs {
		s.AddBackup(b)
	}
	return s
}

func TestBackupsAreTheMachinesOwnNewestFirst(t *testing.T) {
	s := cluster(t,
		pvetest.Backup{Store: "nas", VMID: 104, At: night.Add(-48 * time.Hour), Config: vmConfig(mine)},
		pvetest.Backup{Store: "pbs", VMID: 104, At: night, Config: vmConfig(mine)},
		pvetest.Backup{Store: "pbs", VMID: 105, At: night.Add(time.Hour), Config: vmConfig(theirs)})
	got := backups(t, s, "pve1/qemu/104", provider.Identity{SMBIOSUUID: strings.ToUpper(mine)})
	if len(got.Backups) != 1 || !got.Backups[0].At.Equal(night) || got.Backups[0].Where != "pbs" || len(got.Gaps) != 0 || len(got.Skipped) != 0 {
		t.Fatalf("got %+v", got)
	}
	for _, r := range s.Requests {
		if !strings.HasPrefix(r, "GET ") {
			t.Errorf("listing backups sent %s", r)
		}
	}
}

// The number was given to this machine after another one was deleted: the
// newest backup under it is not this machine's.
func TestABackupOfTheNumbersFormerOwnerIsNotCounted(t *testing.T) {
	s := cluster(t,
		pvetest.Backup{Store: "pbs", VMID: 104, At: night, Config: vmConfig(theirs)},
		pvetest.Backup{Store: "pbs", VMID: 104, At: night.Add(-time.Hour), Config: vmConfig(mine)})
	got := backups(t, s, "pve1/qemu/104", provider.Identity{SMBIOSUUID: mine})
	if len(got.Backups) != 1 || !got.Backups[0].At.Equal(night.Add(-time.Hour)) {
		t.Fatalf("got %+v", got)
	}
	if len(got.Skipped) != 1 || !strings.Contains(got.Skipped[0], "belongs to another guest") {
		t.Errorf("skipped %q", got.Skipped)
	}
}

func TestAnUnfinishedOrBadBackupIsNotCounted(t *testing.T) {
	s := cluster(t,
		pvetest.Backup{Store: "pbs", VMID: 104, At: night, Config: vmConfig(mine), Unfinished: true},
		pvetest.Backup{Store: "pbs", VMID: 104, At: night.Add(-time.Hour), Config: vmConfig(mine), BadVerify: true})
	got := backups(t, s, "pve1/qemu/104", provider.Identity{SMBIOSUUID: mine})
	if len(got.Backups) != 0 || len(got.Skipped) != 2 || len(got.Gaps) != 0 {
		t.Fatalf("got %+v", got)
	}
}

// A container has no SMBIOS UUID; its network card's address says whose it is.
func TestAContainersBackupIsMatchedByItsNetworkCard(t *testing.T) {
	conf := func(mac string) string { return "hostname: ct\nnet0: name=eth0,bridge=vmbr0,hwaddr=" + mac + "\n" }
	s := cluster(t,
		pvetest.Backup{Store: "pbs", VMID: 200, Kind: "lxc", At: night, Config: conf("BC:24:11:00:00:01")},
		pvetest.Backup{Store: "pbs", VMID: 200, Kind: "lxc", At: night.Add(-time.Hour), Config: conf("BC:24:11:AA:BB:CC")})
	got := backups(t, s, "pve1/lxc/200", provider.Identity{MACs: []string{myMAC}})
	if len(got.Backups) != 1 || !got.Backups[0].At.Equal(night.Add(-time.Hour)) {
		t.Fatalf("got %+v", got)
	}
}

// Proxmox answers 200 with an empty list to a token that may not see the
// backups. That is not a machine without backups.
func TestHiddenBackupsAreAGapNotAnAbsence(t *testing.T) {
	for name, tc := range map[string]struct {
		privs map[string][]string
		want  string
	}{
		"no VM.Backup": {map[string][]string{
			"/storage": {"Datastore.Audit"}, "/storage/pbs": {"Datastore.AllocateSpace"}, "/storage/nas": {"Datastore.Allocate"}},
			"the token lacks VM.Backup on /vms/104"},
		"audit only": {map[string][]string{
			"/storage": {"Datastore.Audit"}, "/storage/pbs": {"Datastore.Audit"}, "/storage/nas": {"Datastore.Allocate"}, "/vms/104": {"VM.Backup"}},
			"the token lacks Datastore.AllocateSpace on /storage/pbs"},
		"a storage not listed": {map[string][]string{
			"/storage/nas": {"Datastore.Allocate", "Datastore.Audit"}, "/vms/104": {"VM.Backup"}},
			"the token lacks Datastore.Audit on /storage"},
	} {
		t.Run(name, func(t *testing.T) {
			s := cluster(t, pvetest.Backup{Store: "pbs", VMID: 104, At: night, Config: vmConfig(mine)})
			s.Privileges = tc.privs
			got := backups(t, s, "pve1/qemu/104", provider.Identity{SMBIOSUUID: mine})
			if len(got.Backups) != 0 || !strings.Contains(strings.Join(got.Gaps, "\n"), tc.want) {
				t.Fatalf("got %+v, want the gap %q", got, tc.want)
			}
		})
	}
}

func TestAnUnreachableStorageIsAGap(t *testing.T) {
	s := cluster(t)
	s.BackupStores[0].Status = "unknown"
	got := backups(t, s, "pve1/qemu/104", provider.Identity{SMBIOSUUID: mine})
	if len(got.Gaps) != 1 || !strings.Contains(got.Gaps[0], "pbs on pve1 is unknown") {
		t.Fatalf("got %+v", got)
	}
}

func TestBackupsNeedAnIdentity(t *testing.T) {
	s := cluster(t)
	c, _ := proxmox.NewClient(s.URL, pvetest.Token, false)
	_, err := c.GuestBackups(context.Background(), "pve1/qemu/104", provider.Identity{SMBIOSUUID: "00000000-0000-0000-0000-000000000000"}, 1)
	var no *provider.RefusedError
	if !errors.As(err, &no) {
		t.Fatalf("err %v, want a refusal", err)
	}
	if len(s.Requests) != 0 {
		t.Errorf("asked Proxmox anyway: %v", s.Requests)
	}
}
