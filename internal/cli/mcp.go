package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nlink-jp/pathguard"

	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/serve"
	"github.com/nlink-jp/mcptool/workdir"
	pgwd "github.com/nlink-jp/pathguard/workdir"

	"github.com/nlink-jp/image-forge/internal/config"
	"github.com/nlink-jp/image-forge/internal/engine"
	"github.com/nlink-jp/image-forge/internal/mcp/toolerr"
	"github.com/nlink-jp/image-forge/internal/mcp/tools"
	"github.com/nlink-jp/image-forge/internal/mcp/workspace"
	"github.com/nlink-jp/image-forge/internal/store"
)

// mcpVersion is set from main's version at dispatch time so the MCP handshake
// reports the same build string as `image-forge version`.
var mcpVersion = "dev"

// runMCP starts the MCP stdio server. It exposes get_usage, generate,
// check_job, and list_models over JSON-RPC 2.0 on stdin/stdout. Logs go to
// stderr (stdout is the MCP transport). TODO: Streamable HTTP transport is out
// of scope for v1 (stdio only).
func runMCP(args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}

	// The embedded sd.cpp / ggml / Metal C code writes progress bars and logs to
	// fd 1 (stdout). MCP stdio requires stdout to carry ONLY the JSON-RPC stream,
	// so hand the transport a private handle to the real stdout and repoint fd 1
	// at stderr — any library (or stray Go) write to stdout then lands on stderr,
	// harmless, instead of corrupting the protocol.
	mcpOut, err := mcpClaim()
	if err != nil {
		return fmt.Errorf("mcp: isolate stdout: %w", err)
	}

	// Logs must go to stderr; stdout carries the MCP JSON-RPC stream.
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	conf, err := config.Load()
	if err != nil {
		return fmt.Errorf("mcp: config: %w", err)
	}

	re := NewResidentEngine()
	jobs := tools.NewJobs()
	srv, err := mcptool.New(mcptool.Info{Name: "image-forge-mcp", Version: mcpVersion, Instructions: tools.Instructions},
		mcptool.Options{Logger: logger})
	if err != nil {
		return err
	}
	workDir, workspaces, reads := mcpGuards()
	if err := tools.Register(srv, &tools.Deps{
		DefaultModel: conf.DefaultModel,
		WS:           workspaces,
		WorkDir:      workDir,
		Render:       &residentRenderer{re: re, reads: reads},
		Upscale:      &engineUpscaler{},
		ListModels:   func(scope string) (any, error) { return ListModels(scope) },
		Jobs:         jobs,
		Logger:       logger,
	}); err != nil {
		return err
	}

	logger.Info("image-forge mcp server ready",
		"default_model", conf.DefaultModel, "engine", engine.Info())
	// serve.Run cancels the server's ctx on SIGINT and SIGTERM (and ends at
	// stdin EOF), then stops the jobs and waits up to jobDrain for a running
	// render to unwind. The engine is freed only when they stopped in time:
	// a render that did not may still be inside generate_image (model loading
	// cannot be interrupted), so the engine is then left to the process's exit
	// rather than freed under it (ADR-0013).
	return serve.Run(context.Background(), srv, serve.Options{
		Stdin:        mcpStdin,
		Stdout:       mcpOut,
		Background:   []serve.Background{jobs},
		DrainTimeout: jobDrain,
		AfterDrain:   afterDrain(re.Close, logger),
		Logger:       logger,
	})
}

// afterDrain frees the engine once the jobs stopped in time, and otherwise
// says why it is left to the process's exit.
func afterDrain(closeEngine func(), logger *slog.Logger) func(drained bool) {
	return func(drained bool) {
		if drained {
			closeEngine()
			return
		}
		logger.Warn("a cancelled job did not finish within the drain bound; the engine is left to the process's exit", "bound", jobDrain)
	}
}

// jobDrain bounds how long the server waits, on its way out, for a cancelled
// job to finish its own cleanup.
const jobDrain = 30 * time.Second

// mcpStdin is the process's stdin and mcpClaim the stdout isolation
// (mcptool's serve.GuardStdout); tests stand in for them, and for the signal
// through serve.NotifyContext.
var (
	mcpStdin io.Reader = os.Stdin
	mcpClaim           = serve.GuardStdout
)

// residentRenderer adapts the shared cli.ResidentEngine to the tools.Renderer
// interface: it pre-checks that the requested model is installed (returning a
// structured model_not_found), then drives ResidentEngine and translates its
// engine.Event stream into the tools progress callback.
type residentRenderer struct {
	re    *ResidentEngine
	reads workdir.Resolver // judges raw model paths (mcpGuards)
}

