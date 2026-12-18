// Command update downloads the published Ikale reference data into the
// refdata package (bundle.json, shared_detector.bin.zst, version.json) and
// checks that it loads. Run it from the refdata directory:
//
//	go generate ./internal/verifier/ikale/refdata              (from the plugin)
//	go run ./update [-source https://lm.ikale.io/data/]       (from refdata)
//
// Then raise the plugin version: the data is part of its content.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
)

func main() {
	source := flag.String("source", lmfpd.DefaultDataURLs[0], "data source, a base URL ending in /")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := update(ctx, *source); err != nil {
		log.Fatal(err)
	}
}

func update(ctx context.Context, source string) error {
	bundle, err := get(ctx, source+"bundle.json")
	if err != nil {
		return err
	}
	var b struct {
		BuiltAt string `json:"built_at"`
		Files   map[string]struct {
			Parts  []string `json:"parts"`
			SHA256 string   `json:"sha256"`
		} `json:"files"`
	}
	if err := json.Unmarshal(bundle, &b); err != nil {
		return fmt.Errorf("bundle.json: %w", err)
	}
	file, ok := b.Files["shared_detector.bin"]
	if !ok {
		return fmt.Errorf("bundle.json does not list shared_detector.bin")
	}
	var compressed []byte
	for _, part := range file.Parts {
		chunk, err := get(ctx, source+"chunks/"+part)
		if err != nil {
			return err
		}
		compressed = append(compressed, chunk...)
	}
	det, err := lmfpd.LoadBundle(bundle, compressed)
	if err != nil {
		return fmt.Errorf("the downloaded data does not load: %w", err)
	}
	sum := sha256.Sum256(compressed)
	version, err := json.MarshalIndent(map[string]any{
		"built_at":          det.BuiltAt(),
		"detector_sha256":   file.SHA256,
		"compressed_sha256": hex.EncodeToString(sum[:]),
		"compressed_bytes":  len(compressed),
		"source":            source,
		"fetched_at":        time.Now().UTC().Format(time.RFC3339),
	}, "", "  ")
	if err != nil {
		return err
	}
	for name, data := range map[string][]byte{
		"bundle.json": bundle, "shared_detector.bin.zst": compressed, "version.json": append(version, '\n'),
	} {
		if err := os.WriteFile(name, data, 0o644); err != nil {
			return err
		}
	}
	fmt.Printf("reference data built_at %s, detector sha256 %s, %d bytes compressed\n", det.BuiltAt(), file.SHA256, len(compressed))
	return nil
}

func get(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}
