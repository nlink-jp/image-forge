package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// sd.cpp lost skip-layer guidance from its C API in master-1258: it exists only
// as DGL's slg(). An SLG render therefore runs a program image-forge writes,
// in the shape sd.cpp's own image template (src/api/templates/image.dgl)
// renders for an SD3 text-to-image request, plus the skipped predictor and
// slg() (ADR-0014). With the SLG scale at 0 that shape gives the same bytes as
// sd_generate_image, which the engine-build test checks; keep the two in step
// when the pin moves.
//
// Pure (no cgo) so the text is tested without the runtime.

// slgSkipLayers are the transformer blocks skipped for SD3.5, and the step
// window the guidance applies in — the values sd.cpp used for its slg
// parameters before the API change (layers [7,8,9], 0.01 to 0.2).
var slgSkipLayers = []int{7, 8, 9}

const (
	slgStartFraction = 0.01
	slgStopFraction  = 0.2
)

// sd.cpp's request defaults, used where the request leaves a field 0.
const (
	sdDefaultSize     = 512
	sdDefaultSteps    = 20
	sdDefaultCFG      = 7.0
	sdDefaultGuidance = 3.5
	sd3SizeMultiple   = 8
)

// slgProgram is what one SLG image needs. Paths are as the session was
// opened; LoRAs and the sampling settings as the request asked.
type slgProgram struct {
	Open      OpenParams
	LoRAs     []LoRA
	Prompt    string // passed as an input binding, not written into the source
	Negative  string
	Width     int
	Height    int
	Steps     int
	CFG       float64
	Guidance  float64
	FlowShift float64
	Sampler   string
	Scheduler string
	ClipSkip  int
	Seed      int64
	SLGScale  float64
	VAETiling bool
}

// slgInputs are the names of the string bindings the program's main takes.
var slgInputs = []string{"prompt", "negative_prompt"}

