# Adding a model to the catalog

The curated catalog lives in [`internal/catalog/catalog.go`](../../internal/catalog/catalog.go)
as the list returned by `Default()`. Each entry lets a user run
`image-forge models pull <name>` and get the checkpoint **plus its per-model
gotchas** (CLIP-skip, dedicated VAE, prompt prefix, …) applied automatically via
the model profile. This guide is the checklist for adding one.

> The point of the catalog is to hide gotchas. If a model needs a non-obvious
> setting to produce good output, encode it in the entry — don't make the user
> discover it.

## 0. Before you start

- Work in the canonical checkout (`util-series/image-forge`), on `main`.
- You'll need the model's real source reference and, for Civitai, a
  `CIVITAI_TOKEN` to download during E2E.

## 1. Identify the source and get the exact reference

`Source` supports Hugging Face, Civitai, a direct URL, or a multi-component set.

### Hugging Face (single file) — preferred when available

Use a **file-qualified** ref: `owner/repo/file.safetensors`.

```sh
# List the repo's root-level .safetensors and check gating:
curl -s "https://huggingface.co/api/models/SG161222/RealVisXL_V5.0" \
  | python3 -c 'import sys,json; d=json.load(sys.stdin); print("gated:",d.get("gated"),"license:",(d.get("cardData") or {}).get("license")); [print(s["rfilename"]) for s in d["siblings"] if s["rfilename"].endswith(".safetensors") and "/" not in s["rfilename"]]'
```

- **Gated repos**: `401` = no/invalid token; `403` = valid token but the license
  hasn't been accepted on the web. For `403`, find an **ungated mirror** (e.g.
  `camenduru/FLUX.1-dev/ae.safetensors`, `adamo1139/…-ungated/…`) rather than
  forcing users to click through a license.
- **Diffusers-format repos are NOT single-file pullable.** If the `.safetensors`
  live only under `unet/`, `text_encoder/`, `vae/` folders (no single root
  checkpoint), you cannot use a single `HF` ref — use a Civitai version id or the
  multi-component path instead. (Many `John6666/*` Civitai mirrors are
  diffusers-only.)
- **HF Xet storage**: some repos serve weights via Xet (the `resolve/main/…` URL
  302-redirects to `*.cdn.hf.co`). A full GET (following redirects) returns the
  real bytes — our downloader handles it. Don't be alarmed that a `Range: 0-0`
  probe returns a small manifest instead of one byte.

### Civitai — use the VERSION id, not the model id

`Source.Civitai` takes a **version id** (the number `models pull` resolves via the
API). The catalog URL usually only has the *model* id, so look up the version:

```sh
# model id 439889 -> latest version id + base model + primary file
curl -s "https://civitai.com/api/v1/models/439889" \
  | python3 -c 'import sys,json; d=json.load(sys.stdin); v=d["modelVersions"][0]; print("version id:",v["id"],"| base:",v["baseModel"]); [print(f["name"],f.get("type")) for f in v["files"] if f.get("primary")]'
```

Or read `?modelVersionId=` from a version-specific URL. Downloads need
`CIVITAI_TOKEN` (env or config). Tokens are redacted from logs — never commit one.

## 2. Choose the profile fields

Start from the architecture defaults and override only the gotchas.

| Field | How to pick it |
| --- | --- |
| `Arch` | `ArchSDXL` / `ArchSD15` / `ArchSD35` / `ArchFlux` / `ArchFlux2` / `ArchZImage` / `ArchAnima` / `ArchQwenImage21`. Pony & Illustrious are `ArchSDXL`; FLUX.2 is not `ArchFlux`. |
| `Prediction` | `PredEps` for almost everything; `PredVPred` for v-prediction models (e.g. NoobAI v-pred). |
| `Rating` | `RatingSafe` / `RatingQuestionable` / `RatingExplicit`. NSFW-capable anime/Pony → `Questionable`; NSFW-leaning → `Explicit`. `Questionable`/`Explicit` require `--allow-nsfw`. The flag is the gate; the rating is your honest signal. Judgment is left to the user. |
| `License` | The upstream license; append `(verify)` / "see Civitai listing" when a community merge's terms are unclear. |
| `Steps` / `CFG` / `Sampler` / `Scheduler` | Only when the model's card recommends other values than the arch defaults (a base model of a distilled family, a card that names DPM++ 2M SDE Karras). Names are sd.cpp's (`engine.Samplers()` / `Schedulers()`); a test rejects any other. |
| `FlashAttn` | Only for a model that renders a blank image without flash attention (Z-Image base on Metal). It forces flash attention on for that model. |
| `Sigmas` | A model that ships its own fixed sigma schedule (Qwen-Image-2.1 Turbo): the values, ending in 0. It sets the step count; `--steps` or `--scheduler` drops it. |
| `MinRAMGB` / `RecRAMGB` | SDXL: `16` / `32`. SD1.5: `8` / `16`. FLUX/SD3.5-large: `16` (Q4) / `32`. |

