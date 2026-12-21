// Package catalog is the model catalog: curated, binary-embedded entries plus
// (later) user-extensible ones. Each entry carries the metadata needed to
// surface license and content rating and to build a profile on pull/import.
package catalog

import (
	"strings"

	"github.com/nlink-jp/image-forge/internal/profile"
)

// Source identifies where a model (and its dedicated VAE) is fetched from.
// A single-file model sets HF / Civitai / URL; a multi-component model (FLUX,
// SD3.5, Z-Image) leaves those empty and sets DiffusionModel + the encoders.
type Source struct {
	HF      string // "org/repo" or "org/repo/file.safetensors"
	Civitai string // model or version id
	URL     string // direct URL
	VAE     string // dedicated VAE source (e.g. madebyollin/sdxl-vae-fp16-fix)

	// Multi-component: each is an hf owner/repo/file reference. DiffusionModel also
	// accepts a "civitai:<versionId>" ref (a Civitai-hosted DiT paired with the
	// HF-hosted encoders/VAE below — e.g. an Anima checkpoint from Civitai).
	DiffusionModel string
	ClipL          string
	ClipG          string
	T5XXL          string
	LLM            string // LLM text encoder (e.g. Qwen for Z-Image)
}

// Kind classifies a catalog entry. The empty string means a diffusion model (the
// default); the rest are auxiliary models that are not renderable on their own.
// LoRA / ControlNet entries are bound to a base architecture (see ADR-0006);
// upscalers are architecture-agnostic.
const (
	KindDiffusion  = ""
	KindUpscaler   = "upscaler"
	KindLoRA       = "lora"
	KindControlNet = "controlnet"
)

// License flags surface notable usage restrictions of a model to the user (a
// front-end can highlight them). They are stable identifiers derived from the
// source listing's terms — informational, not legal advice. A model may carry
// several, or none (permissive). The License string still holds the full text.
const (
	LicenseNonCommercial = "non-commercial" // commercial use of outputs not permitted
	LicenseNoDerivatives = "no-derivatives" // derivative works not permitted
	LicenseAttribution   = "attribution"    // credit / attribution required
	LicenseShareAlike    = "share-alike"    // derivatives must keep the same license
	LicenseReview        = "review-license" // terms unclear / model-specific — check before relying on it
)

// Entry is a catalog record.
type Entry struct {
	Name       string
	Kind       string // "" (diffusion, default) | upscaler | lora | controlnet
	Arch       profile.Arch
	Prediction profile.Prediction
	Rating     profile.Rating
	License    string
	// LicenseSource names where License was read from: the listing or model card
	// that states the terms for the **weights this entry downloads**.
	//
	// It is required, and it is usually *not* the repository in Source. Most
	// entries here fetch from a quantization or mirror repo (second-state/…-GGUF,
	// city96/…-gguf, comfyanonymous/…_fp16_safetensors, a re-upload), and such a
	// repo may declare a different licence from the weights' publisher, declare
	// none at all, or — the case that shipped wrong here — the terms may get read
	// from the *base* model instead: anima-turbo claimed NVIDIA's Open Model
	// License, which governs the Cosmos base, while the weights being downloaded
	// are CircleStone's non-commercial licence.
	//
	// A publisher's family is not uniform either: two repos from one owner, and
	// even two files in one repo, can differ (the Anima repo carries CircleStone
	// weights beside Apache-2.0 Qwen components). Read the card for the file, not
	// for the family, and record which card you read.
	LicenseSource string
	LicenseFlags  []string // notable restrictions (non-commercial / no-derivatives / …)
	// Attribution is the credit text to give when a license requires it — written
	// into the output PNG's metadata and shown by a front-end. Set it whenever
	// LicenseFlags includes attribution.
	Attribution  string
	MinRAMGB     int // baseline RAM to run (with the recommended quantization)
	RecRAMGB     int // RAM for a comfortable fp16 / large run
	Source       Source
	ClipSkip     int       // override on top of profile.ArchDefaults(Arch)
	Steps        int       // sampling-steps override (0 = arch default); e.g. non-distilled FLUX.1-dev needs ~20, not schnell's 4
	CFG          float64   // CFG override (0 = arch default)
	Sampler      string    // sampler override ("" = arch default)
	Scheduler    string    // scheduler override ("" = sd.cpp's choice)
	Sigmas       []float64 // the model's own sigma schedule (see profile.Profile.Sigmas)
	FlashAttn    bool      // the model needs flash attention (see profile.Profile.FlashAttn)
	PromptPrefix string    // e.g. Pony-family score tags
	Notes        string
	Experimental bool // e.g. v-pred models pending sd.cpp verification

	// TriggerWords are the activation tokens a LoRA needs in the prompt to take
	// effect (Civitai calls them "trained words"). Without them the LoRA loads but
	// does nothing, so they must survive installation — they are copied onto the
	// registry entry and surfaced by `models list --json`. Empty for LoRAs that
	// need no trigger (LCM, sliders) and for non-LoRA kinds.
	TriggerWords []string

	// hires.fix defaults surfaced through the profile. Set HiresEnabled on a model
	// whose upstream notes recommend "always use hires".
	HiresEnabled  bool
	HiresScale    float64
	HiresDenoise  float64
	HiresUpscaler string
	HiresSteps    int
}

// NeedsOptIn reports whether pulling this entry requires an explicit NSFW opt-in.
func (e Entry) NeedsOptIn() bool {
	return e.Rating == profile.RatingQuestionable || e.Rating == profile.RatingExplicit
}

// IsUpscaler reports whether this entry is a standalone ESRGAN upscaler rather
// than a diffusion model.
func (e Entry) IsUpscaler() bool { return e.Kind == KindUpscaler }

// IsLoRA reports whether this entry is a LoRA adapter applied on top of a base
// diffusion model of the same Arch.
func (e Entry) IsLoRA() bool { return e.Kind == KindLoRA }

// IsControlNet reports whether this entry is a ControlNet model loaded alongside
// a base diffusion model of the same Arch.
func (e Entry) IsControlNet() bool { return e.Kind == KindControlNet }

// IsAuxiliary reports whether this entry is a non-renderable helper model
// (upscaler / LoRA / ControlNet) rather than a base diffusion model.
func (e Entry) IsAuxiliary() bool { return e.Kind != KindDiffusion }

// IsMultiComponent reports whether this model is assembled from separate weight
// files (diffusion model + encoders + VAE) rather than a single checkpoint.
func (e Entry) IsMultiComponent() bool {
	return e.Source.DiffusionModel != ""
}

// CivitaiRef reports whether a component ref is a Civitai reference of the form
// "civitai:<versionId>", returning the version id. The catalog owns this format
// (a Source field convention), and both the download router (internal/cli) and
// PageURL below rely on it.
func CivitaiRef(ref string) (versionID string, ok bool) {
	if id, found := strings.CutPrefix(ref, "civitai:"); found {
		return id, true
	}
	return "", false
}

// PageURL returns the human-facing web page for this model's source — the
// Civitai model page or the Hugging Face repo — derived from Source, plus true.
// A front-end (or `models open`) can send the user straight there instead of
// making them search. Returns ("", false) when no page can be formed (e.g. a
// bare-URL source, or a model with no web home).
//
// Civitai stores only a version id, but https://civitai.com/model-versions/<id>
// 308-redirects to the canonical model page (…/models/<modelId>?modelVersionId=<id>),
// so the version id alone is enough — no model id or API call needed.
func (e Entry) PageURL() (string, bool) {
	s := e.Source
	// A Civitai source wins: either the single-file Civitai id or a civitai: DiT.
	if s.Civitai != "" {
		return civitaiVersionURL(s.Civitai), true
	}
	if vid, ok := CivitaiRef(s.DiffusionModel); ok && vid != "" {
		return civitaiVersionURL(vid), true
	}
	// Hugging Face: the repo page is owner/repo (any file path is dropped).
	if u, ok := hfRepoURL(s.HF); ok {
		return u, true
	}
	if u, ok := hfRepoURL(s.DiffusionModel); ok {
		return u, true
	}
	return "", false
}

func civitaiVersionURL(versionID string) string {
	return "https://civitai.com/model-versions/" + versionID
}

// hfRepoURL turns an "owner/repo[/file...]" ref into the repo's Hugging Face page.
// A "civitai:" ref or a value without at least owner/repo yields no URL.
func hfRepoURL(ref string) (string, bool) {
	if ref == "" {
		return "", false
	}
	if _, isCivitai := CivitaiRef(ref); isCivitai {
		return "", false
	}
	parts := strings.SplitN(ref, "/", 3)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", false
	}
	return "https://huggingface.co/" + parts[0] + "/" + parts[1], true
}

// Profile builds the generation profile for this entry: architecture defaults
// with the entry's overrides layered on top.
func (e Entry) Profile() profile.Profile {
	p := profile.ArchDefaults(e.Arch)
	p.Name = e.Name
	if e.Prediction != "" {
		p.Prediction = e.Prediction
	}
	if e.ClipSkip != 0 {
		p.ClipSkip = e.ClipSkip
	}
	if e.Steps != 0 {
		p.Steps = e.Steps
	}
	if e.CFG != 0 {
		p.CFG = e.CFG
	}
	if e.Sampler != "" {
		p.Sampler = e.Sampler
	}
	if e.Scheduler != "" {
		p.Scheduler = e.Scheduler
	}
	if len(e.Sigmas) > 0 {
		p.Sigmas = e.Sigmas
		p.Steps = len(e.Sigmas) - 1
	}
	if e.FlashAttn {
		p.FlashAttn = true
	}
	if e.PromptPrefix != "" {
		p.PromptPrefix = e.PromptPrefix
	}
	// A negative prompt changes the result only under real CFG: an entry that
	// overrides a distilled arch's CFG 1 (a base model of a turbo family)
	// takes one, and one that sets CFG 1 does not.
	p.NegativeOK = p.CFG != 1
	p.HiresEnabled = e.HiresEnabled
	p.HiresScale = e.HiresScale
	p.HiresDenoise = e.HiresDenoise
	p.HiresUpscaler = e.HiresUpscaler
	p.HiresSteps = e.HiresSteps
	return p
}

