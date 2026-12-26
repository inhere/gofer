package waitnotice

import "testing"

func TestRipeAtTheGraceBoundary(t *testing.T) {
	const asked = 1000
	if ripe, at := GateRipe(asked+GateGraceSec-1, asked); ripe || at != asked+GateGraceSec {
		t.Fatalf("one second early: ripe=%v recheck=%d", ripe, at)
	}
	if ripe, at := GateRipe(asked+GateGraceSec, asked); !ripe || at != 0 {
		t.Fatalf("on the boundary: ripe=%v recheck=%d", ripe, at)
	}
}