### Per-model gotchas to encode

- **SDXL dedicated VAE** — always attach the fp16-fix VAE to SDXL entries to avoid
  the fp16 black-image (NaN) failure:
  `VAE: "madebyollin/sdxl-vae-fp16-fix/sdxl.vae.safetensors"`.
- **CLIP-skip** — the SDXL arch default is **2** (anime-leaning). Anime/Pony/
  Illustrious: leave it (or set `ClipSkip: 2` explicitly). **Photorealistic SDXL**
  (RealVisXL, Juggernaut): override to `ClipSkip: 1`.
- **Pony score tags** — Pony-family models need the quality prefix, so hide it:
  `PromptPrefix: "score_9, score_8_up, score_7_up, score_6_up, score_5_up, score_4_up"`.
- **hires.fix** — if the model's upstream notes recommend "always use hires,"
  ship it on: set `HiresEnabled: true` (the profile also honors `HiresScale` /
  `HiresDenoise` / `HiresUpscaler`; leave them 0/"" to use the conservative
  defaults 1.5 / 0.5 / latent). Users still override with `--hires auto|on|off`.
- **Upscaler (ESRGAN) entries** are a different `Kind: "upscaler"` — a single
  `.pth`/`.safetensors` ESRGAN with no VAE/prediction/profile (e.g.
  `realesrgan-x4plus`). They power `image-forge upscale` and hires
  `--hires-upscaler model`. Upscalers are **architecture-agnostic**: leave `Arch`
  unset.
- **LoRA entries** use `Kind: catalog.KindLoRA` and, unlike upscalers, **must set
  `Arch`** — a LoRA only works on the base architecture it was trained against, and
  the registry's `arch` is what lets `models list --json` consumers (and the GUI)
  hide incompatible ones. No VAE, prediction, clip-skip, or hires fields.

  ```go
  {
      Name: "lcm-lora-sdxl", Kind: KindLoRA, Arch: profile.ArchSDXL,
      Rating: profile.RatingSafe, License: "OpenRAIL++",
      MinRAMGB: 16, RecRAMGB: 32,
      Source: Source{HF: "latent-consistency/lcm-lora-sdxl/pytorch_lora_weights.safetensors"},
      Notes:  "Few-step sampling. Use ~4-8 steps, CFG ~1-2, sampler lcm.",
      // TriggerWords: []string{"mythp0rt"},  // if the LoRA needs activation tokens
  }
  ```

  **`TriggerWords`** are the prompt tokens that activate the LoRA (Civitai calls
  them "trained words"). Set them if the upstream page lists any — **a LoRA whose
  trigger is missing loads without error and silently does nothing**, which is a
  miserable thing to debug. They are copied onto the registry entry at install
  time, printed after `pull`, and exposed as `trigger_words` in
  `models list --json`. Leave empty for LoRAs that need none (LCM, sliders).

  **Verify a LoRA's format and effect before adding it.** sd.cpp wants kohya-style
  keys (`lora_unet_*.lora_down.weight` / `.lora_up.weight` / `.alpha`). Read the
  safetensors header — you don't need the whole file:

  ```sh
  python3 -c "
  import struct, json, sys
  with open(sys.argv[1],'rb') as f:
      hdr = json.loads(f.read(struct.unpack('<Q', f.read(8))[0]))
  keys = [k for k in hdr if k != '__metadata__']
  print('kohya:', any(k.startswith('lora_unet') for k in keys), '| tensors:', len(keys))
  print('has text-encoder tensors:', any(k.startswith('lora_te') for k in keys))
  " some-lora.safetensors
  ```

  Then **render once with it** (`gen --lora <name>:1.0`) and compare against the
  same seed without it. A LoRA that loads but does nothing, or one that crashes
  sd.cpp, must not ship in the catalog. (UNet-only LoRAs — no `lora_te*` — used to
  segfault sd.cpp's up-front merge path, so image-forge applies LoRAs at run
  time — `lora_apply_mode = forward` since master-1258. See ADR-0006 and
  ADR-0014.)

