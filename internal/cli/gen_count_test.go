package cli

import (
	"testing"

	"github.com/nlink-jp/image-forge/internal/engine"
)

// --count runs one Render per image; the events it prints rise across the
// whole run and name the image, where each Render alone restarts from 0.
func TestCountEventRisesAcrossTheRun(t *testing.T) {
	for _, c := range []struct {
		ev       engine.Event
		i, n     int
		wantFrac float64
		wantMsg  string
	}{
		{engine.Event{Kind: "progress", Progress: 0.5, Message: "step 4/8"}, 0, 1, 0.5, "step 4/8"},
		{engine.Event{Kind: "progress", Progress: 0.5, Message: "step 4/8"}, 0, 2, 0.25, "image 1/2: step 4/8"},
		{engine.Event{Kind: "progress", Progress: 0, Message: "step 0/8"}, 1, 2, 0.5, "image 2/2: step 0/8"},
		{engine.Event{Kind: "done", Progress: 1, Output: "a.png"}, 0, 2, 0.5, ""},
		{engine.Event{Kind: "done", Progress: 1, Output: "b.png"}, 1, 2, 1, ""},
		{engine.Event{Kind: "load", Message: "/m.safetensors"}, 1, 2, 0, "/m.safetensors"},
	} {
		got := countEvent(c.ev, c.i, c.n)
		if got.Progress != c.wantFrac || got.Message != c.wantMsg || got.Output != c.ev.Output {
			t.Errorf("countEvent(%+v, %d, %d) = %+v, want progress %v message %q", c.ev, c.i, c.n, got, c.wantFrac, c.wantMsg)
		}
	}
}
