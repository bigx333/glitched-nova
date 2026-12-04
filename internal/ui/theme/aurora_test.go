package theme

import "testing"

func TestAuroraShaderCompilesAndFrameComputes(t *testing.T) {
	u := loadAuroraShader()
	if u == nil || u.prog == nil {
		t.Fatal("aurora.kage failed to compile")
	}

	var live auroraFrame
	live.compute(1280, 1.25, false, 0)

	for k := range 3 {
		minY, maxY := float32(10), float32(-10)
		for i := range auroraSamples {
			y := live.curtainY[i*4+k]
			w := live.curtainW[i*4+k]
			if y < -1 || y > 2 || w < -2 || w > 2 {
				t.Fatalf("curtain %d sample %d out of expected range: y=%v w=%v", k, i, y, w)
			}
			minY = min(minY, y)
			maxY = max(maxY, y)
		}
		if maxY-minY <= 1e-4 {
			t.Fatalf("curtain %d height curve unexpectedly flat: min=%v max=%v", k, minY, maxY)
		}
	}

	// Reduced-motion mode must produce identical frames regardless of timestamp.
	var stillA, stillB auroraFrame
	stillA.compute(1280, 0.5, true, 0)
	stillB.compute(1280, 42.0, true, 0)
	if stillA != stillB {
		t.Fatal("expected still=true auroraFrame to be deterministic across timestamps")
	}
}