- **`LicenseFlags`** record notable usage restrictions as machine-readable
  identifiers (`catalog.LicenseNonCommercial` / `LicenseNoDerivatives` /
  `LicenseAttribution` / `LicenseShareAlike` / `LicenseReview`), so a front-end can
  highlight them — the free-text `License` alone is too varied to parse reliably.
  Apply them to **every kind** (base models included — commercial rights matter
  most there), and derive them from the listing, don't guess. Use `LicenseReview`
  when the terms are unclear or the source declares no license. For a Civitai model the terms are in the API's
  `allowCommercialUse` / `allowDerivatives` / `allowNoCredit`:

  ```sh
  # commercial use of generated images needs "Image" (or "Sell"); rent-only => non-commercial
  curl -s "https://civitai.com/api/v1/models/<id>" | python3 -c "
  import sys,json; m=json.load(sys.stdin)
  acu=str(m.get('allowCommercialUse')); print('non-commercial:', not ('Image' in acu or 'Sell' in acu))
  print('no-derivatives:', m.get('allowDerivatives') is False)
  print('attribution:', m.get('allowNoCredit') is False)"
  ```

  These are informational, not legal advice, and are carried onto the registry
  entry and into `models list --json` as `license_flags`. Leave empty for
  permissive models (OpenRAIL / Apache / commercial-OK Civitai listings).

- **`Attribution`** is the credit text to give when the license requires it — set
  it on **every** entry whose `LicenseFlags` includes `LicenseAttribution`, and
  only those (a test enforces the pairing). Make it a self-contained, shareable
  credit, e.g. `"Illustrious XL by ONOMAAI (Civitai)"` — no filesystem paths. At
  generation time the `Attribution` of every model that shaped the render (base
  model + LoRAs) is de-duplicated, joined, and written to the output PNG's
  `image-forge` metadata under a `credit` field (a record for whoever shares the
  image — nothing is burned into the pixels). It is also surfaced as
  `attribution` in `models list --json` so a front-end can show and copy it.

- **ControlNet entries** use `Kind: catalog.KindControlNet` and likewise **must set
  `Arch`**. `controlnet-canny-sd15` (SD1.5) and `controlnet-canny-sdxl` (SDXL) ship.
  Changing the ControlNet **reloads the base model** (it is part of the engine's
  reload key), unlike LoRAs which apply per render.

  sd.cpp loads **both** the original ControlNet format (`control_model.` /
  `input_blocks.` keys, as in the comfyanonymous SD1.5 repackages) **and
  diffusers-format SDXL ControlNets** (keys under `down_blocks` /
  `controlnet_down_blocks` / `controlnet_cond_embedding`) — it converts the names on
  load and sizes the ControlNet graph for SDXL's deep transformers (upstream #1752,
  in the vendored sd.cpp). So a diffusers SDXL ControlNet (xinsir,
  lllyasviel/sd_control_collection) can be listed with its `HF` source directly, no
  pre-conversion. **Still render it before adding** (`gen --control-net <name>
  --control <img> --canny`) and confirm the output follows the control edges — the
  "don't ship what you haven't rendered" rule stands.
- **Multi-component** (FLUX / SD3.5 / Z-Image / **Anima**) — leave `HF`/`Civitai`
  empty and set `DiffusionModel` + the encoders (`ClipL` / `ClipG` / `T5XXL` / `LLM`) + `VAE`.
  A "checkpoint" on Civitai is often the DiT **only**: inspect the safetensors header
  and check whether it holds anything besides `model.diffusion_model.*`. If not, it
  needs its text encoder and VAE listed separately, or sd.cpp fails with
  `failed to load model`. (Anima: DiT + Qwen3-0.6B + Qwen-Image VAE.)
  **A component can come from Civitai:** any of the component fields (typically
  `DiffusionModel`) accepts a `civitai:<versionId>` ref, resolved via the Civitai API
  at pull time (needs `CIVITAI_TOKEN`) — the rest stay Hugging Face refs. This is how a
  Civitai-hosted DiT is paired with the shared HF-hosted encoders/VAE (e.g. `anima-yume`,
  `nova-anime-am`: a Civitai Anima DiT + `circlestone-labs/Anima` Qwen3-0.6B + Qwen-Image VAE).
  Note Anima's "base" checkpoints are **not** guidance-distilled like `anima-turbo`, so they
  need a `Steps`/`CFG` override (CFG 1 / 10 steps renders washed-out; ~CFG 5 / 24 steps is clean).
  **Use standard fp8 (`t5xxl_fp8_e4m3fn`), bf16, or GGUF encoders only** — ComfyUI's
  `fp8_scaled` / `fp8_mixed` builds are NOT sd.cpp-compatible (they load blank or fail).
