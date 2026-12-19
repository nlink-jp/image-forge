# AGENTS.md — image-forge

## What this is

A local diffusion image-generation engine + model-management CLI for macOS
(Apple Silicon). Wraps **stable-diffusion.cpp** (ggml/Metal, statically linked via
CGO) behind a Go single binary. Hides per-model gotchas (CLIP-skip, dedicated VAE,
resolution, sampler, prediction type, quantization) inside **model profiles** so
users never hand-tune them. Series: **util-series**. Local-diffusion counterpart to
`gem-image` (cloud Gemini).

Status: **released** (public, signed + notarized; versions are in CHANGELOG.md). **Phase 1 + Phase 2
complete.** inpaint (`gen --init --mask`) wired + E2E-verified. `gen` txt2img/img2img/inpaint/
LoRA, `models` list/import/pull/open/quantize/relocate/rm/gc, resident `serve`, config.toml — all E2E
on M2 Max (SD1.5 + Animagine XL / SDXL, q8_0, LCM-LoRA, NoobAI v-pred). v-prediction
is wired via the profile (`--prediction eps|v|auto` overrides). Civitai downloads,
**multi-component models** (FLUX / FLUX.2 klein / SD3.5 / Z-Image / **Anima** / Qwen-Image-2.1; resumable/retrying
downloads; a component field may use a `civitai:<versionId>` ref to pair a Civitai-hosted
DiT with shared HF encoders/VAE — e.g. `anima-yume`, `nova-anime-am`; the 40-block
`anima-gem` loads as the same arch because sd.cpp reads Anima's block count from the
weights), and **ControlNet**
(`--control-net`/`--control`/`--canny` via `preprocess_canny`) are all wired and
verified E2E. ControlNet is verified for **SD1.5** (`controlnet-canny-sd15`) **and
SDXL** (`controlnet-canny-sdxl`) — the vendored sd.cpp (upstream #1752) converts
diffusers-format ControlNet names on load and sizes the ControlNet graph for SDXL,
so diffusers SDXL ControlNets load directly (no pre-conversion). `gen`, `serve`,
**and the MCP `generate` tool** all expose LoRA + ControlNet. Phase 1 + Phase 2
features are complete. Full design: `docs/{ja,en}/image-forge-rfp*`.

## Build & test

```sh
make build         # scaffold binary (no engine) → dist/image-forge
make build-engine  # full binary w/ sd.cpp runtime (needs cmake + Metal Toolchain)
make test          # go test ./...
make vet           # go vet ./...
make verify-vendor # vendored tree == pinned upstream + third_party/patches (ADR-0011)
make vuln            # govulncheck over the build; `make package` runs it first and stops on a finding
make verify-release  # gate: .notarized marker + freshness (run before upload)
```

- **Never `go build` directly** — always `make build` (outputs to `dist/`).
- Version is injected via `-ldflags -X main.version=$(git describe ...)`.
- The engine is compiled in only under the `cgo_sdcpp` build tag. Default builds
  use the stub (`internal/engine/engine_stub.go`) that returns `ErrNoRuntime`.

## Structure

```
main.go                     entry; injects version; delegates to internal/cli
internal/cli/               dispatch (cli.go); gen (gen.go); models (models.go); serve (serve.go);
                            upscale (upscale.go); mcp server bootstrap (mcp.go); shared resident
                            engine (render.go); model-resolution + profile/hires merge (resolve.go)
internal/mcp/               `image-forge mcp` MCP stdio server (ADR-0003): tools on nlink-jp/mcptool
                            (ADR-0013) over nlink-jp/mcp (both MCP eras; ADR-0012), toolerr (codes only),
                            workspace (os.Root containment), tools
                            (get_usage/generate/check_job/list_models/upscale)
internal/profile/           model profiles, per-arch defaults, arch Detect (the gotcha-hiding core)
internal/catalog/           curated model catalog (kind, content_rating, license + license_source/license_flags/attribution, trigger_words, RAM tier, source) + Profile()
internal/store/             installed-model registry (JSON) at $IMAGE_FORGE_HOME/registry.json;
                            ModelsDir relocatable via config models_dir / $IMAGE_FORGE_MODELS_DIR
                            (store.SetModelsDir, set from config in cli.Run — store stays config-free).
                            InstalledModel.Files() lists a model's weight files;
                            Registry.ReferencedFiles() is the in-use set for gc/purge
internal/config/            optional config.toml (default_model/output/allow_nsfw/tokens/
                            [performance] flash_attn + vae_tiling; nlink-jp/toml, strict: an unknown key is an error)
internal/download/          HF (hf:owner/repo/file) / URL fetch with progress; token from caller
internal/engine/            Session interface (Open loads once, Render renders many); output.go
                            (pure, tested); pngmeta.go (pure: tEXt/iTXt writer for embedded
                            metadata, ADR-0005); engine_stub.go (no runtime); engine_sdcpp.go (CGO
                            sd.cpp binding: Open/Render/Upscale, under `cgo_sdcpp`)
docs/{ja,en}/               RFP; adding-a-model.md (catalog contributor guide); adr/ decisions
Makefile                    build/build-engine/deps/test/vet/clean/build-all
```

## Gotchas

- **The MCP protocol is nlink-jp/mcp's, the tool conventions nlink-jp/mcptool's**
  (ADR-0012, ADR-0013; organization ADR-030 §6, ADR-031). Nothing outside the
  module handles `initialize` or `server/discover`. Tools register through
  `mcptool.Add` with their argument structs; `internal/cli/mcp.go` serves with
  `serve.Run`, guards stdout with `serve.GuardStdout`, hands the job manager
  (`tools.NewJobs`, mcptool/job, one runner) to it as background work drained
  for `jobDrain`, and frees the engine in `afterDrain` only when the jobs
  stopped in time. Tests drive the server through `tooltest` (the harness in
  `tools_test.go`, `contract_test.go`, `check_job_test.go`; `usage_test.go`
  holds the manual to every code); compare codes whole — `invalid_arguments`
  contains `invalid_argument`. `check_job`'s states are `failed`, not
  `error`, and `cancelled` for a job the server stopped. An unknown tool is
  -32602 and a panic in a call -32603 — the module's rules. SIGINT and
  SIGTERM end `serve.Run` even while it waits for input; it then stops the
  job manager (`Background`) and waits up to `jobDrain` before
  `afterDrain`. The manager is not tied to the signal's ctx: its `Stop`
  is what cancels its jobs. (The old loop looked at its ctx only between lines, so a
  signal while it waited for input was ignored until stdin closed, the
  resident engine with it.)
- **A batch is N files.** The engine writes `engine.OutputPath(name, i, N)`
  for image i with seed + i, and `generate` reads exactly those names —
  never predict them any other way.
- **The engine never writes into the workspace.** It opens its files with
  plain `os.Create`, which follows a link at the name, and the workspace is
  the caller's to write. Each job renders into a private directory of its
  own in the system temporary directory (`renderScratch`: `os.MkdirTemp`,
  0700, removed when the job ends), and the images reach `output/` only
  through the containment root (`WriteFileAtomic`). Do not move the scratch
  back into the workspace: every variant of that (names in `output/`, a
  shared `output/.partial`, a per-job directory under it) was found to
  collide with the caller's files, another server, or a killed one. A batch
  reads every image before placing any; a failed placement removes only the
  finals whose name was not there at all (`Lstat`). `WriteFileAtomic` writes
  through a random temporary name created with `O_EXCL` (never a link, never
  a name the caller could have prepared) and removes only that on failure. `batch` is bounded to 1..8 (`maxBatch`).
- **The path judgement is nlink-jp/pathguard's, not this repository's.**
  mcptool/workdir only takes `_meta` from the call and carries pathguard's
  errors onto `mcptool.Error` (ADR-0010, ADR-0013); `LocalPath` returns
  `(reason, why)`. `generate` and `upscale` read their work directory only
  through `Resolve`: a runtime may name it in `_meta` alone (mcptool v0.1.5). Do not add a location list or a
  name comparison here; a fix to the judgement is a pathguard release and a
  dependency bump. `mcpGuards` in `internal/cli/mcp.go` wires every guard: the
  work-directory resolver (data, models and config directories), the workspace
  manager (`workspace.NewManager(check)` judges `<work_dir>/<workspace_id>`),
  and the read guard for raw model paths (floor + the config files, and the
  config directory only when it is image-forge's own — `configPlaces`).
  Workspace inputs are judged as the file they resolve to (`resolveInput`), before
  `VerifyRegular` asks whether they exist — the other order answered "not in the
  workspace" for a missing `.env` and "refused" for an existing one (ADR-0010,
  amendment v0.29.1). `TestExistenceIsNotRevealed` (internal/mcp/tools) and
  `TestModelPathExistenceIsNotRevealed` / `TestTheRendererAnswersModelPathsAlike`
  (internal/cli) compare the answer for a path with and without its file — the
  last through `residentRenderer.Render`, so resolving a hires model before
  judging it fails; four mutations are caught by assertion. A zero
  `Resolver` or a Manager without a check refuses every call, tests included.
  Raw LoRA / ControlNet / hires paths from MCP are judged by `mcpReadRefused`
  before anything stats them, skipping installed names — any new argument the
  engine reads by path goes through it too.

- **A model's licence comes from the card of the weights, not from the repo the
  bytes come from.** Most entries download from a quantization or mirror repo
  (`second-state/…-GGUF`, `city96/…-gguf`, a re-upload), which can declare a
  different licence or none. `anima-turbo` shipped reporting NVIDIA's Open Model
  License — the terms of the Cosmos *base model* — and therefore told users
  commercial use was fine, while the weights it downloads are CircleStone's
  non-commercial licence. A publisher's family is not uniform either: the same
  Anima repo holds CircleStone weights beside Apache-2.0 Qwen components.
  `Entry.LicenseSource` records which card was read, `licenceSources` in
  `internal/cli/licensesource_test.go` pins it per entry, and the entry count is
  compared so a new model cannot be added without stating its provenance. Note
  also that `installedViews` reports the **catalog's** licence for a cataloged
  model: the registry keeps what was recorded at install time, so a correction
  would otherwise never reach a model someone already pulled.

- **Containment: the workspace base is verified by real path, because the path
  is handed to code outside any root.** `os.Root` contains operations *within*
  the root but resolves the root path itself normally, so `os.OpenRoot` on a
  symlink planted at `<work_dir>/<id>` anchors on the link's target and every
  read and write lands outside `work_dir` while reporting success.
  `workspace.makeBaseDir` therefore creates the directory through an `os.Root`
  on `work_dir` **and** compares `filepath.EvalSymlinks` of the result against
  `<real work_dir>/<id>`; the comparison is the part that must stay, because
  `w.BaseDir` is later passed to `os.OpenRoot` and to the engine. The same rule
  applies one level down: any absolute path handed to the diffusion engine
  (which opens it with plain `os.Create`) must first be unlinked *through* the
  root — `generate`/`upscale` do that for `output/<name>.tmp.png`. Both are
  pinned by `TestEnsureUnderRefusesLinkedWorkspaceDir` and
  `TestGenerate/UpscaleDoesNotWriteThroughPlantedTmpLink`.
- **Toolchain for the engine build**: `cmake` (`brew install cmake`) and the Xcode
  **Metal Toolchain** (`xcodebuild -downloadComponent MetalToolchain`) are required
  for `make deps` / `make build-engine`. Neither is needed for scaffold work.
- **sd.cpp's API is options + DGL since master-1258 (ADR-0014).** Settings are
  named keys on opaque option objects (`sd_opt_set_string(opt, "sample.method",
  …)`); a setter rejects an unknown key or bad value, and `opts` in
  `engine_sdcpp.go` returns that as an error — never ignore one. Results are
  `sd_result_t` with U8 `[C,W,H]` tensors. The keys are in sd.cpp's
  `docs/guides/c_api.md`. Enum helpers are gone: sampler/scheduler/wtype names
  are lists in `names.go` (wtype goes to ggml's spelling, `q4_k` → `q4_K`);
  `TestNamesAcceptedBySdcpp` (engine build) sets each one.
- **Contexts load lazily.** `sd_ctx_create` returns at once; the first render
  loads the weights (stage `loading`), later renders reuse them. `Open` calls
  `sd_ctx_supports_image_generation` (family detection, no weights) so a file
  that is not an image model still fails at `Open`.
- **SLG and canny are DGL programs (ADR-0014).** The C API lost both. SLG
  (`SLGScale > 0`, SD3 only, no img2img/ControlNet/hires) runs a program
  `slgprogram.go` writes in the shape of sd.cpp's `src/api/templates/image.dgl`,
  on `sd_ctx_get_dgl_ctx` (models shared with ordinary renders). Model paths must
  be literals in DGL source (JSON-escaped); prompts go in as input bindings.
  **When the pin moves, run `IMAGE_FORGE_TEST_MODELS_DIR=<models dir> make
  test-engine`**: SLG at scale 0 must give the same bytes as
  `sd_generate_image` and load nothing again (several settings), every name
  in `names.go` must be accepted, and quantizing must work. Canny is
  `image::canny` on a standalone DGL context — the same `sd::preprocess_canny`.
- **Flash attention: set `flash_attn_mode` explicitly.** Left unset, sd.cpp's
  auto turns it on for Metal; image-forge passes `on`/`off` from `FlashAttn`.
- **Render progress comes from the context's progress callback**
  (`sd_ctx_set_progress_callback`, stages `executing`/`loading`/`preparing`/
  `sampling`/`vae_decode`/…). Only `sampling` carries its pass
  (`sd_sampling_progress_t.sample_pass`); `generationProgress` (`progress.go`,
  pure, tested without cgo) remembers the last one for the other stages, maps
  passes to images (N base passes, then N hires passes; `passOffset` for the
  one-run-per-image SLG batch), keeps the fraction rising, and holds it at 0.95
  until the decode after the last pass. The standalone `upscale` reports tiles
  through the upscaler's own callback (`tileProgress`).
- **sd.cpp prints progress to stdout unless a callback is registered
  (critical)**: with none, it shows its built-in console bar on **fd 1**, which
  corrupts the `mcp` JSON-RPC stream. `Open` and `Upscale` register the callback
  right away with `console_progress` off and no sink (`ifg_ctx_progress(ctx,
  nil)`), and a render only swaps the sink. Defense-in-depth: `runMCP` dups the
  real stdout for the transport and repoints fd 1 at stderr (mcptool's
  `serve.GuardStdout`, as `mcpClaim` in `mcp.go`). Verify with a stdio client
  (open→generate→check_job→PNG; the probe clients of nlink-jp/mcp's
  `mcpprobe`); a blank/garbage line on the response stream means something
  reached stdout anyway.
- **sd.cpp drops all logs unless a log callback is registered.** That includes
  ggml's errors (e.g. "kernel not found"), so a backend abort shows only a
  backtrace. `installLog` in `engine_sdcpp.go` registers one at every entry
  point (Open / Upscale / Quantize) and forwards WARN+ERROR to **stderr**;
  `IMAGE_FORGE_SDCPP_LOG=verbose` forwards everything. Start any "it just
  crashes" investigation there.
- **The vendored ggml carries one local patch (ADR-0011, narrowed by
  ADR-0014).** ggml's Metal `supports_op` claimed FP8 matrix products it has no
  kernel for, aborting every FLUX / SD3.5 render. Since master-1258 ggml
  declines `F8_E4M3` itself; `third_party/patches/0001-…` now declines only
  `F8_E5M2` (matrix products and row lookups), and sd.cpp's per-call cast runs.
  Patches live in `third_party/patches/` with a `series` file; `make deps`
  applies them and `make verify-vendor` (run by every `build-engine`) fails
  unless the vendored checkout and every submodule inside it sit on their
  pinned commits (as the index records them — stage a moved pointer), hold no
  untracked file, and differ from those commits only by the patches — never
  edit the vendored tree by hand. **To move the sd.cpp pin:
  `scripts/vendor-patches.sh revert`, move it, `git submodule update --init
  --recursive` inside it, `make deps`**; if the patch no longer applies, check
  whether upstream now declines the type itself (render `flux1-schnell` and
  `sd35-medium`) before deciding. The submodule is `ignore = dirty` in
  `.gitmodules` for this reason.
- **Build sd.cpp with `-DSD_METAL=ON`, not `-DGGML_METAL=ON`.** Only the former
  compiles sd.cpp's own Metal extensions (`src/core/metal`, INT8 kernels). `make deps`
  runs on every engine build: it applies the vendored patches and lets cmake
  decide what is stale, so a moved pin or a changed patch is rebuilt without
  any manual step.
- **`make deps` builds with `SD_JOBS` (default 4) parallel jobs, WebP/WebM
  off.** An unbounded `-j` takes every core for many minutes. The configure
  step runs only when `build/CMakeCache.txt` is missing; after changing a cmake
  option, reconfigure by hand (`cmake -S … -B … -D…`) rather than `--fresh`,
  which rebuilds everything.
- **CGO static link is proven** (ADR-0001): `make build-engine` links sd.cpp + ggml
  + Metal into one 4.7 MB binary (verified on M2 Max, `image-forge version` inits
  Metal). `make deps` builds the sd.cpp static libs; the CGO flags live in
  `internal/engine/engine_sdcpp.go` (paths via `${SRCDIR}`).
- **Metal cold-load ~8.5 s** (one-time) — a reason the resident `serve` mode loads
  the model/device once.
- **`go test ./...` must exclude `third_party/`** — the vendored submodule carries
  stray Go files (libwebp swig). Use `make test` / `make vet` (they filter it out).
- **cgo pointer rule**: any array/struct whose pointer is stored inside a C struct
  passed to C (e.g. `g.loras`, `g.init_image.data`) must be C-allocated
  (`C.malloc`), never a Go slice — else cgo panics with "Go pointer to unpinned Go
  pointer". LoRA validated via LCM-LoRA (coherent 4-step gen only with the LoRA).
- **Adding a catalog model**: follow [`docs/en/adding-a-model.md`](docs/en/adding-a-model.md)
  (JA: [`docs/ja/adding-a-model.ja.md`](docs/ja/adding-a-model.ja.md)) — the source
  lookup, the per-arch/Pony/realistic gotchas, the entry's `Kind` + `LicenseFlags` /
  `Attribution` / `TriggerWords` (each backed by a test to keep it honest), and the
  mandatory pull+render E2E.
- **Non-catalog aux models via `pull`** (ADR-0007): `pull` reads kind/arch/triggers
  from the matched catalog entry; a raw `hf:`/`civitai:`/URL ref has none, so it took
  the base-diffusion default and a LoRA got mis-typed. `pull` now takes `--kind` /
  `--arch` / `--trigger` (like `import`) for that `!known` path; catalog names ignore
  them (with a stderr note). The kind→profile rule is the shared pure `auxProfile`
  (cli/models.go), used by both `pull` and `import` — one home, unit-tested.
- **An arch is a fact or a guess, and only facts refuse** (ADR-0006): every
  registration writes `ArchSource` — `catalog`, `flag` (`--arch`, validated by
  `parseArch`) or `detected` (`profile.Detect`, SDXL when the name matches
  nothing). `trustedArch` is the one reading of it, and `resolveAuxModel`
  compares only trusted arches, so `gen`, `serve` and the MCP worker (via
  `buildRender`) refuse a LoRA / ControlNet for another base before loading.
  A pre-0.28.0 entry has no source and is trusted only as the catalog entry of
  the same name and arch. A new registration path must set `ArchSource`, or
  its models are never checked; `quantize` carries the source's trust over.
  `archcheck_plumbing_test.go` fails if either call site stops passing it.
- **`models_dir` vs the registry** (ADR-0008): config's `models_dir` only redirects
  where *new* pulls are written; the registry records an **absolute path per weight
  file**, so moving models to another disk leaves every entry stale. `models relocate`
  reconciles them — dry-run by default, `--apply` writes, `--to DIR` targets another
  dir (and is the undo). It rebases a path to `<dir>/<basename>` **only** when the
  recorded path is gone AND the candidate exists; a still-resolvable path is never
  touched, an unmatched one is reported. Implicit rebasing at `store.Load()` was
  rejected — it would load a same-named file with no word to the user. The file-field
  walk lives in one place, `InstalledModel.fileRefs()` (get/set + JSON field name);
  `Files()`, `MissingFiles()` and `Registry.Relocate()` are all built on it, so a new
  component field only has to be added there. **Every listing surface stats the files**
  (`installedView.MissingFiles` → `models list`'s `STATUS` column, `--json`, MCP
  `list_models`) and `resolveModel`/`resolveUpscalerModel` reject a model with missing
  weights via `checkInstalledFiles` — before ADR-0008 all of them reported registry
  state as fact and the failure surfaced as an opaque engine error at render time.
  `exists` is injected everywhere so none of this needs a real filesystem in tests.
- **Upscaling & hires.fix** (ADR-0004): sd.cpp does both. Standalone
  `image-forge upscale` uses `new_upscaler_ctx`/`upscale` with an ESRGAN model
  (catalog `Kind: "upscaler"`, e.g. `realesrgan-x4plus`). hires.fix is set in the
  gen params (`g.hires` via `sd_hires_params_init`) and driven by the model
  profile; `gen --hires auto|on|off` (auto follows the profile). The hires
  upscaler resolves CLI → profile → config `[hires] upscaler` → built-in latent;
  `"auto"` picks `[upscaler] default_model`, else the sole installed ESRGAN, else
  latent (`pickUpscalerModel`) — two installed and no default means latent.
  `str_to_sd_hires_upscaler` is case-sensitive on display names — map lowercase
  names to the enum directly (see `hiresUpscalerEnum`).
- **Performance flags are opt-in (`[performance]`).** `flash_attn` (`OpenParams.FlashAttn`,
  set at load) and `vae_tiling` (`Request.VAETiling` → `g.vae_tiling_params.enabled`, set
  per-render) both default OFF because they change same-seed output slightly; each has a
  `gen --flash-attn` / `--vae-tiling` override and is also honored by `serve`/`mcp` via config.
  A profile can **require** flash attention (`Profile.FlashAttn`, from the catalog entry):
  `flashAttnFor` turns it on over the config and over `--flash-attn=false` (warning). Z-Image
  base needs it — its plain attention overflows f16 on Metal and renders white (ADR-0014).
  `vae_tiling` is the escape hatch for high-res VAE-decode OOM on 16 GB (sd.cpp falls back to a
  256px tile when `tile_size`/`rel_size` are 0). sd.cpp also has an `auto_fit` ctx mode that
  auto-tiles on actual OOM, but it bundles discrete-GPU param-offload logic and logs a scary
  "no usable GPU devices" on Metal, so we don't enable it.
  `wtype` (`OpenParams.WType` → `cp.wtype`, reusing the `quantTypes` map) quantizes weights at
  load so a big f16 model fits without a pre-converted GGUF — unlike the other two it IS part of
  `reloadKey` (it changes the loaded weights), and unknown types are rejected by `validateWType`
  (`engine.QuantTypes()`/`ValidWType`, cgo + stub).
- **Disk reclamation (`rm --purge` / `gc`) is share-aware AND HITL-gated.** Files
  can be shared across registry entries (a common VAE, text encoders reused by
  multi-component models), and `import` registers files *in place* (Path can be
  outside ModelsDir). So `--purge` deletes a file only when no *other* installed
  model references it (usedByOthers computed *before* removal, so a declined purge
  is a full no-op) AND it's under ModelsDir; `gc` only touches unreferenced
  top-level files in ModelsDir, never directories, never files elsewhere.
- **Every destructive delete goes through `confirmFunc` (confirm.go).** `gc --force`
  and `rm --purge` list the files + size, then call `confirm(summary)`. Production
  wires `stdinConfirm` → `confirmDestructive`, which requires an interactive TTY
  (`isInteractive`, a dependency-free `ModeCharDevice` check) and an exact `yes`
  (`affirmative`). **A non-TTY (script / pipe / `go test`) can never confirm, so it
  can never delete.** The only escape hatch is `--confirmed-by-frontend`
  (`resolveConfirm`): a trusted front-end (the GUI) passes it *after* its own
  confirmation dialog, so `ServeClient.removeArgs` appends it for `rm --purge`. This exists because a
  `gc --force` run against the wrong ModelsDir once deleted real models. Test the
  delete logic via the `runGc` / `runRm` cores with an injected confirmer on a
  throwaway dir; regression tests (`*_NoTTY_DeletesNothing`) assert the real command
  paths delete nothing without a TTY. Still also pin `store.SetModelsDir(dir)` in
  such tests — `cli.Run()` leaks the real config's models_dir into that global
  (see `gcTestDirs`); the TTY gate is the second line of defense.
- **Models are never bundled/redistributed.** Users download; the catalog only
  points at sources and surfaces license + content rating.
- **NSFW is opt-in.** `questionable`/`explicit` entries need `--allow-nsfw` / config.
- **v-prediction is experimental.** sd.cpp v-pred/ZSNR support is maturing; NoobAI /
  Illustrious v2 are flagged `Experimental` until verified. eps models are reliable.
- **Distilled vs non-distilled Flux.** `flux1-schnell` is guidance-distilled (4 steps,
  CFG 1 — the ArchFlux default). `flux1-dev` is NOT: it needs ~20 steps, so its
  catalog entry sets the per-entry `Steps` override (also `CFG` available). sd.cpp's
  `distilled_guidance` default (3.5) is already the right Flux guidance, so nothing
  else is needed.
- **Qwen-Image-2.1 is `ArchQwenImage21`, text-to-image only.** It shares no
  loadable part with Qwen-Image 1.x: the Anima entries use the 1.x VAE, which
  cannot decode its latents, so never point it at that file. sd.cpp picks the
  model up from the DiT's tensors; the profile only supplies euler / CFG 6 /
  40 steps / 1024. Measured on an M2 Max: 1024x1024 takes ~30 s per step at
  CFG 6 and ~15 s at CFG 1 (the unconditional pass is skipped), flash attention
  saves ~10%; peak memory footprint at 1024x1024 is ~10.5 GB. **Sizes above
  ~1440x1440 render broken**: 1024 (4096 tokens), 1280 (6400) and 1440 (8100) are correct,
  1536 (9216) and 2048 (16384) are blurred, banded and ignore the prompt, at
  any step count and with or without flash attention. The break coincides with
  `max_image_seq_len = 8192` in sd.cpp's scheduler for this model
  (`denoiser.hpp`); the cause was not established. `profile.CheckSize`
  therefore refuses more than 8192 tokens (2,097,152 px) for this arch, base
  size and hires target alike — judged on the size the render really starts
  from (the init / control image's when one is given) and after sd.cpp's
  round-up to a multiple of 32 — at the two places a render is built (`gen` and
  `buildRender`), and only when the arch is a fact (ADR-0006). If a later
  sd.cpp renders larger sizes correctly, re-measure and lift `MaxPixels`. "no vision weights
  detected" on stderr is expected — the text encoder GGUF has no vision tower,
  which only editing needs. Not wired: Turbo (it needs `custom_sigmas`) and
  editing (reference images + `llm_vision_path`). A diffusers-format LoRA with
  no alpha keys (`anime-fusal-qwen-image-2.1`) loads and applies as is.
- **Flow/DiT guidance knobs (`Request.Guidance`/`FlowShift`/`SLGScale`/`ImgCFG`).**
  Map to `sample.guidance.distilled_guidance` / `sample.flow_shift` /
  (SLG: the DGL program above) / `sample.guidance.img_cfg`. Each 0 keeps
  sd.cpp's default; sd.cpp ignores knobs that don't apply to the loaded arch.
  Exposed as `gen --guidance/--flow-shift/--slg-scale/--img-cfg`, serve JSON,
  and MCP.
- **Catalog source ids are provisional** (RFP stage) — verify each HF/Civitai id
  before wiring `pull`.
- **Secrets**: `HF_TOKEN` / `CIVITAI_TOKEN` via env/config only — never commit.
- **Tests are mandatory** for new behaviour; keep the engine layer injectable so
  generation logic is testable without the runtime.
