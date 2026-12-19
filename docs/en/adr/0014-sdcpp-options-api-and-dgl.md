# ADR-0014: Move to stable-diffusion.cpp's options API, with DGL for SLG and canny

- Status: Accepted
- Date: 2026-12-19

## Context

image-forge vendored stable-diffusion.cpp `master-1090` (2026-11-12). `master-1258` (2026-12-18) is
169 commits ahead and carries fixes image-forge's users meet: hires.fix sigmas, Z-Image detection,
prompt escapes, four LoRA defects, unaligned tensors, VAE encode retries and faster Metal kernels. It
is also the base the new model families need (FLUX.2 klein, Z-Image base, the Qwen-Image-2.1 Turbo
sigma schedule).

Between the two, sd.cpp replaced its C API:

- **Options are opaque.** The `sd_ctx_params_t` / `sd_img_gen_params_t` structs and their `_init`
  functions are gone. A caller creates an option object and sets named keys
  (`sd_opt_set_string(opt, "sample.method", "euler")`); a setter rejects an unknown key or an invalid
  value with a status and leaves the previous value. Results are `sd_result_t` holding U8 tensors
  `[channels, width, height]`.
- **Generation runs a program.** `sd_generate_image` builds a program in sd.cpp's DGL (a small
  scripting language for generation graphs) and runs it. Each result carries that program.
- **Some features exist only as DGL.** The C API no longer has skip-layer guidance (SLG) or canny
  preprocessing: "custom preprocessing, SLG, timestep shifting … are explicit DGL workflows".
  image-forge exposes both (`--slg-scale` and `--canny` on `gen`, the same fields in `serve` and the
  MCP `generate` tool).
- **The enum helpers are no longer exported.** Sampler, scheduler, prediction and weight-type names
  are plain strings, checked by the setters.
- **Contexts load lazily.** `sd_ctx_create` keeps the configuration and returns at once; the first
  generation loads the models, and they stay loaded between generations.
- **Progress and log callbacks changed.** Progress is set per context
  (`sd_ctx_set_progress_callback`) and the global tile callback is gone; the log callback takes a
  third argument.
- **The upscaler has its own option objects**, and its tile size defaults to 128.

What was measured on `master-1258` before deciding (a C probe linked against the vendored static
libraries, on an M2 Max):

- Every sampler and scheduler name image-forge offers is accepted by the setters; a misspelt name
  is rejected. `wtype` names follow ggml's spelling (`q4_K`), so image-forge's lowercase `q4_k` is
  rejected unless translated. Hires upscaler names are matched without regard to case.
- `sd_ctx_create` returned in 0.00 s; the model loaded during the first generation, and a second
  generation in the same context loaded nothing.
- Progress arrives through the context callback with the stages `executing`, `loading` (counting
  tensors), `preparing`, `sampling` (with the sample pass, one per image), `vae_decode` and, for
  hires, the same stages again. A program run through the context's DGL context reports through the
  same callback.
- An SD3.5 Medium program written by hand in the shape sd.cpp generates, with SLG at scale 0, gave
  **byte-identical** pixels to `sd_generate_image` with the same settings. With scale 2.5 it gave a
  different, valid image. Run after an ordinary render in the same context, it loaded no model again
  and gave the same bytes as when run alone.
- With flash attention or a `wtype` set, sd.cpp's generated program passes `attn_type = "flash"` and
  `wtype = "<name>"` to each loader.
- DGL requires model paths to be literals in the source; strings are JSON-escaped. Prompts can be
  passed as input bindings.
- DGL's `image::canny` calls the same `sd::preprocess_canny` the old C function called, unchanged
  between the two versions.
- sd.cpp inspects each LoRA and applies it to the diffusion model, the text encoder or both, as its
  tensors say. In DGL, `apply_lora` on a model the LoRA has no weights for is an error, while
  `apply_loras(..., require_match = false)` skips it: applied that way to both, a UNet-only LoRA gave
  byte-identical pixels to `sd_generate_image`.
- Left unset, flash attention is no longer off: sd.cpp passes no attention option, and auto turns it
  on for Metal. `flash_attn_mode` set to `off` or `on` is passed to every loader as
  `attn_type = "off"` or `"flash"`.
- ggml now declines `F8_E4M3` matrix products and row lookups on Metal itself: SD3.5 rendered with
  the FP8 T5 without image-forge's patch (ADR-0011). It still does not decline `F8_E5M2`, for which
  Metal has neither kernel.

## Decision

1. **Move the pin to `master-1258` and rewrite the binding on the options API.** Every `Request`
   and `OpenParams` field maps to a documented key. A setter's failure is returned as an error that
   names the key and sd.cpp's message, never ignored.
2. **Open stays cheap and probes the model.** `Open` creates the context and calls
   `sd_ctx_supports_image_generation`, which detects the model family without loading weights, so a
   file that is not an image model fails at `Open` as before. Loading errors from the weights
   themselves arrive from the first `Render`. Nothing loads eagerly: `serve` already keeps the
   session for the next request.
