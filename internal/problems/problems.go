// Package problems holds the base of the RFC 9457 problem type URIs the server emits.
//
// Clients match on the slug after the last "/", never on the full URI, so the base can
// change without breaking older apps.
package problems

// Base is the only place the problem type domain is written. Change it here.
const Base = "https://tesymate.com/problems/"

// Type returns the problem type URI for slug.
func Type(slug string) string { return Base + slug }
