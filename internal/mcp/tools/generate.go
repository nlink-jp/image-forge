package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/job"
	"github.com/nlink-jp/mcptool/workdir"

	"github.com/nlink-jp/image-forge/internal/engine"
	"github.com/nlink-jp/image-forge/internal/mcp/toolerr"
	"github.com/nlink-jp/image-forge/internal/mcp/workspace"
)

// generateArgs is the decoded generate tool input.
type generateArgs struct {
	WorkspaceID     string   `json:"workspace_id"`
	WorkDir         string   `json:"work_dir"`
	Prompt          string   `json:"prompt"`
	Model           string   `json:"model"`
	Negative        *string  `json:"negative"`
	Seed            *int64   `json:"seed"`
	Steps           *int     `json:"steps"`
	CFG             *float64 `json:"cfg"`
	Width           *int     `json:"width"`
	Height          *int     `json:"height"`
	Sampler         *string  `json:"sampler"`
	Scheduler       *string  `json:"scheduler"`
	ClipSkip        *int     `json:"clip_skip"`
	Batch           *int     `json:"batch"`
	Init            string   `json:"init"`
	Mask            string   `json:"mask"`
	Strength        *float64 `json:"strength"`
	LoRAs           []string `json:"loras"`
	ControlNet      string   `json:"control_net"`
	Control         string   `json:"control"`
	ControlStrength *float64 `json:"control_strength"`
	Canny           bool     `json:"canny"`
	Guidance        *float64 `json:"guidance"`
	FlowShift       *float64 `json:"flow_shift"`
	SLGScale        *float64 `json:"slg_scale"`
	ImgCFG          *float64 `json:"img_cfg"`
	OutputName      string   `json:"output_name"`
	Hires           string   `json:"hires"`
	HiresScale      *float64 `json:"hires_scale"`
	HiresDenoise    *float64 `json:"hires_denoise"`
	HiresUpscaler   *string  `json:"hires_upscaler"`
	HiresModel      string   `json:"hires_model"`
}

// Output is one produced image, returned on job done.
type Output struct {
	Path    string `json:"path"`     // workspace-relative (output/<name>-<seed>.png)
	AbsPath string `json:"abs_path"` // absolute path on this host
	Seed    int64  `json:"seed"`
}

// GenerateResult is the check_job "done" payload for a generate job.
type GenerateResult struct {
	WorkspaceID string   `json:"workspace_id"`
	Model       string   `json:"model"`
	Prompt      string   `json:"prompt"`
	Outputs     []Output `json:"outputs"`
}

