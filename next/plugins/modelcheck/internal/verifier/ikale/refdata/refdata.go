// Package refdata is the Ikale fingerprint reference data the plugin is
// built with: a bundle.json and its shared_detector.bin as published
// (zstd-compressed, the parts concatenated). It is fixed per plugin version,
// so every node running one version scores with the same data; it is
// updated with `go generate ./internal/verifier/ikale/refdata`, which also
// rewrites version.json, and then the plugin version is raised.
package refdata

import (
	_ "embed"
	"encoding/json"
)

//go:generate go run ./update

// Bundle is bundle.json: the models of the bank, built_at, the detector's
// sha256.
//
//go:embed bundle.json
var Bundle []byte

// Detector is shared_detector.bin, zstd-compressed.
//
//go:embed shared_detector.bin.zst
var Detector []byte

//go:embed version.json
var versionJSON []byte

// Version records where the data came from and its digests.
type Version struct {
	// BuiltAt is the bank's built_at, the version the results record.
	BuiltAt string `json:"built_at"`
	// DetectorSHA256 is the sha256 of shared_detector.bin (bundle.json's).
	DetectorSHA256 string `json:"detector_sha256"`
	// CompressedSHA256 and CompressedBytes describe shared_detector.bin.zst.
	CompressedSHA256 string `json:"compressed_sha256"`
	CompressedBytes  int    `json:"compressed_bytes"`
	Source           string `json:"source"`
	FetchedAt        string `json:"fetched_at"`
}

// Info is version.json.
func Info() Version {
	var v Version
	if err := json.Unmarshal(versionJSON, &v); err != nil {
		panic("refdata: invalid version.json: " + err.Error())
	}
	return v
}
