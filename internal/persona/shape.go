package persona

import "hash/fnv"

// shapes is the fixed set of avatar silhouettes a persona may choose via
// avatar_shape. The frontend renders each as a small SVG with static eyes.
var shapes = []string{"circle", "blob", "square", "triangle", "hexagon", "sm_flower"}

// ValidShape reports whether s is one of the fixed avatar shapes.
func ValidShape(s string) bool {
	for _, v := range shapes {
		if s == v {
			return true
		}
	}
	return false
}

// assignShape picks a stable shape for a persona ID — same determinism
// contract as assignColor (color.go): same ID, same shape, across restarts
// and machines. The hash input is salted ("shape:" prefix) so shape and
// color are independent: len(shapes) divides len(palette) evenly, so
// hashing the bare ID for both would make shape a deterministic function
// of color (hash%5 is fully determined by hash%10), defeating the point
// of having two separately configurable visual attributes.
func assignShape(id string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte("shape:" + id))
	return shapes[h.Sum32()%uint32(len(shapes))]
}