// Default returns the curated, binary-embedded catalog.
//
// The Source refs below are live: `models pull` downloads from them. Each
// entry's licence was read from the publisher's own card or listing and that
// origin is recorded in LicenseSource — re-read the card there, not the repo in
// Source, when revisiting terms (the note that used to stand here called these
// ids provisional, which stopped being true when pull shipped).
func Default() []Entry {
	return []Entry{
		{
			Name: "sd15-emaonly", Arch: profile.ArchSD15, Prediction: profile.PredEps,
			Rating: profile.RatingSafe, License: "CreativeML OpenRAIL-M",
			LicenseSource: "stable-diffusion-v1-5/stable-diffusion-v1-5",
			MinRAMGB:      8, RecRAMGB: 16,
			Source: Source{HF: "second-state/stable-diffusion-v1-5-GGUF/stable-diffusion-v1-5-pruned-emaonly-Q8_0.gguf"},
			Notes:  "Classic SD1.5 (GGUF, baked VAE). Small; a good smoke-test model.",
		},
		{
			Name: "animagine-xl-4", Arch: profile.ArchSDXL, Prediction: profile.PredEps,
			Rating: profile.RatingQuestionable, License: "CreativeML OpenRAIL++-M (per the HF model card)",
			LicenseSource: "cagliostrolab/animagine-xl-4.0",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				HF:  "cagliostrolab/animagine-xl-4.0/animagine-xl-4.0.safetensors",
				VAE: "madebyollin/sdxl-vae-fp16-fix/sdxl.vae.safetensors",
			},
			ClipSkip: 2, Notes: "Anime SDXL, retrained from SDXL 1.0.",
		},
		{
			Name: "illustrious-xl-v1", Arch: profile.ArchSDXL, Prediction: profile.PredEps,
			Rating: profile.RatingQuestionable, License: "OnomaAI Illustrious terms (Civitai listing): no derivatives, credit required. The Hugging Face card for these weights instead declares `other` / `sdxl-license`, linking the SDXL 1.0 licence — the stricter of the two is reported here",
			LicenseSource: "civitai:1096723 listing + OnomaAIResearch/Illustrious-XL-v1.0 card",
			LicenseFlags:  []string{LicenseNoDerivatives, LicenseAttribution},
			Attribution:   "Illustrious XL by ONOMAAI (Civitai)",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				HF:  "OnomaAIResearch/Illustrious-XL-v1.0/Illustrious-XL-v1.0.safetensors",
				VAE: "madebyollin/sdxl-vae-fp16-fix/sdxl.vae.safetensors",
			},
			ClipSkip: 2, Notes: "Anime SDXL base with a large LoRA ecosystem.",
		},
		{
			Name: "illustrious-xl-v1.1", Arch: profile.ArchSDXL, Prediction: profile.PredEps,
			Rating: profile.RatingQuestionable, License: "OnomaAI Illustrious terms (Civitai listing): no derivatives, credit required. The Hugging Face card for these weights instead declares `other` / `sdxl-license`, linking the SDXL 1.0 licence — the stricter of the two is reported here",
			LicenseSource: "civitai:1411690 listing",
			LicenseFlags:  []string{LicenseNoDerivatives, LicenseAttribution},
			Attribution:   "Illustrious XL by ONOMAAI (Civitai)",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				Civitai: "1411690", // https://civitai.com/models/1252206 (v1.1)
				VAE:     "madebyollin/sdxl-vae-fp16-fix/sdxl.vae.safetensors",
			},
			ClipSkip: 2, Notes: "Illustrious XL v1.1 (Civitai): refined v1 anime base. Needs CIVITAI_TOKEN.",
		},
		{
			// OnomaAI published v2.0 on Hugging Face only. Its card declares
			// creativeml-openrail-m — unlike v1.x, whose Civitai listing adds
			// no-derivatives and credit-required terms. There is no v2.0 listing
			// on Civitai, so the card is the only statement of terms.
			Name: "illustrious-xl-v2", Arch: profile.ArchSDXL, Prediction: profile.PredEps,
			Rating: profile.RatingQuestionable, License: "CreativeML OpenRAIL-M (per the Hugging Face card; v2.0 has no Civitai listing with the stricter terms of v1.x)",
			LicenseSource: "OnomaAIResearch/Illustrious-XL-v2.0 card",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				HF:  "OnomaAIResearch/Illustrious-XL-v2.0/Illustrious-XL-v2.0.safetensors",
				VAE: "madebyollin/sdxl-vae-fp16-fix/sdxl.vae.safetensors",
			},
			ClipSkip: 2, Notes: "Illustrious XL v2.0-STABLE (OnomaAI, Hugging Face): the anime SDXL base after v1.1. Kept beside v1 / v1.1, which existing LoRAs were trained on.",
		},
		{
			Name: "akium-unmotivated", Arch: profile.ArchSDXL, Prediction: profile.PredEps,
			Rating: profile.RatingQuestionable, License: "Civitai listing: images non-commercial (rent-only), derivatives allowed",
			LicenseSource: "civitai:3046291 listing",
			LicenseFlags:  []string{LicenseNonCommercial},
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				Civitai: "3046291", // https://civitai.com/models/2711644 (v1.0)
				VAE:     "madebyollin/sdxl-vae-fp16-fix/sdxl.vae.safetensors",
			},
			ClipSkip: 2, Notes: "Illustrious-based anime merge (Civitai). Needs CIVITAI_TOKEN.",
		},
		{
			Name: "akium-ijin", Arch: profile.ArchSDXL, Prediction: profile.PredEps,
			Rating: profile.RatingQuestionable, License: "Civitai listing: images non-commercial (rent-only), derivatives allowed, credit required",
			LicenseSource: "civitai:3081528 listing",
			LicenseFlags:  []string{LicenseNonCommercial, LicenseAttribution},
			Attribution:   "Akium (Civitai)",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				Civitai: "3081528", // https://civitai.com/models/2740167 (Akium IJIN v1.0)
				VAE:     "madebyollin/sdxl-vae-fp16-fix/sdxl.vae.safetensors",
			},
			ClipSkip: 2, Notes: "Illustrious-based anime / 2.5D semi-real SDXL (Akium IJIN, Civitai). Needs CIVITAI_TOKEN.",
		},
		{
			Name: "akium-lumen", Arch: profile.ArchSDXL, Prediction: profile.PredEps,
			Rating: profile.RatingExplicit, License: "Civitai listing: images non-commercial (rent-only), derivatives allowed",
			LicenseSource: "civitai:2962026 listing",
			LicenseFlags:  []string{LicenseNonCommercial},
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				Civitai: "2962026", // https://civitai.com/models/2385399 (Akium Lumen ILL - base v4.0)
				VAE:     "madebyollin/sdxl-vae-fp16-fix/sdxl.vae.safetensors",
			},
			ClipSkip: 2, Notes: "Illustrious-based anime SDXL base (Akium Lumen ILL, Civitai). Needs CIVITAI_TOKEN.",
		},
		{
			// The Anima release of Akium Lumen: another architecture than the
			// Illustrious akium-lumen above, and like every Civitai Anima DiT it
			// pairs with the shared Qwen3 encoder and Qwen-Image VAE. A
			// derivative of CircleStone's Anima, so CircleStone's non-commercial
			// licence governs the weights whatever the listing allows.
			Name: "akium-lumen-anima", Arch: profile.ArchAnima, Prediction: profile.PredEps,
			Rating: profile.RatingExplicit, License: "Civitai listing: images non-commercial (rent-only), derivatives allowed; the description adds: do not resell the model or sell direct merges of it. As a derivative of CircleStone's Anima, the weights stay under the CircleStone Labs Non-Commercial License, whose attribution notice must travel with any copy or derivative",
			LicenseSource: "civitai:3477318 listing; the shared encoder/VAE are Apache-2.0 (Qwen/Qwen3-0.6B-Base, Qwen/Qwen-Image), re-hosted in circlestone-labs/Anima",
			LicenseFlags:  []string{LicenseNonCommercial, LicenseAttribution},
			Attribution:   "The CircleStone Model is licensed by CircleStone Labs LLC under the CircleStone Non-Commercial License. Copyright CircleStone Labs LLC. Modified as Akium Lumen (Akium, Civitai).",
			MinRAMGB:      8, RecRAMGB: 16,
			// The listing's settings for the Anima version: ER-SDE, Beta, 33
			// steps, CFG 4.5.
			Steps: 33, CFG: 4.5, Sampler: "er_sde", Scheduler: "beta",
			Source: Source{
				DiffusionModel: "civitai:3477318", // https://civitai.com/models/2385399 (Akium Lumen v1 Anima)
				LLM:            "circlestone-labs/Anima/split_files/text_encoders/qwen_3_06b_base.safetensors",
				VAE:            "circlestone-labs/Anima/split_files/vae/qwen_image_vae.safetensors",
			},
			Notes: "Akium Lumen for Anima (Civitai): the Anima release of akium-lumen. Multi-component: Civitai DiT + the shared Qwen3-0.6B encoder + Qwen-Image VAE. NOT distilled — the profile sets ER-SDE / Beta / 33 steps / CFG 4.5. Needs CIVITAI_TOKEN.",
		},
		{
			Name: "t-ponynai3-v7", Arch: profile.ArchSDXL, Prediction: profile.PredEps,
			Rating: profile.RatingQuestionable, License: "Civitai listing: NO derivatives; images may be used commercially",
			LicenseSource: "civitai:1392706 listing",
			LicenseFlags:  []string{LicenseNoDerivatives},
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				Civitai: "1392706", // https://civitai.com/models/317902 (v7)
				VAE:     "madebyollin/sdxl-vae-fp16-fix/sdxl.vae.safetensors",
			},
			ClipSkip:     2,
			PromptPrefix: "score_9, score_8_up, score_7_up, score_6_up, score_5_up, score_4_up",
			Notes:        "Pony-based anime merge (Civitai), latest tPonynai3. Score tags auto-prefixed. Needs CIVITAI_TOKEN.",
		},
		{
			Name: "t-ponynai3-v5.5", Arch: profile.ArchSDXL, Prediction: profile.PredEps,
			Rating: profile.RatingQuestionable, License: "Civitai listing: NO derivatives; images may be used commercially",
			LicenseSource: "civitai:593760 listing",
			LicenseFlags:  []string{LicenseNoDerivatives},
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				Civitai: "593760", // https://civitai.com/models/317902 (v5.5)
				VAE:     "madebyollin/sdxl-vae-fp16-fix/sdxl.vae.safetensors",
			},
			ClipSkip:     2,
			PromptPrefix: "score_9, score_8_up, score_7_up, score_6_up, score_5_up, score_4_up",
			Notes:        "Pony-based anime merge (Civitai), earlier tPonynai3 revision. Score tags auto-prefixed. Needs CIVITAI_TOKEN.",
		},
		{
			Name: "momoiro-pony", Arch: profile.ArchSDXL, Prediction: profile.PredEps,
			Rating: profile.RatingExplicit, License: "Civitai listing: NO commercial use, credit required, derivatives allowed",
			LicenseSource: "civitai:425904 listing",
			LicenseFlags:  []string{LicenseNonCommercial, LicenseAttribution},
			Attribution:   "T-ponynai MomoiroPony by superiorenby (Civitai)",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				Civitai: "425904", // https://civitai.com/models/381535 (v1.0)
				VAE:     "madebyollin/sdxl-vae-fp16-fix/sdxl.vae.safetensors",
			},
			ClipSkip:     2,
			PromptPrefix: "score_9, score_8_up, score_7_up, score_6_up, score_5_up, score_4_up",
			Notes:        "T-ponynai MomoiroPony (Civitai): Pony-based anime merge, NSFW-leaning. Score tags auto-prefixed. Needs CIVITAI_TOKEN.",
		},
		{
			Name: "prefect-pony-xl", Arch: profile.ArchSDXL, Prediction: profile.PredEps,
			Rating: profile.RatingQuestionable, License: "Civitai listing: images non-commercial (rent-only), NO derivatives, credit required",
			LicenseSource: "civitai:2114187 listing",
			LicenseFlags:  []string{LicenseNonCommercial, LicenseNoDerivatives, LicenseAttribution},
			Attribution:   "Prefect Pony XL by Goofy_Ai (Civitai)",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				Civitai: "2114187", // https://civitai.com/models/439889 (v6)
				VAE:     "madebyollin/sdxl-vae-fp16-fix/sdxl.vae.safetensors",
			},
			ClipSkip:     2,
			PromptPrefix: "score_9, score_8_up, score_7_up, score_6_up, score_5_up, score_4_up",
			// Its Civitai page recommends hires.fix; ship it on by default so
			// `gen -m prefect-pony-xl` is hires-quality with no extra flags. Users
			// override with --hires off.
			HiresEnabled: true, HiresScale: 1.5, HiresDenoise: 0.5, HiresUpscaler: "latent",
			Notes: "Prefect Pony XL v6 (Civitai): high-quality Pony-based anime/general SDXL. Score tags auto-prefixed. hires.fix on by default. Needs CIVITAI_TOKEN.",
		},
		{
			Name: "realvisxl-v5", Arch: profile.ArchSDXL, Prediction: profile.PredEps,
			Rating: profile.RatingQuestionable, License: "OpenRAIL++-M",
			LicenseSource: "SG161222/RealVisXL_V5.0",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				HF:  "SG161222/RealVisXL_V5.0/RealVisXL_V5.0_fp16.safetensors",
				VAE: "madebyollin/sdxl-vae-fp16-fix/sdxl.vae.safetensors",
			},
			ClipSkip: 1, // photorealistic SDXL: clip-skip 1 (not the anime default of 2)
			Notes:    "Photorealistic SDXL (RealVis V5.0), the realism go-to. NSFW-capable.",
		},
		{
			Name: "juggernaut-xl-v9", Arch: profile.ArchSDXL, Prediction: profile.PredEps,
			Rating: profile.RatingQuestionable, License: "CreativeML OpenRAIL-M",
			LicenseSource: "RunDiffusion/Juggernaut-XL-v9",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				HF:  "RunDiffusion/Juggernaut-XL-v9/Juggernaut-XL_v9_RunDiffusionPhoto_v2.safetensors",
				VAE: "madebyollin/sdxl-vae-fp16-fix/sdxl.vae.safetensors",
			},
			ClipSkip: 1, // photorealistic SDXL: clip-skip 1 (not the anime default of 2)
			Notes:    "Photorealistic SDXL (Juggernaut XL v9), versatile realism. NSFW-capable.",
		},
		{
			// The last SDXL Juggernaut, by its creator KandooAI. The Hugging Face
			// upload is byte-identical to the Civitai release (both SHA-256
			// dd08fa32…5eb66a). The card states CreativeML OpenRAIL-M; the Civitai
			// listing of the same file also asks for credit and allows selling
			// images but not the model — the stricter reading is reported.
			Name: "juggernaut-xl-ragnarok", Arch: profile.ArchSDXL, Prediction: profile.PredEps,
			Rating: profile.RatingExplicit, License: "CreativeML OpenRAIL-M (per the Hugging Face card: commercial use of the model and outputs allowed, use restrictions must be passed on). The Civitai listing of the same file adds that credit is required",
			LicenseSource: "Kandoo/Juggernaut-XL-Ragnarok card + civitai:1759168 listing",
			LicenseFlags:  []string{LicenseAttribution},
			Attribution:   "Juggernaut XL Ragnarok by KandooAI (with RunDiffusion)",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				HF:  "Kandoo/Juggernaut-XL-Ragnarok/juggernautXL_ragnarok.safetensors",
				VAE: "madebyollin/sdxl-vae-fp16-fix/sdxl.vae.safetensors",
			},
			// The card: DPM++ 2M SDE Karras, 30 steps, CFG 5 (portraits) to 6.
			ClipSkip: 1, Steps: 30, CFG: 6, Sampler: "dpm++2m_sde", Scheduler: "karras",
			Notes: "Juggernaut XL Ragnarok (KandooAI): photoreal people, portraits and cinematic scenes, the successor of juggernaut-xl-v9. The profile follows the card: DPM++ 2M SDE / Karras / 30 steps / CFG 6 (5 for portraits). Creates nudity — explicit.",
		},
		{
			Name: "flux1-schnell", Arch: profile.ArchFlux, Prediction: profile.PredEps,
			Rating: profile.RatingSafe, License: "Apache-2.0",
			LicenseSource: "black-forest-labs/FLUX.1-schnell",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				DiffusionModel: "leejet/FLUX.1-schnell-gguf/flux1-schnell-q4_k.gguf",
				ClipL:          "comfyanonymous/flux_text_encoders/clip_l.safetensors",
				T5XXL:          "comfyanonymous/flux_text_encoders/t5xxl_fp8_e4m3fn.safetensors",
				VAE:            "camenduru/FLUX.1-dev/ae.safetensors", // ungated mirror (bfl repo is gated)
			},
			Notes: "Apache-2.0, fast. Multi-component (GGUF diffusion + CLIP-L + T5 + VAE), ~12 GB.",
		},
		{
			Name: "flux1-dev", Arch: profile.ArchFlux, Prediction: profile.PredEps,
			Rating: profile.RatingSafe, License: "FLUX.1 [dev] Non-Commercial License: the model weights are for non-commercial use; generated outputs may be used commercially",
			LicenseSource: "black-forest-labs/FLUX.1-dev",
			LicenseFlags:  []string{LicenseNonCommercial},
			// Not distilled like schnell: needs ~20 steps (sd.cpp's distilled_guidance
			// default of 3.5 is already the standard FLUX.1-dev guidance; CFG stays 1).
			Steps:    20,
			MinRAMGB: 16, RecRAMGB: 32,
			Source: Source{
				DiffusionModel: "city96/FLUX.1-dev-gguf/flux1-dev-Q4_K_S.gguf",
				ClipL:          "comfyanonymous/flux_text_encoders/clip_l.safetensors",
				T5XXL:          "comfyanonymous/flux_text_encoders/t5xxl_fp8_e4m3fn.safetensors",
				VAE:            "camenduru/FLUX.1-dev/ae.safetensors", // ungated mirror (bfl repo is gated)
			},
			Notes: "FLUX.1 [dev] — higher-quality Flux than schnell (needs guidance, more steps, slower). Multi-component (GGUF diffusion + CLIP-L + T5 + VAE), ~12 GB; encoders shared with flux1-schnell. Non-commercial weights.",
		},
		{
			// FLUX.2 [klein] 4B: Apache-2.0, unlike the 9B klein models (FLUX
			// Non-Commercial). The GGUF is a conversion by sd.cpp's author; the
			// text encoder (Qwen3-4B, the same file as z-image's) and the FLUX.2
			// VAE are Comfy-Org's repackages from BFL's klein repo, whose own
			// copies are diffusers folders sd.cpp does not load. The VAE is not
			// FLUX.1's: the two do not decode each other's latents.
			Name: "flux2-klein-4b", Arch: profile.ArchFlux2, Prediction: profile.PredEps,
			Rating: profile.RatingSafe, License: "Apache-2.0",
			LicenseSource: "black-forest-labs/FLUX.2-klein-4B",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				DiffusionModel: "leejet/FLUX.2-klein-4B-GGUF/flux-2-klein-4b-Q8_0.gguf",
				LLM:            "Comfy-Org/Flux-2-Klein-4B/split_files/text_encoders/qwen_3_4b.safetensors",
				VAE:            "Comfy-Org/Flux-2-Klein-4B/split_files/vae/flux2-vae.safetensors",
			},
			Notes: "FLUX.2 [klein] 4B (Black Forest Labs): fast, step-distilled text-to-image — CFG 1, 4 steps, no negative prompt. Multi-component (Q8_0 GGUF DiT + Qwen3-4B LLM + FLUX.2 VAE), ~13 GB. FLUX.1 LoRAs do not apply.",
		},
		{
			// The undistilled klein base: same encoder and VAE, real CFG.
			Name: "flux2-klein-base-4b", Arch: profile.ArchFlux2, Prediction: profile.PredEps,
			Rating: profile.RatingSafe, License: "Apache-2.0",
			LicenseSource: "black-forest-labs/FLUX.2-klein-base-4B",
			MinRAMGB:      16, RecRAMGB: 32,
			// The card's example runs CFG 4 / 50 steps; 28 keeps it practical.
			Steps: 28, CFG: 4,
			Source: Source{
				DiffusionModel: "leejet/FLUX.2-klein-base-4B-GGUF/flux-2-klein-base-4b-Q8_0.gguf",
				LLM:            "Comfy-Org/Flux-2-Klein-4B/split_files/text_encoders/qwen_3_4b.safetensors",
				VAE:            "Comfy-Org/Flux-2-Klein-4B/split_files/vae/flux2-vae.safetensors",
			},
			Notes: "FLUX.2 [klein] base 4B (Black Forest Labs): the undistilled klein, for quality and fine-tuning — CFG 4 / 28 steps, negative prompts work. Shares the encoder and VAE with flux2-klein-4b.",
		},
		{
			Name: "sd35-medium", Arch: profile.ArchSD35, Prediction: profile.PredEps,
			Rating: profile.RatingSafe, License: "Stability Community License: free incl. commercial under $1M annual revenue; attribution required; enterprise license above that",
			LicenseSource: "stabilityai/stable-diffusion-3.5-medium",
			LicenseFlags:  []string{LicenseAttribution},
			Attribution:   "Powered by Stability AI",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				DiffusionModel: "city96/stable-diffusion-3.5-medium-gguf/sd3.5_medium-Q4_K_M.gguf",
				ClipL:          "Comfy-Org/stable-diffusion-3.5/text_encoders/clip_l.safetensors",
				ClipG:          "Comfy-Org/stable-diffusion-3.5/text_encoders/clip_g.safetensors",
				T5XXL:          "Comfy-Org/stable-diffusion-3.5/text_encoders/t5xxl_fp8_e4m3fn.safetensors",
				VAE:            "adamo1139/stable-diffusion-3.5-large-turbo-ungated/vae/diffusion_pytorch_model.safetensors",
			},
			Notes: "SD3.5 Medium (GGUF diffusion + CLIP-L/G + T5 + VAE), multi-component. ~2 GB new download (encoders shared with FLUX).",
		},
		{
			Name: "sd35-large", Arch: profile.ArchSD35, Prediction: profile.PredEps,
			Rating: profile.RatingSafe, License: "Stability Community License: free incl. commercial under $1M annual revenue; attribution required; enterprise license above that",
			LicenseSource: "stabilityai/stable-diffusion-3.5-large",
			LicenseFlags:  []string{LicenseAttribution},
			Attribution:   "Powered by Stability AI",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				DiffusionModel: "city96/stable-diffusion-3.5-large-gguf/sd3.5_large-Q4_0.gguf",
				ClipL:          "Comfy-Org/stable-diffusion-3.5/text_encoders/clip_l.safetensors",
				ClipG:          "Comfy-Org/stable-diffusion-3.5/text_encoders/clip_g.safetensors",
				T5XXL:          "Comfy-Org/stable-diffusion-3.5/text_encoders/t5xxl_fp8_e4m3fn.safetensors",
				VAE:            "adamo1139/stable-diffusion-3.5-large-turbo-ungated/vae/diffusion_pytorch_model.safetensors",
			},
			Notes: "SD3.5 Large — higher quality than Medium (larger diffusion, more compute). Multi-component (GGUF + CLIP-L/G + T5 + VAE); encoders/VAE shared with sd35-medium.",
		},
		{
			Name: "z-image-turbo", Arch: profile.ArchZImage, Prediction: profile.PredEps,
			Rating: profile.RatingSafe, License: "Apache-2.0 (Tongyi-MAI/Z-Image)",
			LicenseSource: "Tongyi-MAI/Z-Image",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				DiffusionModel: "Comfy-Org/Z-Image-Turbo/split_files/diffusion_models/z_image_turbo_bf16.safetensors",
				LLM:            "Comfy-Org/Z-Image-Turbo/split_files/text_encoders/qwen_3_4b.safetensors",
				VAE:            "Comfy-Org/Z-Image-Turbo/split_files/vae/ae.safetensors",
			},
			Notes: "Efficient turbo model. Multi-component (DiT + Qwen-3-4B LLM + VAE), ~20 GB.",
		},
		{
			// The undistilled Z-Image: the same text encoder and VAE as the
			// Turbo, real CFG. The DiT is Comfy-Org's int8 convrot repackage
			// (6.2 GB); Tongyi's own weights are a diffusers folder.
			//
			// It needs flash attention. With sd.cpp's plain attention on Metal
			// its activations overflow half precision and the image comes out
			// white (upstream leejet/stable-diffusion.cpp#1488, the same on
			// CUDA); flash attention renders it, with no scaling needed.
			// leejet/Z-Image-GGUF's Q8_0 stays white even with flash attention,
			// so it is not used.
			Name: "z-image", Arch: profile.ArchZImage, Prediction: profile.PredEps,
			Rating: profile.RatingSafe, License: "Apache-2.0 (Tongyi-MAI/Z-Image)",
			LicenseSource: "Tongyi-MAI/Z-Image",
			MinRAMGB:      16, RecRAMGB: 32,
			// The card: guidance 3-5, 28-50 steps.
			Steps: 28, CFG: 4, FlashAttn: true,
			Source: Source{
				DiffusionModel: "Comfy-Org/Z-Image/split_files/diffusion_models/z_image_int8_convrot.safetensors",
				LLM:            "Comfy-Org/Z-Image-Turbo/split_files/text_encoders/qwen_3_4b.safetensors",
				VAE:            "Comfy-Org/Z-Image-Turbo/split_files/vae/ae.safetensors",
			},
			Notes: "Z-Image (Tongyi-MAI), the undistilled base of z-image-turbo: more diverse, follows negative prompts — CFG 4 / 28 steps. Multi-component (int8 convrot DiT 6.2 GB + Qwen3-4B LLM + VAE, both shared with z-image-turbo). Always runs with flash attention, which it needs.",
		},
		{
			// Three files from three repos, under two licences. The DiT (a GGUF
			// conversion by sd.cpp's author) and the VAE (Comfy-Org's repackage) are
			// Qwen-Image-2.1 weights: the Qwen Research License of Qwen/Qwen-Image-2.1
			// governs both — neither conversion repo states terms of its own that
			// could replace it (leejet's declares none; Comfy-Org's points back at
			// the same LICENSE). The text encoder is Qwen's own GGUF of Qwen3-VL-8B,
			// which is Apache-2.0.
			//
			// The VAE is this model's own: the Qwen-Image 1.x VAE that the Anima
			// entries share will not decode its latents.
			Name: "qwen-image-2.1", Arch: profile.ArchQwenImage21, Prediction: profile.PredEps,
			Rating: profile.RatingSafe, License: "Qwen Research License Agreement: use, copies, modifications and derivative works are for non-commercial purposes only, which the licence defines as research or evaluation (commercial use needs a separate licence from Tongyi Lab); the licence does not carve out generated outputs; the attribution notice and a copy of the licence must travel with any redistributed copy or derivative",
			LicenseSource: "Qwen/Qwen-Image-2.1 LICENSE; the text encoder is Apache-2.0 (Qwen/Qwen3-VL-8B-Instruct)",
			LicenseFlags:  []string{LicenseNonCommercial, LicenseAttribution},
			Attribution:   "Qwen is licensed under the Qwen RESEARCH LICENSE AGREEMENT, Copyright (c) 2026 Hangzhou Tongyi Laboratory Technology Co., Ltd. All Rights Reserved.",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				DiffusionModel: "leejet/Qwen-Image-2.1-GGUF/qwen_image_2.1-Q4_K.gguf",
				LLM:            "Qwen/Qwen3-VL-8B-Instruct-GGUF/Qwen3VL-8B-Instruct-Q4_K_M.gguf",
				VAE:            "Comfy-Org/Qwen-Image-2.1/vae/qwen_image_2.1_vae_bf16.safetensors",
			},
			Notes: "Qwen-Image-2.1 (7B DiT), text-to-image. Multi-component (GGUF Q4_K DiT + Qwen3-VL-8B Q4_K_M LLM + its own VAE), ~10 GB. Not distilled: CFG 6 / 40 steps / euler, negative prompts work. Sizes are rounded up to a multiple of 32; at most 2,097,152 pixels (1440x1440) — larger sizes render broken and are refused. About 20 minutes per image on an M2 Max at the defaults. Research-only weights. Image editing with reference images is not wired yet.",
		},
		{
			// The accelerated Qwen-Image-2.1, released by Qwen beside the base.
			// Qwen's own weights are a diffusers folder; this is Comfy-Org's
			// int8 convrot single file of them, which sd.cpp loads natively.
			// It needs its fixed 8-step sigma schedule (sd.cpp's
			// `--sigmas qwen-image-2.1-turbo`, the card's sample_sigmas plus the
			// final 0): other schedules have not been evaluated by Qwen.
			Name: "qwen-image-2.1-turbo", Arch: profile.ArchQwenImage21, Prediction: profile.PredEps,
			Rating: profile.RatingSafe, License: "Qwen Research License Agreement: use, copies, modifications and derivative works are for non-commercial purposes only, which the licence defines as research or evaluation (commercial use needs a separate licence from Tongyi Lab); the licence does not carve out generated outputs; the attribution notice and a copy of the licence must travel with any redistributed copy or derivative",
			LicenseSource: "Qwen/Qwen-Image-2.1-Turbo LICENSE; the text encoder is Apache-2.0 (Qwen/Qwen3-VL-8B-Instruct)",
			LicenseFlags:  []string{LicenseNonCommercial, LicenseAttribution},
			Attribution:   "Qwen is licensed under the Qwen RESEARCH LICENSE AGREEMENT, Copyright (c) 2026 Hangzhou Tongyi Laboratory Technology Co., Ltd. All Rights Reserved.",
			MinRAMGB:      16, RecRAMGB: 32,
			CFG:    1,
			Sigmas: []float64{1.0, 0.978453, 0.95418, 0.926626, 0.89508, 0.845148, 0.704534, 0.414568, 0.0},
			Source: Source{
				DiffusionModel: "Comfy-Org/Qwen-Image-2.1/diffusion_models/qwen_image_2.1_turbo_int8_convrot.safetensors",
				LLM:            "Qwen/Qwen3-VL-8B-Instruct-GGUF/Qwen3VL-8B-Instruct-Q4_K_M.gguf",
				VAE:            "Comfy-Org/Qwen-Image-2.1/vae/qwen_image_2.1_vae_bf16.safetensors",
			},
			Notes: "Qwen-Image-2.1 Turbo (Qwen): 8 steps on its own fixed sigma schedule, CFG 1, euler — about a fifth of qwen-image-2.1's time. Multi-component (int8 convrot DiT 7.3 GB + the Qwen3-VL-8B LLM and VAE shared with qwen-image-2.1). --steps or --scheduler replaces the schedule, which Qwen has not evaluated. Same 1440x1440 limit as qwen-image-2.1. Research-only weights.",
		},
		{
			Name: "noobai-xl-vpred", Arch: profile.ArchSDXL, Prediction: profile.PredVPred,
			Rating: profile.RatingExplicit, License: "Fair AI Public License 1.0-SD (copyleft: model derivatives must keep the same license)",
			LicenseSource: "Laxhar/noobai-XL-Vpred-1.0",
			LicenseFlags:  []string{LicenseShareAlike},
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{
				HF:  "Laxhar/noobai-XL-Vpred-1.0/NoobAI-XL-Vpred-v1.0.safetensors",
				VAE: "madebyollin/sdxl-vae-fp16-fix/sdxl.vae.safetensors",
			},
			ClipSkip: 2,
			Notes:    "v-prediction SDXL (verified; the profile sets prediction=v). NSFW-capable.",
		},
		{
			// Anima is its own architecture (sd.cpp VERSION_ANIMA), not an SDXL
			// derivative — see profile.ArchAnima. Like Z-Image it is multi-component:
			// the DiT checkpoint carries only `model.diffusion_model.*`, and sd.cpp's
			// AnimaConditioner wants a Qwen3 LLM under `text_encoders.llm` plus the
			// Qwen-Image VAE. The single-file Civitai download will NOT load.
			Name: "anima-turbo", Arch: profile.ArchAnima, Prediction: profile.PredEps,
			Rating: profile.RatingSafe, License: "CircleStone Labs Non-Commercial License v1.2: the weights are for non-commercial, non-production use (revenue-generating use needs a licence from CircleStone); generated outputs may be used commercially (§2.e); the attribution notice must travel with any copy or derivative",
			LicenseSource: "circlestone-labs/Anima LICENSE.md",
			LicenseFlags:  []string{LicenseNonCommercial, LicenseAttribution},
			Attribution:   "The CircleStone Model is licensed by CircleStone Labs LLC under the CircleStone Non-Commercial License. Copyright CircleStone Labs LLC.",
			MinRAMGB:      8, RecRAMGB: 16,
			Source: Source{
				DiffusionModel: "circlestone-labs/Anima/split_files/diffusion_models/anima-turbo-v1.0.safetensors",
				LLM:            "circlestone-labs/Anima/split_files/text_encoders/qwen_3_06b_base.safetensors",
				VAE:            "circlestone-labs/Anima/split_files/vae/qwen_image_vae.safetensors",
			},
			Notes: "Anima turbo (CircleStone Labs x Comfy Org, 2B): anime / illustration focused, explicitly not for realism. Distilled — CFG 1 and 8-12 steps (the profile sets 10, sampler euler, no negative prompt). Multi-component: DiT by CircleStone (non-commercial) + Qwen3-0.6B text encoder and Qwen-Image VAE, which are Apache-2.0 files by Qwen re-hosted in the same repo. Base for Anima LoRAs — a LoRA trained on it is a Derivative under CircleStone's licence, which carries the same restriction.",
		},
		{
			Name: "anima-yume", Arch: profile.ArchAnima, Prediction: profile.PredEps,
			Rating: profile.RatingQuestionable, License: "Civitai listing: images non-commercial (rent-only), derivatives allowed. As a derivative of CircleStone's Anima, the weights stay under the CircleStone Labs Non-Commercial License, whose attribution notice must travel with any copy or derivative",
			LicenseSource: "civitai:3065644 listing; the shared encoder/VAE are Apache-2.0 (Qwen/Qwen3-0.6B-Base, Qwen/Qwen-Image), re-hosted in circlestone-labs/Anima",
			LicenseFlags:  []string{LicenseNonCommercial, LicenseAttribution},
			Attribution:   "The CircleStone Model is licensed by CircleStone Labs LLC under the CircleStone Non-Commercial License. Copyright CircleStone Labs LLC. Modified as AnimaYume (duongve13112002, Civitai).",
			MinRAMGB:      8, RecRAMGB: 16,
			// Unlike anima-turbo, the AnimaYume "base final" checkpoint is NOT
			// guidance-distilled: at the arch default (CFG 1, 10 steps) it renders
			// washed-out and incoherent. It needs real CFG and step counts, so
			// override the anima arch defaults here (verified E2E: CFG 5 / 24 steps
			// produces clean output, CFG 1 / 10 does not).
			Steps: 24, CFG: 5,
			Source: Source{
				DiffusionModel: "civitai:3065644", // https://civitai.com/models/2385278 (AnimaYume v1.0 base final)
				LLM:            "circlestone-labs/Anima/split_files/text_encoders/qwen_3_06b_base.safetensors",
				VAE:            "circlestone-labs/Anima/split_files/vae/qwen_image_vae.safetensors",
			},
			Notes: "Anima-based anime model (AnimaYume, Civitai). Multi-component: Civitai DiT + the shared Qwen3-0.6B encoder + Qwen-Image VAE. NOT distilled — the profile sets CFG 5 / 24 steps (overriding the anima arch turbo defaults). Needs CIVITAI_TOKEN.",
		},
		{
			Name: "nova-anime-am", Arch: profile.ArchAnima, Prediction: profile.PredEps,
			Rating: profile.RatingExplicit, License: "Civitai listing: commercial image use and derivatives allowed, credit optional — but the description's rules forbid commercial use of generated images that are not edited (or only turned black and white); the stricter reading is reported. As a derivative of CircleStone's Anima, the weights stay under the CircleStone Labs Non-Commercial License, whose attribution notice must travel with any copy or derivative",
			LicenseFlags:  []string{LicenseNonCommercial, LicenseAttribution, LicenseReview},
			Attribution:   "The CircleStone Model is licensed by CircleStone Labs LLC under the CircleStone Non-Commercial License. Copyright CircleStone Labs LLC. Modified as Nova Anime AM (Crody, Civitai).",
			LicenseSource: "civitai:3086321 listing + description; the shared encoder/VAE are Apache-2.0 (Qwen/Qwen3-0.6B-Base, Qwen/Qwen-Image), re-hosted in circlestone-labs/Anima",
			MinRAMGB:      8, RecRAMGB: 16,
			// Not distilled — same as anima-yume, needs real CFG / steps (verified E2E).
			Steps: 24, CFG: 5,
			Source: Source{
				DiffusionModel: "civitai:3086321", // https://civitai.com/models/2604424 (Nova Anime AM v3.0)
				LLM:            "circlestone-labs/Anima/split_files/text_encoders/qwen_3_06b_base.safetensors",
				VAE:            "circlestone-labs/Anima/split_files/vae/qwen_image_vae.safetensors",
			},
			Notes: "Anima-based anime model (Nova Anime AM by Crody, Civitai). Multi-component: single-file Civitai DiT + the shared Qwen3-0.6B encoder + Qwen-Image VAE. Explicit-capable. Needs CIVITAI_TOKEN.",
		},
		{
			// A 2.9B Anima: Gazingstars123/Anima-2.9B grew the DiT from 28 to 40
			// blocks, and Anima-Gem post-trains that. The tensor layout is the
			// Civitai Anima one (`net.*`, llm_adapter bundled) with 12 more blocks,
			// and sd.cpp reads the block count from the weights (AnimaConfig::
			// detect_from_weights), so it loads as plain VERSION_ANIMA — verified
			// E2E: `anima: num_layers = 40`, no unknown tensors. Same shared Qwen3
			// encoder and Qwen-Image VAE as every other Anima entry.
			//
			// The file is pinned to v1.1: the repo keeps v1 beside it and the
			// author is training a v2, so a moving name would change the model
			// under an existing install.
			Name: "anima-gem", Arch: profile.ArchAnima, Prediction: profile.PredEps,
			Rating: profile.RatingSafe, License: "CircleStone Labs Non-Commercial License v1.2 (a Derivative of CircleStone's Anima): the weights are for non-commercial, non-production use; generated outputs may be used commercially (§2.e); the attribution notice must travel with any copy or derivative. The model card adds that, as a derivative of nvidia/Cosmos-Predict2-2B-Text2Image, the weights are also subject to the NVIDIA Open Model License",
			LicenseSource: "zamay/Anima-Gem-2.9B card + LICENSE.md (byte-identical to circlestone-labs/Anima LICENSE.md); the shared encoder/VAE are Apache-2.0 (Qwen/Qwen3-0.6B-Base, Qwen/Qwen-Image), re-hosted in circlestone-labs/Anima",
			LicenseFlags:  []string{LicenseNonCommercial, LicenseAttribution},
			Attribution:   "The CircleStone Model is licensed by CircleStone Labs LLC under the CircleStone Non-Commercial License. Copyright CircleStone Labs LLC. Modified as Anima-2.9B (Gazingstars123) and Anima-Gem-2.9B (zamay).",
			// Measured: 7.9 GB peak footprint at 1152x896 (DiT 5.6 GB + encoder
			// 1.1 GB + VAE 0.2 GB resident), about 1.35x the time of the 2B
			// anima-yume at the same settings.
			MinRAMGB: 16, RecRAMGB: 32,
			// Not distilled: the card's recommended CFG 3.5-5 / 28-50 steps; its
			// benchmarks run at CFG 4.5 / 28 steps.
			Steps: 28, CFG: 4.5,
			Source: Source{
				DiffusionModel: "zamay/Anima-Gem-2.9B/Anima-Gem-2.9B-v1.1.safetensors",
				LLM:            "circlestone-labs/Anima/split_files/text_encoders/qwen_3_06b_base.safetensors",
				VAE:            "circlestone-labs/Anima/split_files/vae/qwen_image_vae.safetensors",
			},
			Notes: "Anima-Gem-2.9B v1.1 (zamay, Hugging Face): pure-2D anime / illustration, post-trained on Anima-2.9B, the 40-block layer expansion of CircleStone's Anima. Multi-component: 5.8 GB DiT + the shared Qwen3-0.6B encoder + Qwen-Image VAE. NOT distilled — the profile sets CFG 4.5 / 28 steps. The card recommends a negative prompt (e.g. \"worst quality, low quality, watermark, signature, text, 3d, 2.5d, bad anatomy, bad hands\") and --scheduler sgm_uniform, and warns that short prompts drift to light, plain backgrounds — describe the background and lighting.",
		},
		{
			// Same folder, same licence and size as anima-turbo (v1.0), which
			// stays for its LoRAs and reproducibility.
			Name: "anima-turbo-v1.2", Arch: profile.ArchAnima, Prediction: profile.PredEps,
			Rating: profile.RatingSafe, License: "CircleStone Labs Non-Commercial License v1.2: the weights are for non-commercial, non-production use (revenue-generating use needs a licence from CircleStone); generated outputs may be used commercially (§2.e); the attribution notice must travel with any copy or derivative",
			LicenseSource: "circlestone-labs/Anima LICENSE.md",
			LicenseFlags:  []string{LicenseNonCommercial, LicenseAttribution},
			Attribution:   "The CircleStone Model is licensed by CircleStone Labs LLC under the CircleStone Non-Commercial License. Copyright CircleStone Labs LLC.",
			MinRAMGB:      8, RecRAMGB: 16,
			Source: Source{
				DiffusionModel: "circlestone-labs/Anima/split_files/diffusion_models/anima-turbo-v1.2.safetensors",
				LLM:            "circlestone-labs/Anima/split_files/text_encoders/qwen_3_06b_base.safetensors",
				VAE:            "circlestone-labs/Anima/split_files/vae/qwen_image_vae.safetensors",
			},
			Notes: "Anima turbo v1.2 (CircleStone Labs, 2026-12): the current turbo release; same settings as anima-turbo (CFG 1, 10 steps, euler, no negative prompt).",
		},
		{
			Name: "anima-yume-v1.5", Arch: profile.ArchAnima, Prediction: profile.PredEps,
			Rating: profile.RatingQuestionable, License: "Civitai listing: images non-commercial (rent-only), derivatives allowed. As a derivative of CircleStone's Anima, the weights stay under the CircleStone Labs Non-Commercial License, whose attribution notice must travel with any copy or derivative",
			LicenseSource: "civitai:3300637 listing; the shared encoder/VAE are Apache-2.0 (Qwen/Qwen3-0.6B-Base, Qwen/Qwen-Image), re-hosted in circlestone-labs/Anima",
			LicenseFlags:  []string{LicenseNonCommercial, LicenseAttribution},
			Attribution:   "The CircleStone Model is licensed by CircleStone Labs LLC under the CircleStone Non-Commercial License. Copyright CircleStone Labs LLC. Modified as AnimaYume (duongve13112002, Civitai).",
			MinRAMGB:      8, RecRAMGB: 16,
			Steps: 24, CFG: 5,
			Source: Source{
				DiffusionModel: "civitai:3300637", // https://civitai.com/models/2385278 (AnimaYume v1.5 base)
				LLM:            "circlestone-labs/Anima/split_files/text_encoders/qwen_3_06b_base.safetensors",
				VAE:            "circlestone-labs/Anima/split_files/vae/qwen_image_vae.safetensors",
			},
			Notes: "AnimaYume v1.5 (Civitai): the update of anima-yume. The author warns it may break LoRAs trained on Anima v1.0 — anima-yume (v1.0) stays for those. Not distilled: CFG 5 / 24 steps. Needs CIVITAI_TOKEN.",
		},
		{
			Name: "nova-anime-am-v8", Arch: profile.ArchAnima, Prediction: profile.PredEps,
			Rating: profile.RatingExplicit, License: "Civitai listing: commercial image use and derivatives allowed, credit optional — but the description's rules forbid commercial use of generated images that are not edited (or only turned black and white); the stricter reading is reported. As a derivative of CircleStone's Anima, the weights stay under the CircleStone Labs Non-Commercial License, whose attribution notice must travel with any copy or derivative",
			LicenseSource: "civitai:3496582 listing + description; the shared encoder/VAE are Apache-2.0 (Qwen/Qwen3-0.6B-Base, Qwen/Qwen-Image), re-hosted in circlestone-labs/Anima",
			LicenseFlags:  []string{LicenseNonCommercial, LicenseAttribution, LicenseReview},
			Attribution:   "The CircleStone Model is licensed by CircleStone Labs LLC under the CircleStone Non-Commercial License. Copyright CircleStone Labs LLC. Modified as Nova Anime AM (Crody, Civitai).",
			MinRAMGB:      8, RecRAMGB: 16,
			// The listing: Euler a, 20-30 steps, CFG 4-6.
			Steps: 24, CFG: 5, Sampler: "euler_a",
			Source: Source{
				DiffusionModel: "civitai:3496582", // https://civitai.com/models/2604424 (Nova Anime AM v8.0:2B)
				LLM:            "circlestone-labs/Anima/split_files/text_encoders/qwen_3_06b_base.safetensors",
				VAE:            "circlestone-labs/Anima/split_files/vae/qwen_image_vae.safetensors",
			},
			Notes: "Nova Anime AM v8.0:2B (Crody, Civitai): the update of nova-anime-am, still the 2B Anima (the author moved the 2.9B line to another model). Not distilled: Euler a / CFG 5 / 24 steps. Explicit-capable. Needs CIVITAI_TOKEN.",
		},
		{
			// v2 is post-trained on silvermoong/SilvermoonMix-Anima-Evolved V2.3,
			// a fine-tune of CircleStone's Anima by a third party, under the same
			// CircleStone licence (its card declares it). v1.1 (anima-gem) stays
			// as the author's 100%-first-party checkpoint.
			Name: "anima-gem-v2", Arch: profile.ArchAnima, Prediction: profile.PredEps,
			Rating: profile.RatingSafe, License: "CircleStone Labs Non-Commercial License v1.2 (a Derivative of CircleStone's Anima, through SilvermoonMix-Anima-Evolved V2.3, which carries the same licence): the weights are for non-commercial, non-production use; generated outputs may be used commercially (§2.e); the attribution notice must travel with any copy or derivative. Also subject to the NVIDIA Open Model License as a derivative of Cosmos-Predict2",
			LicenseSource: "zamay/Anima-Gem-2.9B card + LICENSE.md; silvermoong/SilvermoonMix-Anima-Evolved card; the shared encoder/VAE are Apache-2.0 (Qwen/Qwen3-0.6B-Base, Qwen/Qwen-Image), re-hosted in circlestone-labs/Anima",
			LicenseFlags:  []string{LicenseNonCommercial, LicenseAttribution},
			Attribution:   "The CircleStone Model is licensed by CircleStone Labs LLC under the CircleStone Non-Commercial License. Copyright CircleStone Labs LLC. Modified as SilvermoonMix-Anima-Evolved (silvermoong) and Anima-Gem-2.9B (zamay).",
			MinRAMGB:      16, RecRAMGB: 32,
			// The card: CFG 3.5-5 / 28-50 steps, euler + sgm_uniform.
			Steps: 28, CFG: 4.5, Scheduler: "sgm_uniform",
			Source: Source{
				DiffusionModel: "zamay/Anima-Gem-2.9B/Anima-Gem-2.9B-v2.safetensors",
				LLM:            "circlestone-labs/Anima/split_files/text_encoders/qwen_3_06b_base.safetensors",
				VAE:            "circlestone-labs/Anima/split_files/vae/qwen_image_vae.safetensors",
			},
			Notes: "Anima-Gem-2.9B v2 (zamay): the previous release (anima-gem-v3 is the one the author now recommends), RL-tuned on a third-party Anima fine-tune (SilvermoonMix V2.3); anima-gem (v1.1) stays as the first-party-only checkpoint. Not distilled: CFG 4.5 / 28 steps / euler + sgm_uniform. The card's negative prompt: \"worst quality, low quality, score_1\".",
		},
		{
			// v3 is v2 plus a 0.25-weighted delta on the 12 inserted blocks from
			// _Luner_'s 2.9B bake, then another round of RL. The card credits the
			// author but does not say which of _Luner_'s Civitai models the bake
			// is, and those listings carry terms of their own — hence the review
			// flag. Same 928 tensors, shapes and dtypes as v2.
			Name: "anima-gem-v3", Arch: profile.ArchAnima, Prediction: profile.PredEps,
			Rating: profile.RatingSafe, License: "CircleStone Labs Non-Commercial License v1.2 (a Derivative of CircleStone's Anima, through anima-gem-v2 and SilvermoonMix-Anima-Evolved V2.3): the weights are for non-commercial, non-production use; generated outputs may be used commercially (§2.e); the attribution notice must travel with any copy or derivative. Also subject to the NVIDIA Open Model License as a derivative of Cosmos-Predict2. Review: it merges weights by _Luner_ whose source listing the card does not identify, so any further terms on them are unknown",
			LicenseSource: "zamay/Anima-Gem-2.9B card + LICENSE.md; silvermoong/SilvermoonMix-Anima-Evolved card; the shared encoder/VAE are Apache-2.0 (Qwen/Qwen3-0.6B-Base, Qwen/Qwen-Image), re-hosted in circlestone-labs/Anima",
			LicenseFlags:  []string{LicenseNonCommercial, LicenseAttribution, LicenseReview},
			Attribution:   "The CircleStone Model is licensed by CircleStone Labs LLC under the CircleStone Non-Commercial License. Copyright CircleStone Labs LLC. Modified as SilvermoonMix-Anima-Evolved (silvermoong), a 2.9B block bake (_Luner_, Civitai) and Anima-Gem-2.9B (zamay).",
			MinRAMGB:      16, RecRAMGB: 32,
			// The card: CFG 3.5-5 / 28-50 steps, euler + sgm_uniform; v3's own
			// benchmarks run at CFG 4.5 / 30 steps.
			Steps: 30, CFG: 4.5, Scheduler: "sgm_uniform",
			Source: Source{
				DiffusionModel: "zamay/Anima-Gem-2.9B/Anima-Gem-2.9B-v3.safetensors",
				LLM:            "circlestone-labs/Anima/split_files/text_encoders/qwen_3_06b_base.safetensors",
				VAE:            "circlestone-labs/Anima/split_files/vae/qwen_image_vae.safetensors",
			},
			Notes: "Anima-Gem-2.9B v3 (zamay, 2026-12): the author's recommended release for generation; builds on v2 with merged third-party block weights (_Luner_) and further RL, for better character recognition and cleaner anatomy by the author's benchmarks. anima-gem-v2 stays for its exact seeds, anima-gem (v1.1) as the first-party-only checkpoint. Not distilled: CFG 4.5 / 30 steps / euler + sgm_uniform. Use a negative prompt (e.g. \"worst quality, low quality, watermark, signature, text, 3d, 2.5d, bad anatomy, bad hands\").",
		},
		{
			Name: "realesrgan-x4plus", Kind: KindUpscaler,
			Rating: profile.RatingSafe, License: "BSD-3-Clause",
			LicenseSource: "github.com/xinntao/Real-ESRGAN",
			MinRAMGB:      4, RecRAMGB: 8,
			Source: Source{HF: "schwgHao/RealESRGAN_x4plus/RealESRGAN_x4plus.pth"},
			Notes:  "Real-ESRGAN x4 general-purpose upscaler (ESRGAN). For `image-forge upscale` and `gen --hires-upscaler model --hires-model realesrgan-x4plus`.",
		},
		{
			Name: "realesrgan-x4-anime", Kind: KindUpscaler,
			Rating: profile.RatingSafe, License: "BSD-3-Clause",
			LicenseSource: "github.com/xinntao/Real-ESRGAN",
			MinRAMGB:      4, RecRAMGB: 8,
			Source: Source{HF: "utnah/esrgan/RealESRGAN_x4plus_anime_6B.pth"},
			Notes:  "Real-ESRGAN x4 anime-tuned upscaler (ESRGAN, 6B). For `image-forge upscale` and `gen --hires-upscaler model --hires-model realesrgan-x4-anime`.",
		},

		// ControlNet models (ADR-0006). Bound to a base architecture and loaded
		// alongside it — changing the ControlNet reloads the base model (it is in
		// the engine's reload key), unlike LoRAs which apply per render. Drive with
		// `gen --control-net <name> --control <image>`; add --canny to preprocess a
		// normal image into an edge map.
		{
			Name: "controlnet-canny-sd15", Kind: KindControlNet, Arch: profile.ArchSD15,
			Rating: profile.RatingSafe, License: "OpenRAIL (as declared by lllyasviel/ControlNet-v1-1; the fp16 conversion repo declares nothing)",
			LicenseSource: "lllyasviel/ControlNet-v1-1",
			MinRAMGB:      8, RecRAMGB: 16,
			Source: Source{HF: "comfyanonymous/ControlNet-v1-1_fp16_safetensors/control_v11p_sd15_canny_fp16.safetensors"},
			Notes:  "Canny-edge ControlNet for SD1.5. `gen -m <sd15> --control-net controlnet-canny-sd15 --control edge.png` (add --canny to derive edges from a normal image).",
		},
		{
			Name: "controlnet-canny-sdxl", Kind: KindControlNet, Arch: profile.ArchSDXL,
			Rating: profile.RatingSafe, License: "Apache-2.0 (xinsir/controlnet-canny-sdxl-1.0)",
			LicenseSource: "xinsir/controlnet-canny-sdxl-1.0",
			MinRAMGB:      16, RecRAMGB: 32,
			// A diffusers-format ControlNet. sd.cpp converts its names on load and now
			// sizes the ControlNet graph for SDXL's deep transformers (upstream #1752),
			// so it loads directly — no pre-conversion needed.
			Source: Source{HF: "xinsir/controlnet-canny-sdxl-1.0/diffusion_pytorch_model.safetensors"},
			Notes:  "Canny-edge ControlNet for SDXL (xinsir). `gen -m <sdxl> --control-net controlnet-canny-sdxl --control edge.png` (add --canny to derive edges).",
		},

		// LoRA adapters (ADR-0006). Bound to a base architecture; applied per
		// render with `gen --lora <name>:<weight>` (no model reload).
		{
			Name: "lcm-lora-sdxl", Kind: KindLoRA, Arch: profile.ArchSDXL,
			Rating: profile.RatingSafe, License: "OpenRAIL++",
			LicenseSource: "latent-consistency/lcm-lora-sdxl",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{HF: "latent-consistency/lcm-lora-sdxl/pytorch_lora_weights.safetensors"},
			Notes:  "Latent Consistency LoRA for SDXL: few-step sampling. Use ~4-8 steps, CFG ~1-2, sampler lcm. e.g. `gen --lora lcm-lora-sdxl:1.0 --steps 6 --cfg 1.5 --sampler lcm`.",
		},
		{
			Name: "lcm-lora-sd15", Kind: KindLoRA, Arch: profile.ArchSD15,
			Rating: profile.RatingSafe, License: "OpenRAIL++",
			LicenseSource: "latent-consistency/lcm-lora-sdv1-5",
			MinRAMGB:      8, RecRAMGB: 16,
			Source: Source{HF: "latent-consistency/lcm-lora-sdv1-5/pytorch_lora_weights.safetensors"},
			Notes:  "Latent Consistency LoRA for SD1.5: few-step sampling. Use ~4-8 steps, CFG ~1-2, sampler lcm.",
		},
		{
			Name: "sdxl-lightning-4step", Kind: KindLoRA, Arch: profile.ArchSDXL,
			Rating: profile.RatingSafe, License: "OpenRAIL++",
			LicenseSource: "ByteDance/SDXL-Lightning",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{HF: "ByteDance/SDXL-Lightning/sdxl_lightning_4step_lora.safetensors"},
			Notes:  "SDXL Lightning (ByteDance): 4-step sampling, generally sharper than LCM. Use `--steps 4 --cfg 1 --sampler euler`.",
		},
		{
			Name: "sdxl-lightning-8step", Kind: KindLoRA, Arch: profile.ArchSDXL,
			Rating: profile.RatingSafe, License: "OpenRAIL++",
			LicenseSource: "ByteDance/SDXL-Lightning",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{HF: "ByteDance/SDXL-Lightning/sdxl_lightning_8step_lora.safetensors"},
			Notes:  "SDXL Lightning (ByteDance): 8-step sampling, higher quality than the 4-step. Use `--steps 8 --cfg 1 --sampler euler`.",
		},
		{
			Name: "dmd2-sdxl-4step", Kind: KindLoRA, Arch: profile.ArchSDXL,
			Rating: profile.RatingSafe, License: "CC BY-NC 4.0 (non-commercial only)",
			LicenseSource: "tianweiy/DMD2",
			LicenseFlags:  []string{LicenseNonCommercial, LicenseAttribution},
			Attribution:   "DMD2 by Tianwei Yin et al. (CC BY-NC 4.0)",
			MinRAMGB:      16, RecRAMGB: 32,
			Source: Source{HF: "tianweiy/DMD2/dmd2_sdxl_4step_lora_fp16.safetensors"},
			Notes:  "DMD2 (Improved Distribution Matching Distillation): 4-step sampling. Use `--steps 4 --cfg 1 --sampler euler`. NOTE: CC BY-NC 4.0 — non-commercial use only.",
		},

		// Style / concept LoRAs from Civitai (SDXL-family bases: Illustrious, NoobAI).
		// Each needs its TriggerWords in the prompt or it does nothing. Ratings mirror
		// the Civitai listing's nsfwLevel; questionable/explicit require --allow-nsfw.
		{
			Name: "mythic-fantasy-illustrious", Kind: KindLoRA, Arch: profile.ArchSDXL,
			Rating: profile.RatingQuestionable, License: "Civitai listing: derivatives allowed, commercial image/rent/sell",
			LicenseSource: "civitai:1373674 listing",
			MinRAMGB:      16, RecRAMGB: 32,
			Source:       Source{Civitai: "1373674"}, // https://civitai.com/models/599757 (illustrious)
			TriggerWords: []string{"mythp0rt"},
			Notes:        "Velvet's Mythic Fantasy style (Illustrious). Painterly fantasy portraits.",
		},
		{
			Name: "genba-neko-illustrious", Kind: KindLoRA, Arch: profile.ArchSDXL,
			Rating: profile.RatingSafe, License: "Civitai listing: NO derivatives, credit required, commercial rent-on-Civitai only",
			LicenseSource: "civitai:1619987 listing",
			LicenseFlags:  []string{LicenseNonCommercial, LicenseNoDerivatives, LicenseAttribution},
			Attribution:   "Genba Neko Like by HypnotistDolphin (Civitai)",
			MinRAMGB:      16, RecRAMGB: 32,
			Source:       Source{Civitai: "1619987"}, // https://civitai.com/models/1128981 (v2.0 IL)
			TriggerWords: []string{"genba_neko", "chibi", "pointing", "standing on one leg", ":3", "open mouth", "meme", "parody"},
			Notes:        "現場猫風 / Genba Neko meme style (Illustrious).",
		},
		{
			Name: "lighting-slider-illustrious", Kind: KindLoRA, Arch: profile.ArchSDXL,
			Rating: profile.RatingQuestionable, License: "Civitai listing: derivatives allowed, commercial image/rent",
			LicenseSource: "civitai:1444863 listing",
			MinRAMGB:      16, RecRAMGB: 32,
			Source:       Source{Civitai: "1444863"}, // https://civitai.com/models/1280702 (Illustrious)
			TriggerWords: []string{"dark", "late night", "blue hour"},
			Notes:        "Lighting / darkness slider (Illustrious). Adjust the LoRA weight to move the exposure; on this base a positive weight brightened and a negative one darkened (measured mean luma: -1.0 => 22, no LoRA => 40, +1.0 => 108). The direction is base-dependent — the Anima version darkens at positive weight — so try both signs.",
		},
		{
			Name: "s1-dramatic-lighting-illustrious", Kind: KindLoRA, Arch: profile.ArchSDXL,
			Rating: profile.RatingQuestionable, License: "Civitai listing: derivatives allowed, commercial rent-on-Civitai only",
			LicenseSource: "civitai:2200691 listing",
			LicenseFlags:  []string{LicenseNonCommercial},
			MinRAMGB:      16, RecRAMGB: 32,
			Source:       Source{Civitai: "2200691"}, // https://civitai.com/models/661736 (Illustrious V1)
			TriggerWords: []string{"s1_dram"},
			Notes:        "S1 Dramatic Lighting (Illustrious V1). In practice it shifts the art style as much as the lighting. V2 exists but its listing is rated explicit; V1 is the same effect at a lower rating.",
		},
		{
			Name: "pov-on-couch-illustrious", Kind: KindLoRA, Arch: profile.ArchSDXL,
			Rating: profile.RatingExplicit, License: "Civitai listing: derivatives allowed, commercial image/rent-on-Civitai",
			LicenseSource: "civitai:1361868 listing",
			MinRAMGB:      16, RecRAMGB: 32,
			Source:       Source{Civitai: "1361868"}, // https://civitai.com/models/1209145 (v1.0)
			TriggerWords: []string{"pov", "on couch"},
			Notes:        "POV on-couch pose LoRA (Illustrious). The trigger is plain English, so the base model already produces a couch scene; the LoRA mainly strengthens the low POV angle and hands. NSFW-capable.",
		},
		{
			Name: "ai-illust-ojisan-noobai", Kind: KindLoRA, Arch: profile.ArchSDXL,
			Rating: profile.RatingExplicit, License: "Civitai listing: derivatives allowed, commercial image/rent-on-Civitai",
			LicenseSource: "civitai:2927805 listing",
			MinRAMGB:      16, RecRAMGB: 32,
			Source:       Source{Civitai: "2927805"}, // https://civitai.com/models/2564226 (v1.0 Chenkin)
			TriggerWords: []string{"@411llust0j1s4n,"},
			Notes:        "AIイラストおじさん / Uncle AI illustration style (NoobAI, an SDXL family base). NSFW-capable.",
		},

		// The same styles trained on the Anima base (Arch: anima). Use with the
		// anima-turbo model. Ratings mirror the Civitai listing's nsfwLevel.
		{
			Name: "mythic-fantasy-anima", Kind: KindLoRA, Arch: profile.ArchAnima,
			Rating: profile.RatingQuestionable, License: "Civitai listing: derivatives allowed, commercial image/rent/sell",
			LicenseSource: "civitai:3084665 listing",
			MinRAMGB:      8, RecRAMGB: 16,
			Source:       Source{Civitai: "3084665"}, // https://civitai.com/models/599757 (Anima Portrait Style)
			TriggerWords: []string{"mythp0rt"},
			Notes:        "Velvet's Mythic Fantasy style (Anima). Painterly fantasy portraits.",
		},
		{
			Name: "genba-neko-anima", Kind: KindLoRA, Arch: profile.ArchAnima,
			Rating: profile.RatingSafe, License: "Civitai listing: NO derivatives, credit required, commercial rent-on-Civitai only",
			LicenseSource: "civitai:3029956 listing",
			LicenseFlags:  []string{LicenseNonCommercial, LicenseNoDerivatives, LicenseAttribution},
			Attribution:   "Genba Neko Like by HypnotistDolphin (Civitai)",
			MinRAMGB:      8, RecRAMGB: 16,
			Source:       Source{Civitai: "3029956"}, // https://civitai.com/models/1128981 (v1.0 Anima)
			TriggerWords: []string{"genba_neko", "chibi", "pointing", "standing on one leg", ":3", "open mouth", "meme", "parody"},
			Notes:        "現場猫風 / Genba Neko meme style (Anima).",
		},
		{
			Name: "lighting-slider-anima", Kind: KindLoRA, Arch: profile.ArchAnima,
			Rating: profile.RatingSafe, License: "Civitai listing: derivatives allowed, commercial image/rent",
			LicenseSource: "civitai:3078972 listing",
			MinRAMGB:      8, RecRAMGB: 16,
			Source: Source{Civitai: "3078972"}, // https://civitai.com/models/1280702 (Anima)
			Notes:  "Lighting / darkness slider (Anima). A slider with no trigger word: adjust the LoRA weight to move the exposure (see lighting-slider-illustrious for the measured direction).",
		},
		{
			Name: "s1-dramatic-lighting-anima", Kind: KindLoRA, Arch: profile.ArchAnima,
			Rating: profile.RatingQuestionable, License: "Civitai listing: derivatives allowed, commercial rent-on-Civitai only",
			LicenseSource: "civitai:3037397 listing",
			LicenseFlags:  []string{LicenseNonCommercial},
			MinRAMGB:      8, RecRAMGB: 16,
			Source:       Source{Civitai: "3037397"}, // https://civitai.com/models/661736 (Anima v1.0)
			TriggerWords: []string{"s1_dram"},
			Notes:        "S1 Dramatic Lighting (Anima).",
		},
		{
			Name: "pov-on-couch-anima", Kind: KindLoRA, Arch: profile.ArchAnima,
			Rating: profile.RatingExplicit, License: "Civitai listing: derivatives allowed, commercial image/rent-on-Civitai",
			LicenseSource: "civitai:3101268 listing",
			MinRAMGB:      8, RecRAMGB: 16,
			Source:       Source{Civitai: "3101268"}, // https://civitai.com/models/1209145 (v2.0 Anima)
			TriggerWords: []string{"pov", "on couch"},
			Notes:        "POV on-couch pose LoRA (Anima). NSFW-capable.",
		},
		{
			Name: "ai-illust-ojisan-anima", Kind: KindLoRA, Arch: profile.ArchAnima,
			Rating: profile.RatingExplicit, License: "Civitai listing: derivatives allowed, commercial image/rent-on-Civitai",
			LicenseSource: "civitai:3038551 listing",
			MinRAMGB:      8, RecRAMGB: 16,
			Source:       Source{Civitai: "3038551"}, // https://civitai.com/models/2564226 (v1.0 AB1)
			TriggerWords: []string{"@411llust0j1s4n,"},
			Notes:        "AIイラストおじさん / Uncle AI illustration style (Anima). NSFW-capable.",
		},
		{
			Name: "s1-dramatic-lighting-anima-v2", Kind: KindLoRA, Arch: profile.ArchAnima,
			Rating: profile.RatingQuestionable, License: "Civitai listing: derivatives allowed, commercial rent-on-Civitai only",
			LicenseSource: "civitai:3126711 listing",
			LicenseFlags:  []string{LicenseNonCommercial},
			MinRAMGB:      8, RecRAMGB: 16,
			Source:       Source{Civitai: "3126711"}, // https://civitai.com/models/661736 (Anima V2)
			TriggerWords: []string{"s1_dram"},
			Notes:        "S1 Dramatic Lighting V2 (Anima): retrained on 229 images (V1: 50).",
		},
		{
			Name: "ai-illust-ojisan-anima-v1.1", Kind: KindLoRA, Arch: profile.ArchAnima,
			Rating: profile.RatingExplicit, License: "Civitai listing: derivatives allowed, commercial image/rent-on-Civitai",
			LicenseSource: "civitai:3402553 listing",
			MinRAMGB:      8, RecRAMGB: 16,
			Source:       Source{Civitai: "3402553"}, // https://civitai.com/models/2564226 (v1.1 AB1)
			TriggerWords: []string{"@411llust0j1s4n,"},
			Notes:        "AIイラストおじさん / Uncle AI illustration style v1.1 (Anima): retuned training of v1.0. The author describes it as a living artist's style and will remove it if the artist asks. NSFW-capable.",
		},
		{
			// A LoRA on Qwen-Image-2.1 is a derivative of it: the repo ships the
			// Qwen Research License verbatim as its LICENSE, with the NOTICE the
			// licence asks for. The repo also carries a Turbo-only adapter (a
			// preview, for a base this catalog does not ship) and a 17.5 GB
			// "Heretic" text encoder the author trained against; neither is pulled.
			Name: "anime-fusal-qwen-image-2.1", Kind: KindLoRA, Arch: profile.ArchQwenImage21,
			Rating: profile.RatingExplicit, License: "Qwen Research License Agreement (the LoRA is a derivative of Qwen-Image-2.1): non-commercial — research or evaluation — use only; the attribution notice and a copy of the licence must travel with any redistributed copy",
			LicenseSource: "MicksHF/Qwen-Image-2.1-Anime-Fusal LICENSE + NOTICE (the Qwen Research License, verbatim)",
			LicenseFlags:  []string{LicenseNonCommercial, LicenseAttribution},
			Attribution:   "Qwen is licensed under the Qwen RESEARCH LICENSE AGREEMENT, Copyright (c) 2026 Hangzhou Tongyi Laboratory Technology Co., Ltd. All Rights Reserved. Built with Qwen. FUSAL Anime LoRA by MicksHF.",
			MinRAMGB:      16, RecRAMGB: 32,
			Source:       Source{HF: "MicksHF/Qwen-Image-2.1-Anime-Fusal/fusal-qwen-image-2.1-v2-exact-r80.safetensors"},
			TriggerWords: []string{"fusal style."},
			Notes:        "FUSAL anime style for qwen-image-2.1 (rank 80; made for the base model, not Turbo). Verified with the stock text encoder: strength 0.7 shifts the style clearly, 1.0 overpowers the scene and the background breaks down — stay around 0.6-0.8. The author's settings are `--cfg 1 --steps 25` and a structured prompt that opens with the trigger; CFG 1 also takes about a third of the time of the base defaults. NSFW-capable: roughly 30% of its training set is adult material.",
		},
	}
}

// Find returns the entry with the given name, or false.
func Find(name string) (Entry, bool) {
	for _, e := range Default() {
		if e.Name == name {
			return e, true
		}
	}
	return Entry{}, false
}
