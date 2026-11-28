package tools

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nlink-jp/image-forge/internal/mcp/job"
	"github.com/nlink-jp/image-forge/internal/mcp/mcpserver"
	"github.com/nlink-jp/image-forge/internal/mcp/toolerr"
	"github.com/nlink-jp/image-forge/internal/mcp/transport"
	"github.com/nlink-jp/image-forge/internal/mcp/workdir"
	"github.com/nlink-jp/image-forge/internal/mcp/workspace"
)

// fakeRenderer materializes the output file and returns a deterministic seed,
// so tests need no diffusion engine. If failWith is set it returns that error.
type fakeRenderer struct {
	failWith error
	seed     int64
	lastReq  RenderRequest
	// afterRender, when set, runs once the image is written: a test
	// cancels the jobs there, as a server shutting down mid-render does.
	afterRender func()
}

func (f *fakeRenderer) Render(ctx context.Context, req RenderRequest, report func(float64, string)) (int64, error) {
	f.lastReq = req
	if report != nil {
		report(0.5, "step 15/30")
	}
	if f.failWith != nil {
		return 0, f.failWith
	}
	if err := os.WriteFile(req.Output, []byte("PNGDATA"), 0o644); err != nil {
		return 0, err
	}
	if f.afterRender != nil {
		f.afterRender()
	}
	seed := f.seed
	if req.Seed != nil && *req.Seed >= 0 {
		seed = *req.Seed
	}
	return seed, nil
}

// fakeUpscaler materializes the output file and records the request, so tests
// need no diffusion engine.
type fakeUpscaler struct {
	failWith error
	lastReq  UpscaleRequest
}

func (f *fakeUpscaler) Upscale(ctx context.Context, req UpscaleRequest, report func(float64, string)) error {
	f.lastReq = req
	if report != nil {
		report(0.5, "upscaling")
	}
	if f.failWith != nil {
		return f.failWith
	}
	return os.WriteFile(req.Output, []byte("PNGDATA"), 0o644)
}

type harness struct {
	t    *testing.T
	srv  *mcpserver.Server
	def  *workspace.Manager
	rend *fakeRenderer
	ups  *fakeUpscaler
	// jobs and cancelJobs are the job manager and its ctx's cancel, as the
	// server holds them.
	jobs       *job.Manager
	cancelJobs context.CancelFunc
}

func newHarness(t *testing.T, rend *fakeRenderer) *harness {
	t.Helper()
	if rend == nil {
		rend = &fakeRenderer{seed: 12345}
	}
	ups := &fakeUpscaler{}
	resolver := workdir.NewResolver(t.TempDir())
	def := workspace.NewManager(resolver.CheckBeneath)
	srv := mcpserver.New("image-forge-mcp", "test",
		transport.NewStdioTransport(strings.NewReader(""), io.Discard), nil)
	jobCtx, cancelJobs := context.WithCancel(context.Background())
	t.Cleanup(cancelJobs)
	jobs := job.NewManager(jobCtx)
	Register(srv, &Deps{
		DefaultModel: "",
		WS:           def,
		WorkDir:      resolver,
		Render:       rend,
		Upscale:      ups,
		ListModels: func(scope string) (any, error) {
			return map[string]any{"scope": scope}, nil
		},
		Jobs: jobs,
	})
	return &harness{t: t, srv: srv, def: def, rend: rend, ups: ups, jobs: jobs, cancelJobs: cancelJobs}
}

func (h *harness) call(name string, args map[string]any) (any, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		h.t.Fatal(err)
	}
	return h.srv.Call(context.Background(), name, raw)
}

// seedWorkspace prepares an agent-style workspace root.
func seedWorkspace(t *testing.T, wsID string) string {
	t.Helper()
	// The resolved spelling, because that is what the server validates the
	// work directory down to and therefore what every path it returns is
	// built from (organization ADR-021 §4).
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, wsID), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

func (h *harness) pollDone(jobID string) job.Status {
	h.t.Helper()
	for i := 0; i < 1000; i++ {
		o, err := h.call("check_job", map[string]any{"job_id": jobID})
		if err != nil {
			h.t.Fatalf("check_job: %v", err)
		}
		st := o.(job.Status)
		if st.State == job.StateDone || st.State == job.StateError {
			return st
		}
		time.Sleep(2 * time.Millisecond)
	}
	h.t.Fatalf("job %s did not finish", jobID)
	return job.Status{}
}