// mcpGuards builds the MCP server's path guards — the one place they are
// wired, so a test holds the wiring rather than a copy of it:
//   - the work-directory resolver, refusing this server's own directories as
//     a destination: the data directory, the models directory (which
//     models_dir can move outside it) and the config directory (ADR-0009,
//     ADR-0010);
//   - the workspace manager, which judges every <work_dir>/<workspace_id>
//     with it before making it;
//   - the read guard for raw LoRA / ControlNet / hires model paths: the floor
//     plus the config directory, which may hold hf_token and civitai_token —
//     not the models directory, where LoRAs are read from.
func mcpGuards() (workdir.Resolver, *workspace.Manager, workdir.Resolver) {
	cfg := configPlaces()
	server := append([]pathguard.Place{
		pathguard.ServerDir(store.Home(), ""),
		pathguard.ServerDir(store.ModelsDir(), ""),
	}, cfg...)
	wd := workdir.New(pgwd.Options{Protected: server, RequiredHint: requiredHint})
	return wd, workspace.NewManager(wd.CheckBeneath), workdir.New(pgwd.Options{Protected: cfg, RequiredHint: requiredHint})
}

// requiredHint is this server's sentence for work_dir_required: why the
// directory has to be one the caller can read back.
const requiredHint = "Results come back as paths, and a path you cannot open is worth nothing."

// configPlaces are this server's configuration: the file config.Path() names
// and the legacy file in the data directory, either of which may hold hf_token
// and civitai_token; and the directory holding the config file only when it
// is image-forge's own — the default or $XDG_CONFIG_HOME form, i.e. when
// IMAGE_FORGE_CONFIG is unset. A config file put at ~/image-forge.toml, or in a
// source checkout named image-forge, must not make its directory a server
// directory. A relative config path is made absolute the way the loader reads
// it, from the working directory.
func configPlaces() []pathguard.Place {
	file := config.Path()
	if abs, err := filepath.Abs(file); err == nil {
		file = abs
	}
	configFile := func(p string) pathguard.Place {
		return pathguard.Place{Path: p, Kind: pathguard.Protected, Reason: "server_dir",
			Why: "it is this server's config file " + p + ", which may hold tokens"}
	}
	places := []pathguard.Place{configFile(file), configFile(config.LegacyPath())}
	if os.Getenv("IMAGE_FORGE_CONFIG") == "" {
		dir := filepath.Dir(file)
		places = append(places, pathguard.ServerDir(dir, "which holds its configuration"))
	}
	return places
}

func (a *residentRenderer) Render(ctx context.Context, req tools.RenderRequest, report func(fraction float64, message string)) (int64, error) {
	if err := ensureInstalled(req.Model); err != nil {
		return 0, err
	}
	// Judge the raw paths before anything opens or stats them: resolving
	// hires_model stats a raw path, and "not a file" versus "refused" would
	// tell a caller whether a credential file exists.
	reg, err := store.Load()
	if err != nil {
		return 0, mcptool.Errorf(toolerr.CodeRenderFailed, "load registry: %v", err)
	}
	installed := func(n string) bool { _, ok := reg.Get(n); return ok }
	if err := mcpReadRefused(a.reads, installed, req.LoRAs, req.ControlNet, req.HiresModel); err != nil {
		return 0, err
	}

	// hires_model may be an installed upscaler name; resolve it to a path.
	hiresModel, err := resolveHiresModel(req.HiresModel)
	if err != nil {
		return 0, mcptool.Errorf(toolerr.CodeInvalidArguments, "%v", err)
	}

	rr := RenderRequest{
		Prompt: req.Prompt, Negative: req.Negative, Model: req.Model,
		Output: req.Output, Seed: req.Seed, Steps: req.Steps, CFG: req.CFG,
		Width: req.Width, Height: req.Height, Sampler: req.Sampler, Scheduler: req.Scheduler,
		ClipSkip: req.ClipSkip, Batch: req.Batch,
		Init: req.Init, Mask: req.Mask, Strength: req.Strength,
		// LoRA/ControlNet names→paths are resolved downstream by buildRender
		// (parseLoras + resolveAuxRefs); pass them through verbatim here.
		LoRAs: req.LoRAs, ControlNet: req.ControlNet, Control: req.Control,
		ControlStrength: req.ControlStrength, Canny: req.Canny,
		Guidance: req.Guidance, FlowShift: req.FlowShift, SLGScale: req.SLGScale, ImgCFG: req.ImgCFG,
		Hires: req.Hires, HiresScale: req.HiresScale, HiresDenoise: req.HiresDenoise,
		HiresUpscaler: req.HiresUpscaler, HiresModel: hiresModel,
	}

	events := make(chan engine.Event, 8)
	done := make(chan struct{})
	go relayProgress(events, report, done)
	_, seed, err := a.re.Render(ctx, rr, events)
	close(events)
	<-done
	return seed, err
}

