package httpapi

import "encoding/json"

// Nullable is a JSON field of a partial update that tells an absent field
// (Set false) from an explicit null (Valid false) and a value (V).
type Nullable[T any] struct {
	Set   bool
	Valid bool
	V     T
}

func (n *Nullable[T]) UnmarshalJSON(b []byte) error {
	n.Set = true
	if string(b) == "null" {
		var zero T
		n.Valid, n.V = false, zero
		return nil
	}
	n.Valid = true
	return json.Unmarshal(b, &n.V)
}

// Ptr is the value, nil when the field is absent or null.
func (n Nullable[T]) Ptr() *T {
	if !n.Valid {
		return nil
	}
	return &n.V
}
