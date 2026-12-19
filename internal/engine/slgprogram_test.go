package engine

import (
	"strings"
	"testing"
)

func sd35Open() OpenParams {
	return OpenParams{
		DiffusionModel: "/m/sd3.5_medium-Q4_K_M.gguf",
		ClipL:          "/m/clip_l.safetensors",
		ClipG:          "/m/clip_g.safetensors",
		T5XXL:          "/m/t5xxl_fp8_e4m3fn.safetensors",
		VAEPath:        "/m/diffusion_pytorch_model.safetensors",
	}
}

func TestSLGProgramShape(t *testing.T) {
	src, err := slgProgram{
		Open: sd35Open(), Width: 512, Height: 512, Steps: 20, CFG: 4.5,
		Sampler: "euler", Scheduler: "discrete", Seed: 42, SLGScale: 2.5,
	}.source()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`    model_path = "/m/sd3.5_medium-Q4_K_M.gguf"`,
		`    text_path = "/m/clip_l.safetensors"`, // clip_l first, as sd.cpp picks it
		`    vae_path = "/m/diffusion_pytorch_model.safetensors"`,
		`    cfg_scale = 4.5`,
		`    eta = 0.0`,
		`fn main(prompt, negative_prompt) {`,
		`    base_model = load_dit(model_path, attn_type = "off", family = "sd3")`,
		`    base_text = load_text_encoder(text_path, attn_type = "off", family = "sd3", clip_g_path = "/m/clip_g.safetensors", clip_l_path = "/m/clip_l.safetensors", t5_path = "/m/t5xxl_fp8_e4m3fn.safetensors")`,
		`    skipped = predictor(model, positive, circular_x = false, circular_y = false, guidance = 3.5, prediction = "auto", skip_layers = [7, 8, 9])`,
		`    guided = slg(guided_cfg, pos, skipped, scale = 2.5, start_step_fraction = 0.01, stop_step_fraction = 0.2)`,
		`    sigmas = make_sigmas(guided, latent = base, steps = steps, scheduler = scheduler)`,
		`clip_skip = -1`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("missing %q in\n%s", want, src)
		}
	}
	if strings.Contains(src, "load_lora") {
		t.Error("no LoRA asked for, but the program loads one")
	}
}

func TestSLGProgramOptions(t *testing.T) {
	o := sd35Open()
	o.FlashAttn, o.WType, o.Prediction = true, "q4_k", "v"
	src, err := slgProgram{
		Open: o, Width: 516, Height: 0, ClipSkip: 2, FlowShift: 3, Sampler: "euler_a",
		Seed: 7, SLGScale: 1,
		LoRAs: []LoRA{{Path: `/m/a "b".safetensors`, Weight: 0.8}, {Path: "/m/c.safetensors", Weight: 1}},
	}.source()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`attn_type = "flash", family = "sd3", wtype = "q4_K"`, // ggml's spelling
		`prediction = "v"`,
		`    width = 520`,  // 516 rounds to the nearest multiple of 8, halves up
		`    height = 512`, // sd.cpp's default
		`    steps = 20`,
		`    cfg_scale = 7.0`,
		`    eta = 1.0`, // euler_a is ancestral
		`clip_skip = 2`,
		`scheduler = scheduler, flow_shift = 3.0)`,
		`    scheduler = "discrete"`,
		`    loras = load_loras(["/m/a \"b\".safetensors", "/m/c.safetensors"])`,
		`    model_l = apply_loras(base_model, loras, weights = [0.800000011920929, 1.0], mode = "forward", require_match = false)`,
		`    text_l = apply_loras(base_text, loras, weights = [0.800000011920929, 1.0], mode = "forward", require_match = false)`,
		"    model = model_l\n    text = text_l\n",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("missing %q in\n%s", want, src)
		}
	}
}

func TestSLGProgramCFG1SkipsTheNegative(t *testing.T) {
	src, err := slgProgram{Open: sd35Open(), CFG: 1, SLGScale: 2}.source()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(src, "    negative = positive\n") || strings.Contains(src, "encode_prompt(text, negative_prompt") {
		t.Errorf("CFG 1 should reuse the positive condition:\n%s", src)
	}
}

