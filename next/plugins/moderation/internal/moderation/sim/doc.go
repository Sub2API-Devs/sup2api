// Package sim is the near-duplicate ("similar") block cache of the
// moderation plugin: it decides whether a request is close enough to
// content an auditor or a person already blocked to be blocked without
// asking the auditor again.
//
// It only does blocks. A pass is never inferred from similarity (a near
// copy judged "pass" would let violating variants through), and the exact
// verdict cache stays first: a segment the exact cache passed is never
// blocked by this package (the caller drops it, see Residual).
//
// The pipeline, all pure and deterministic across nodes:
//
//	Normalize      strong normalization for this layer only (NFKC-like
//	               folding, case fold, homoglyphs, no punctuation/space)
//	Shingles       character k-grams (default 4) hashed to 64 bits with
//	               FNV-1a 64 + a splitmix64 finalizer, minus a stop set of
//	               template shingles
//	Sign           one-permutation MinHash with optimal densification,
//	               128 slots of 32 bits (Signature, 516 bytes serialized)
//	Index          in-memory LSH (b=32 bands × r=4 rows), partitioned by
//	               scope, capacity bounded, least recently hit evicted
//	Matcher        windows long text (128/256/1024 runes, 50% overlap),
//	               queries the
//	               positive and the negative index, reranks candidates with
//	               exact Jaccard and containment on residual shingles
//	Decide         thresholds → none / review / block with an explanation
//
// The PostgreSQL tables that hold the authoritative entries are described in
// SCHEMA.md; this package does not touch the database.
//
// Changing the normalization, K, the hash or the slot layout changes every
// signature: bump SignatureVersion and rebuild the index.
package sim
