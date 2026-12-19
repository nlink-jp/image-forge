package engine

import "fmt"

// generationProgress turns sd.cpp's generation events into one fraction that
// only rises, and a message that names the phase.
//
// sd.cpp counts the sampling passes of a request. A generation of N images
// samples N passes, and twice as many with hires.fix, where since master-1258
// each image is finished before the next starts: without hires pass k is image
// k; with it, pass 2k-1 is image k and pass 2k its hires pass. Sampling fills
// the fraction up to sampledShare; what follows (decoding) holds it there,
// and the session reports 1 when the images are written.
//
// Pure (no cgo) so it is tested without the runtime.
type generationProgress struct {
	batch int
	hires bool
	last  float64
	pass  int // the last sampling pass seen
	// passOffset is added to each sampling pass: a batch rendered as one run
	// per image (the SLG programs) samples pass 1 in every run.
	passOffset int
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
//
// Since master-1258 only a sampling event carries its pass; a caller passes a
// pass below 1 for the others, and the last sampling pass stands in for it.
func (g *generationProgress) event(stage, detail string, pass int, completed, total int64) (float64, string) {
	if stage == "sampling" && pass > 0 {
		pass += g.passOffset
		g.pass = pass
	} else if pass < 1 {
		pass = g.pass
	}
	var msg string
	switch stage {
	case "sampling":
		msg = g.sampling(pass, completed, total)
	case "executing":
		msg = "starting"
	case "loading":
		// Since master-1258 a context loads its models on the first render,
		// counting tensors; later renders reuse them and skip this stage.
		msg = "loading the model"
		if total > 0 {
			msg = fmt.Sprintf("loading the model (%d/%d tensors)", completed, total)
		}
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
		// With hires.fix, the encode after an image's base pass (an odd
		// pass) is of the image it upscaled; otherwise it is an init image,
		// which a batch encodes again for each image.
		msg = "encoding the input image"
		if g.hires && pass%2 == 1 {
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
	case "tiling":
		// A pass over tiles: hires.fix's upscale, or a tiled VAE.
		msg = "processing tiles"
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
	if g.hires {
		image = (pass + 1) / 2
		if pass%2 == 0 {
			phase = "hires "
		}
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

// tileProgress follows the standalone ESRGAN upscale. Since master-1258 the
// upscaler runs as a DGL program and reports the same stages as a render:
// only "tiling" counts tiles; the others are named, holding the fraction.
type tileProgress struct{ last float64 }

func (t *tileProgress) stageEvent(stage string, completed, total int) (float64, string) {
	switch stage {
	case "tiling":
		if total > 0 {
			return t.event(completed, total)
		}
		return t.last, "upscaling"
	case "executing":
		return t.last, "starting"
	case "loading":
		if total > 0 {
			return t.last, fmt.Sprintf("loading the model (%d/%d tensors)", completed, total)
		}
		return t.last, "loading the model"
	case "":
		return t.last, "upscaling"
	}
	return t.last, stage
}

func (t *tileProgress) event(step, steps int) (float64, string) {
	if steps > 0 {
		if f := float64(min(max(step, 0), steps)) / float64(steps); f > t.last {
			t.last = f
		}
		return t.last, fmt.Sprintf("tile %d/%d", step, steps)
	}
	return t.last, fmt.Sprintf("tile %d", step)
}