func TestSLGProgramVAETiling(t *testing.T) {
	src, err := slgProgram{Open: sd35Open(), SLGScale: 2, VAETiling: true}.source()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(src, "dit_to_vae_latents(vae, latent), tiling = tiling(enabled = true,") {
		t.Errorf("VAE tiling not passed to vae_decode:\n%s", src)
	}
}

func TestSLGProgramSingleFile(t *testing.T) {
	src, err := slgProgram{Open: OpenParams{ModelPath: "/m/sd3.5_large.safetensors"}, SLGScale: 2}.source()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"model_path", "text_path", "vae_path"} {
		if !strings.Contains(src, "    "+p+` = "/m/sd3.5_large.safetensors"`) {
			t.Errorf("%s should be the checkpoint in\n%s", p, src)
		}
	}
	if _, err := (slgProgram{}).source(); err == nil {
		t.Error("no model: want an error")
	}
	if _, err := (slgProgram{Open: OpenParams{DiffusionModel: "/m/d.gguf"}}).source(); err == nil {
		t.Error("a DiT with no text encoder: want an error")
	}
}

func TestAlignDimension(t *testing.T) {
	for _, c := range []struct{ in, want int }{{512, 512}, {516, 520}, {515, 512}, {3, 8}, {520, 520}} {
		if got := alignDimension(c.in, 8); got != c.want {
			t.Errorf("align(%d) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestDGLLiterals(t *testing.T) {
	if got := dglString(`a "b" \ <c> ` + "\n"); got != `"a \"b\" \\ <c> \n"` {
		t.Errorf("dglString: %s", got)
	}
	for f, want := range map[float64]string{4.5: "4.5", 7: "7.0", 0: "0.0", 0.01: "0.01", 2.8: "2.8"} {
		if got := dglNumber(f); got != want {
			t.Errorf("dglNumber(%v) = %s, want %s", f, got, want)
		}
	}
}

func TestNames(t *testing.T) {
	if !ValidSampler("euler_a") || ValidSampler("Euler") || ValidSampler("bogus") {
		t.Error("sampler validation")
	}
	if !ValidScheduler("normal") || !ValidScheduler("karras") || ValidScheduler("bogus") {
		t.Error("scheduler validation")
	}
	if n, ok := ggmlTypeName("Q4_K"); !ok || n != "q4_K" {
		t.Errorf("ggmlTypeName(Q4_K) = %q %v", n, ok)
	}
	if ValidWType("q4_K_M") || !ValidWType("q8_0") {
		t.Error("wtype validation")
	}
	s := Samplers()
	s[0] = "changed"
	if Samplers()[0] != "euler" {
		t.Error("Samplers must return a copy")
	}
}

// sd.cpp's default scheduler follows the method, and the CFG++ samplers
// encode the negative prompt even at CFG 1 (generation_program.cpp).
func TestSLGProgramFollowsMethodDefaults(t *testing.T) {
	for _, c := range []struct {
		sampler, scheduler, want string
	}{
		{"", "", `scheduler = "discrete"`},
		{"lcm", "", `scheduler = "lcm"`},
		{"tcd", "", `scheduler = "lcm"`},
		{"ddim_trailing", "", `scheduler = "simple"`},
		{"lcm", "karras", `scheduler = "karras"`},
		{"euler", "normal", `scheduler = "discrete"`},
	} {
		src, err := slgProgram{Open: sd35Open(), Sampler: c.sampler, Scheduler: c.scheduler, SLGScale: 2}.source()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(src, c.want) {
			t.Errorf("sampler %q scheduler %q: want %s in\n%s", c.sampler, c.scheduler, c.want, src)
		}
	}
	for _, m := range []string{"euler_cfg_pp", "euler_a_cfg_pp"} {
		src, err := slgProgram{Open: sd35Open(), Sampler: m, CFG: 1, SLGScale: 2}.source()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(src, "negative = positive") || !strings.Contains(src, "negative = encode_prompt(") {
			t.Errorf("%s at CFG 1 must encode the negative prompt:\n%s", m, src)
		}
	}
}