- **Beware architecture names that are substrings of each other.** `profile.Detect`
  matches on the model name, and `animagine` (SDXL) contains `anima` (a different
  architecture). Order the matches so the longer name wins, and add a test —
  otherwise a misdetected model silently gets the wrong profile defaults.

## 3. Add the entry

Add to the list in `Default()`, grouped with similar models. Example (Civitai
Pony) — see the real entries around `prefect-pony-xl` / `realvisxl-v5`:

```go
{
    Name: "prefect-pony-xl", Arch: profile.ArchSDXL, Prediction: profile.PredEps,
    Rating: profile.RatingQuestionable, License: "Civitai listing: images non-commercial (rent-only), NO derivatives, credit required",
    LicenseFlags: []string{LicenseNonCommercial, LicenseNoDerivatives, LicenseAttribution},
    Attribution:  "Prefect Pony XL by Goofy_Ai (Civitai)", // required because LicenseAttribution is set
    MinRAMGB:     16, RecRAMGB: 32,
    Source: Source{
        Civitai: "2114187", // https://civitai.com/models/439889 (v6)
        VAE:     "madebyollin/sdxl-vae-fp16-fix/sdxl.vae.safetensors",
    },
    ClipSkip:     2,
    PromptPrefix: "score_9, score_8_up, score_7_up, score_6_up, score_5_up, score_4_up",
    Notes:        "Prefect Pony XL v6 (Civitai): high-quality Pony SDXL. Needs CIVITAI_TOKEN.",
},
```

## 4. Add/update tests

Tests are mandatory. In [`internal/catalog/catalog_test.go`](../../internal/catalog/catalog_test.go):

- Add the name to the relevant existing table test (e.g. Pony score-prefix,
  Civitai version-id, photoreal clip-skip-1).
- The base invariants (non-empty name, unique, license present, prediction
  propagates) already cover every entry — keep them green.

**If the entry carries `LicenseFlags` and/or `Attribution`**, also update the
license tests in
[`internal/cli/licenseflags_test.go`](../../internal/cli/licenseflags_test.go):

- Add the entry's expected flags to the `want` map in **`TestBaseModelLicenseFlags`**
  (a spot-check so a wrong or dropped flag is caught, not just an unknown-identifier
  typo). Permissive models map to `nil`.
- These are automatically enforced and need no per-entry edit, but know they run:
  **`TestAttributionFlagMatchesText`** fails if an `attribution`-flagged entry has
  no `Attribution` text (or vice-versa); **`TestLicenseFlagsAreKnownAndConsistentWithText`**
  fails on an unknown flag or a `non-commercial` flag the `License` prose doesn't
  reflect. A LoRA's `TriggerWords` likewise surface through the view tests.

## 5. Build & check

```sh
make build          # scaffold compiles
make test           # go test (third_party excluded)
make vet
./dist/image-forge models list --catalog --json   # your entry, incl. license_flags / attribution / trigger_words
```

## 6. Verify E2E on the real engine (mandatory before release)

Catalog metadata being right is not enough — pull and render it:

```sh
make build-engine
image-forge models pull <name> [--allow-nsfw]     # downloads (or reuses an existing file)
image-forge gen -m <name> -p "…" -o /tmp/test.png
```

Then **open the PNG** and confirm it's a coherent image, not a black frame (VAE/
NaN) or pure noise (wrong prediction type). `models pull` reuses an already-present
checkpoint/VAE (`haveFile`), so re-verifying is cheap if you already have the file.

## 7. Ship it

- Update `CHANGELOG.md` (a single-model addition is a patch bump).
- READMEs don't enumerate models, so they usually need no change.
- Release per the org checklist: `chore: release vX.Y.Z` → tag → `make package`
  (sign + notarize) → `gh release` + upload zip → bump the umbrella submodule
  pointer → `check-org.sh`.

## Gotchas cheat-sheet

- Civitai `Source` wants the **version id**, not the model id.
- Gated HF: `401` = token; `403` = license-not-accepted → ungated mirror.
- Diffusers-layout HF repos aren't single-file pullable.
- ComfyUI `fp8_scaled` / `fp8_mixed` encoders/checkpoints are sd.cpp-incompatible.
- SDXL arch default CLIP-skip is 2 (anime); photorealistic → override to 1.
- SDXL fp16 needs the fp16-fix VAE (else black images).
- Pony-family needs the `score_*` prompt prefix.
- Black image → VAE/precision; pure noise → wrong `Prediction` (eps vs v).
