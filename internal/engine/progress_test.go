package engine

import (
	"math"
	"testing"
)

type genEvent struct {
	stage, detail    string
	pass             int
	completed, total int64
	wantMsg          string
	wantFrac         float64 // NaN: only check it does not fall
}

func runEvents(t *testing.T, g *generationProgress, evs []genEvent) {
	t.Helper()
	prev := 0.0
	for i, e := range evs {
		f, msg := g.event(e.stage, e.detail, e.pass, e.completed, e.total)
		if f < prev {
			t.Errorf("event %d (%s %d/%d): the fraction fell from %v to %v", i, e.stage, e.completed, e.total, prev, f)
		}
		if f > 1 {
			t.Errorf("event %d: fraction %v above 1", i, f)
		}
		prev = f
		if e.wantMsg != "" && msg != e.wantMsg {
			t.Errorf("event %d: message %q, want %q", i, msg, e.wantMsg)
		}
		if !math.IsNaN(e.wantFrac) && math.Abs(f-e.wantFrac) > 1e-9 {
			t.Errorf("event %d (%q): fraction %v, want %v", i, msg, f, e.wantFrac)
		}
	}
}

// One image: the steps fill the sampled share, decoding holds it there and
// says so — it does not fall back to 0 and count tiles as steps.
func TestOneImageProgressRisesAndNamesThePhase(t *testing.T) {
	runEvents(t, newGenerationProgress(1, false), []genEvent{
		{"preparing", "", 0, 0, 0, "preparing", 0},
		{"conditioning", "positive_prompt", 0, 0, 0, "encoding the prompt", 0},
		{"sampling", "", 1, 0, 8, "step 0/8", 0},
		{"sampling", "", 1, 4, 8, "step 4/8", 0.5 * sampledShare},
		{"sampling", "", 1, 8, 8, "step 8/8", sampledShare},
		{"vae_decode", "", 1, 0, 0, "decoding the image", sampledShare},
	})
}

// A batch counts images, each from 0 to its steps, across one rising
// fraction.
func TestABatchNamesTheImageAndKeepsRising(t *testing.T) {
	runEvents(t, newGenerationProgress(3, false), []genEvent{
		{"sampling", "", 1, 4, 8, "image 1/3: step 4/8", 0.5 / 3 * sampledShare},
		{"sampling", "", 1, 8, 8, "image 1/3: step 8/8", 1.0 / 3 * sampledShare},
		{"sampling", "", 2, 0, 8, "image 2/3: step 0/8", 1.0 / 3 * sampledShare},
		{"sampling", "", 3, 8, 8, "image 3/3: step 8/8", sampledShare},
		{"vae_decode", "", 3, 0, 0, "decoding the image", sampledShare},
	})
}

// hires.fix samples every image again: passes N+1..2N are the hires passes
// of images 1..N, and the upscale between them is named.
func TestHiresPassesAreNamedAndCounted(t *testing.T) {
	runEvents(t, newGenerationProgress(2, true), []genEvent{
		{"sampling", "", 1, 20, 20, "image 1/2: step 20/20", 0.25 * sampledShare},
		{"sampling", "", 2, 20, 20, "image 2/2: step 20/20", 0.5 * sampledShare},
		// A model or lanczos upscaler decodes before it upscales: that
		// decode is not the last one, and the fraction holds.
		{"vae_decode", "", 2, 0, 0, "decoding the image", 0.5 * sampledShare},
		{"upscaling", "hires", 2, 0, 0, "upscaling for hires.fix", 0.5 * sampledShare},
		{"vae_encode", "", 2, 0, 0, "encoding the upscaled image", 0.5 * sampledShare},
		{"sampling", "", 3, 5, 10, "image 1/2: hires step 5/10", 0.625 * sampledShare},
		{"sampling", "", 4, 10, 10, "image 2/2: hires step 10/10", sampledShare},
	})
	runEvents(t, newGenerationProgress(1, true), []genEvent{
		{"sampling", "", 1, 20, 20, "step 20/20", 0.5 * sampledShare},
		{"sampling", "", 2, 5, 10, "hires step 5/10", 0.75 * sampledShare},
	})
}

// Passes beyond the plan, an unknown total, odd counts and unknown stages
// never push the fraction past the sampled share or back down.
func TestUnplannedEventsNeitherOverrunNorFall(t *testing.T) {
	runEvents(t, newGenerationProgress(1, false), []genEvent{
		{"sampling", "high_noise", 1, 10, 10, "step 10/10", sampledShare},
		{"sampling", "low_noise", 2, 3, 10, "step 3/10", sampledShare},
		{"sampling", "", 2, 0, 0, "step 0", sampledShare},
		{"sampling", "", 0, -5, 10, "", sampledShare},
		{"sampling", "", 1, 99, 10, "", sampledShare},
		{"audio_decode", "", 0, 0, 0, "audio_decode", sampledShare},
	})
	runEvents(t, newGenerationProgress(0, false), []genEvent{
		{"sampling", "", 1, 5, 10, "step 5/10", 0.5 * sampledShare},
	})
	runEvents(t, newGenerationProgress(1, false), []genEvent{
		{"preparing", "loras", 0, 0, 0, "applying LoRAs", 0},
		{"conditioning", "image_condition", 0, 0, 0, "encoding the input image", 0},
		{"vae_encode", "", 0, 0, 0, "encoding the input image", 0},
	})
}

// The standalone upscale counts tiles, and says so.
func TestTileProgressRisesAndSaysTile(t *testing.T) {
	var tp tileProgress
	prev := 0.0
	for _, c := range []struct {
		step, steps int
		msg         string
		frac        float64
	}{
		{0, 16, "tile 0/16", 0}, {8, 16, "tile 8/16", 0.5}, {16, 16, "tile 16/16", 1},
		{0, 16, "tile 0/16", 1}, {3, 0, "tile 3", 1}, {40, 16, "tile 40/16", 1},
	} {
		f, msg := tp.event(c.step, c.steps)
		if f < prev || msg != c.msg || f != c.frac {
			t.Errorf("(%d,%d) = %v %q, want %v %q", c.step, c.steps, f, msg, c.frac, c.msg)
		}
		prev = f
	}
}