// source renders the program. Every path is a JSON-escaped literal in the var
// block (DGL loads models only from literals); prompts stay input bindings.
func (p slgProgram) source() (string, error) {
	o := p.Open
	primary := o.DiffusionModel
	if primary == "" {
		primary = o.ModelPath
	}
	if primary == "" {
		return "", fmt.Errorf("sdcpp: SLG needs a model path")
	}
	// The text and VAE paths follow sd.cpp's component_bindings.
	text := o.LLM
	if text == "" {
		text = o.ModelPath
	}
	for _, c := range []string{o.ClipL, o.T5XXL, o.ClipG} {
		if text == "" {
			text = c
		}
	}
	if text == "" {
		return "", fmt.Errorf("sdcpp: SLG needs a checkpoint or a text encoder")
	}
	vae := o.VAEPath
	if vae == "" {
		vae = o.ModelPath
	}
	if vae == "" {
		vae = primary
	}

	loader := loaderArgs(o)
	textArgs := loader
	for _, kv := range [][2]string{{"clip_g_path", o.ClipG}, {"clip_l_path", o.ClipL}, {"t5_path", o.T5XXL}} {
		if kv[1] != "" {
			textArgs += ", " + kv[0] + " = " + dglString(kv[1])
		}
	}

	width := alignDimension(orDefault(p.Width, sdDefaultSize), sd3SizeMultiple)
	height := alignDimension(orDefault(p.Height, sdDefaultSize), sd3SizeMultiple)
	steps := orDefault(p.Steps, sdDefaultSteps)
	cfg := p.CFG
	if cfg <= 0 {
		cfg = sdDefaultCFG
	}
	guidance := p.Guidance
	if guidance <= 0 {
		guidance = sdDefaultGuidance
	}
	method := p.Sampler
	if method == "" {
		method = "euler" // SD3's default sample method
	}
	scheduler := p.Scheduler
	switch {
	case scheduler == "normal":
		scheduler = "discrete" // the setter's alias; the program takes the name
	case scheduler != "":
	// sd.cpp's default follows the method (generation_program.cpp); SD3's own
	// is discrete. EDM v-prediction, which picks exponential, is not offered.
	case method == "lcm" || method == "tcd":
		scheduler = "lcm"
	case method == "ddim_trailing":
		scheduler = "simple"
	default:
		scheduler = "discrete"
	}
	clipSkip := p.ClipSkip
	if clipSkip <= 0 {
		clipSkip = -1
	}
	schedule := ""
	if p.FlowShift > 0 {
		schedule = ", flow_shift = " + dglNumber(p.FlowShift)
	}

	var b strings.Builder
	b.WriteString("# version: 0.0.0\n\nvar {\n")
	fmt.Fprintf(&b, "    cfg_scale = %s\n", dglNumber(cfg))
	fmt.Fprintf(&b, "    eta = %s\n", dglNumber(sampleEta(method)))
	fmt.Fprintf(&b, "    height = %d\n", height)
	fmt.Fprintf(&b, "    method = %s\n", dglString(method))
	fmt.Fprintf(&b, "    model_path = %s\n", dglString(primary))
	b.WriteString("    rng_type = \"cuda\"\n")
	fmt.Fprintf(&b, "    scheduler = %s\n", dglString(scheduler))
	fmt.Fprintf(&b, "    seed = %d\n", p.Seed)
	fmt.Fprintf(&b, "    steps = %d\n", steps)
	fmt.Fprintf(&b, "    text_path = %s\n", dglString(text))
	fmt.Fprintf(&b, "    vae_path = %s\n", dglString(vae))
	fmt.Fprintf(&b, "    width = %d\n", width)
	b.WriteString("}\n\n")

	b.WriteString("fn main(prompt, negative_prompt) {\n")
	fmt.Fprintf(&b, "    base_model = load_dit(model_path%s)\n", loader)
	fmt.Fprintf(&b, "    base_text = load_text_encoder(text_path%s)\n", textArgs)
	fmt.Fprintf(&b, "    vae = load_vae(vae_path%s)\n", loader)
	model, textEnc := "base_model", "base_text"
	if len(p.LoRAs) > 0 {
		// sd.cpp inspects each LoRA to apply it only where it has weights;
		// require_match = false skips a side the LoRA leaves untouched,
		// which measured byte-identical for a UNet-only LoRA.
		paths := make([]string, len(p.LoRAs))
		weights := make([]string, len(p.LoRAs))
		for i, l := range p.LoRAs {
			paths[i] = dglString(l.Path)
			weights[i] = dglNumber(float64(float32(l.Weight)))
		}
		fmt.Fprintf(&b, "    loras = load_loras([%s])\n", strings.Join(paths, ", "))
		fmt.Fprintf(&b, "    model_l = apply_loras(base_model, loras, weights = [%s], mode = \"forward\", require_match = false)\n", strings.Join(weights, ", "))
		fmt.Fprintf(&b, "    text_l = apply_loras(base_text, loras, weights = [%s], mode = \"forward\", require_match = false)\n", strings.Join(weights, ", "))
		model, textEnc = "model_l", "text_l"
	}
	fmt.Fprintf(&b, "    model = %s\n    text = %s\n", model, textEnc)
	b.WriteString("    base = tensor::zeros(latent_shape(vae, width = width, height = height))\n")
	fmt.Fprintf(&b, "    positive = encode_prompt(text, prompt, width = width, height = height, clip_skip = %d)\n", clipSkip)
	// sd.cpp encodes the negative prompt when CFG is not 1, and always for the
	// CFG++ samplers, which use the unconditional prediction themselves.
	if cfg != 1 || method == "euler_cfg_pp" || method == "euler_a_cfg_pp" {
		fmt.Fprintf(&b, "    negative = encode_prompt(text, negative_prompt, width = width, height = height, clip_skip = %d)\n", clipSkip)
	} else {
		// At CFG 1 sd.cpp does not encode the negative prompt (it cannot
		// change the result) and reuses the positive condition.
		b.WriteString("    negative = positive\n")
	}
	pred := fmt.Sprintf(", circular_x = false, circular_y = false, guidance = %s, prediction = %s", dglNumber(float64(float32(guidance))), dglString(predictionName(o.Prediction)))
	fmt.Fprintf(&b, "    pos = predictor(model, positive%s)\n", pred)
	fmt.Fprintf(&b, "    neg = predictor(model, negative%s)\n", pred)
	fmt.Fprintf(&b, "    skipped = predictor(model, positive%s, skip_layers = %s)\n", pred, dglInts(slgSkipLayers))
	b.WriteString("    guided_cfg = cfg(pos, neg, scale = cfg_scale)\n")
	fmt.Fprintf(&b, "    guided = slg(guided_cfg, pos, skipped, scale = %s, start_step_fraction = %s, stop_step_fraction = %s)\n",
		dglNumber(p.SLGScale), dglNumber(slgStartFraction), dglNumber(slgStopFraction))
	fmt.Fprintf(&b, "    sigmas = make_sigmas(guided, latent = base, steps = steps, scheduler = scheduler%s)\n", schedule)
	b.WriteString("    rng = make_rng(rng_type, seed = seed)\n")
	b.WriteString("    start = add_noise(guided, base, tensor::randn_like(base, rng = rng), sigma = sigmas[0])\n")
	b.WriteString("    latent = sample(start, sigmas, predict = guided, method = method, rng = rng, eta = eta)\n")
	tiling := ""
	if p.VAETiling {
		// sd.cpp's tiling_options with only `enabled` set: its default tile
		// size (0 = the VAE's own) and 0.5 overlap.
		tiling = ", tiling = tiling(enabled = true, rel_size_h = 0.0, rel_size_w = 0.0, target_overlap = 0.5, temporal_tiling = false, tile_size_h = 0, tile_size_w = 0)"
	}
	fmt.Fprintf(&b, "    image = vae_decode(vae, dit_to_vae_latents(vae, latent)%s)\n", tiling)
	b.WriteString("    return {image = image}\n}\n")
	return b.String(), nil
}