3. **Names are image-forge's own.** Samplers and schedulers are lists in image-forge, taken from
   sd.cpp's documentation and checked against the setters by a test in the engine build. `wtype`
   names stay lowercase for the user and are translated to ggml's spelling.
4. **SLG runs as a generated DGL program.** When `SLGScale > 0`, the session writes a program in the
   shape sd.cpp generates for SD3 (the same loaders with the same options, `cfg`, sampling and VAE
   decode), with `skip_layers = [7, 8, 9]` on a third predictor and `slg(...)` with the step window
   sd.cpp used before (1 % to 20 %). Model paths are JSON-escaped literals; prompts are input
   bindings. LoRAs are applied with `apply_loras(..., require_match = false)` to the model and the
   text encoder, so each side takes the weights it has. It runs on the context's own DGL context, so
   the models are shared with ordinary renders. It covers txt2img, LoRAs and batches (one run per image, seed + i). SLG together with
   img2img, inpainting, ControlNet or hires.fix, or on a model that is not SD3, is refused with an
   error that says so, before anything loads.
5. **Canny runs as a one-line DGL program** (`image::canny` with the thresholds the old call used)
   on a standalone DGL context, before the control image is set.
6. **Progress keeps its contract.** `generationProgress` learns the stages `executing`, `loading`
   and `preparing`; the fraction still only rises. The upscaler reports tiles through its own
   callback. Registering a callback keeps sd.cpp's console progress off stdout, which is the MCP
   channel.
7. **The ADR-0011 patch shrinks to `F8_E5M2`.** It declines E5M2 matrix products and row lookups on
   Metal, the two places upstream now declines E4M3. The `revert`, move, `apply` order and `verify`
   are unchanged.
8. **What the review of this design added.**
   - sd.cpp's error text is per OS thread and valid until the next call, and Go may move a
     goroutine between threads from one cgo call to the next: `Open`, `Render`, `Upscale` and
     `Quantize` hold their thread for their whole run.
   - `sd_cancel_generation` does not reach a DGL run: the SLG path cancels with
     `sd_dgl_ctx_cancel`, and checks for cancellation before each image's run.
   - With hires.fix, sd.cpp now finishes each image before the next (pass 2k-1 is image k, pass
     2k its hires pass) and reports a `tiling` stage; the progress plan follows that.
   - `--img-cfg` on a model that does not use it was a warning; sd.cpp now refuses the render.
     image-forge keeps the old behaviour: on that refusal it warns, unsets the option and renders.
   - ggml logs the Metal device's start-up (about fifty debug lines) before sd.cpp hooks its log;
     image-forge routes ggml's log through its own filter from the first call.
9. **Build:** `make deps` turns off WebP and WebM (image-forge writes PNG itself) and builds with a
   bounded number of parallel jobs (`SD_JOBS`, default 4).

## Consequences

- A request that worked before renders the same way. The one exception is SLG on a model other than
  SD3.5, or combined with img2img, ControlNet or hires.fix: sd.cpp used to accept those, and
  image-forge now refuses them. The SD3.5 txt2img use the option was documented for is kept.
- The SLG program is a copy of the shape sd.cpp generates. If sd.cpp changes that shape, the SLG
  path does not follow by itself. The engine-build test that compares an SLG-0 program with
  `sd_generate_image` byte for byte is what detects the drift on the next pin move.
- A broken weight file is reported by the first render rather than by `Open`.
- On the SLG path, a LoRA that has weights for neither the model nor the text encoder is skipped
  silently; `sd_generate_image` reports it as an error.
- Flash attention stays off unless asked for: since `master-1258` sd.cpp turns it on for Metal in
  auto mode, so image-forge sets `flash_attn_mode` explicitly.
- The GUI (image-forge-gui) bakes in the CLI; it picks up this change only with its own release.

- **Z-Image base needs flash attention.** With sd.cpp's plain attention its DiT overflows half
  precision on Metal and the image comes out white — at CFG 1 and 4, at 512 and 1024 — while
  it renders on the CPU backend; Z-Image Turbo renders either way. Upstream knows it as
  numerical overflow (leejet/stable-diffusion.cpp#1488, on CUDA) and suggests the
  `linear_scale` / `attn_scale` context options. Measured here with Comfy-Org's int8 convrot
  DiT: flash attention alone renders it, and `linear_scale` without flash attention does not
  (`attn_scale` acts only on the flash path). leejet's Q8_0 GGUF stays white even with flash
  attention and is not used. So a profile can require flash attention (`FlashAttn`), which
  wins over the config and over `--flash-attn=false` (with a warning), and the `z-image`
  entry sets it.

## Alternatives considered

- **Drop SLG.** Smaller, but it removes an option users have in four places (CLI, serve, MCP, GUI)
  with no replacement. The user chose to keep it.
- **Run every render as a DGL program.** One code path, but image-forge would then own every
  family's program shape, which sd.cpp maintains and changes; only the two features the C API lost
  justify that cost.
- **Stay on `master-1090`.** No rewrite, but no upstream fixes, and no base for the new families.
