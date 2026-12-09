package sim

import (
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	// Slots is the number of MinHash slots (one-permutation bins).
	Slots = 128
	// slotBits is log2(Slots): the top bits of a shingle hash pick the bin.
	slotBits = 7
	// SignatureVersion is the layout and algorithm version written in front
	// of every serialized signature. Bump it whenever Normalize, the hash,
	// K's meaning or the slot layout change.
	SignatureVersion = 1
	// SignatureBytes is the length of a serialized signature.
	SignatureBytes = 4 + 4*Slots

	densifySeed = 0x5ad3_c0de_51a1_0001
)

// Signature is a 128-slot one-permutation MinHash. A slot holds the low 32
// bits of the smallest shingle hash that fell in its bin; empty bins are
// filled by optimal densification, so two signatures are always comparable
// slot by slot. 32 bits make an accidental equal slot a 2^-32 event.
type Signature [Slots]uint32

// Sign computes the signature of a set (or of a multiset: duplicates do not
// change a minimum, so position hashes can be passed as they are; hashes in
// stop must be filtered by the caller). ok is false for an empty input.
//
// One-permutation hashing (Li, Owen, Zhang 2012): the top 7 bits of a hash
// pick one of the 128 bins, the low 32 bits are the value, every bin keeps
// its minimum. Optimal densification (Shrivastava 2017): an empty bin i
// copies the value of the first non-empty bin of the sequence
// mix64(seed ^ i<<32 ^ attempt) mod 128, the same sequence on every node.
func Sign(hs []uint64) (sig Signature, ok bool) {
	var filled [Slots]bool
	for i := range sig {
		sig[i] = ^uint32(0)
	}
	n := 0
	for _, h := range hs {
		b := h >> (64 - slotBits)
		v := uint32(h)
		if !filled[b] {
			filled[b], sig[b] = true, v
			n++
		} else if v < sig[b] {
			sig[b] = v
		}
	}
	if n == 0 {
		return sig, false
	}
	if n == Slots {
		return sig, true
	}
	orig := sig
	for i := 0; i < Slots; i++ {
		if filled[i] {
			continue
		}
		for attempt := uint64(1); ; attempt++ {
			j := mix64(densifySeed^uint64(i)<<32^attempt) & (Slots - 1)
			if filled[j] {
				sig[i] = orig[j]
				break
			}
			if attempt > 4*Slots*Slots { // unreachable in practice; stay total
				for k := 1; k < Slots; k++ {
					if j := (i + k) & (Slots - 1); filled[j] {
						sig[i] = orig[j]
						break
					}
				}
				break
			}
		}
	}
	return sig, true
}

// EstimateJaccard is the fraction of equal slots: an unbiased estimate of
// the Jaccard similarity of the two sets, standard error about
// sqrt(J(1-J)/128) (0.03 at J=0.85).
func EstimateJaccard(a, b *Signature) float64 {
	eq := 0
	for i := range a {
		if a[i] == b[i] {
			eq++
		}
	}
	return float64(eq) / Slots
}

// MarshalBinary serializes the signature for the signature bytea column:
// version byte, shingle size byte, two zero bytes, 128 little-endian uint32.
func (s *Signature) MarshalBinary() ([]byte, error) { return s.Encode(DefaultK), nil }

// Encode serializes the signature recording the shingle size k it was
// built with.
func (s *Signature) Encode(k int) []byte {
	b := make([]byte, SignatureBytes)
	b[0], b[1] = SignatureVersion, byte(k)
	for i, v := range s {
		binary.LittleEndian.PutUint32(b[4+4*i:], v)
	}
	return b
}

// DecodeSignature parses a serialized signature and checks that it was built
// by this version with shingle size k.
func DecodeSignature(b []byte, k int) (Signature, error) {
	var s Signature
	if len(b) != SignatureBytes {
		return s, fmt.Errorf("sim: signature is %d bytes, want %d", len(b), SignatureBytes)
	}
	if b[0] != SignatureVersion {
		return s, fmt.Errorf("sim: signature version %d, want %d", b[0], SignatureVersion)
	}
	if int(b[1]) != k {
		return s, fmt.Errorf("sim: signature built with k=%d, want %d", b[1], k)
	}
	if b[2] != 0 || b[3] != 0 {
		return s, errors.New("sim: signature header has non-zero reserved bytes")
	}
	for i := range s {
		s[i] = binary.LittleEndian.Uint32(b[4+4*i:])
	}
	return s, nil
}