// mcpReadRefused judges the raw paths an MCP call names for the engine to
// read. LoRA and ControlNet references are installed names or raw paths
// (ADR-0006), and a hires model is an installed upscaler or a file; a raw path
// is read wherever it lies, so it must not be a credential or agent-control
// location, nor this server's config directory (organization ADR-021 §7;
// pathguard's Local policy, which follows links and refuses a NUL byte, which
// C would stop at). An installed name is skipped: the registry resolves it to
// the file it names, which is what is opened, and judging the name as a path
// would judge the server's working directory instead. The CLI and the GUI's
// serve loop are a person's own choice and are not judged.
func mcpReadRefused(reads workdir.Resolver, installed func(string) bool, loras []string, controlNet, hiresModel string) error {
	refs := make([]string, 0, len(loras)+2)
	for _, l := range loras {
		p, _, _ := strings.Cut(l, ":")
		refs = append(refs, p)
	}
	refs = append(refs, controlNet, hiresModel)
	for _, ref := range refs {
		if ref == "" || installed(ref) {
			continue
		}
		if _, why := reads.LocalPath(ref, ref); why != "" {
			return mcptool.Errorf(toolerr.CodePathNotAllowed, "%q is refused: %s", ref, why)
		}
	}
	return nil
}

// engineUpscaler adapts engine.Upscale to the tools.Upscaler interface: it
// resolves the requested upscaler model (an installed upscaler name, or a sane
// installed default when none is given), then streams progress to the tools
// report callback.
type engineUpscaler struct{}

func (u *engineUpscaler) Upscale(ctx context.Context, req tools.UpscaleRequest, report func(fraction float64, message string)) error {
	esrgan, err := resolveMCPUpscaler(req.Model)
	if err != nil {
		return err
	}

	// Embed a light metadata record (upscaler / factor / source) unless disabled,
	// mirroring the CLI `upscale` command.
	var meta []engine.PNGText
	if conf, cerr := config.Load(); cerr != nil || conf.EmbedMetadata() {
		meta = buildUpscaleMetadata(req.Model, esrgan, req.Scale, req.Input)
	}

	events := make(chan engine.Event, 8)
	done := make(chan struct{})
	go relayProgress(events, report, done)
	uerr := engine.Upscale(engine.UpscaleParams{
		InputPath:  req.Input,
		ESRGANPath: esrgan,
		OutputPath: req.Output,
		Factor:     req.Scale,
		Events:     events,
		Metadata:   meta,
	})
	close(events)
	<-done
	return uerr
}

// resolveMCPUpscaler resolves the upscaler model for an MCP upscale request. A
// named model must be an installed upscaler; when no name is given it picks the
// single installed upscaler, erroring (with pull guidance) if there are zero or
// several to choose from.
func resolveMCPUpscaler(name string) (string, error) {
	reg, err := store.Load()
	if err != nil {
		return "", mcptool.Errorf(toolerr.CodeRenderFailed, "load registry: %v", err)
	}
	if name != "" {
		im, ok := reg.Get(name)
		if !ok {
			return "", mcptool.Errorf(toolerr.CodeModelNotFound,
				"upscaler %q is not installed — the user pulls it with `image-forge models pull %s`", name, name)
		}
		if !im.IsUpscaler() {
			return "", mcptool.Errorf(toolerr.CodeInvalidArguments, "model %q is a diffusion model, not an upscaler", name)
		}
		return im.Path, nil
	}
	var found []store.InstalledModel
	for _, m := range reg.Models {
		if m.IsUpscaler() {
			found = append(found, m)
		}
	}
	switch len(found) {
	case 0:
		return "", mcptool.NewError(toolerr.CodeModelRequired,
			"no upscaler installed — the user pulls one with `image-forge models pull realesrgan-x4plus`, then pass its name as \"model\"")
	case 1:
		return found[0].Path, nil
	default:
		return "", mcptool.NewError(toolerr.CodeModelRequired,
			"multiple upscalers installed — pass one as \"model\" (call list_models scope=installed)")
	}
}

// ensureInstalled returns model_not_found when the named model is not in the
// registry, so the generate tool surfaces a precise, actionable code (rather
// than a generic render_failed) before any model load is attempted.
func ensureInstalled(name string) error {
	if name == "" {
		return nil // caller already guaranteed a model is set
	}
	reg, err := store.Load()
	if err != nil {
		return mcptool.Errorf(toolerr.CodeRenderFailed, "load registry: %v", err)
	}
	if _, ok := reg.Get(name); !ok {
		return mcptool.Errorf(toolerr.CodeModelNotFound,
			"model %q is not installed — call list_models (scope=installed); the user pulls catalog models with `image-forge models pull %s`", name, name)
	}
	return nil
}

// relayProgress hands the engine's events to a job's report until events is
// closed, then closes done. A load is reported as such, progress as the
// engine words it, and a written image as 1: the work is through. report may
// be nil; the events are drained either way, so the engine never blocks.
func relayProgress(events <-chan engine.Event, report func(float64, string), done chan<- struct{}) {
	defer close(done)
	for ev := range events {
		if report == nil {
			continue
		}
		switch ev.Kind {
		case "load":
			report(0, "loading model")
		case "progress":
			report(ev.Progress, ev.Message)
		case "done":
			report(1, "done")
		}
	}
}
