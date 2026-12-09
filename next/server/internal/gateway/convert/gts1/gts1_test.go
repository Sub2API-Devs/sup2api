package gts1

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testSignature = "CpcBAdHtim8xV1Y2ZQ0kq3NmS2RkU0lEUGx6S0xjN3Q=" // standard base64, as Gemini sends it

func TestBindingIsStableAndScoped(t *testing.T) {
	a := Binding([]byte("secret"), "12")
	assert.Len(t, a, 8)
	assert.Equal(t, a, Binding([]byte("secret"), "12"))
	assert.NotEqual(t, a, Binding([]byte("secret"), "12:1"), "a key index is its own scope")
	assert.NotEqual(t, a, Binding([]byte("other"), "12"), "a rotated secret invalidates old bindings")
}

func TestToolIDRoundTrip(t *testing.T) {
	binding := Binding([]byte("secret"), "7")
	encoded, err := EncodeToolID("toolu_01abc", binding, testSignature)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(encoded, "toolu_01abc__gts1_"+binding+"_"))

	signed, ok := DecodeToolID(encoded)
	require.True(t, ok)
	assert.Equal(t, Signed{ID: "toolu_01abc", Binding: binding, Signature: testSignature}, signed)
	assert.Equal(t, "toolu_01abc", RestoreToolID(encoded))
}

func TestThinkingSignatureRoundTrip(t *testing.T) {
	binding := Binding([]byte("secret"), "7")
	value := EncodeThinkingSignature(binding, testSignature)
	assert.True(t, strings.HasPrefix(value, "gts1."+binding+"."))
	assert.True(t, IsThinkingSignature(value))

	signed, ok := DecodeThinkingSignature(value)
	require.True(t, ok)
	assert.Equal(t, Signed{Binding: binding, Signature: testSignature}, signed)
}

func TestDecodeToolIDRejects(t *testing.T) {
	binding := Binding([]byte("secret"), "7")
	encoded, err := EncodeToolID("call_1", binding, testSignature)
	require.NoError(t, err)

	cases := map[string]string{
		"truncated by a client": encoded[:40],
		"one char short":        encoded[:len(encoded)-1],
		"length field forged":   strings.Replace(encoded, "_"+binding+"_", "_"+binding+"_9", 1),
		"binding not hex":       strings.Replace(encoded, binding, "zzzzzzzz", 1),
		"payload not base64url": "call_1__gts1_" + binding + "_4_ab+/",
		"no marker":             "toolu_plain",
		"claude native id":      "toolu_01A09q90qw90lq917835lq9",
	}
	for name, id := range cases {
		t.Run(name, func(t *testing.T) {
			_, ok := DecodeToolID(id)
			assert.False(t, ok)
			assert.Equal(t, id, RestoreToolID(id), "an id without a valid suffix is kept as is")
		})
	}
}

func TestDecodeToolIDSkipsMarkersThatDoNotCheckOut(t *testing.T) {
	binding := Binding([]byte("secret"), "7")

	// The original id holds the marker itself.
	encoded, err := EncodeToolID("call__gts1_deadbeef_3_abc", binding, testSignature)
	require.NoError(t, err)
	signed, ok := DecodeToolID(encoded)
	require.True(t, ok)
	assert.Equal(t, "call__gts1_deadbeef_3_abc", signed.ID)
	assert.Equal(t, testSignature, signed.Signature)

	// The payload holds the marker: base64url uses '_' and letters, so a
	// signature can encode to text containing "__gts1_".
	payload := "AV__gts1_deadbeef_4_AAAA"
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	require.NoError(t, err)
	require.Equal(t, byte(0x01), raw[0])
	signature := base64.StdEncoding.EncodeToString(raw[1:])
	encoded, err = EncodeToolID("call_2", binding, signature)
	require.NoError(t, err)
	require.Contains(t, encoded, "_"+payload)
	signed, ok = DecodeToolID(encoded)
	require.True(t, ok)
	assert.Equal(t, Signed{ID: "call_2", Binding: binding, Signature: signature}, signed)
}

func TestEncodeToolIDLimits(t *testing.T) {
	binding := Binding([]byte("secret"), "7")
	long := base64.StdEncoding.EncodeToString(make([]byte, 1600))
	id, err := EncodeToolID("call_1", binding, long)
	assert.ErrorIs(t, err, ErrTooLong)
	assert.Equal(t, "call_1", id)

	for name, signature := range map[string]string{
		"sentinel is not base64": "skip_thought_signature_validator",
		"empty":                  "",
	} {
		t.Run(name, func(t *testing.T) {
			id, err := EncodeToolID("call_1", binding, signature)
			assert.ErrorIs(t, err, ErrNotEncodable)
			assert.Equal(t, "call_1", id)
			assert.Empty(t, EncodeThinkingSignature(binding, signature))
		})
	}
}

func TestDecodeThinkingSignatureRejects(t *testing.T) {
	binding := Binding([]byte("secret"), "7")
	for name, value := range map[string]string{
		"claude native signature": "EqQBCgIYAhIM1gbcDa9GJwZA2b3hGgxBdjrkzLoky3dl1pkiMOYds",
		"bad binding":             "gts1.xyz.AQID",
		"bad payload":             "gts1." + binding + ".***",
		"no payload separator":    "gts1." + binding,
	} {
		t.Run(name, func(t *testing.T) {
			_, ok := DecodeThinkingSignature(value)
			assert.False(t, ok)
		})
	}
}

func TestReservedKindRestoresIDWithoutSignature(t *testing.T) {
	binding := Binding([]byte("secret"), "7")
	payload := base64.RawURLEncoding.EncodeToString([]byte{0x02, 1, 2, 3})
	id := "call_1__gts1_" + binding + "_6_" + payload
	require.Len(t, payload, 6)
	signed, ok := DecodeToolID(id)
	require.True(t, ok)
	assert.Equal(t, Signed{ID: "call_1", Binding: binding}, signed)
}

func TestContains(t *testing.T) {
	assert.True(t, Contains([]byte(`{"id":"a__gts1_x"}`)))
	assert.False(t, Contains([]byte(`{"id":"toolu_1"}`)))
}

// The wire format is shared with new-api: these values, computed
// independently (HMAC-SHA256 and base64url by hand), must not change.
func TestWireFormatIsFixed(t *testing.T) {
	binding := Binding([]byte("secret"), "7")
	assert.Equal(t, "e85b0cf3", binding)
	id, err := EncodeToolID("toolu_01abc", binding, testSignature)
	require.NoError(t, err)
	assert.Equal(t, "toolu_01abc__gts1_e85b0cf3_44_AQqXAQHR7YpvMVdWNmUNJKtzZktkZFNJRFBsektMYzd0", id)
	assert.Equal(t, "gts1.e85b0cf3.AQqXAQHR7YpvMVdWNmUNJKtzZktkZFNJRFBsektMYzd0", EncodeThinkingSignature(binding, testSignature))
}
