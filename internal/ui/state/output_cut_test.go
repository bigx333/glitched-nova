package state

import "testing"

func TestOutputFromTheMiddleIsCut(t *testing.T) {
	s := &AppState{}
	key := ItemKey{"t", "i"}
	s.addCommandOutput(key, "same line\n", 500, false)
	s.addCommandOutput(key, "more\n", 510, false)
	if !s.CommandOutputs[key].Cut {
		t.Error("the missing beginning isn't noticed")
	}
	other := ItemKey{"t", "j"}
	s.addCommandOutput(other, "one\n", 0, false)
	s.addCommandOutput(other, "two\n", 4, false)
	if s.CommandOutputs[other].Cut {
		t.Error("nothing is missing")
	}
	s.addCommandOutput(other, "nine\n", 32, false)
	if !s.CommandOutputs[other].Cut {
		t.Error("the gap isn't noticed")
	}
}