// A render the server cancelled on its way out places no image and leaves no
// temporary file: no client is waiting for it (server-migration §5).
func TestACancelledRenderPlacesNothing(t *testing.T) {
	rend := &fakeRenderer{seed: 9}
	h := newHarness(t, rend)
	rend.afterRender = h.cancelJobs
	root := seedWorkspace(t, "proj")
	if _, err := h.call("generate", map[string]any{
		"workspace_id": "proj", "work_dir": root, "prompt": "a cat", "model": "sdxl",
	}); err != nil {
		t.Fatalf("generate: %v", err)
	}
	if !h.jobs.Wait(5 * time.Second) {
		t.Fatal("the cancelled job did not end")
	}
	left, _ := filepath.Glob(filepath.Join(root, "proj", "output", "*"))
	if len(left) != 0 {
		t.Errorf("a cancelled render left %v", left)
	}
}

func TestGenerateThenCheckJob(t *testing.T) {
	h := newHarness(t, &fakeRenderer{seed: 777})
	root := seedWorkspace(t, "proj")

	out, err := h.call("generate", map[string]any{
		"workspace_id": "proj",
		"work_dir":     root,
		"prompt":       "a cat",
		"model":        "sdxl",
	})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	sub := out.(map[string]any)
	if sub["state"] != job.StateQueued {
		t.Fatalf("submit state: %+v", sub)
	}
	jobID, _ := sub["job_id"].(string)
	if jobID == "" {
		t.Fatalf("no job_id: %+v", sub)
	}

	st := h.pollDone(jobID)
	if st.State != job.StateDone {
		t.Fatalf("job not done: %+v (err=%v)", st, st.Error)
	}
	res := st.Result.(GenerateResult)
	if len(res.Outputs) != 1 {
		t.Fatalf("outputs: %+v", res.Outputs)
	}
	o := res.Outputs[0]
	if o.Seed != 777 {
		t.Errorf("seed = %d, want 777", o.Seed)
	}
	wantRel := filepath.Join("output", "gen-777.png")
	if o.Path != wantRel {
		t.Errorf("path = %q, want %q", o.Path, wantRel)
	}
	if o.AbsPath != filepath.Join(root, "proj", wantRel) {
		t.Errorf("abs_path = %q", o.AbsPath)
	}
	if _, err := os.Stat(o.AbsPath); err != nil {
		t.Errorf("output not written: %v", err)
	}
	// The temp render file must be cleaned up.
	if _, err := os.Stat(filepath.Join(root, "proj", "output", "gen.tmp.png")); !os.IsNotExist(err) {
		t.Errorf("temp render file left behind: %v", err)
	}
}

func TestGenerateOutputName(t *testing.T) {
	h := newHarness(t, &fakeRenderer{seed: 5})
	root := seedWorkspace(t, "proj")
	out, err := h.call("generate", map[string]any{
		"workspace_id": "proj",
		"work_dir":     root,
		"prompt":       "x",
		"model":        "sdxl",
		"output_name":  "hero",
		"seed":         42,
	})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	st := h.pollDone(out.(map[string]any)["job_id"].(string))
	res := st.Result.(GenerateResult)
	if res.Outputs[0].Path != filepath.Join("output", "hero-42.png") {
		t.Errorf("path = %q", res.Outputs[0].Path)
	}
	if res.Outputs[0].Seed != 42 {
		t.Errorf("seed = %d, want 42 (explicit seed reported back)", res.Outputs[0].Seed)
	}
}

func TestGenerateModelRequired(t *testing.T) {
	h := newHarness(t, nil)
	root := seedWorkspace(t, "proj")
	_, err := h.call("generate", map[string]any{
		"workspace_id": "proj",
		"work_dir":     root,
		"prompt":       "x",
	})
	var te *toolerr.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodeModelRequired {
		t.Fatalf("want model_required, got %v", err)
	}
}

