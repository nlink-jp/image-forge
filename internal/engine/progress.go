package engine

import "fmt"

// generationProgress turns sd.cpp's generation events into one fraction that
// only rises, and a message that names the phase.
//
// sd.cpp's older progress callback carried only (step, steps): it fired for
// every sampling step and again for every tile of a tiled VAE decode or ESRGAN
// pass, so after sampling the fraction fell back toward 0 and the message
// called tiles "steps" ("step 140/140" for an 8-step render). Its generation
// events name the stage and count sampling passes instead. A generation of N
// images samples N passes, and N more when hires.fix runs: pass k of the
// first N is image k, pass N+k is image k's hires pass. Sampling fills the
// fraction up to sampledShare; what follows (decoding) holds it there, and
// the session reports 1 when the images are written.
//
// Pure (no cgo) so it is tested without the runtime.
type generationProgress struct {
	batch int
	hires bool
	last  float64
}

// sampledShare is the fraction sampling fills; decoding and writing the
// images take the rest.
const sampledShare = 0.95

func newGenerationProgress(batch int, hires bool) *generationProgress {
	if batch < 1 {
		batch = 1
	}
	return &generationProgress{batch: batch, hires: hires}
}

// event maps one generation event to the fraction and message to report.
// pass counts sampling passes from 1; completed and total count the steps of
// the current pass (total 0 means unknown).
func (g *generationProgress) event(stage, detail string, pass int, completed, total int64) (float64, string) {
	var msg string
	switch stage {
	case "sampling":
		msg = g.sampling(pass, completed, total)
	case "preparing":
		// sd.cpp passes its LoRA step ("loras") whether or not any LoRA
		// was asked for, so it is not named apart.
		msg = "preparing"
	case "conditioning":
		msg = "encoding the prompt"
		if detail == "image_condition" {
			msg = "encoding the input image"
		}
	case "vae_encode":
		// Before any pass it is the init image; after one, hires.fix
		// encoding the image it upscaled.
		msg = "encoding the input image"
		if pass > 0 {
			msg = "encoding the upscaled image"
		}
	case "vae_decode":
		msg = "decoding the image"
		// hires.fix with a model or lanczos upscaler decodes between the
		// passes too; only the decode after the last pass completes sampling.
		if pass >= g.passes() {
			g.rise(sampledShare)
		}
	case "upscaling":
		msg = "upscaling for hires.fix"
	default:
		msg = stage
	}
	return g.last, msg
}

// passes is the number of sampling passes planned: one per image, two with
// hires.fix.
func (g *generationProgress) passes() int {
	if g.hires {
		return 2 * g.batch
	}
	return g.batch
}

func (g *generationProgress) sampling(pass int, completed, total int64) string {
	passes := g.passes()
	if pass < 1 {
		pass = 1
	}
	within := 0.0
	if total > 0 {
		within = float64(min(max(completed, 0), total)) / float64(total)
	}
	// A pass beyond the ones planned (a model that samples twice per
	// image) holds the fraction where sampling ends rather than overrun it.
	g.rise(min(float64(pass-1)+within, float64(passes)) / float64(passes) * sampledShare)

	steps := fmt.Sprintf("step %d/%d", completed, total)
	if total <= 0 {
		steps = fmt.Sprintf("step %d", completed)
	}
	if pass > passes {
		return steps
	}
	image, phase := pass, ""
	if pass > g.batch {
		image, phase = pass-g.batch, "hires "
	}
	if g.batch == 1 {
		return phase + steps
	}
	return fmt.Sprintf("image %d/%d: %s%s", image, g.batch, phase, steps)
}

func (g *generationProgress) rise(f float64) {
	if f > g.last {
		g.last = f
	}
}

// tileProgress is the older callback's (step, steps) for a pass that counts
// tiles — the standalone ESRGAN upscale — kept rising and named for what it
// counts.
type tileProgress struct{ last float64 }

func (t *tileProgress) event(step, steps int) (float64, string) {
	if steps > 0 {
		if f := float64(min(max(step, 0), steps)) / float64(steps); f > t.last {
			t.last = f
		}
		return t.last, fmt.Sprintf("tile %d/%d", step, steps)
	}
	return t.last, fmt.Sprintf("tile %d", step)
}
