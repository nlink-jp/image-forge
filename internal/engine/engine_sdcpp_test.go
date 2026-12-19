//go:build cgo_sdcpp

package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Every name image-forge offers must be one sd.cpp accepts (its enum helpers
// are no longer exported, so the lists are image-forge's own; ADR-0014).
func TestNamesAcceptedBySdcpp(t *testing.T) {
	if bad := rejectedNames(); len(bad) > 0 {
		t.Errorf("sd.cpp rejects: %v", bad)
	}
}

// The SLG program must keep the shape sd.cpp generates: at scale 0 it renders
// the same bytes as sd_generate_image. It needs SD3.5 weights, so it runs only
// when IMAGE_FORGE_TEST_MODELS_DIR names a folder holding the catalog's
// sd35-medium files.
func TestSLGProgramMatchesSdcpp(t *testing.T) {
	dir := os.Getenv("IMAGE_FORGE_TEST_MODELS_DIR")
	if dir == "" {
		t.Skip("set IMAGE_FORGE_TEST_MODELS_DIR to the folder with sd3.5_medium-Q4_K_M.gguf, clip_l, clip_g, t5xxl_fp8_e4m3fn and the SD3.5 VAE")
	}
	p := OpenParams{
		DiffusionModel: filepath.Join(dir, "sd3.5_medium-Q4_K_M.gguf"),
		ClipL:          filepath.Join(dir, "clip_l.safetensors"),
		ClipG:          filepath.Join(dir, "clip_g.safetensors"),
		T5XXL:          filepath.Join(dir, "t5xxl_fp8_e4m3fn.safetensors"),
		VAEPath:        filepath.Join(dir, "diffusion_pytorch_model.safetensors"),
	}
	full := Request{Prompt: "a red apple on a table", Negative: "blurry", Width: 256, Height: 256,
		Steps: 4, CFG: 4.5, Sampler: "euler", Seed: 3}
	for _, c := range []struct {
		name string
		open func(OpenParams) OpenParams
		req  Request
	}{
		{"defaults", nil, Request{Prompt: "a red apple", Width: 256, Height: 256, Steps: 4, Seed: 3}},
		{"explicit settings", nil, full},
		{"clip skip and flow shift", nil, func() Request { r := full; r.ClipSkip, r.FlowShift = 2, 2.5; return r }()},
		{"cfg 1 (no negative pass)", nil, func() Request { r := full; r.CFG = 1; return r }()},
		{"VAE tiling", nil, func() Request { r := full; r.VAETiling = true; return r }()},
		{"lcm sampler, its default scheduler", nil, func() Request { r := full; r.Sampler = "lcm"; r.Scheduler = ""; r.CFG = 1.5; return r }()},
		{"CFG++ at cfg 1", nil, func() Request { r := full; r.Sampler = "euler_cfg_pp"; r.CFG = 1; return r }()},
		{"ancestral sampler", nil, func() Request { r := full; r.Sampler, r.Scheduler = "euler_a", "karras"; return r }()},
		{"flash attention and wtype", func(o OpenParams) OpenParams { o.FlashAttn, o.WType = true, "q8_0"; return o }, full},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := p
			if c.open != nil {
				o = c.open(o)
			}
			same, loads, err := slgParity(o, c.req)
			if err != nil {
				t.Fatal(err)
			}
			if !same {
				t.Error("the SLG program at scale 0 renders differently from sd_generate_image: sd.cpp's program shape moved (see slgprogram.go)")
			}
			if loads > 0 {
				t.Errorf("the SLG run loaded models again (%d loading events): its loader options differ from sd.cpp's", loads)
			}
		})
	}
}

// Quantize still converts through sd.cpp's convert (its signature did not
// change in master-1258). Needs the catalog's sd15-emaonly in
// IMAGE_FORGE_TEST_MODELS_DIR.
func TestQuantizeSdcpp(t *testing.T) {
	dir := os.Getenv("IMAGE_FORGE_TEST_MODELS_DIR")
	if dir == "" {
		t.Skip("set IMAGE_FORGE_TEST_MODELS_DIR to the models folder holding sd15-emaonly.gguf")
	}
	out := filepath.Join(t.TempDir(), "q4_k.gguf")
	if err := Quantize(filepath.Join(dir, "sd15-emaonly.gguf"), "", out, "q4_k"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(out)
	if err != nil || fi.Size() < 100<<20 {
		t.Fatalf("quantized file: %v (size %d)", err, fi.Size())
	}
	if _, err := Open(OpenParams{ModelPath: out}); err != nil {
		t.Errorf("the quantized model does not open: %v", err)
	}
}

// sd.cpp ignores a cancel made while it is not executing. A render whose
// context is done before it starts, or that is cancelled while the model is
// still loading, must still stop instead of running every step.
func TestCancelStopsTheRenderSdcpp(t *testing.T) {
	dir := os.Getenv("IMAGE_FORGE_TEST_MODELS_DIR")
	if dir == "" {
		t.Skip("set IMAGE_FORGE_TEST_MODELS_DIR to the models folder holding sd15-emaonly.gguf")
	}
	sess, err := Open(OpenParams{ModelPath: filepath.Join(dir, "sd15-emaonly.gguf")})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	req := Request{Prompt: "a red apple", Width: 512, Height: 512, Steps: 40, CFG: 7, Seed: 1, Batch: 1,
		Output: filepath.Join(t.TempDir(), "o.png")}

	done, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if err := sess.Render(done, req, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("already cancelled: got %v, want context.Canceled", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("already cancelled: took %v", d)
	}

	// Cancelled 50 ms in: before the first step, during the model load.
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	start = time.Now()
	if err := sess.Render(ctx, req, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled while loading: got %v, want context.Canceled", err)
	}
	early := time.Since(start)

	// The same render to the end, for scale.
	start = time.Now()
	if err := sess.Render(context.Background(), req, nil); err != nil {
		t.Fatal(err)
	}
	if full := time.Since(start); early > full/2 {
		t.Errorf("the cancelled render took %v, the full one %v: the cancel was not acted on", early, full)
	}
}
