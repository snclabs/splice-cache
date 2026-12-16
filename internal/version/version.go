// Package version is the single place every version number of SpliceCache is
// declared. The release version changes with every release; the contract
// versions below change only when the corresponding contract changes, so a
// release can be rolled back without guessing what it is compatible with.
package version

import "runtime"

// Release, Commit and BuildDate are stamped at build time:
//
//	go build -ldflags "-X .../internal/version.Release=$(cat VERSION) ..."
var (
	Release   = "0.0.0-dev"
	Commit    = "unknown"
	BuildDate = "unknown"
)

const (
	// API is the HTTP path generation (/v1/...).
	API = "v1"
	// DataSchema is the layout of stored records and store keys. Records
	// written under another schema are never read; they age out or are
	// dropped by starting a new generation.
	DataSchema = 1
	// KeyPrefix is the default store key prefix for DataSchema.
	KeyPrefix = "sc:v1"
	// Config is the accepted value of the top-level "version" key.
	Config = 1
	// Plan is the structured plan contract exchanged with planners.
	Plan = 1
	// Policy is the verification policy generation recorded on each entry.
	Policy = 1
	// Index is the layout of the derived semantic index.
	Index = 1
)

// Info is the version block reported by `info` and `version`.
type Info struct {
	Release    string `json:"release"`
	Commit     string `json:"commit"`
	BuildDate  string `json:"build_date"`
	Go         string `json:"go"`
	OS         string `json:"os"`
	Arch       string `json:"arch"`
	API        string `json:"api"`
	DataSchema int    `json:"data_schema"`
	Config     int    `json:"config_schema"`
	Plan       int    `json:"plan_contract"`
	Policy     int    `json:"policy"`
	Index      int    `json:"index_layout"`
}

// Get returns the version block of this build.
func Get() Info {
	return Info{
		Release: Release, Commit: Commit, BuildDate: BuildDate,
		Go: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH,
		API: API, DataSchema: DataSchema, Config: Config, Plan: Plan, Policy: Policy, Index: Index,
	}
}
