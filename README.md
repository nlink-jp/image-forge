# image-forge

A local diffusion image-generation engine and model-management CLI for macOS
(Apple Silicon). Run modern models — anime-focused (Animagine XL, Illustrious,
Pony family) and general high-quality (FLUX, SD3.5, Z-Image, Qwen-Image-2.1) — locally, **without
touching a single internal setting**.

Every per-model gotcha (CLIP-skip, the dedicated SDXL fp16-fix VAE, native
resolution, sampler/steps, prediction type) is hidden inside a **model profile**
and applied automatically. `image-forge` is the local-diffusion counterpart to
`gem-image` (cloud Gemini).

Built on [stable-diffusion.cpp](https://github.com/leejet/stable-diffusion.cpp)
(ggml/Metal), statically linked into a single Go binary.

## Requirements

- **macOS on Apple Silicon** (arm64) with Metal.
- **RAM: 16 GB baseline (minimum), 32 GB+ recommended.** SDXL / Z-Image / Anima run
  well on 16 GB; FLUX / SD3.5 need Q4 quantization on 16 GB and are comfortable on
  32 GB+.
- Build toolchain (engine build only): `cmake`, the Xcode **Metal Toolchain**, and
  a CGO-enabled Go 1.26+.

Model weights are **not bundled**; you download them yourself (the catalog surfaces
each model's license and content rating).

## Install / Build

```sh
brew install cmake
xcodebuild -downloadComponent MetalToolchain
make build-engine            # single binary at dist/image-forge

make build                   # scaffold binary WITHOUT the runtime (for development)
```

## Quick start

```sh
# 1. Get a model — downloads the checkpoint + its dedicated VAE and registers a profile:
image-forge models pull animagine-xl-4 --allow-nsfw

# 2. Generate — the profile fills in CLIP-skip / VAE / 1024 / sampler for you:
image-forge gen -m animagine-xl-4 -p "1girl, cherry blossoms, masterpiece" -o out.png
```

## How profiles work

Each model carries a **profile** that encodes the settings it needs to produce good
output (architecture, CLIP-skip, dedicated VAE, native resolution, sampler, steps,
CFG, prompt prefix). `gen -m <name>` applies that profile automatically; any flag
you pass explicitly overrides it. This is what lets you run Pony/Animagine SDXL
models correctly without knowing that they need CLIP-skip 2, a 1024 canvas, and the
fp16-fix VAE.

## Commands

### `gen` — generate

| flag | meaning |
| --- | --- |
| `-p` | prompt (required) |
| `-n` | negative prompt |
| `-m` | installed model name (see `models list`) |
| `--model-path` | path to a model file (bypasses the registry) |
| `-o` | output path (default `out.png`; batches insert an index) |
| `--seed` | seed (default 42; `-1` = random) |
| `--count` | number of images; with `--seed -1` each gets a fresh random seed (files named `<out>-<seed>.png`, and the seed is printed) |
| `--steps` `--cfg` `-W` `-H` `--sampler` `--scheduler` `--clip-skip` | override the profile (`--scheduler`: discrete / karras / exponential / ays / …) |
| `--vae` | external VAE (overrides the profile) |
| `--prediction` | force `eps` / `v` (v-prediction) / `auto`; default: from the model profile |
| `--batch` | images per run (sd.cpp batch, sequential seeds) |
| `--init` `--strength` | img2img: init image + denoise strength (0..1; lower = closer to the init) |
| `--mask` | inpaint (with `--init`): regenerate only the white region of the mask (same size as the init) |
| `--lora <name\|path>:<weight>` | apply a LoRA (repeatable). An installed LoRA's registry name resolves to its file; a path also works. Applied per render — no model reload |
| `--control-net <name\|path>` `--control <image>` | ControlNet: steer generation by a control image (add `--control-strength`, and `--canny` to edge-preprocess). **Changing the ControlNet reloads the base model** |
| `--guidance` | Flux distilled guidance scale (**flux1-dev**; default 3.5). Higher = closer to the prompt. The single most important knob for flux1-dev |
| `--flow-shift` | flow-matching timestep shift (Flux / SD3.5; default: model) |
| `--slg-scale` | skip-layer guidance for **SD3.5**: 0 = off, ~2.5 is a good value (skips layers 7–9). Text-to-image only: refused with `--init`/`--mask`, ControlNet, hires.fix, or a model that is not SD3.5 |
| `--img-cfg` | separate image CFG for img2img / instruct edits (default: same as `--cfg`) |
| `--hires auto\|on\|off` | hires.fix (generate → upscale → a 2nd img2img pass for detail). `auto` (default) follows the model profile; `on`/`off` force it |
| `--hires-scale` `--hires-denoise` `--hires-upscaler latent\|lanczos\|nearest\|model` `--hires-model <name\|path>` | fine-tune hires (defaults: scale 1.5, denoise 0.5; upscaler from the profile, else config `[hires] upscaler` — `auto`: an ESRGAN (`[upscaler] default_model`, or the only one installed), else latent) |
| `--no-metadata` | do not embed the prompt/parameters/model into the PNG |

Progress is emitted as a JSON-line stream on stderr (`load` / `progress` / `done` /
`error`), one event per line; the output path is printed to stdout. A
`progress` event's fraction only rises across the whole run — every image of a
`--batch` or `--count` and the hires.fix pass included — and its message names the phase
(`image 2/3: step 5/20`, `hires step 3/10`, `decoding the image`; `tile 3/16`
for `upscale`). With `--count`, each render is prefixed `image i/N` — or
`render i/N` when it is a `--batch`.

**Embedded metadata**: generated PNGs carry the prompt, parameters, and model in
text chunks by default — an **AUTOMATIC1111-compatible `parameters` chunk** (which
Civitai / A1111 parse) plus an **`image-forge` JSON** chunk. Unicode prompts
use `iTXt` (UTF-8) so they round-trip. Turn it off with `--no-metadata` or config
`[metadata] embed = false` (e.g. to keep prompts out of shared images).

**No filesystem paths are embedded.** Models are recorded by identifier — the
registry name when installed, else the file's base name — so a shared image never
reveals your directory layout or username, and `"loras": ["lcm-lora-sdxl:1"]` is
directly re-runnable. Input images (img2img init, ControlNet control) are not
recorded at all; only the parameters that shaped the render (`strength`, `canny`).

**Attribution.** When a model in use requires credit, the `image-forge` JSON
carries a `credit` field combining the attributions of every model that shaped
the render (base model + LoRAs), so whoever shares the image has the credit the
license calls for. It is a record only — nothing is burned into the pixels — and
permissive renders write no `credit` at all. A model's own attribution is also in
`models list --json` as `attribution`, next to its `license_flags`.

### `upscale` — super-resolve an image

```sh
image-forge upscale <input> -o <output> [--scale N] [--model <name> | --model-path <path>]
```

Runs a standalone Real-ESRGAN pass (typically 4×) over an existing image. The
ESRGAN model comes from an installed `upscaler`-kind model (`--model`, e.g.
`realesrgan-x4plus` / `realesrgan-x4-anime` — `models pull` them) or a direct
`--model-path`; with neither, it uses the config `[upscaler] default_model` or the
sole installed upscaler. Progress streams as JSON on stderr; the output path is
printed to stdout.

### `models` — manage models

```sh
image-forge models list [--catalog|--all] [--json] [--kind K]   # installed (default), catalog, or both
image-forge models pull <name | hf:owner/repo/file | civitai:<versionId> | url> [--allow-nsfw] [--name N] [--kind K] [--arch A] [--trigger "a,b"]
image-forge models open <name> [--print]                        # open the model's Civitai / HF page (--print = just the URL)
image-forge models import <path> [--name N] [--arch A] [--vae V] [--kind K] [--trigger "a,b"]
image-forge models quantize <name> --to <type> [--name N]
image-forge models relocate [--apply] [--to DIR]                # re-point the registry after moving the models dir (dry-run without --apply)
image-forge models rm <name> [--purge]                          # --purge also deletes the weight files
image-forge models gc [--force]                                 # reclaim orphaned files (dry-run without --force)
```

`models open <name>` opens the model's source page — its Civitai model page or
Hugging Face repo — in your browser, so you can read the model card without
searching for it (`--print` writes the URL instead of opening). The same URL is
exposed as `page_url` in `models list --json`, which is how the GUI offers its
"open model page" link.

#### Moving your models to another disk

`models_dir` in `config.toml` controls where *newly pulled* files are written.
Installed models are recorded in the registry by absolute path, so changing it
does not move anything already installed — those entries keep pointing at the old
location. Move the models in three steps:

```sh
mv /old/models/* /Volumes/Big/image-forge/models/   # 1. move the files
$EDITOR ~/.local/share/image-forge/config.toml      # 2. set models_dir
image-forge models relocate                         # 3. preview, then --apply
image-forge models relocate --apply
```

`models relocate` rewrites a recorded path to `<models_dir>/<same filename>` only
when the recorded path is gone **and** that file is there — a model that still
resolves where it is stays untouched, and a missing file with no match is reported,
never guessed at. `--to DIR` targets another directory (which is also how you undo
a relocate: re-run it with `--to` the old directory).

Until you run it, `models list` marks those models `MISSING` and generation refuses
them with the same advice — a model that cannot be loaded is never silently offered
(see [ADR-0008](docs/en/adr/0008-models-dir-relocation.md)). The same check catches an
external volume that simply isn't mounted; there, mount it rather than relocating.

`models rm --purge` deletes the model's weight files too, but keeps any file
another installed model still shares (a common VAE / text encoder) and any file
outside the managed models dir (imported in place). `models gc` reclaims files in
the models dir that no installed model references — leftover `.part` downloads, or
files left behind by a plain `rm`; it only reports until you pass `--force`.

**Both deletes ask before removing anything.** `gc --force` and `rm --purge` list
the exact files and total size, then require you to type `yes` at an interactive
terminal. If stdin is not a terminal (a script, a pipe, a test), they refuse and
delete nothing — so these commands can never wipe your models from automation. The
one exception is `--confirmed-by-frontend`, which a trusted front-end (the GUI)
passes *after* confirming the deletion with you in its own dialog; it is for
front-ends, not for scripts.

The registry holds four **kinds** (`--kind diffusion|lora|controlnet|upscaler`):
a base diffusion model, plus three auxiliary kinds that aren't renderable on
their own. LoRA and ControlNet entries record the base **architecture** they were
trained against, so incompatible combinations can be caught up front (ADR-0006):
`gen`, `serve` and the MCP server refuse an installed LoRA or ControlNet made for
another architecture than the installed model, before anything loads. Only
architectures that are facts are compared — the catalog's own, or one given with
`--arch` (validated: `sd15|sdxl|sd35|flux|flux2|zimage|anima|qwenimage21`; Pony, Illustrious and
NoobAI are `sdxl`). An install that named no `--arch` records a guess from the
registered name (`--name`, else the file name), which is not compared. To overrule a record you know is wrong,
re-register with `--arch`, or pass the LoRA / ControlNet file by path.
`models list --json` reports `arch_trusted` for each model, so a front-end can
filter by the same rule.

```sh
image-forge models pull lcm-lora-sdxl          # a LoRA, like any other model
image-forge models list --kind lora --json     # what a front-end enumerates
image-forge gen -p "a red apple" -m animagine-xl-4 \
  --lora lcm-lora-sdxl:1.0 --steps 6 --cfg 1.5 --sampler lcm

image-forge models pull controlnet-canny-sdxl  # a ControlNet (SDXL)
image-forge gen -p "a house at night, snow" -m juggernaut-xl-v9 \
  --control-net controlnet-canny-sdxl --control photo.png --canny

# a LoRA that isn't in the catalog: tell pull what it is, or it registers as a
# base diffusion model (ADR-0007)
image-forge models pull hf:owner/repo/lora.safetensors \
  --kind lora --arch sdxl --trigger "trigger_word" --name my-lora
```

**ControlNet** ships for both **SD1.5** (`controlnet-canny-sd15`) and **SDXL**
(`controlnet-canny-sdxl`). The engine loads both the original ControlNet format
and **diffusers-format SDXL ControlNets** (converting the names on load), so most
canny/depth/etc. ControlNets work via `models import <path> --kind controlnet`
once you've confirmed they render.

Many LoRAs need **trigger words** in the prompt to take effect — without them the
LoRA loads and silently does nothing. They are recorded in the catalog, kept on
the registry entry at install time, printed after `pull` / `import`, and exposed
as `trigger_words` in `models list --json` (so a front-end can show or insert
them). `--trigger "a,b"` sets them when importing a local file or pulling a
non-catalog ref.

- **list** shows your **installed** models by default (name, arch, rating,
  license, path); pulled ESRGAN upscalers appear here too with arch `upscaler`.
  `--catalog` lists the curated catalog instead (with an `installed` column), and
  `--all` shows both as separate sections. Add `--json` to any of these for
  machine-readable output (each entry carries a `kind` — `""`/diffusion, `lora`,
  `controlnet`, or `upscaler`; installed → array; catalog → array with an
  `installed` flag; `--all` → an object with `installed` and `catalog` arrays).
- **pull** resolves a catalog name to its source, downloads the checkpoint and (for
  catalog entries) the dedicated VAE, and registers a profile. You can also pull a
  raw `hf:owner/repo/file` reference, a `civitai:<versionId>` reference (the number
  in a Civitai model's download URL — requires `CIVITAI_TOKEN`), or a direct URL.
  **Multi-component models** (e.g. FLUX) download all their weight files — diffusion
  model + text encoders + VAE — automatically. Downloads resume and retry, so a
  dropped connection during a large model doesn't start over, and a checkpoint or
  VAE you already have (even under another registered name) is reused rather than
  re-downloaded. A catalog name carries its own kind, architecture, and trigger
  words; a **non-catalog ref** (raw `hf:`/`civitai:`/URL) has none, so it defaults
  to a base diffusion model. Pass `--kind lora|controlnet|upscaler` (with `--arch`
  and `--trigger` as needed) to register it correctly — otherwise a LoRA is
  silently installed as a base model (ADR-0007). Overrides are ignored (with a
  note) for catalog names, which stay authoritative.
- **import** registers a model file you already have; the architecture is
  auto-detected from the name (override with `--arch sdxl|sd15|sd35|flux|flux2|zimage|anima|qwenimage21`),
  and `--kind` / `--trigger` tag a local LoRA/ControlNet/upscaler just as on `pull`.
- **quantize** converts a registered model to a GGUF at `--to` ∈
  `q8_0 q5_0 q5_1 q4_0 q4_1 q2_k q3_k q4_k q5_k q6_k f16 f32`, baking in its VAE, and
  registers it as `<name>-<type>`. q8_0 ≈ half size at near-full quality; q4_* ≈ a
  third, for tight RAM.

### `serve` — resident mode

Loads a model once and renders many requests against it (reloading only when the
requested model changes), avoiding the per-request model load + Metal init.

```sh
image-forge serve < requests.jsonl
```

**Input** — one JSON object per line on stdin:

```json
{"prompt":"1girl, cherry blossoms","model":"animagine-xl-4","seed":1,"output":"a.png"}
```

Fields: `prompt` (required); `model` or `model_path`; and optional `negative`,
`seed`, `steps`, `cfg`, `width`, `height`, `sampler`, `scheduler`, `prediction`,
`clip_skip`, `batch`, `init`, `mask`, `strength`, `loras` (`["path:weight", ...]`),
`control_net`, `control`, `control_strength`, `canny`, `output`, `vae`. Absent
optional fields fall back to the model profile. `seed: -1` draws a random seed
(reported in the `done` event).

**Output** — one JSON event per line on stdout:
`{"kind":"ready"}` at start, `{"kind":"load","message":"<path>"}` on a (re)load,
`{"kind":"progress","progress":0.5,"message":"step 4/8"}` as it goes (rising, the
phase named, as for `gen`), `{"kind":"done","output":"a.png"}`
per image, `{"kind":"error","message":"..."}` on failure.

### `mcp` — MCP server (use it from an AI)

Exposes image generation to an AI over the Model Context Protocol (JSON-RPC 2.0
on stdio), reusing the resident engine.

```sh
image-forge mcp
```

It is **file-mediated** (like the voice-/video-studio MCP servers): tools return
file **paths**, never image bytes. Every call names a `work_dir` — an absolute
path the caller can read back — and the workspace is `<work_dir>/<workspace_id>/`;
generated PNGs land in its `output/`. There is no flag and no default: a
directory the server picked is one the caller may not be able to open, which
would make the returned path useless. A `work_dir` in a system location, your
home directory itself, a credential or agent-control location, or this server's
own data, models or config directory is refused — and so is a workspace
`<work_dir>/<workspace_id>` that would land in one. A LoRA, ControlNet or hires
model named by a raw path in a credential or agent-control location, in this
server's config directory, or a `.env` file is refused too; installed names are
the registry's. So is an input image in the workspace that is a `.env`, lies in
this server's own directories, or is where a link directly inside a credential
directory points; those and the raw model paths are refused whether or not the
file is there. All under any spelling
([nlink-jp/pathguard](https://github.com/nlink-jp/pathguard) makes that
judgement). Apart from the model files it loads, every path the server touches
is confined to that workspace by the kernel, and the workspace directory itself must be a
real directory under `work_dir`: a symlink planted at
`<work_dir>/<workspace_id>` is refused rather than followed, so nothing lands
outside the directory you named. Generation is **async** — a
render takes a minute or two, so the server returns a `job_id` immediately and
the client polls.
Two spellings still get past it — a name in another Unicode normalisation and a hard link; the limits are listed in [ADR-0010](docs/en/adr/0010-pathguard.md).

Tools:

- **`get_usage`** — the operating manual (workspace model, params, job lifecycle,
  recovery table). Call it first.
- **`generate`** — enqueue a render: `workspace_id` + `prompt` (required), plus
  optional `model`, `negative`, `seed`, `steps`, `cfg`, `width`, `height`,
  `sampler`, `scheduler`, `clip_skip`, `batch`, `init`/`mask`/`strength`
  (img2img/inpaint, workspace-relative paths), `loras` (`["name-or-path:weight"]`),
  `control_net` + `control` (a workspace-relative control image) +
  `control_strength` + `canny`, `hires` (auto/on/off) +
  `hires_scale`/`hires_denoise`/`hires_upscaler`/`hires_model`, `output_name`.
  `batch` is 1 to 8; each image of a batch is its own output, with seed + its
  index. Returns a `job_id`.
- **`upscale`** — enqueue a Real-ESRGAN upscale of a workspace image:
  `workspace_id` + `input` (required), optional `model`/`scale`/`output_name`.
  Returns a `job_id`.
- **`check_job`** — poll a `job_id`: `state` (`queued`, `running`, `done`,
  `failed`, or `cancelled` for a job the server stopped on its way out),
  progress, and on done the output PNG path(s) + seed(s).
- **`list_models`** — installed / catalog models (`scope`), the same views as
  `models list --json`.

Errors are structured `{code, message, details}`. To register it with a client,
point the client at the `image-forge` binary with the `mcp` argument. See
ADR-0003 for the design.

The server speaks both eras of the MCP protocol: the 2026-07-28 revision
(clients that probe with `server/discover`) and the earlier `initialize`
handshake (2025-11-25, 2025-06-18, 2024-11-05), through the organization's
module [nlink-jp/mcp](https://github.com/nlink-jp/mcp). SIGINT and SIGTERM
stop it cleanly, cancelling the jobs in flight. Requests piped in are all
answered before the server exits at end of input.
([ADR-0012](docs/en/adr/0012-mcp-through-nlink-jp-mcp.md))

The tool conventions come from [nlink-jp/mcptool](https://github.com/nlink-jp/mcptool):
arguments are decoded before a tool runs (names match exactly, case included),
and an argument error is `invalid_arguments` — `missing_argument` for one left
out — naming the argument in `details.argument`. `check_job` reports `queued`,
`running`, `done`, `failed` or `cancelled`; with 128 jobs queued or running,
`generate` and `upscale` answer `too_many_jobs`.
([ADR-0013](docs/en/adr/0013-tool-conventions-through-mcptool.md))

## Models & content rating

The curated catalog tags each entry with `content_rating`
(`safe` / `questionable` / `explicit`) and `license`. Questionable/explicit models
require an explicit opt-in (`--allow-nsfw`); the final judgment is left to you.

`license` is accompanied by `license_source`: the card or listing those terms
were read from. It is usually **not** the repository the bytes come from — most
entries download from a quantization or mirror repo, which may declare a
different licence, none at all, or belong to a base model with other terms. So
the catalog records which card was read, and if you need to check the terms
yourself, that is the one to open.

Downloads come from Hugging Face / Civitai / direct URLs. Provide tokens via
`HF_TOKEN` / `CIVITAI_TOKEN` (environment) — **never commit them**.

> **v-prediction models** (NoobAI v-pred) work: the model's profile sets the
> v-prediction parameterization automatically (override with `--prediction v|eps|auto`).
> Epsilon-prediction models (Animagine XL 4.0, Illustrious v1 / v2, Pony) also work.

### Qwen-Image-2.1

```sh
image-forge models pull qwen-image-2.1        # ~10 GB: DiT (Q4_K) + Qwen3-VL-8B + its VAE
image-forge gen -m qwen-image-2.1 -o cat.png \
  -p "a lovely cat holding a sign that says 'image-forge', photo, soft daylight"
```

- **Text-to-image only.** Image editing with reference images is not
  supported yet.
- **`qwen-image-2.1-turbo` is the fast one**: 8 steps on the model's own
  fixed sigma schedule, CFG 1 — about 2 minutes at 1024x1024 on an M2 Max
  instead of 20. It shares the encoder and VAE with `qwen-image-2.1`, so only
  its 7.3 GB DiT is downloaded when that one is installed. `--steps` or
  `--scheduler` replaces the fixed schedule, which Qwen has not evaluated. The
  same research-only terms and size limit apply.
- **Research and evaluation only.** The weights are under the Qwen Research
  License: no commercial use, and the licence makes no exception for generated
  images. `models list` shows the terms and the attribution notice.
- **It is slow.** The profile's defaults — 1024x1024, 40 steps, CFG 6, euler —
  take about 20 minutes on an M2 Max; `--flash-attn` saves roughly a tenth.
  The model is not distilled, so fewer steps cost quality.
- **The image may be at most 2,097,152 pixels** (1440x1440, or 1920x1088).
  Width and height are rounded up to a multiple of 32. Above that area the model renders
  a blurred, banded image that ignores the prompt — 1536x1536 and 2048x2048
  did, after 35 and 51 minutes — so `gen`, `serve` and the MCP server refuse a
  larger size before anything loads (the init or control image's size when
  one is given), and a hires.fix whose target would exceed
  it. 1024x1024, 1280x1280 and 1440x1440 were checked to render correctly.
- **Anime style**: `anime-fusal-qwen-image-2.1` is a LoRA for this model
  (`--allow-nsfw` to pull; same research-only terms). Use it at strength
  0.6-0.8 with the author's `--cfg 1 --steps 25`, which also brings a render
  down to about 7 minutes:

  ```sh
  image-forge models pull anime-fusal-qwen-image-2.1 --allow-nsfw
  image-forge gen -m qwen-image-2.1 --lora anime-fusal-qwen-image-2.1:0.7 \
    --cfg 1 --steps 25 -o girl.png \
    -p "fusal style. A girl with long silver hair on a seaside road at dusk, anime illustration"
  ```

### Anima-Gem-2.9B

```sh
image-forge models pull anima-gem     # ~7.3 GB: 5.8 GB DiT + the shared Qwen3-0.6B encoder and Qwen-Image VAE
image-forge gen -m anima-gem -W 1152 -H 896 --scheduler sgm_uniform -o ride.png \
  -p "1girl, solo, cycling, countryside road, bright blue sky, crisp summer clouds, pure 2D anime illustration, detailed background" \
  -n "worst quality, low quality, watermark, signature, text, 3d, 2.5d, bad anatomy, bad hands"
```

- **A 2.9B Anima.** It is post-trained on Anima-2.9B, which grew CircleStone's
  Anima from 28 to 40 transformer blocks. The other Anima entries are 2B; this
  one loads as the same `anima` architecture (the block count is read from the
  weights). The encoder and VAE are the ones the other Anima entries use, so
  if one is installed only the DiT is downloaded.
- **Not distilled.** The profile sets CFG 4.5 and 28 steps, the settings the
  model card benchmarks at (it recommends CFG 3.5-5 and 28-50 steps). Use a
  negative prompt; the card recommends `--scheduler sgm_uniform`.
- **Describe the scene.** The card warns that short prompts drift to light,
  plain backgrounds: name the background, the lighting and the palette.
- **Non-commercial weights.** CircleStone Labs Non-Commercial License v1.2 —
  the weights are for non-commercial, non-production use; generated images may
  be used commercially. The card adds the NVIDIA Open Model License of the
  Cosmos base model. `models list` shows the terms and the attribution notice.
- **Pinned by name.** `anima-gem` is v1.1, the author's checkpoint with no
  third-party weights in it; `anima-gem-v2` is tuned on top of a third-party
  Anima fine-tune (SilvermoonMix, under the same CircleStone licence);
  `anima-gem-v3`, the one the author now recommends for generation, builds on v2
  and merges further third-party weights (by `_Luner_`) whose own terms the
  card does not state, so it carries the `review` flag. Each downloads its file
  by name, so an installed model does not change under you.
- **Cost.** On an M2 Max a 1152x896, 28-step render takes about 5.5 minutes
  (about 1.35x the 2B `anima-yume` at the same settings) with a peak footprint
  of about 8 GB.

### FLUX.2 [klein] 4B

```sh
image-forge models pull flux2-klein-4b     # ~13 GB: DiT (Q8_0) + Qwen3-4B + the FLUX.2 VAE
image-forge gen -m flux2-klein-4b -o apple.png -p "a red apple on a wooden table, photo"
```

- **Apache-2.0**, commercial use allowed (the 9B klein models are not, and are
  not in the catalog).
- **`flux2-klein-4b` is step-distilled**: CFG 1, 4 steps, no negative prompt —
  about 25 seconds at 768x768 on an M2 Max. **`flux2-klein-base-4b`** is the
  undistilled model: CFG 4, 28 steps, negative prompts work. They share the
  encoder and VAE.
- **Its own architecture (`flux2`).** FLUX.1 LoRAs, its VAE and its encoders do
  not apply. The Qwen3-4B encoder is the same file as `z-image-turbo`'s and is
  reused when installed.

## Configuration

- **Data directory**: `$IMAGE_FORGE_HOME` (default `~/.local/share/image-forge`)
  holds the model registry (`registry.json`) and pulled model files (`models/`).
- **Model directory** (for a bigger disk): set `models_dir` in the config (or
  `$IMAGE_FORGE_MODELS_DIR`) to store the multi-GB model files elsewhere. It
  affects **new** pulls; already-installed models keep the absolute paths in the
  registry, so both locations coexist. To move models you already have, move the
  files and run [`models relocate --apply`](#moving-your-models-to-another-disk).
  The small `registry.json` stays in the data directory.
- **Config file** (optional): `~/.config/image-forge/config.toml` (honors
  `$XDG_CONFIG_HOME` and `$IMAGE_FORGE_CONFIG`). Sets `default_model`, `output`,
  `allow_nsfw`, fallback tokens, and the hires upscaler policy (`[hires] upscaler`
  defaults to `"auto"` — the ESRGAN named by `[upscaler] default_model`, or the
  only one installed, else the built-in latent). See [`config.example.toml`](config.example.toml)
  — copy it and edit. (The pre-v0.5 location, `$IMAGE_FORGE_HOME/config.toml`, is
  still read as a fallback.) A key the file does not know — a typo, say — is an
  error that names it, not a setting silently ignored.
- **Flash attention** (opt-in): `[performance] flash_attn = true` (or `gen
  --flash-attn`). On Apple Silicon it is neutral at native resolution and a modest
  win only on **large / hires** renders; it changes outputs slightly, so it is off
  by default to keep same-seed outputs stable.
- **Tiled VAE decoding** (opt-in): `[performance] vae_tiling = true` (or `gen
  --vae-tiling`). Decodes the final latent in overlapping 256px tiles, capping
  VAE-decode memory so **high-resolution / hires** renders that would otherwise run
  out of memory during VAE decode — the usual failure point on 16 GB — can finish.
  Costs a little speed and adds near-invisible seams, so it is off by default; turn
  it on if a high-res render dies at the decode step.
- **Load-time weight quantization**: `[performance] wtype = "q4_k"` (or `gen --wtype
  q4_k`). Quantizes an f16 checkpoint's weights **as they load** — fitting a bigger
  model into 16/32 GB without a pre-converted GGUF on disk or a second copy. Any
  `models quantize` type works (`q8_0` … `q4_0`; `f16`/`f32` keep full precision).
  Empty = keep the checkpoint's original weights. Trades a little quality for the
  memory saving; changing it reloads the model.
- **Tokens**: `HF_TOKEN` (gated HF repos), `CIVITAI_TOKEN` (Civitai downloads).
  Environment variables take precedence over the config file. **Never commit tokens.**

## Development

```sh
make build          # scaffold binary (no runtime)
make build-engine   # full binary with the sd.cpp runtime
make test           # go test (third_party excluded)
make vet
make verify-vendor   # the vendored runtime is the pinned upstream plus third_party/patches
make test-engine     # engine tests against the linked runtime (see the Makefile)
```

The bundled stable-diffusion.cpp is built from a pinned upstream commit plus the
patches in `third_party/patches/` ([ADR-0011](docs/en/adr/0011-vendored-patch-fp8-metal.md),
[ADR-0014](docs/en/adr/0014-sdcpp-options-api-and-dgl.md)). `make deps` compiles it
with 4 parallel jobs; set `SD_JOBS` to change that.

Part of **util-series**. See [AGENTS.md](AGENTS.md) for structure and gotchas,
[docs/en/adding-a-model.md](docs/en/adding-a-model.md) to add a catalog model, and
[docs/en/image-forge-rfp.md](docs/en/image-forge-rfp.md) for the full design.

## License

MIT — see [LICENSE](LICENSE).

The shipped binary statically links [stable-diffusion.cpp](https://github.com/leejet/stable-diffusion.cpp)
(MIT, © 2023 leejet) and [ggml](https://github.com/ggml-org/ggml) (MIT,
© 2023–2026 The ggml authors). Model weights are not bundled; each model keeps
its own license (surfaced by `models list`).