// loaderArgs are the options sd.cpp's loader_options passes to each loader for
// an SD3 model: the family, the attention choice, and a load-time weight type.
func loaderArgs(o OpenParams) string {
	s := `, attn_type = "off"`
	if o.FlashAttn {
		s = `, attn_type = "flash"`
	}
	s += `, family = "sd3"`
	if o.WType != "" {
		if t, ok := ggmlTypeName(o.WType); ok {
			s += ", wtype = " + dglString(t)
		}
	}
	return s
}

// predictionName is sd.cpp's name for a prediction override; empty is auto.
func predictionName(p string) string {
	if p == "" {
		return "auto"
	}
	return p
}

// sampleEta is sd.cpp's default eta for a sample method: 1 for the ancestral
// and SDE samplers, 0 otherwise.
func sampleEta(method string) float64 {
	switch method {
	case "euler_a", "dpm++2s_a", "er_sde", "euler_a_cfg_pp", "dpm++2m_sde", "dpm++2m_sde_bt":
		return 1
	}
	return 0
}

// alignDimension is sd.cpp's align_image_dimension: round to the nearest
// multiple, halves up, never below one multiple.
func alignDimension(size, multiple int) int {
	r := size % multiple
	down := size - r
	if r >= multiple-r {
		return down + multiple
	}
	return max(multiple, down)
}

func orDefault(v, d int) int {
	if v <= 0 {
		return d
	}
	return v
}

// dglString writes s as a DGL string literal: DGL strings use JSON escaping.
func dglString(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a Go string always encodes
	return strings.TrimSuffix(buf.String(), "\n")
}

// dglNumber writes a number the way sd.cpp's nlohmann::json does: integral
// values with ".0", others in the shortest form that reads back exactly.
func dglNumber(f float64) string {
	if math.Trunc(f) == f && math.Abs(f) < 1e15 {
		return strconv.FormatFloat(f, 'f', 1, 64)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

func dglInts(v []int) string {
	s := make([]string, len(v))
	for i, n := range v {
		s[i] = strconv.Itoa(n)
	}
	return "[" + strings.Join(s, ", ") + "]"
}
