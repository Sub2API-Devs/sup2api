package convert

import (
	"slices"
	"strings"
)

// What the transition converters (chat -> responses, the image pairs) share
// with the protocol units that moved to the SDK (sdk/irconv/canon), kept
// here until the pairs go through the IR.

// members returns the member names of o in sorted order, removing null
// members (null means "not set").
func members(o jobject) []string {
	names := make([]string, 0, len(o))
	for k, v := range o {
		if v == nil {
			delete(o, k)
			continue
		}
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}

// dropUnknown removes the null members of o and the members not listed,
// reporting each removed non-null member's path to drop.
func dropUnknown(o jobject, path string, drop func(path string), names ...string) {
	for _, k := range members(o) {
		if !slices.Contains(names, k) {
			delete(o, k)
			drop(path + "." + k)
		}
	}
}

// responsesItemLoss is the loss category of a Responses item of a type
// that is left out.
func responsesItemLoss(typ string) LossCategory {
	if strings.HasSuffix(typ, "_call") || strings.HasSuffix(typ, "_output") || strings.HasPrefix(typ, "mcp_") {
		return LossTool
	}
	return LossOther
}
