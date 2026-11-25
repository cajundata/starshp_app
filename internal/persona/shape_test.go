package persona

import "testing"

func TestAssignShapeIsDeterministicAndValid(t *testing.T) {
	for _, id := range []string{"scout", "skeptic", "editor", "assistant"} {
		a, b := assignShape(id), assignShape(id)
		if a != b {
			t.Errorf("assignShape(%q) not deterministic: %q vs %q", id, a, b)
		}
		if !ValidShape(a) {
			t.Errorf("assignShape(%q) = %q, not a valid shape", id, a)
		}
	}
}

func TestValidShapeRejectsUnknownAndWrongCase(t *testing.T) {
	for _, bad := range []string{"", "star", "Circle", "BLOB", "blob "} {
		if ValidShape(bad) {
			t.Errorf("ValidShape(%q) = true, want false", bad)
		}
	}
}

func TestValidShapeAcceptsFixedSet(t *testing.T) {
	for _, s := range []string{"circle", "blob", "square", "triangle", "hexagon"} {
		if !ValidShape(s) {
			t.Errorf("ValidShape(%q) = false, want true", s)
		}
	}
}
