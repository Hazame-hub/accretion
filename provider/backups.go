package provider

import (
	"context"
	"time"
)

// Backup is one finished backup of a machine, as the provider lists it. It
// says that a copy exists, not that it restores.
type Backup struct {
	// At is when it was started: what is in it is at least that old.
	At time.Time `json:"at"`
	// Where is the storage it is on.
	Where string `json:"where"`
	// ID is the provider's own name for it.
	ID        string `json:"id"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

// BackupList is what a provider could say about a machine's backups.
type BackupList struct {
	// Backups are this machine's, matched by identity, newest first.
	Backups []Backup `json:"backups"`
	// Skipped says, newest first, which ones listed under the machine's
	// number were not counted, and why: they belong to another machine that
	// had the number, or they are not usable.
	Skipped []string `json:"skipped,omitempty"`
	// Gaps says what could not be looked at. A backup that was found is real
	// with or without them; with any of them, one that was not found may
	// still exist.
	Gaps []string `json:"gaps,omitempty"`
}

// Backups is a Session whose provider lists backups. One that does not keep
// them does not implement it, and whether a machine is backed up is then
// unknown.
type Backups interface {
	// Backups lists up to limit backups of the machine at ref that carry id.
	// The number in ref is where to look; id decides whose they are, because
	// a number is given to another machine once it is free.
	Backups(ctx context.Context, ref Ref, id Identity, limit int) (BackupList, error)
}
