// Package tools implements the MCP tools exposed by `image-forge mcp`.
//
// The server is file-mediated: tools return file PATHS (workspace-relative and
// absolute), never image bytes. Generated PNGs are written under the
// workspace's output/ subdirectory. Generation is async — generate enqueues a
// job and returns a job_id; check_job polls it.
package tools

import (
	"context"
	"log/slog"

	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/job"
	"github.com/nlink-jp/mcptool/workdir"

	"github.com/nlink-jp/image-forge/internal/mcp/toolerr"
	"github.com/nlink-jp/image-forge/internal/mcp/workspace"
)

// Renderer renders one generation request to an output file, returning the
// concrete seed used. It is an interface so tests can supply a fake and the
// protocol/plumbing tests run under the plain (no-cgo) build. The production
// implementation is cli.ResidentEngine, which keeps one model resident and
// reloads only when the model identity changes.
//
// Render is NOT safe for concurrent use (the Metal engine is not
// concurrent-safe); the job manager serializes calls through a single worker.
type Renderer interface {
	// Render renders req, writing the image to req.Output (an absolute path).
	// report is called with 0..1 progress. Returns the seed actually used.
	// A batch of N writes engine.OutputPath(req.Output, i, N) for i in
	// 0..N-1, image i with the returned seed + i, as the engine does.
	Render(ctx context.Context, req RenderRequest, report func(fraction float64, message string)) (seed int64, err error)
}

// RenderRequest is the engine-neutral request the Renderer receives. Pointer
// fields are overrides: nil => use the model profile's default. Output is an
// absolute path inside the workspace's output/ directory.
type RenderRequest struct {
	Prompt    string
	Negative  *string
	Model     string
	Output    string
	Seed      *int64
	Steps     *int
	CFG       *float64
	Width     *int
	Height    *int
	Sampler   *string
	Scheduler *string
	ClipSkip  *int
	Batch     *int
	Init      string // absolute path (verified regular) or empty
	Mask      string // absolute path (verified regular) or empty
	Strength  *float64

	// LoRA / ControlNet. LoRAs are "<name-or-path>:<weight>"; ControlNet is an
	// installed name or path — both resolved by the impl (buildRender). Control is
	// the absolute control-image path (verified regular) or empty.
	LoRAs           []string
	ControlNet      string
	Control         string
	ControlStrength *float64
	Canny           bool

	// Flow-matching / distilled guidance knobs (Flux & SD3.5); nil => sd.cpp default.
	Guidance  *float64
	FlowShift *float64
	SLGScale  *float64
	ImgCFG    *float64

	// hires.fix. Hires is the mode: "" / "auto" (follow the profile), "on", "off".
	Hires         string
	HiresScale    *float64
	HiresDenoise  *float64
	HiresUpscaler *string
	HiresModel    string // installed upscaler name (resolved by the impl) or path
}

// Upscaler runs a standalone ESRGAN super-resolution pass. Like Renderer it is
// an interface so tests supply a fake and the plumbing tests run under the
// no-cgo build; the production implementation calls engine.Upscale. It is NOT
// safe for concurrent use — the job manager serializes calls.
type Upscaler interface {
	// Upscale reads req.Input and writes the upscaled image to req.Output (both
	// absolute paths). report is called with 0..1 progress.
	Upscale(ctx context.Context, req UpscaleRequest, report func(fraction float64, message string)) error
}

// UpscaleRequest is the engine-neutral upscale request. Input/Output are
// absolute paths inside the workspace; Model is an installed upscaler name (the
// implementation resolves it, or picks a sane default when empty); Scale <= 0
// means the model's native factor.
type UpscaleRequest struct {
	Input  string
	Output string
	Model  string
	Scale  int
}

// ModelLister returns the installed and/or catalog model views as a
// JSON-serializable value for the given scope ("installed"|"catalog"|"all").
// It is injected (rather than importing internal/cli) to avoid an import cycle;
// the cli bootstrap wires in cli.ListModels, which reuses the exact views that
// back `models list`.
type ModelLister func(scope string) (any, error)

// Deps carries the shared dependencies of all tools.
type Deps struct {
	// DefaultModel is used by generate when no model arg is given (from config).
	DefaultModel string
	// WS materializes workspaces under the caller's work directory.
	WS *workspace.Manager
	// WorkDir resolves and validates the per-call work directory: the
	// argument, then the request's _meta, then an error (organization
	// ADR-021). Build it with mcptool/workdir.New; the zero value refuses
	// every call.
	WorkDir workdir.Resolver
	// Render performs the actual generation (real engine or a test fake).
	Render Renderer
	// Upscale performs standalone ESRGAN super-resolution (real engine or a fake).
	Upscale Upscaler
	// ListModels backs the list_models tool (injected; see ModelLister).
	ListModels ModelLister
	// Jobs tracks background (async) renders with one runner, in order
	// (mcptool/job; NewJobs builds it).
	Jobs *job.Manager[Progress]
	// Logger is optional.
	Logger *slog.Logger
}

// Register adds the tools to the MCP server, in the order tools/list shows
// them. mcptool checks each schema against its argument struct and decodes
// the arguments before a tool runs (ADR-0013).
func Register(ms *mcptool.Server, d *Deps) error {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Jobs == nil {
		d.Jobs = NewJobs()
	}
	for _, reg := range []func(*mcptool.Server, *Deps) error{registerGetUsage, registerGenerate, registerUpscale, registerCheckJob, registerListModels} {
		if err := reg(ms, d); err != nil {
			return err
		}
	}
	return nil
}

// Progress is a coarse view of how far a render has advanced.
type Progress struct {
	Fraction float64 `json:"fraction"`          // 0..1 (best-effort; the engine reports sampling steps)
	Message  string  `json:"message,omitempty"` // e.g. "loading model", "step 12/30"
}

// NewJobs is the job manager the server renders on: one job at a time, in
// the order submitted, so the Metal engine is only ever driven by a single
// goroutine. Jobs are not persisted: after a restart check_job answers
// job_not_found, and re-running generate is safe.
func NewJobs() *job.Manager[Progress] {
	return job.New[Progress](job.Options{Runners: 1})
}

// retiredWorkDirNames are the spellings the work directory argument carried
// across the fleet before org ADR-021 settled on work_dir. They get no
// special treatment any more (ADR-0013): an argument by any of these names is
// unknown, like any other. The contract tests keep them out of the schemas.
var retiredWorkDirNames = []string{"workspace_root", "workspaceRoot", "workspace_dir"}

// argErr refuses the argument name inside a handler: the same code as a
// refusal at decoding, so a caller handles argument errors by one code.
func argErr(name, msg string) error {
	return mcptool.NewError(toolerr.CodeInvalidArguments, msg).With("argument", name)
}
