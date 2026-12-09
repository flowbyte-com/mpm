// Package cohort0031 implements the fixed, one-off MH-001B cohort remediation utility.
package cohort0031

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/flowbyte-com/mpm/internal/buildinfo"
	_ "github.com/mattn/go-sqlite3"
)

const (
	CohortDigest           = "e2804ed431afc94a3ec4ff2de20abd9d65eebd5ff72b1b7c98eb65fb63d8fe74"
	CohortNewlineDigest    = "407a28bf27b7b058e6d2430de872bd28e014de760bb5e6d6d77fe458219483a7"
	Operation              = "cohort_remove"
	PolicyVersion          = "mh001a-r003-cohort0031"
	SchemaFingerprint      = "a31876f99d62e94c6d0753081c496ce2e10bd0d9ea1acefb56fa28693c1acd54"
	SchemaFullHash         = "08360f4720d608717c45a4cba6ca2f4ac44f1a499fda4993ae2404e60fceed85"
	MigrationInventoryHash = "b91ab73a6197ad661011800285aaf4bec215499d4a754e26263325ef4c969429"
	SupportedRelease       = "v0.1.0-mh001a-retention-safety"
	SupportedReleaseCommit = "fab4d63fd23288f3f90f39be0af8eaf896838fb5"
	ApprovalPrefix         = "cohort.approval."
	ManifestFormat         = "mpm-cohort-remediation-manifest/v3"
	ExportFormat           = "mpm-cohort-export/v1"
)

//go:embed cohort.json
var cohortJSON []byte

var (
	ErrAuthority = errors.New("cohort0031: fixed cohort authority mismatch")
	// SourceTree and SourceDirty are stamped by make build-cohort from the
	// committed source checkout; they are never caller-supplied.
	SourceTree  = ""
	SourceDirty = "unknown"
)

// BuildCommit returns the utility's authoritative compiled commit.
func BuildCommit() string { return buildinfo.Commit }

// CohortIDs returns the embedded fixed historical inventory.
func CohortIDs() ([]string, error) {
	var ids []string
	if err := json.Unmarshal(cohortJSON, &ids); err != nil {
		return nil, err
	}
	if DigestJSON(ids) != CohortDigest {
		return nil, ErrAuthority
	}
	return ids, nil
}

// DigestJSON returns the canonical compact-JSON digest of an ID set.
func DigestJSON(ids []string) string {
	b, _ := json.Marshal(ids)
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
