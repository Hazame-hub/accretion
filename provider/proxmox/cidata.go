package proxmox

import (
	"time"

	"github.com/hazame-hub/accretion/provider/seediso"
)

// The seed ISO writer moved to package seediso so that every provider that
// hands a guest a NoCloud seed or an answer disc writes the same bytes. These
// names stay so existing callers (Sybil Continuum's among them) are unchanged.

// ISOSector is an ISO 9660 sector.
const ISOSector = seediso.ISOSector

// CidataLabel is the volume label cloud-init's NoCloud datasource looks for.
const CidataLabel = seediso.CidataLabel

// OEMDRVLabel is the volume label Anaconda reads a kickstart from.
const OEMDRVLabel = seediso.OEMDRVLabel

// BuildNoCloudISO is seediso.BuildNoCloudISO.
func BuildNoCloudISO(files map[string][]byte, when time.Time) ([]byte, error) {
	return seediso.BuildNoCloudISO(files, when)
}

// BuildSeedISO is seediso.BuildSeedISO.
func BuildSeedISO(label string, files map[string][]byte, when time.Time) ([]byte, error) {
	return seediso.BuildSeedISO(label, files, when)
}

// UCS2 is seediso.UCS2.
func UCS2(s string) []byte { return seediso.UCS2(s) }
