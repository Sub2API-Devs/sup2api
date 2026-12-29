// Package acp manages account-isolated official `agy acp` subprocesses over stdio JSON-RPC 2.0.
package acp

import (
	"encoding/base64"
	"regexp"
	"strings"
)

var validResponseIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)

type pbField struct {
	num      uint64
	wireType uint64
	bytesVal []byte
}

// ExtractThoughtSignatureFromStepPayload parses an agy steps.step_payload Protobuf message (without CGO),
// extracting field 20.14 (thoughtSignature as base64) and field 20.6 or 20.15 (upstream responseId).
func ExtractThoughtSignatureFromStepPayload(payload []byte) (thoughtSignature, responseID string) {
	for _, f := range parseProtobufFields(payload) {
		if f.num != 20 || f.wireType != 2 || len(f.bytesVal) == 0 {
			continue
		}
		sig, rid := parsePlannerResponseFields(f.bytesVal)
		if sig != "" {
			thoughtSignature = sig
		}
		if rid != "" && responseID == "" {
			responseID = rid
		}
	}
	return thoughtSignature, responseID
}

func parsePlannerResponseFields(buf []byte) (thoughtSignature, responseID string) {
	for _, sf := range parseProtobufFields(buf) {
		if sf.wireType != 2 || len(sf.bytesVal) == 0 {
			continue
		}
		if sf.num == 14 && len(sf.bytesVal) >= 16 {
			thoughtSignature = base64.StdEncoding.EncodeToString(sf.bytesVal)
		} else if (sf.num == 6 || sf.num == 15) && responseID == "" && len(sf.bytesVal) >= 8 && len(sf.bytesVal) <= 96 {
			cand := strings.TrimSpace(string(sf.bytesVal))
			if validResponseIDRE.MatchString(cand) {
				responseID = cand
			}
		}
	}
	return thoughtSignature, responseID
}

func parseProtobufFields(buf []byte) []pbField {
	fields, _ := parseProtobuf(buf)
	return fields
}

// parseProtobuf returns the fields up to the first malformed one, and whether there was none.
func parseProtobuf(buf []byte) (fields []pbField, whole bool) {
	for i := 0; i < len(buf); {
		tag, next, ok := readVarint(buf, i)
		if !ok || tag>>3 == 0 {
			return fields, false
		}
		field, after, valid := consumeWireValue(buf, next, tag>>3, tag&7)
		if !valid {
			return fields, false
		}
		fields = append(fields, field)
		i = after
	}
	return fields, true
}

func consumeWireValue(buf []byte, i int, fn, wt uint64) (pbField, int, bool) {
	n := len(buf)
	switch wt {
	case 0:
		_, next, ok := readVarint(buf, i)
		return pbField{num: fn, wireType: wt}, next, ok
	case 1:
		if i+8 > n {
			return pbField{}, 0, false
		}
		return pbField{num: fn, wireType: wt}, i + 8, true
	case 5:
		if i+4 > n {
			return pbField{}, 0, false
		}
		return pbField{num: fn, wireType: wt}, i + 4, true
	case 2:
		ln, next, ok := readVarint(buf, i)
		if !ok || ln > uint64(n-next) {
			return pbField{}, 0, false
		}
		end := next + int(ln)
		return pbField{num: fn, wireType: wt, bytesVal: buf[next:end]}, end, true
	default:
		return pbField{}, 0, false
	}
}

func readVarint(buf []byte, start int) (uint64, int, bool) {
	var val uint64
	var shift uint
	for i := start; i < len(buf); i++ {
		b := buf[i]
		val |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return val, i + 1, true
		}
		shift += 7
		if shift >= 64 {
			return 0, 0, false
		}
	}
	return 0, 0, false
}
