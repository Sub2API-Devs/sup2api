package lmfpd

// This file is not part of upstream lmfpd v0.2.2: sub2api's modelcheck plugin
// adds it (see SUB2API.md) to load reference data it embeds in its binary,
// as its sandbox can neither download the data nor read files.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/klauspost/compress/zstd"
)

// LoadBundle returns a Detector for reference data held in memory: a
// bundle.json and its shared_detector.bin, zstd-compressed as published (the
// parts of the bundle's file entry concatenated). It applies the schema
// checks of a download and also checks the detector against the bundle's
// sha256. Nothing is read from the network or a cache.
func LoadBundle(bundleJSON, compressedDetector []byte) (*Detector, error) {
	var b bundle
	if err := json.Unmarshal(bundleJSON, &b); err != nil {
		return nil, fmt.Errorf("lmfpd: bundle.json: %w", err)
	}
	if b.Schema != dataSchema || b.DetectorSchema != detectorSchema {
		return nil, fmt.Errorf("data schema %s/%s is not supported by this SDK version. Upgrade lmfpd.",
			jsString(b.Schema), jsString(b.DetectorSchema))
	}
	file, ok := b.Files[detectorFile]
	if !ok {
		return nil, errors.New("bundle.json does not list " + detectorFile + ".")
	}
	decoder, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	detectorBytes, err := decoder.DecodeAll(compressedDetector, nil)
	decoder.Close()
	if err != nil {
		return nil, err
	}
	if sum := sha256.Sum256(detectorBytes); file.SHA256 != "" && hex.EncodeToString(sum[:]) != file.SHA256 {
		return nil, fmt.Errorf("lmfpd: %s does not match the sha256 of bundle.json", detectorFile)
	}
	det, err := decodeDetector(detectorBytes)
	if err != nil {
		return nil, err
	}
	return newDetector(&b.bank, det)
}
