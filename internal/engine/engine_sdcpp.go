//go:build cgo_sdcpp

package engine

/*
#cgo CFLAGS: -I${SRCDIR}/../../third_party/stable-diffusion.cpp/include
#cgo CFLAGS: -I${SRCDIR}/../../third_party/stable-diffusion.cpp/ggml/include
#cgo LDFLAGS: ${SRCDIR}/../../third_party/stable-diffusion.cpp/build/libstable-diffusion.a
#cgo LDFLAGS: ${SRCDIR}/../../third_party/stable-diffusion.cpp/build/ggml/src/libggml.a
#cgo LDFLAGS: ${SRCDIR}/../../third_party/stable-diffusion.cpp/build/ggml/src/libggml-cpu.a
#cgo LDFLAGS: ${SRCDIR}/../../third_party/stable-diffusion.cpp/build/ggml/src/ggml-metal/libggml-metal.a
#cgo LDFLAGS: ${SRCDIR}/../../third_party/stable-diffusion.cpp/build/ggml/src/ggml-blas/libggml-blas.a
#cgo LDFLAGS: ${SRCDIR}/../../third_party/stable-diffusion.cpp/build/ggml/src/libggml-base.a
#cgo LDFLAGS: -lc++ -framework Foundation -framework Metal -framework MetalKit -framework Accelerate
#include <stdlib.h>
#include <string.h>
#include <stdio.h>
#include <stable-diffusion.h>
#include <ggml.h>

// Progress: since master-1258 a context (and an upscaler) carries its own
// generation-progress callback. Only a "sampling" event says which sampling
// pass it belongs to; the others are passed on with pass -1. With data NULL
// the event is dropped: the callback stays registered between renders so that
// sd.cpp never falls back to printing its own progress bar on stdout, which is
// the MCP channel. data carries a cgo.Handle, an integer: it crosses as a
// uintptr_t and becomes a void* only on the C side, as cgo.Handle's docs ask.
extern void goGenProgress(char* stage, char* detail, int pass, int64_t completed, int64_t total, uintptr_t data);
static void ifg_progress(const sd_generation_progress_t* p, void* data) {
	if (data == NULL) return;
	int pass = -1;
	if (p->stage && strcmp(p->stage, "sampling") == 0 && p->stage_data)
		pass = ((const sd_sampling_progress_t*)p->stage_data)->sample_pass;
	goGenProgress((char*)(p->stage ? p->stage : ""), (char*)(p->detail ? p->detail : ""),
	              pass, p->completed, p->total, (uintptr_t)data);
}
static sd_progress_options_t ifg_quiet(void) {
	sd_progress_options_t o;
	memset(&o, 0, sizeof o); // console_progress off, previews off
	return o;
}
static sd_status_t ifg_ctx_progress(sd_ctx_t* ctx, uintptr_t data) {
	sd_progress_options_t o = ifg_quiet();
	return sd_ctx_set_progress_callback(ctx, ifg_progress, (void*)data, &o);
}
static sd_status_t ifg_upscaler_progress(sd_upscaler_t* u, uintptr_t data) {
	sd_progress_options_t o = ifg_quiet();
	return sd_upscaler_set_progress_callback(u, ifg_progress, (void*)data, &o);
}

// sd.cpp drops every log line — its own and ggml's, errors included — unless a
// log callback is registered. Without one a failed load or a backend abort
// leaves no reason behind. Forward warnings and errors to stderr (never stdout:
// that is the machine channel); ifg_log_min lowers the threshold for debugging.
static int ifg_log_min = SD_LOG_WARN;
static void ifg_log(enum sd_log_level_t level, const char* text, void* data) {
	(void)data;
	if ((int)level < ifg_log_min || text == NULL) return;
	fputs(text, stderr);
}
// ggml logs on its own until sd.cpp hooks it, which happens only once a model
// runtime exists: the Metal device's start-up (some 50 DEBUG lines since
// master-1258) would reach stderr unfiltered. Route ggml through the same
// threshold from the start. A CONT line continues the previous one's level.
static int ifg_ggml_last = GGML_LOG_LEVEL_DEBUG;
static void ifg_ggml_log(enum ggml_log_level level, const char* text, void* data) {
	(void)data;
	if (level == GGML_LOG_LEVEL_CONT) level = (enum ggml_log_level)ifg_ggml_last;
	else ifg_ggml_last = level;
	int min = ifg_log_min == SD_LOG_DEBUG ? GGML_LOG_LEVEL_DEBUG : GGML_LOG_LEVEL_WARN;
	if ((int)level < min || text == NULL) return;
	fputs(text, stderr);
}
static void ifg_install_log(int verbose) {
	ifg_log_min = verbose ? SD_LOG_DEBUG : SD_LOG_WARN;
	ggml_log_set(ifg_ggml_log, NULL);
	sd_set_log_callback(ifg_log, NULL, false);
}

// The DGL input binding holds a union, which cgo cannot assign: set it here.
static void ifg_dgl_string(sd_dgl_input_t* in, const char* name, const char* value) {
	memset(in, 0, sizeof *in);
	in->name = name;
	in->kind = SD_DGL_INPUT_STRING;
	in->value.string = value;
}
static void ifg_dgl_tensor(sd_dgl_input_t* in, const char* name, const sd_tensor_t* value) {
	memset(in, 0, sizeof *in);
	in->name = name;
	in->kind = SD_DGL_INPUT_TENSOR;
	in->value.tensor = value;
}
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // register JPEG decoder for init images
	_ "image/png"  // register PNG decoder for init images (encoding is done by encodePNGWithText)
	"os"
	"regexp"
	"runtime"
	"runtime/cgo"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"
)

// installLog registers the sd.cpp log callback once per process. Every entry
// point that can reach sd.cpp calls it first. IMAGE_FORGE_SDCPP_LOG=verbose
// forwards every level instead of warnings and errors only.
var logOnce sync.Once

func installLog() {
	logOnce.Do(func() {
		v := 0
		if strings.EqualFold(os.Getenv("IMAGE_FORGE_SDCPP_LOG"), "verbose") {
			v = 1
		}
		C.ifg_install_log(C.int(v))
	})
}

// lastError is sd.cpp's thread-local diagnostic. It must be read on the OS
// thread that made the failing call, before another API call. Go may move a
// goroutine between threads from one cgo call to the next, so every entry
// point that reads it (Open, Render, Upscale, Quantize) holds its thread with
// lockThread for its whole run.
func lastError() string {
	if s := C.GoString(C.sd_get_last_error()); s != "" {
		return s
	}
	return "no detail"
}

// lockThread pins the calling goroutine to its OS thread; call the returned
// func when the entry point returns.
func lockThread() func() {
	runtime.LockOSThread()
	return runtime.UnlockOSThread
}

func statusErr(st C.sd_status_t, what string) error {
	if st == C.SD_STATUS_OK {
		return nil
	}
	if st == C.SD_STATUS_CANCELLED {
		return context.Canceled
	}
	return fmt.Errorf("sdcpp: %s: %s", what, lastError())
}

// opts wraps one sd.cpp option object. Each setter's failure is kept (the
// first one), never ignored: a rejected value means sd.cpp would have run with
// a different one.
type opts struct {
	p   *C.sd_opt_t
	err error
}

func (o *opts) check(st C.sd_status_t, key string) {
	if st != C.SD_STATUS_OK && o.err == nil {
		o.err = fmt.Errorf("sdcpp: option %s: %s", key, lastError())
	}
}

func (o *opts) str(key, v string) {
	ck, cv := C.CString(key), C.CString(v)
	defer C.free(unsafe.Pointer(ck))
	defer C.free(unsafe.Pointer(cv))
	o.check(C.sd_opt_set_string(o.p, ck, cv), key)
}

func (o *opts) int(key string, v int64) {
	ck := C.CString(key)
	defer C.free(unsafe.Pointer(ck))
	o.check(C.sd_opt_set_int(o.p, ck, C.int64_t(v)), key)
}

func (o *opts) float(key string, v float64) {
	ck := C.CString(key)
	defer C.free(unsafe.Pointer(ck))
	o.check(C.sd_opt_set_float(o.p, ck, C.double(v)), key)
}

func (o *opts) floats(key string, v []float64) {
	if len(v) == 0 {
		return
	}
	f := make([]C.float, len(v))
	for i, x := range v {
		f[i] = C.float(x)
	}
	ck := C.CString(key)
	defer C.free(unsafe.Pointer(ck))
	o.check(C.sd_opt_set_floats(o.p, ck, &f[0], C.size_t(len(f))), key)
}

func (o *opts) bool(key string, v bool) {
	ck := C.CString(key)
	defer C.free(unsafe.Pointer(ck))
	o.check(C.sd_opt_set_bool(o.p, ck, C.bool(v)), key)
}

// tensor sets an image; sd.cpp retains its own reference, so the caller frees
// its handle when the call returns.
func (o *opts) tensor(key string, t *C.sd_tensor_t) {
	ck := C.CString(key)
	defer C.free(unsafe.Pointer(ck))
	o.check(C.sd_opt_set_tensor(o.p, ck, t), key)
}

// loras sets the LoRA list. sd.cpp copies the paths; the array and strings
// live in C memory for the call (a Go array of structs holding C pointers is
// fine to pass, but keeping it in C keeps the cgo pointer rules out of it).
func (o *opts) loras(key string, ls []LoRA) {
	if len(ls) == 0 {
		return
	}
	n := len(ls)
	arr := (*C.sd_lora_t)(C.calloc(C.size_t(n), C.size_t(unsafe.Sizeof(C.sd_lora_t{}))))
	defer C.free(unsafe.Pointer(arr))
	slot := unsafe.Slice(arr, n)
	for i, l := range ls {
		cp := C.CString(l.Path)
		defer C.free(unsafe.Pointer(cp))
		slot[i].path = cp
		slot[i].multiplier = C.float(l.Weight)
	}
	ck := C.CString(key)
	defer C.free(unsafe.Pointer(ck))
	o.check(C.sd_opt_set_loras(o.p, ck, arr, C.size_t(n)), key)
}

func (o *opts) unset(key string) {
	ck := C.CString(key)
	defer C.free(unsafe.Pointer(ck))
	o.check(C.sd_opt_unset(o.p, ck), key)
}

func (o *opts) free() {
	C.sd_opt_free(o.p)
	o.p = nil
}

// Quantize converts a model to a GGUF of the given quant type (e.g. "q8_0",
// "q4_k"), optionally baking in a VAE.
func Quantize(inputPath, vaePath, outputPath, quantType string) error {
	t, ok := sdType(quantType)
	if !ok {
		return fmt.Errorf("sdcpp: unknown quant type %q", quantType)
	}
	defer lockThread()()
	installLog()
	// sd.cpp's convert wraps these in std::string, so they must not be NULL —
	// pass empty C strings when absent.
	cIn := C.CString(inputPath)
	defer C.free(unsafe.Pointer(cIn))
	cOut := C.CString(outputPath)
	defer C.free(unsafe.Pointer(cOut))
	cVae := C.CString(vaePath)
	defer C.free(unsafe.Pointer(cVae))
	cRules := C.CString("")
	defer C.free(unsafe.Pointer(cRules))
	if !bool(C.convert(cIn, cVae, cOut, t, cRules, C.bool(true))) {
		return fmt.Errorf("sdcpp: quantization to %s failed", quantType)
	}
	return nil
}

// sdType is the sd.cpp type for a weight-type name image-forge accepts,
// found by ggml's name so the table is not repeated here.
func sdType(name string) (C.enum_sd_type_t, bool) {
	g, ok := ggmlTypeName(name)
	if !ok {
		return 0, false
	}
	for i := 0; i < int(C.SD_TYPE_COUNT); i++ {
		if C.GoString(C.sd_type_name(C.enum_sd_type_t(i))) == g {
			return C.enum_sd_type_t(i), true
		}
	}
	return 0, false
}

// Info returns build/system info from the linked stable-diffusion.cpp runtime.
func Info() string {
	installLog() // the system info starts the Metal device, which logs
	return "engine: stable-diffusion.cpp " + C.GoString(C.sd_version()) + " — " + C.GoString(C.sd_get_system_info())
}

// Open configures a context for a model. sd.cpp loads the weights on the first
// render and keeps them for the next ones; Open only checks that the files
// describe an image model, which sd.cpp can tell without reading the weights.
func Open(p OpenParams) (Session, error) {
	if p.ModelPath == "" && p.DiffusionModel == "" {
		return nil, errors.New("sdcpp: a model path or diffusion model is required")
	}
	defer lockThread()()
	installLog()
	o := &opts{p: C.sd_ctx_opt_create()}
	if o.p == nil {
		return nil, errors.New("sdcpp: out of memory")
	}
	defer o.free()

	// LoRA application mode. sd.cpp's auto merges a LoRA into unquantized
	// weights up front; that path crashed on some LoRAs (UNet-only SDXL
	// LCM-LoRAs) before. forward applies it in the forward pass instead:
	// correctness over speed.
	o.str("lora_apply_mode", "forward")

	// Flash attention for every module, on or off as asked. Set explicitly:
	// left alone, sd.cpp turns it on for Metal by itself since master-1258.
	if p.FlashAttn {
		o.str("flash_attn_mode", "on")
	} else {
		o.str("flash_attn_mode", "off")
	}

	// Load-time weight quantization, in ggml's spelling (q4_k -> q4_K).
	if p.WType != "" {
		t, ok := ggmlTypeName(p.WType)
		if !ok {
			return nil, fmt.Errorf("sdcpp: unknown weight type %q", p.WType)
		}
		o.str("wtype", t)
	}

	for _, kv := range [][2]string{
		{"model_path", p.ModelPath}, {"diffusion_model_path", p.DiffusionModel},
		{"clip_l_path", p.ClipL}, {"clip_g_path", p.ClipG}, {"t5xxl_path", p.T5XXL},
		{"llm_path", p.LLM}, {"vae_path", p.VAEPath}, {"control_net_path", p.ControlNet},
	} {
		if kv[1] != "" {
			o.str(kv[0], kv[1])
		}
	}
	// "" leaves auto-detection; "v" forces v-prediction for models sd.cpp
	// cannot detect.
	if p.Prediction != "" {
		o.str("prediction", p.Prediction)
	}
	if o.err != nil {
		return nil, o.err
	}

	var ctx *C.sd_ctx_t
	if err := statusErr(C.sd_ctx_create(o.p, &ctx), "create context"); err != nil {
		return nil, err
	}
	s := &sdSession{ctx: ctx, open: p}
	// Registered from the start, with no sink: sd.cpp then never prints its own
	// progress to stdout, model loading included.
	if err := statusErr(C.ifg_ctx_progress(ctx, 0), "progress callback"); err != nil {
		s.Close()
		return nil, err
	}
	if !bool(C.sd_ctx_supports_image_generation(ctx)) {
		msg := lastError()
		s.Close()
		name := p.ModelPath
		if name == "" {
			name = p.DiffusionModel
		}
		return nil, fmt.Errorf("sdcpp: %q is not an image model sd.cpp can load: %s", name, msg)
	}
	s.version = C.GoString(C.sd_get_model_version_name(ctx))
	return s, nil
}

type sdSession struct {
	ctx     *C.sd_ctx_t
	open    OpenParams
	version string // sd.cpp's name for the model family, e.g. "SD3.x"
}

func (s *sdSession) Close() error {
	if s.ctx != nil {
		C.sd_ctx_free(s.ctx)
		s.ctx = nil
	}
	return nil
}

// genSink receives a render's (or an upscale's) progress events.
type genSink struct {
	events chan<- Event
	plan   *generationProgress
	tiles  *tileProgress // set for the standalone upscale, which counts tiles
}

//export goGenProgress
func goGenProgress(stage, detail *C.char, pass C.int, completed, total C.int64_t, data C.uintptr_t) {
	if data == 0 {
		return
	}
	s, ok := cgo.Handle(data).Value().(*genSink)
	if !ok || s.events == nil {
		return
	}
	var (
		p   float64
		msg string
	)
	if s.tiles != nil {
		p, msg = s.tiles.stageEvent(C.GoString(stage), int(completed), int(total))
	} else {
		p, msg = s.plan.event(C.GoString(stage), C.GoString(detail), int(pass), int64(completed), int64(total))
	}
	s.events <- Event{Kind: "progress", Progress: p, Message: msg}
}

// Render generates from the loaded model. The caller must read from events
// concurrently. ModelPath/VAEPath on req are ignored (the model is already open).
func (s *sdSession) Render(ctx context.Context, req Request, events chan<- Event) error {
	if s.ctx == nil {
		return errors.New("sdcpp: session is closed")
	}
	defer lockThread()()
	if req.SLGScale > 0 {
		return s.renderSLG(ctx, req, events)
	}
	batch := max(req.Batch, 1)

	o := &opts{p: C.sd_img_gen_opt_create()}
	if o.p == nil {
		return errors.New("sdcpp: out of memory")
	}
	defer o.free()

	o.str("prompt", req.Prompt)
	if req.Negative != "" {
		o.str("negative_prompt", req.Negative)
	}
	if req.ClipSkip > 0 {
		o.int("clip_skip", int64(req.ClipSkip))
	}
	if req.Width > 0 {
		o.int("width", int64(req.Width))
	}
	if req.Height > 0 {
		o.int("height", int64(req.Height))
	}
	if len(req.Sigmas) > 0 {
		// A model's own schedule; sd.cpp takes the step count from it.
		o.floats("sample.sigmas", req.Sigmas)
	} else if req.Steps > 0 {
		o.int("sample.steps", int64(req.Steps))
	}
	if req.CFG > 0 {
		o.float("sample.guidance.txt_cfg", req.CFG)
	}
	// Flow-matching / distilled guidance knobs (Flux & SD3.5). Each 0 leaves
	// sd.cpp's default; sd.cpp ignores whichever don't apply to the loaded arch.
	if req.Guidance > 0 {
		o.float("sample.guidance.distilled_guidance", req.Guidance)
	}
	if req.FlowShift > 0 {
		o.float("sample.flow_shift", req.FlowShift)
	}
	if req.ImgCFG > 0 {
		o.float("sample.guidance.img_cfg", req.ImgCFG)
	}
	if req.Sampler != "" {
		o.str("sample.method", req.Sampler)
	}
	if req.Scheduler != "" {
		o.str("sample.scheduler", req.Scheduler)
	}
	o.int("seed", req.Seed)
	o.int("batch_count", int64(batch))

	// VAE tiling: decode the final latent in overlapping tiles to cap VAE-decode
	// memory at high resolution; sd.cpp's tile size and overlap defaults apply.
	if req.VAETiling {
		o.bool("vae_tiling.enabled", true)
	}

	// hires.fix: sd.cpp's documented defaults, overridden only where asked.
	// sd.cpp derives the target size from the scale.
	if req.Hires {
		o.bool("hires.enabled", true)
		if req.HiresScale > 0 {
			o.float("hires.scale", req.HiresScale)
		}
		if req.HiresDenoise > 0 {
			o.float("hires.denoising_strength", req.HiresDenoise)
		}
		if req.HiresSteps > 0 {
			o.int("hires.steps", int64(req.HiresSteps))
		}
		up := strings.ToLower(req.HiresUpscaler)
		if up == "" {
			up = "latent"
		}
		o.str("hires.upscaler", up)
		if up == "model" && req.HiresModel != "" {
			o.str("hires.model_path", req.HiresModel)
		}
	}

	o.loras("loras", req.LoRAs)

	// img2img / inpaint: the output takes the init image's size.
	if req.InitImage != "" {
		init, w, h, err := loadImageTensor(req.InitImage, 3)
		if err != nil {
			return fmt.Errorf("sdcpp: init image: %w", err)
		}
		defer C.sd_tensor_free(init)
		o.tensor("init_image", init)
		o.int("width", int64(w))
		o.int("height", int64(h))
		if req.Strength > 0 {
			o.float("strength", req.Strength)
		}
		if req.Mask != "" {
			mask, mw, mh, err := loadImageTensor(req.Mask, 1)
			if err != nil {
				return fmt.Errorf("sdcpp: mask image: %w", err)
			}
			defer C.sd_tensor_free(mask)
			if mw != w || mh != h {
				return fmt.Errorf("sdcpp: mask %dx%d must match the init image %dx%d", mw, mh, w, h)
			}
			o.tensor("mask_image", mask)
		}
	} else if req.Mask != "" {
		return errors.New("sdcpp: --mask requires --init (inpaint edits an existing image)")
	}

	// ControlNet: the guidance image, optionally as canny edges, sizes the
	// output. Requires an OpenParams.ControlNet model.
	if req.ControlImage != "" {
		ctrl, w, h, err := loadImageTensor(req.ControlImage, 3)
		if err != nil {
			return fmt.Errorf("sdcpp: control image: %w", err)
		}
		defer C.sd_tensor_free(ctrl)
		if req.Canny {
			edges, err := cannyTensor(ctrl)
			if err != nil {
				return err
			}
			defer C.sd_tensor_free(edges)
			ctrl = edges
		}
		o.tensor("control_image", ctrl)
		o.int("width", int64(w))
		o.int("height", int64(h))
		if req.ControlStrength > 0 {
			o.float("control_strength", req.ControlStrength)
		}
	}
	if o.err != nil {
		return o.err
	}

	release, err := s.watch(ctx, events, newGenerationProgress(batch, req.Hires), func() {
		C.sd_cancel_generation(s.ctx, C.SD_CANCEL_ALL)
	})
	if err != nil {
		return err
	}
	// sd.cpp clears its cancel flag at the end of every run, so a previous
	// render's cancel does not carry over; one that came before this one
	// starts is caught here.
	if err := ctx.Err(); err != nil {
		release()
		return err
	}
	var res *C.sd_result_t
	st := C.sd_generate_image(s.ctx, o.p, &res)
	genErr := statusErr(st, "generation failed")
	if st == C.SD_STATUS_UNSUPPORTED && req.ImgCFG > 0 && strings.Contains(genErr.Error(), "img_cfg") {
		// Before master-1258 sd.cpp warned and ignored an image CFG the model
		// does not use; now it refuses the render before sampling. Keep the
		// old behaviour: say so, drop the setting and render.
		fmt.Fprintln(os.Stderr, "warning: --img-cfg is not used by this model with these inputs; ignored")
		o.unset("sample.guidance.img_cfg")
		if o.err != nil {
			release()
			return o.err
		}
		if err := ctx.Err(); err != nil {
			release()
			return err
		}
		st = C.sd_generate_image(s.ctx, o.p, &res)
		genErr = statusErr(st, "generation failed")
	}
	release()
	if res != nil {
		defer C.sd_result_free(res)
	}
	if err := ctx.Err(); err != nil {
		return err // cancelled: report context.Canceled, not a generic failure
	}
	if genErr != nil {
		return genErr
	}

	n := int(C.sd_result_get_image_count(res))
	// The caller knows the names only from the batch it asked for
	// (OutputPath(req.Output, i, batch)); a different count would write
	// names it never prepared, so nothing is written.
	if n != batch {
		return fmt.Errorf("sdcpp: asked for %d images, got %d", batch, n)
	}
	for i := 0; i < n; i++ {
		// Each image's program records the seed it used; seed + i is what
		// sd.cpp has always used, and stands in if the program cannot be read.
		seed := req.Seed + int64(i)
		if v, ok := programSeed(C.GoString(C.sd_result_get_generation_info(res, C.size_t(i)))); ok {
			seed = v
		}
		if err := s.writeImage(C.sd_result_get_image(res, C.size_t(i)), req, i, n, seed, events); err != nil {
			return err
		}
	}
	return nil
}

// cancelRepeat is how often a cancelled render repeats its cancel request
// until sd.cpp, which ignores one made while it is not executing, acts on it.
const cancelRepeat = 50 * time.Millisecond

// watch points the context's progress at events for one render and wires ctx
// cancellation to cancel. The returned func undoes both; call it once the
// render returns (before reading its result). It waits for the watcher to
// stop first: a cancel still in flight holds sd.cpp's context lock, which
// would make the next call find the context busy, or cancel a later render.
func (s *sdSession) watch(ctx context.Context, events chan<- Event, plan *generationProgress, cancel func()) (func(), error) {
	h := cgo.NewHandle(&genSink{events: events, plan: plan})
	if err := statusErr(C.ifg_ctx_progress(s.ctx, C.uintptr_t(h)), "progress callback"); err != nil {
		h.Delete()
		return nil, err
	}
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-ctx.Done():
		case <-done:
			return
		}
		// sd.cpp drops a cancel that arrives while nothing is executing (before
		// the run has started, or between two calls), so repeat it until the
		// caller is finished.
		t := time.NewTicker(cancelRepeat)
		defer t.Stop()
		for {
			cancel()
			select {
			case <-done:
				return
			case <-t.C:
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
		// Keep a callback, drop the sink. With the watcher stopped nothing
		// else holds the context, so this cannot find it busy; were it to
		// fail, the sink must stay valid rather than be freed under sd.cpp.
		if C.ifg_ctx_progress(s.ctx, 0) != C.SD_STATUS_OK {
			return
		}
		h.Delete()
	}, nil
}

// renderSLG renders with skip-layer guidance, which sd.cpp offers only as a
// DGL program (ADR-0014): one program per image, on the context's own DGL
// context so the models are shared with ordinary renders.
func (s *sdSession) renderSLG(ctx context.Context, req Request, events chan<- Event) error {
	switch {
	case !strings.HasPrefix(s.version, "SD3"):
		return fmt.Errorf("sdcpp: skip-layer guidance needs an SD3.5 model, and this one is %s", s.version)
	case req.InitImage != "" || req.Mask != "":
		return errors.New("sdcpp: skip-layer guidance cannot be combined with --init or --mask")
	case req.ControlImage != "":
		return errors.New("sdcpp: skip-layer guidance cannot be combined with ControlNet")
	case req.Hires:
		return errors.New("sdcpp: skip-layer guidance cannot be combined with hires.fix")
	case len(req.Sigmas) > 0:
		return errors.New("sdcpp: skip-layer guidance cannot be combined with a model's own sigma schedule")
	}
	batch := max(req.Batch, 1)
	dgl := C.sd_ctx_get_dgl_ctx(s.ctx)
	if dgl == nil {
		return fmt.Errorf("sdcpp: DGL context: %s", lastError())
	}
	cPrompt, cNeg := C.CString(req.Prompt), C.CString(req.Negative)
	defer C.free(unsafe.Pointer(cPrompt))
	defer C.free(unsafe.Pointer(cNeg))
	cNames := [2]*C.char{C.CString(slgInputs[0]), C.CString(slgInputs[1])}
	defer C.free(unsafe.Pointer(cNames[0]))
	defer C.free(unsafe.Pointer(cNames[1]))
	inputs := (*C.sd_dgl_input_t)(C.calloc(2, C.size_t(unsafe.Sizeof(C.sd_dgl_input_t{}))))
	defer C.free(unsafe.Pointer(inputs))
	in := unsafe.Slice(inputs, 2)
	C.ifg_dgl_string(&in[0], cNames[0], cPrompt)
	C.ifg_dgl_string(&in[1], cNames[1], cNeg)

	// Each image is one run that samples once; the plan counts the runs as
	// the passes of one batch.
	plan := newGenerationProgress(batch, false)
	for i := 0; i < batch; i++ {
		seed := req.Seed + int64(i)
		src, err := slgProgram{
			Open: s.open, LoRAs: req.LoRAs, Width: req.Width, Height: req.Height,
			Steps: req.Steps, CFG: req.CFG, Guidance: req.Guidance, FlowShift: req.FlowShift,
			Sampler: req.Sampler, Scheduler: req.Scheduler, ClipSkip: req.ClipSkip,
			Seed: seed, SLGScale: req.SLGScale, VAETiling: req.VAETiling,
		}.source()
		if err != nil {
			return err
		}
		plan.passOffset = i
		// sd_dgl_ctx_cancel stops only a run in progress: a cancel that came
		// between two images would otherwise be dropped.
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.runSLG(ctx, dgl, src, inputs, plan, req, i, batch, seed, events); err != nil {
			return err
		}
	}
	return nil
}

// runSLG runs one image's SLG program and writes the image.
func (s *sdSession) runSLG(ctx context.Context, dgl *C.sd_dgl_ctx_t, src string, inputs *C.sd_dgl_input_t,
	plan *generationProgress, req Request, i, n int, seed int64, events chan<- Event) error {
	cSrc := C.CString(src)
	defer C.free(unsafe.Pointer(cSrc))
	release, err := s.watch(ctx, events, plan, func() { C.sd_dgl_ctx_cancel(dgl) })
	if err != nil {
		return err
	}
	var res *C.sd_dgl_result_t
	runErr := statusErr(C.sd_dgl_run(dgl, cSrc, inputs, 2, &res), "SLG program")
	release()
	defer C.sd_dgl_result_free(res)
	if err := ctx.Err(); err != nil {
		return err
	}
	if runErr != nil {
		return runErr
	}
	cImage := C.CString("image")
	defer C.free(unsafe.Pointer(cImage))
	img := C.sd_dgl_value_tensor(C.sd_dgl_value_field(C.sd_dgl_result_root(res), cImage))
	return s.writeImage(img, req, i, n, seed, events)
}

// writeImage writes image i of n and reports it.
func (s *sdSession) writeImage(t *C.sd_tensor_t, req Request, i, n int, seed int64, events chan<- Event) error {
	path := OutputPath(req.Output, i, n)
	var meta []PNGText
	if req.Metadata != nil {
		meta = req.Metadata(seed) // per-image metadata records this image's seed
	}
	if err := saveTensor(t, path, meta); err != nil {
		return err
	}
	if events != nil {
		events <- Event{Kind: "done", Progress: 1, Output: path, Seed: seed}
	}
	return nil
}

var programSeedRe = regexp.MustCompile(`(?m)^\s*seed = (-?\d+)\s*$`)

// programSeed reads the seed from the var block of the program sd.cpp ran.
func programSeed(program string) (int64, bool) {
	m := programSeedRe.FindStringSubmatch(program)
	if m == nil {
		return 0, false
	}
	v, err := strconv.ParseInt(m[1], 10, 64)
	return v, err == nil
}

// cannyTensor runs DGL's image::canny with the thresholds the former C call
// used (high 0.08, low 0.08, weak 0.8, strong 1), on a standalone DGL context.
// The function is the same sd::preprocess_canny as before (ADR-0014).
func cannyTensor(img *C.sd_tensor_t) (*C.sd_tensor_t, error) {
	const src = `fn main(img) { return {edges = image::canny(img, high_threshold = 0.08, low_threshold = 0.08, weak = 0.8, strong = 1)} }`
	d := C.sd_dgl_ctx_create()
	if d == nil {
		return nil, fmt.Errorf("sdcpp: canny: %s", lastError())
	}
	defer C.sd_dgl_ctx_free(d)
	cSrc, cName, cEdges := C.CString(src), C.CString("img"), C.CString("edges")
	defer C.free(unsafe.Pointer(cSrc))
	defer C.free(unsafe.Pointer(cName))
	defer C.free(unsafe.Pointer(cEdges))
	in := (*C.sd_dgl_input_t)(C.calloc(1, C.size_t(unsafe.Sizeof(C.sd_dgl_input_t{}))))
	defer C.free(unsafe.Pointer(in))
	C.ifg_dgl_tensor(in, cName, img)
	var res *C.sd_dgl_result_t
	if err := statusErr(C.sd_dgl_run(d, cSrc, in, 1, &res), "canny"); err != nil {
		return nil, err
	}
	defer C.sd_dgl_result_free(res)
	edges := C.sd_dgl_value_tensor(C.sd_dgl_value_field(C.sd_dgl_result_root(res), cEdges))
	if edges == nil {
		return nil, fmt.Errorf("sdcpp: canny returned no image: %s", lastError())
	}
	return C.sd_tensor_retain(edges), nil // outlives the result
}

// Upscale runs a standalone Real-ESRGAN super-resolution pass over a single
// image. The model's own scale (typically 4x) sets the output size.
func Upscale(p UpscaleParams) error {
	if p.ESRGANPath == "" {
		return errors.New("sdcpp: an ESRGAN model path is required")
	}
	defer lockThread()()
	installLog()
	o := &opts{p: C.sd_upscaler_opt_create()}
	if o.p == nil {
		return errors.New("sdcpp: out of memory")
	}
	defer o.free()
	o.str("model_path", p.ESRGANPath)
	// 512 px tiles, as before (sd.cpp's default is now 128): fewer seams and
	// passes, and peak memory still in check on the 16 GB baseline.
	o.int("tile_size", 512)
	if o.err != nil {
		return o.err
	}
	var up *C.sd_upscaler_t
	if err := statusErr(C.sd_upscaler_create(o.p, &up), "load upscaler "+p.ESRGANPath); err != nil {
		return err
	}
	defer C.sd_upscaler_free(up)

	// A callback from the start, so sd.cpp prints nothing to stdout.
	var h cgo.Handle
	if p.Events != nil {
		h = cgo.NewHandle(&genSink{events: p.Events, tiles: &tileProgress{}})
		defer h.Delete()
	}
	if err := statusErr(C.ifg_upscaler_progress(up, C.uintptr_t(h)), "progress callback"); err != nil {
		return err
	}
	defer C.ifg_upscaler_progress(up, 0) // detach before the handle goes

	img, _, _, err := loadImageTensor(p.InputPath, 3)
	if err != nil {
		return fmt.Errorf("sdcpp: upscale input: %w", err)
	}
	defer C.sd_tensor_free(img)
	uo := &opts{p: C.sd_upscale_opt_create()}
	if uo.p == nil {
		return errors.New("sdcpp: out of memory")
	}
	defer uo.free()
	uo.tensor("image", img)
	if uo.err != nil {
		return uo.err
	}
	var res *C.sd_result_t
	if err := statusErr(C.sd_upscale(up, uo.p, &res), "upscale failed"); err != nil {
		return err
	}
	defer C.sd_result_free(res)
	if C.sd_result_get_image_count(res) < 1 {
		return errors.New("sdcpp: upscale returned no image")
	}
	if err := saveTensor(C.sd_result_get_image(res, 0), p.OutputPath, p.Metadata); err != nil {
		return err
	}
	if p.Events != nil {
		p.Events <- Event{Kind: "done", Progress: 1, Output: p.OutputPath}
	}
	return nil
}

// loadImageTensor decodes a PNG/JPEG file into a U8 [channels, width, height]
// tensor: RGB for channels 3, the red channel for a 1-channel mask (white =
// regenerate, black = keep). sd.cpp copies the bytes; free the tensor with
// sd_tensor_free.
func loadImageTensor(path string, channels int) (*C.sd_tensor_t, int, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, 0, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return nil, 0, 0, err
	}
	pix, w, h := imagePixels(img, channels)
	shape := [3]C.int64_t{C.int64_t(channels), C.int64_t(w), C.int64_t(h)}
	t := C.sd_tensor_create(C.SD_TENSOR_U8, 3, &shape[0], unsafe.Pointer(&pix[0]), C.size_t(len(pix)))
	if t == nil {
		return nil, 0, 0, fmt.Errorf("tensor: %s", lastError())
	}
	return t, w, h, nil
}

// saveTensor encodes a U8 [channels, width, height] image tensor to a PNG,
// splicing in the generation-metadata text chunks (see encodePNGWithText).
func saveTensor(t *C.sd_tensor_t, path string, texts []PNGText) error {
	if t == nil || C.sd_tensor_rank(t) < 3 || C.sd_tensor_type(t) != C.SD_TENSOR_U8 {
		return errors.New("sdcpp: no image returned")
	}
	ch, w, h := int(C.sd_tensor_dim(t, 0)), int(C.sd_tensor_dim(t, 1)), int(C.sd_tensor_dim(t, 2))
	if w == 0 || h == 0 || C.sd_tensor_data(t) == nil {
		return errors.New("sdcpp: empty image returned")
	}
	raw := C.GoBytes(C.sd_tensor_data(t), C.int(ch*w*h))
	img, err := nrgbaFromPixels(raw, ch, w, h)
	if err != nil {
		return err
	}
	data, err := encodePNGWithText(img, texts)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// rejectedNames returns the sampler, scheduler and weight-type names in
// image-forge's lists that sd.cpp's setters reject (tested in the engine
// build; cgo cannot be used from a _test file).
func rejectedNames() []string {
	var bad []string
	g := &opts{p: C.sd_img_gen_opt_create()}
	defer g.free()
	for _, n := range samplerNames {
		if g.str("sample.method", n); g.err != nil {
			bad, g.err = append(bad, "sampler "+n), nil
		}
	}
	for _, n := range schedulerNames {
		if g.str("sample.scheduler", n); g.err != nil {
			bad, g.err = append(bad, "scheduler "+n), nil
		}
	}
	c := &opts{p: C.sd_ctx_opt_create()}
	defer c.free()
	for _, n := range QuantTypes() {
		t, _ := ggmlTypeName(n)
		if c.str("wtype", t); c.err != nil {
			bad, c.err = append(bad, "wtype "+n), nil
		}
		if _, ok := sdType(n); !ok {
			bad = append(bad, "sd type "+n)
		}
	}
	return bad
}

// slgParity renders req once through sd_generate_image and once through the
// SLG program with the scale at 0 in the same session. It reports whether the
// pixels are equal (ADR-0014: the program must keep sd.cpp's shape) and how
// many loading events the SLG run sent: none, if its loaders matched the ones
// sd_generate_image used and the models were shared.
func slgParity(p OpenParams, req Request) (same bool, loads int, err error) {
	defer lockThread()()
	sess, err := Open(p)
	if err != nil {
		return false, 0, err
	}
	defer sess.Close()
	s := sess.(*sdSession)
	dir, err := os.MkdirTemp("", "slgparity")
	if err != nil {
		return false, 0, err
	}
	defer os.RemoveAll(dir)
	req.Batch, req.SLGScale = 1, 0
	req.Output = dir + "/std.png"
	if err := s.Render(context.Background(), req, nil); err != nil {
		return false, 0, err
	}
	// The same request down the SLG path, scale 0.
	req.Output = dir + "/slg.png"
	dgl := C.sd_ctx_get_dgl_ctx(s.ctx)
	src, err := slgProgram{
		Open: s.open, LoRAs: req.LoRAs, Width: req.Width, Height: req.Height, Steps: req.Steps,
		CFG: req.CFG, Guidance: req.Guidance, FlowShift: req.FlowShift, Sampler: req.Sampler,
		Scheduler: req.Scheduler, ClipSkip: req.ClipSkip, Seed: req.Seed, SLGScale: 0,
		VAETiling: req.VAETiling,
	}.source()
	if err != nil {
		return false, 0, err
	}
	cPrompt, cNeg := C.CString(req.Prompt), C.CString(req.Negative)
	defer C.free(unsafe.Pointer(cPrompt))
	defer C.free(unsafe.Pointer(cNeg))
	cN0, cN1 := C.CString(slgInputs[0]), C.CString(slgInputs[1])
	defer C.free(unsafe.Pointer(cN0))
	defer C.free(unsafe.Pointer(cN1))
	inputs := (*C.sd_dgl_input_t)(C.calloc(2, C.size_t(unsafe.Sizeof(C.sd_dgl_input_t{}))))
	defer C.free(unsafe.Pointer(inputs))
	in := unsafe.Slice(inputs, 2)
	C.ifg_dgl_string(&in[0], cN0, cPrompt)
	C.ifg_dgl_string(&in[1], cN1, cNeg)
	events := make(chan Event, 64)
	counted := make(chan int)
	go func() {
		n := 0
		for e := range events {
			if strings.HasPrefix(e.Message, "loading") {
				n++
			}
		}
		counted <- n
	}()
	runErr := s.runSLG(context.Background(), dgl, src, inputs, newGenerationProgress(1, false), req, 0, 1, req.Seed, events)
	close(events)
	loads = <-counted
	if runErr != nil {
		return false, loads, runErr
	}
	a, err := os.ReadFile(dir + "/std.png")
	if err != nil {
		return false, loads, err
	}
	b, err := os.ReadFile(dir + "/slg.png")
	if err != nil {
		return false, loads, err
	}
	return string(a) == string(b), loads, nil
}