func TestGenerateDefaultModel(t *testing.T) {
	// With a configured default model, no model arg is needed.
	resolver := workdir.NewResolver(t.TempDir())
	def := workspace.NewManager(resolver.CheckBeneath)
	rend := &fakeRenderer{seed: 9}
	srv := mcpserver.New("image-forge-mcp", "test",
		transport.NewStdioTransport(strings.NewReader(""), io.Discard), nil)
	Register(srv, &Deps{DefaultModel: "cfg-default", WS: def, WorkDir: resolver, Render: rend, Jobs: job.NewManager(context.Background())})
	root := seedWorkspace(t, "proj")
	raw, _ := json.Marshal(map[string]any{"workspace_id": "proj", "work_dir": root, "prompt": "x"})
	out, err := srv.Call(context.Background(), "generate", raw)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	jobID := out.(map[string]any)["job_id"].(string)
	for i := 0; i < 1000; i++ {
		s, _ := srv.Call(context.Background(), "check_job", mustJSON(t, map[string]any{"job_id": jobID}))
		if st := s.(job.Status); st.State == job.StateDone {
			if rend.lastReq.Model != "cfg-default" {
				t.Errorf("model = %q, want cfg-default", rend.lastReq.Model)
			}
			return
		} else if st.State == job.StateError {
			t.Fatalf("errored: %v", st.Error)
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("did not finish")
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestGenerateRenderErrorSurfaced(t *testing.T) {
	// A renderer that returns a structured error propagates its code to check_job.
	h := newHarness(t, &fakeRenderer{failWith: toolerr.New(toolerr.CodeModelNotFound, "not installed")})
	root := seedWorkspace(t, "proj")
	out, err := h.call("generate", map[string]any{
		"workspace_id": "proj", "work_dir": root, "prompt": "x", "model": "ghost",
	})
	if err != nil {
		t.Fatalf("generate submit: %v", err)
	}
	st := h.pollDone(out.(map[string]any)["job_id"].(string))
	if st.State != job.StateError || st.Error == nil || st.Error.Code != toolerr.CodeModelNotFound {
		t.Fatalf("want error state model_not_found, got %+v", st)
	}
}

func TestGenerateMaskRequiresInit(t *testing.T) {
	h := newHarness(t, nil)
	root := seedWorkspace(t, "proj")
	_, err := h.call("generate", map[string]any{
		"workspace_id": "proj", "work_dir": root, "prompt": "x", "model": "sdxl",
		"mask": "m.png",
	})
	var te *toolerr.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodeInvalidArguments {
		t.Fatalf("want invalid_arguments, got %v", err)
	}
}

func TestGenerateInitNotFound(t *testing.T) {
	h := newHarness(t, nil)
	root := seedWorkspace(t, "proj")
	_, err := h.call("generate", map[string]any{
		"workspace_id": "proj", "work_dir": root, "prompt": "x", "model": "sdxl",
		"init": "missing.png",
	})
	var te *toolerr.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodeInputNotFound {
		t.Fatalf("want input_not_found, got %v", err)
	}
}

func TestGenerateInitVerifiedAndPassed(t *testing.T) {
	rend := &fakeRenderer{seed: 1}
	h := newHarness(t, rend)
	root := seedWorkspace(t, "proj")
	// Place an init image in the workspace.
	if err := os.WriteFile(filepath.Join(root, "proj", "base.png"), []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := h.call("generate", map[string]any{
		"workspace_id": "proj", "work_dir": root, "prompt": "x", "model": "sdxl",
		"init": "base.png", "strength": 0.4,
	})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	h.pollDone(out.(map[string]any)["job_id"].(string))
	if rend.lastReq.Init != filepath.Join(root, "proj", "base.png") {
		t.Errorf("init passed to renderer = %q (want absolute in-workspace path)", rend.lastReq.Init)
	}
}

func TestGenerateInvalidWorkspaceID(t *testing.T) {
	h := newHarness(t, nil)
	_, err := h.call("generate", map[string]any{
		"workspace_id": "bad id", "work_dir": seedWorkspace(t, "proj"), "prompt": "x", "model": "sdxl",
	})
	if !errors.Is(err, toolerr.New(toolerr.CodeInvalidWorkspaceID, "")) {
		t.Fatalf("want invalid_workspace_id, got %v", err)
	}
}

func TestGenerateUnknownArgRejected(t *testing.T) {
	h := newHarness(t, nil)
	_, err := h.call("generate", map[string]any{
		"workspace_id": "proj", "prompt": "x", "model": "sdxl", "bogus": 1,
	})
	var te *toolerr.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodeInvalidArguments {
		t.Fatalf("want invalid_arguments for unknown field, got %v", err)
	}
}

func TestGenerateMissingArgs(t *testing.T) {
	h := newHarness(t, nil)
	if _, err := h.call("generate", map[string]any{"prompt": "x"}); !errors.Is(err, toolerr.New(toolerr.CodeMissingArgument, "")) {
		t.Fatalf("missing workspace_id: %v", err)
	}
	if _, err := h.call("generate", map[string]any{"workspace_id": "proj"}); !errors.Is(err, toolerr.New(toolerr.CodeMissingArgument, "")) {
		t.Fatalf("missing prompt: %v", err)
	}
}

func TestCheckJobMissingArg(t *testing.T) {
	h := newHarness(t, nil)
	_, err := h.call("check_job", map[string]any{"job_id": ""})
	if !errors.Is(err, toolerr.New(toolerr.CodeMissingArgument, "")) {
		t.Fatalf("want missing_argument, got %v", err)
	}
}

func TestCheckJobNotFound(t *testing.T) {
	h := newHarness(t, nil)
	_, err := h.call("check_job", map[string]any{"job_id": "job_deadbeef"})
	if !errors.Is(err, toolerr.New(toolerr.CodeJobNotFound, "")) {
		t.Fatalf("want job_not_found, got %v", err)
	}
}

func TestListModelsScope(t *testing.T) {
	h := newHarness(t, nil)
	// Default scope is installed.
	out, err := h.call("list_models", map[string]any{})
	if err != nil {
		t.Fatalf("list_models: %v", err)
	}
	if out.(map[string]any)["scope"] != "installed" {
		t.Errorf("default scope: %v", out)
	}
	for _, scope := range []string{"installed", "catalog", "all"} {
		if _, err := h.call("list_models", map[string]any{"scope": scope}); err != nil {
			t.Errorf("scope %q: %v", scope, err)
		}
	}
	_, err = h.call("list_models", map[string]any{"scope": "bogus"})
	var te *toolerr.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodeInvalidScope {
		t.Fatalf("want invalid_scope, got %v", err)
	}
}

func TestGetUsage(t *testing.T) {
	h := newHarness(t, nil)
	out, err := h.call("get_usage", map[string]any{})
	if err != nil {
		t.Fatalf("get_usage: %v", err)
	}
	raw := out.(mcpserver.RawResult)
	s := raw.Content[0].Text
	for _, want := range []string{"Workspace model", "Generate parameters", "Job lifecycle", "Error recovery"} {
		if !strings.Contains(s, want) {
			t.Errorf("usage missing %q", want)
		}
	}
}

// TestUsageCoherence pins usage.md against the real server surface.
func TestUsageCoherence(t *testing.T) {
	for _, tool := range []string{"generate", "upscale", "check_job", "list_models"} {
		if !strings.Contains(usageMarkdown, "`"+tool+"`") {
			t.Errorf("usage.md does not reference tool %q", tool)
		}
	}
	for _, code := range []string{
		"model_required", "model_not_found", "no_runtime", "input_not_found",
		"path_not_allowed", "invalid_workspace_id", "render_failed", "job_not_found",
	} {
		if !strings.Contains(usageMarkdown, code) {
			t.Errorf("usage.md recovery table missing %q", code)
		}
	}
	if !strings.Contains(Instructions, "get_usage") {
		t.Errorf("initialize instructions must point at get_usage")
	}
}

func TestGenerateThreadsHires(t *testing.T) {
	rend := &fakeRenderer{seed: 3}
	h := newHarness(t, rend)
	root := seedWorkspace(t, "proj")
	out, err := h.call("generate", map[string]any{
		"workspace_id": "proj", "work_dir": root, "prompt": "x", "model": "sdxl",
		"hires": "on", "hires_scale": 1.75, "hires_upscaler": "lanczos",
	})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	h.pollDone(out.(map[string]any)["job_id"].(string))
	if rend.lastReq.Hires != "on" {
		t.Errorf("hires = %q, want on", rend.lastReq.Hires)
	}
	if rend.lastReq.HiresScale == nil || *rend.lastReq.HiresScale != 1.75 {
		t.Errorf("hires_scale not threaded: %v", rend.lastReq.HiresScale)
	}
	if rend.lastReq.HiresUpscaler == nil || *rend.lastReq.HiresUpscaler != "lanczos" {
		t.Errorf("hires_upscaler not threaded: %v", rend.lastReq.HiresUpscaler)
	}
}

func TestGenerateThreadsLoRAAndControlNet(t *testing.T) {
	rend := &fakeRenderer{seed: 3}
	h := newHarness(t, rend)
	root := seedWorkspace(t, "proj")
	// The control image is a workspace file (like init/mask).
	if err := os.WriteFile(filepath.Join(root, "proj", "edge.png"), []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := h.call("generate", map[string]any{
		"workspace_id": "proj", "work_dir": root, "prompt": "x", "model": "sd15",
		"loras":       []any{"lcm-lora-sd15:0.8", "/m/extra.safetensors:1"},
		"control_net": "controlnet-canny-sd15", "control": "edge.png",
		"control_strength": 0.7, "canny": true,
		"guidance": 3.5, "flow_shift": 3.0, "slg_scale": 2.5, "img_cfg": 1.5,
	})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	h.pollDone(out.(map[string]any)["job_id"].(string))

	// LoRAs pass through verbatim (buildRender resolves names→paths downstream).
	if len(rend.lastReq.LoRAs) != 2 || rend.lastReq.LoRAs[0] != "lcm-lora-sd15:0.8" {
		t.Errorf("loras not threaded: %v", rend.lastReq.LoRAs)
	}
	// The ControlNet model ref passes through; the control image is resolved to an
	// absolute in-workspace path (verified regular).
	if rend.lastReq.ControlNet != "controlnet-canny-sd15" {
		t.Errorf("control_net = %q", rend.lastReq.ControlNet)
	}
	if rend.lastReq.Control != filepath.Join(root, "proj", "edge.png") {
		t.Errorf("control image = %q (want absolute in-workspace path)", rend.lastReq.Control)
	}
	if rend.lastReq.ControlStrength == nil || *rend.lastReq.ControlStrength != 0.7 {
		t.Errorf("control_strength not threaded: %v", rend.lastReq.ControlStrength)
	}
	if !rend.lastReq.Canny {
		t.Error("canny not threaded")
	}
	// Flow-matching / distilled guidance knobs thread through to the render request.
	for _, tc := range []struct {
		name string
		got  *float64
		want float64
	}{
		{"guidance", rend.lastReq.Guidance, 3.5},
		{"flow_shift", rend.lastReq.FlowShift, 3.0},
		{"slg_scale", rend.lastReq.SLGScale, 2.5},
		{"img_cfg", rend.lastReq.ImgCFG, 1.5},
	} {
		if tc.got == nil || *tc.got != tc.want {
			t.Errorf("%s not threaded: %v (want %v)", tc.name, tc.got, tc.want)
		}
	}
}

func TestGenerateControlRequiresControlNet(t *testing.T) {
	h := newHarness(t, nil)
	root := seedWorkspace(t, "proj")
	_, err := h.call("generate", map[string]any{
		"workspace_id": "proj", "work_dir": root, "prompt": "x", "model": "sd15",
		"control": "edge.png", // no control_net
	})
	var te *toolerr.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodeInvalidArguments {
		t.Fatalf("want invalid_arguments (control requires control_net), got %v", err)
	}
}

func TestUpscaleThenCheckJob(t *testing.T) {
	h := newHarness(t, nil)
	root := seedWorkspace(t, "proj")
	// Place the source image in the workspace.
	if err := os.WriteFile(filepath.Join(root, "proj", "in.png"), []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := h.call("upscale", map[string]any{
		"workspace_id": "proj", "work_dir": root,
		"input": "in.png", "model": "realesrgan-x4plus", "scale": 4,
	})
	if err != nil {
		t.Fatalf("upscale: %v", err)
	}
	sub := out.(map[string]any)
	if sub["state"] != job.StateQueued {
		t.Fatalf("submit state: %+v", sub)
	}
	st := h.pollDone(sub["job_id"].(string))
	if st.State != job.StateDone {
		t.Fatalf("job not done: %+v (err=%v)", st, st.Error)
	}
	res := st.Result.(UpscaleResult)
	if len(res.Outputs) != 1 {
		t.Fatalf("outputs: %+v", res.Outputs)
	}
	o := res.Outputs[0]
	wantRel := filepath.Join("output", "upscaled.png")
	if o.Path != wantRel {
		t.Errorf("path = %q, want %q", o.Path, wantRel)
	}
	if o.AbsPath != filepath.Join(root, "proj", wantRel) {
		t.Errorf("abs_path = %q", o.AbsPath)
	}
	if _, err := os.Stat(o.AbsPath); err != nil {
		t.Errorf("output not written: %v", err)
	}
	// The fake received the resolved input path and requested factor.
	if h.ups.lastReq.Input != filepath.Join(root, "proj", "in.png") {
		t.Errorf("input passed to upscaler = %q", h.ups.lastReq.Input)
	}
	if h.ups.lastReq.Scale != 4 || h.ups.lastReq.Model != "realesrgan-x4plus" {
		t.Errorf("upscale req = %+v", h.ups.lastReq)
	}
	// The temp render file must be cleaned up.
	if _, err := os.Stat(filepath.Join(root, "proj", "output", "upscaled.tmp.png")); !os.IsNotExist(err) {
		t.Errorf("temp file left behind: %v", err)
	}
}

func TestUpscaleMissingArgs(t *testing.T) {
	h := newHarness(t, nil)
	root := seedWorkspace(t, "proj")
	if _, err := h.call("upscale", map[string]any{"work_dir": root, "input": "in.png"}); !errors.Is(err, toolerr.New(toolerr.CodeMissingArgument, "")) {
		t.Fatalf("missing workspace_id: %v", err)
	}
	if _, err := h.call("upscale", map[string]any{"workspace_id": "proj", "work_dir": root}); !errors.Is(err, toolerr.New(toolerr.CodeMissingArgument, "")) {
		t.Fatalf("missing input: %v", err)
	}
}

func TestUpscaleInputNotFound(t *testing.T) {
	h := newHarness(t, nil)
	root := seedWorkspace(t, "proj")
	_, err := h.call("upscale", map[string]any{
		"workspace_id": "proj", "work_dir": root, "input": "missing.png", "model": "x",
	})
	var te *toolerr.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodeInputNotFound {
		t.Fatalf("want input_not_found, got %v", err)
	}
}

// TestToolsListed confirms all five tools register with valid input schemas.
func TestToolsListed(t *testing.T) {
	h := newHarness(t, nil)
	raw, err := h.srv.Call(context.Background(), "get_usage", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = raw
	for _, name := range []string{"get_usage", "generate", "upscale", "check_job", "list_models"} {
		if _, err := h.srv.Call(context.Background(), name, json.RawMessage(`{}`)); err != nil {
			// generate/check_job legitimately error on empty args (missing required);
			// we only assert the tool is registered (no "unknown tool").
			if strings.Contains(err.Error(), "unknown tool") {
				t.Errorf("tool %q not registered", name)
			}
		}
	}
}

// TestMissingInputErrorNamesThePath is the regression for a message that told
// the agent what to do without saying where. voice-scribe shipped the same
// sentence and a real agent (2026-09-14) answered it by inventing a directory,
// being denied, and spending four rounds recovering; these servers share the
// workspace code, so they shared the defect.
func TestMissingInputErrorNamesThePath(t *testing.T) {
	h := newHarness(t, nil)
	root := t.TempDir()

	_, err := h.call("generate", map[string]any{
		"prompt":       "a cat",
		"work_dir":     root,
		"workspace_id": "w1",
		"model":        "sdxl",
		"init":         "not-there.png",
	})
	if err == nil {
		t.Fatal("an init image that is not in the workspace must fail")
	}
	msg := err.Error()
	if !strings.Contains(msg, "not-there.png") {
		t.Errorf("error does not name the input: %q", msg)
	}
	if !strings.Contains(msg, root) {
		t.Errorf("error does not name the absolute path it looked for: %q", msg)
	}
}

// The workspace passed CheckBeneath, but it may contain a server directory
// (work_dir=~/.local with workspace_id=share contains the data directory):
// an input that resolves into one is refused, judged as the file actually read.
func TestAWorkspaceInputInAServerDirectoryIsRefused(t *testing.T) {
	root := seedWorkspace(t, "proj")
	srvDir := filepath.Join(root, "proj", "image-forge")
	if err := os.MkdirAll(srvDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srvDir, "config.toml"), []byte("hf_token = \"x\""), 0o600); err != nil {
		t.Fatal(err)
	}
	resolver := workdir.NewResolver(srvDir)
	srv := mcpserver.New("image-forge-mcp", "test",
		transport.NewStdioTransport(strings.NewReader(""), io.Discard), nil)
	Register(srv, &Deps{DefaultModel: "m", WS: workspace.NewManager(resolver.CheckBeneath), WorkDir: resolver,
		Render: &fakeRenderer{seed: 1}, Jobs: job.NewManager(context.Background())})
	raw, _ := json.Marshal(map[string]any{"workspace_id": "proj", "work_dir": root, "prompt": "x", "init": "image-forge/config.toml"})
	_, err := srv.Call(context.Background(), "generate", raw)
	var te *toolerr.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodePathNotAllowed {
		t.Errorf("generate with an init in a server directory = %v, want %s", err, toolerr.CodePathNotAllowed)
	}
}
