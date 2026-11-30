package theme

import "testing"

func TestElectricShaderCompilesAndFrameComputes(t *testing.T) {
	u := loadElectricShader()
	if u == nil || u.prog == nil {
		t.Fatal("electric.kage failed to compile")
	}
	var e electricity
	e.frame(280, 1.25, false)
	if e.count != elMaxPoints {
		t.Fatalf("e.count = %d, want %d", e.count, elMaxPoints)
	}
	e.frame(280, 1.25, true)
	if e.count != elMaxPoints {
		t.Fatalf("still e.count = %d, want %d", e.count, elMaxPoints)
	}
}
