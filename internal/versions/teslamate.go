// Package versions knows TeslaMate releases and checks GitHub for newer
// releases of Tesymate server and TeslaMate.
package versions

import "sort"

// teslaMateRelease is a TeslaMate release and the newest migration it ships.
type teslaMateRelease struct {
	Version string
	Schema  int64
}

// teslaMateReleases maps TeslaMate releases (v2.0.0 onwards) to their newest
// migration, oldest first. Generated from the TeslaMate repository tags with:
//
//	for t in $(git tag -l 'v*' --sort=v:refname | grep -v -- -); do
//	  echo "$t $(git ls-tree -r --name-only $t | grep priv/repo/migrations/ | sed 's#.*/##' | cut -c1-14 | sort | tail -1)"
//	done
//
// Add new releases here when raising store.MaxTestedSchemaVers.
var teslaMateReleases = []teslaMateRelease{
	{"2.0.0", 20250407155134},
	{"2.1.0", 20250613133700},
	{"2.1.1", 20250613133700},
	{"2.2.0", 20250924215353},
	{"3.0.0", 20251225150000},
	{"3.1.0", 20260411070212},
	{"4.0.0", 20260411070212},
	{"4.0.1", 20260411070212},
	{"4.1.0", 20260808090000},
	{"4.1.1", 20260808090000},
	{"4.2.0", 20260808090000},
	{"4.3.0", 20260808090000},
	{"4.4.0", 20261014120000},
	{"4.5.0", 20261102130000},
	{"4.6.0", 20261208120000},
}

// TeslaMateVersion returns the range of known releases that ship exactly this
// schema: min is the first, max the last (empty when it equals min). Both are
// empty when no known release has this schema.
func TeslaMateVersion(schema int64) (min, max string) {
	for _, r := range teslaMateReleases {
		if r.Schema != schema {
			continue
		}
		if min == "" {
			min = r.Version
		} else {
			max = r.Version
		}
	}
	return min, max
}

// TeslaMateMinVersion is the first release that ships the given migration or a
// newer one, used to name the oldest supported release.
func TeslaMateMinVersion(minSchema int64) string {
	i := sort.Search(len(teslaMateReleases), func(i int) bool { return teslaMateReleases[i].Schema >= minSchema })
	if i == len(teslaMateReleases) {
		return ""
	}
	return teslaMateReleases[i].Version
}

// teslaMateSchema returns the schema a known release ships, or 0.
func teslaMateSchema(version string) int64 {
	for _, r := range teslaMateReleases {
		if Compare(r.Version, version) == 0 {
			return r.Schema
		}
	}
	return 0
}