func registerGenerate(ms *mcptool.Server, d *Deps) error {
	return mcptool.Add(ms, mcptool.Tool{
		Name: "generate",
		Description: "Enqueue an image-generation job and return a job_id immediately. The image is rendered in the " +
			"background by the embedded diffusion engine (renders are serialized) and written to the workspace's " +
			"output/ directory as a PNG. Poll check_job with the returned job_id for progress and, on done, the " +
			"output path(s) and seed(s). Reference init/mask/control images by workspace-relative paths (place them " +
			"in the workspace first); apply LoRAs with loras and a ControlNet with control_net + control. If no model " +
			"is given and no default is configured, returns model_required — call list_models to pick one.",
		InputSchema: json.RawMessage(`{
  "type": "object",
  "required": ["work_dir", "workspace_id", "prompt"],
  "properties": {
    "workspace_id": {"type": "string", "description": "One project per workspace; [a-zA-Z0-9_-]{1,64}"},
    "work_dir": {"type": "string", "description": "Absolute path to a directory you can read back \u2014 your session or working directory. The workspace is <work_dir>/<workspace_id>/ and every image lands under it, so a directory you cannot open leaves you holding a path to nothing. It must already exist, and nothing here expands ~ or resolves a relative path."},
    "prompt": {"type": "string", "description": "Text prompt"},
    "model": {"type": "string", "description": "Installed model registry name (see list_models); omit to use the server's default_model"},
    "negative": {"type": "string", "description": "Negative prompt"},
    "seed": {"type": "integer", "description": "Seed; -1 = random (the concrete seed is reported back)"},
    "steps": {"type": "integer", "description": "Sampling steps (override the model profile)"},
    "cfg": {"type": "number", "description": "CFG scale (override the model profile)"},
    "width": {"type": "integer", "description": "Width in px (override the model profile)"},
    "height": {"type": "integer", "description": "Height in px (override the model profile)"},
    "sampler": {"type": "string", "description": "Sampler (override the model profile)"},
    "scheduler": {"type": "string", "description": "Scheduler: discrete|karras|exponential|ays|..."},
    "clip_skip": {"type": "integer", "description": "CLIP skip (override the model profile)"},
    "batch": {"type": "integer", "description": "Images per run, 1 to 8 (sequential seeds; one output each)"},
    "init": {"type": "string", "description": "img2img init image, workspace-relative path (place it in the workspace first)"},
    "mask": {"type": "string", "description": "inpaint mask, workspace-relative path; requires init (white=regenerate, black=keep)"},
    "strength": {"type": "number", "description": "img2img denoise strength 0..1 (with init)"},
    "loras": {"type": "array", "items": {"type": "string"}, "description": "LoRAs to apply, each \"<installed-name-or-path>:<weight>\" (see list_models). Applied per render, no model reload"},
    "control_net": {"type": "string", "description": "ControlNet installed name or path (see list_models with kind controlnet). Loaded with the base model — changing it reloads the base. SD1.5 and SDXL both supported"},
    "control": {"type": "string", "description": "ControlNet control image, workspace-relative path (place it in the workspace first); requires control_net"},
    "control_strength": {"type": "number", "description": "ControlNet strength 0..1 (default 0.9; with control_net)"},
    "canny": {"type": "boolean", "description": "edge-preprocess the control image with canny (off = it is already an edge/structure map)"},
    "guidance": {"type": "number", "description": "Flux distilled guidance scale (flux1-dev; default 3.5). Higher = closer to the prompt"},
    "flow_shift": {"type": "number", "description": "flow-matching timestep shift (Flux / SD3.5; default: model)"},
    "slg_scale": {"type": "number", "description": "skip-layer guidance scale for DiT models (SD3.5): 0=off, ~2.5 is good for SD3.5"},
    "img_cfg": {"type": "number", "description": "separate image CFG for img2img / instruct edits (default: same as cfg)"},
    "output_name": {"type": "string", "description": "Base name for the PNG (default: gen); final file output/<output_name>-<seed>.png"},
    "hires": {"type": "string", "enum": ["auto", "on", "off"], "description": "hires.fix (a second higher-res pass that adds detail): auto (default; follow the model profile) | on | off"},
    "hires_scale": {"type": "number", "description": "hires upscale factor (default: profile or 1.5)"},
    "hires_denoise": {"type": "number", "description": "hires denoise strength 0..1 (default: profile or 0.5)"},
    "hires_upscaler": {"type": "string", "enum": ["latent", "lanczos", "nearest", "model"], "description": "hires upscaler (default: the model profile, else config [hires] upscaler, which by default picks an ESRGAN — the configured default_model, or the only one installed — else latent)"},
    "hires_model": {"type": "string", "description": "installed upscaler name (see list_models), or a raw path to an upscaler file, for hires_upscaler=model; a raw path in a credential or agent-control location, this server's config, or a .env file is refused"}
  },
  "additionalProperties": false
}`),
	}, func(ctx context.Context, in generateArgs) (any, error) {
		if in.WorkspaceID == "" {
			return nil, argErr("workspace_id", "workspace_id must not be empty")
		}
		if in.Prompt == "" {
			return nil, argErr("prompt", "prompt must not be empty")
		}
		if in.Mask != "" && in.Init == "" {
			return nil, argErr("mask", "mask requires init (inpaint needs a base image)")
		}
		if in.Control != "" && in.ControlNet == "" {
			return nil, argErr("control", "control requires control_net (a ControlNet needs a model)")
		}
		// The engine holds a whole batch in memory at once, and nothing
		// else bounds a number the model chose.
		if in.Batch != nil && (*in.Batch < 1 || *in.Batch > maxBatch) {
			return nil, argErr("batch", fmt.Sprintf("batch must be 1 to %d, got %d", maxBatch, *in.Batch))
		}

		model := in.Model
		if model == "" {
			model = d.DefaultModel
		}
		if model == "" {
			return nil, mcptool.NewError(toolerr.CodeModelRequired,
				"no model given and no default_model configured — call list_models and pass one as \"model\"")
		}

		outputName := in.OutputName
		if outputName == "" {
			outputName = "gen"
		}
		if strings.ContainsAny(outputName, `/\`) || strings.Contains(outputName, "..") {
			return nil, argErr("output_name", fmt.Sprintf("output_name must be a plain file name, got %q", in.OutputName))
		}

		workDir, err := d.WorkDir.Resolve(ctx, in.WorkDir)
		if err != nil {
			return nil, err
		}

		ws, err := d.WS.EnsureUnder(workDir, in.WorkspaceID)
		if err != nil {
			return nil, err
		}

		// Resolve + verify input images (init/mask). They are agent-placed inside
		// the workspace and referenced by workspace-relative paths; hand the engine
		// the absolute path only after os.Root confirms it is a real file inside.
		initAbs, err := resolveInput(ws, d.WorkDir, in.Init)
		if err != nil {
			return nil, err
		}
		maskAbs, err := resolveInput(ws, d.WorkDir, in.Mask)
		if err != nil {
			return nil, err
		}
		// The control image is a workspace file (like init/mask); the ControlNet
		// model is a registry name / path, resolved downstream by buildRender.
		controlAbs, err := resolveInput(ws, d.WorkDir, in.Control)
		if err != nil {
			return nil, err
		}

		req := RenderRequest{
			Prompt:    in.Prompt,
			Negative:  in.Negative,
			Model:     model,
			Seed:      in.Seed,
			Steps:     in.Steps,
			CFG:       in.CFG,
			Width:     in.Width,
			Height:    in.Height,
			Sampler:   in.Sampler,
			Scheduler: in.Scheduler,
			ClipSkip:  in.ClipSkip,
			Batch:     in.Batch,
			Init:      initAbs,
			Mask:      maskAbs,
			Strength:  in.Strength,

			LoRAs:           in.LoRAs,
			ControlNet:      in.ControlNet,
			Control:         controlAbs,
			ControlStrength: in.ControlStrength,
			Canny:           in.Canny,
			Guidance:        in.Guidance,
			FlowShift:       in.FlowShift,
			SLGScale:        in.SLGScale,
			ImgCFG:          in.ImgCFG,

			Hires:         in.Hires,
			HiresScale:    in.HiresScale,
			HiresDenoise:  in.HiresDenoise,
			HiresUpscaler: in.HiresUpscaler,
			HiresModel:    in.HiresModel,
		}

		wsID := in.WorkspaceID
		n := 1
		if in.Batch != nil && *in.Batch > 1 {
			n = *in.Batch
		}
		jobID, err := d.Jobs.Submit("generate", Progress{}, func(ctx context.Context, report func(Progress)) (any, error) {
			// The final file names depend on the concrete seed, which we only
			// learn after resolveSeed inside the engine. Render into a
			// scratch directory of this job's own, then place each image at
			// output/<output_name>-<seed>.png once the seed is known. A batch
			// of N is N files, named by the engine's own rule from the one name
			// it is handed.
			scratch, cleanup, err := jobScratch(ws)
			if err != nil {
				return nil, err
			}
			defer cleanup()
			tmpRel := filepath.Join(scratch, outputName+".png")
			tmps := make([]string, n)
			for i := range tmps {
				tmps[i] = engine.OutputPath(tmpRel, i, n)
			}
			r := req
			r.Output = ws.Path(tmpRel)
			seed, rerr := d.Render.Render(ctx, r, func(f float64, msg string) {
				report(Progress{Fraction: f, Message: msg})
			})
			if rerr != nil {
				return nil, mapRenderErr(rerr)
			}
			// A job cancelled while it rendered places no image: no client is
			// waiting for it (server-migration §5).
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			// Every image is read before any is placed, so a render the
			// engine left short places nothing. A job that still fails
			// part-way through placing removes the images it created; one it
			// wrote over (the same seed rendered before) keeps the new render,
			// as a finished job would have left it. The job reports no output
			// either way.
			datas := make([][]byte, n)
			for i, t := range tmps {
				data, err := ws.ReadFile(t)
				if err != nil {
					return nil, mcptool.Errorf(toolerr.CodeRenderFailed, "read rendered image: %v", err)
				}
				datas[i] = data
			}
			outputs := make([]Output, 0, n)
			var created []string
			for i, data := range datas {
				s := seed + int64(i)
				finalRel := filepath.Join(workspace.DirOutput, sprintfSeed(outputName, s))
				_, statErr := ws.Stat(finalRel)
				if err := ws.WriteFileAtomic(finalRel, data); err != nil {
					for _, c := range created {
						_ = ws.Remove(c)
					}
					return nil, err
				}
				if statErr != nil { // it was not there before
					created = append(created, finalRel)
				}
				outputs = append(outputs, Output{Path: finalRel, AbsPath: ws.Path(finalRel), Seed: s})
			}
			return GenerateResult{
				WorkspaceID: wsID,
				Model:       model,
				Prompt:      in.Prompt,
				Outputs:     outputs,
			}, nil
		})
		if err != nil {
			return nil, submitError(err)
		}
		return map[string]any{"job_id": jobID, "state": string(job.Queued)}, nil
	})
}

// resolveInput validates an optional workspace-relative input image and returns
// its absolute path, verifying it is a real file inside the workspace. Empty in
// => empty out (no input).
func resolveInput(ws *workspace.Workspace, wd workdir.Resolver, rel string) (string, error) {
	if rel == "" {
		return "", nil
	}
	cleaned, err := ws.ResolveInside(rel)
	if err != nil {
		return "", err
	}
	abs := ws.Path(cleaned)
	// The workspace passed CheckBeneath, but it may contain a server
	// directory — work_dir=~/.local with workspace_id=share contains the data
	// directory and its legacy config.toml — a .env, or the file a link in
	// ~/.ssh leads to. Judge the file actually read, and judge it before
	// anything asks whether it is there: "not in the workspace" against
	// "refused" would tell the caller which of them exist. pathguard follows
	// the links on the path itself.
	if _, why := wd.LocalPath(abs, abs); why != "" {
		return "", mcptool.Errorf(toolerr.CodePathNotAllowed, "%q is refused: %s", rel, why)
	}
	if err := ws.VerifyRegular(cleaned); err != nil {
		return "", err
	}
	return abs, nil
}

// jobScratch makes a directory of this job's own under workspace.DirPartial
// and returns it, with the function that removes it again.
//
// The engine opens its files with plain os.Create, which follows a symlink
// planted at the name. The directory is new — Mkdir through the containment
// root fails if anything is already there — and its name is random, so no
// link can wait in it, whatever names the engine then writes; and another
// server on the same workspace, or a job after this one, never shares it. A
// directory the root refuses — a linked output/ that leads out of the
// workspace, say — refuses the job rather than handing the path out anyway.
// The cleanup removes only this job's directory, and DirPartial itself once
// nothing else is in it.
func jobScratch(ws *workspace.Workspace) (string, func(), error) {
	if err := ws.MkdirAll(workspace.DirPartial); err != nil {
		return "", nil, err
	}
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", nil, mcptool.Errorf(toolerr.CodeWorkspaceFailed, "scratch directory: %v", err)
	}
	dir := filepath.Join(workspace.DirPartial, hex.EncodeToString(b[:]))
	if err := ws.Mkdir(dir); err != nil {
		return "", nil, err
	}
	return dir, func() {
		_ = ws.RemoveAll(dir)
		_ = ws.Remove(workspace.DirPartial) // only once empty: another job may be using it
	}, nil
}

// maxBatch bounds batch: the engine renders a whole batch in memory.
const maxBatch = 8

// sprintfSeed builds "<base>-<seed>.png".
func sprintfSeed(base string, seed int64) string {
	return base + "-" + strconv.FormatInt(seed, 10) + ".png"
}

// mapRenderErr maps an engine error to a structured tool error. A build without
// the diffusion runtime (engine.ErrNoRuntime) becomes no_runtime; anything else
// becomes render_failed (unless already a *mcptool.Error, e.g. model_not_found
// from resolveModel — which the job manager preserves under errors.As).
func mapRenderErr(err error) error {
	var te *mcptool.Error
	if errors.As(err, &te) {
		return te
	}
	if errors.Is(err, engine.ErrNoRuntime) {
		return mcptool.NewError(toolerr.CodeNoRuntime, err.Error())
	}
	return mcptool.NewError(toolerr.CodeRenderFailed, err.Error())
}
