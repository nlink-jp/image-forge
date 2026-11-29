package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/mcp/client"
	"github.com/nlink-jp/mcptool/job"
	"github.com/nlink-jp/mcptool/tooltest"
	"github.com/nlink-jp/mcptool/workdir"
	"github.com/nlink-jp/pathguard"
	pgwd "github.com/nlink-jp/pathguard/workdir"

	"github.com/nlink-jp/image-forge/internal/engine"
	"github.com/nlink-jp/image-forge/internal/mcp/toolerr"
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
	// failAfterWrite fails the render once its images are written, as an
	// engine that fails part-way does.
	failAfterWrite error
	// unreadable, when > 0, makes image unreadable-1 of a batch a directory,
	// so placing it fails after the images before it were placed.
	unreadable int
}

func (f *fakeRenderer) Render(ctx context.Context, req RenderRequest, report func(float64, string)) (int64, error) {
	f.lastReq = req
	if report != nil {
		report(0.5, "step 15/30")
	}
	if f.failWith != nil {
		return 0, f.failWith
	}
	// The engine's names: req.Output for one image, <base>-<i><ext> for a
	// batch (engine/output.go).
	n := 1
	if req.Batch != nil && *req.Batch > 1 {
		n = *req.Batch
	}
	for i := 0; i < n; i++ {
		out := req.Output
		if n > 1 {
			ext := filepath.Ext(out)
			out = fmt.Sprintf("%s-%d%s", strings.TrimSuffix(out, ext), i, ext)
		}
		if f.unreadable == i+1 {
			if err := os.Mkdir(out, 0o755); err != nil {
				return 0, err
			}
			continue
		}
		if err := os.WriteFile(out, []byte(fmt.Sprintf("PNGDATA-%d", i)), 0o644); err != nil {
			return 0, err
		}
	}
	if f.afterRender != nil {
		f.afterRender()
	}
	if f.failAfterWrite != nil {
		return 0, f.failAfterWrite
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
	// afterUpscale, like fakeRenderer.afterRender, runs once the file is
	// written.
	afterUpscale func()
	// failAfterWrite fails once the file is written.
	failAfterWrite error
}

func (f *fakeUpscaler) Upscale(ctx context.Context, req UpscaleRequest, report func(float64, string)) error {
	f.lastReq = req
	if report != nil {
		report(0.5, "upscaling")
	}
	if f.failWith != nil {
		return f.failWith
	}
	if err := os.WriteFile(req.Output, []byte("PNGDATA"), 0o644); err != nil {
		return err
	}
	if f.afterUpscale != nil {
		f.afterUpscale()
	}
	return f.failAfterWrite
}

type harness struct {
	t    *testing.T
	ms   *mcptool.Server
	cl   *client.Client
	def  *workspace.Manager
	rend *fakeRenderer
	ups  *fakeUpscaler
	// jobs is the job manager, as the server holds it; Stop is what the
	// server does on its way out.
	jobs *job.Manager[Progress]
}

func newHarness(t *testing.T, rend *fakeRenderer) *harness {
	t.Helper()
	return newHarnessWith(t, rend, nil)
}

// newHarnessWith is newHarness with the deps changed by edit before the
// server is built (a server is served once).
func newHarnessWith(t *testing.T, rend *fakeRenderer, edit func(*Deps)) *harness {
	t.Helper()
	if rend == nil {
		rend = &fakeRenderer{seed: 12345}
	}
	ups := &fakeUpscaler{}
	resolver := testResolver(t.TempDir())
	def := workspace.NewManager(resolver.CheckBeneath)
	d := &Deps{
		DefaultModel: "",
		WS:           def,
		WorkDir:      resolver,
		Render:       rend,
		Upscale:      ups,
		ListModels: func(scope string) (any, error) {
			return map[string]any{"scope": scope}, nil
		},
		Jobs: NewJobs(),
	}
	if edit != nil {
		edit(d)
	}
	ms, cl := serveTools(t, d)
	return &harness{t: t, ms: ms, cl: cl, def: d.WS, rend: rend, ups: ups, jobs: d.Jobs}
}

// testResolver protects dir as the server's own directory.
func testResolver(dir string) workdir.Resolver {
	return workdir.New(pgwd.Options{Protected: []pathguard.Place{pathguard.ServerDir(dir, "")}})
}

// serveTools registers every tool over d and opens the server with a client.
func serveTools(t *testing.T, d *Deps) (*mcptool.Server, *client.Client) {
	t.Helper()
	if d.Jobs == nil {
		d.Jobs = NewJobs()
	}
	t.Cleanup(d.Jobs.Stop)
	ms := buildServer(t, d)
	return ms, tooltest.Open(t, func(testing.TB) *mcptool.Server { return ms })
}

// buildServer registers every tool over d. A server is served once, so each
// open builds its own.
func buildServer(t testing.TB, d *Deps) *mcptool.Server {
	t.Helper()
	ms, err := mcptool.New(mcptool.Info{Name: "image-forge-mcp", Version: "test", Instructions: Instructions}, mcptool.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := Register(ms, d); err != nil {
		t.Fatal(err)
	}
	return ms
}

// callOn calls the tool through the protocol. It returns the answer's JSON
// value (or its text, when the answer is not JSON) or the structured tool
// error.
func callOn(t testing.TB, cl *client.Client, name string, raw json.RawMessage, meta map[string]any) (any, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := cl.CallTool(ctx, name, raw, meta)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if e, ok := tooltest.ToolError(res); ok {
		return nil, e
	}
	var block struct{ Text string }
	if len(res.Content) != 1 || json.Unmarshal(res.Content[0], &block) != nil {
		t.Fatalf("%s: content %s", name, res.Content)
	}
	var v any
	if json.Unmarshal([]byte(block.Text), &v) != nil {
		return block.Text, nil
	}
	return v, nil
}

func (h *harness) call(name string, args map[string]any) (any, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		h.t.Fatal(err)
	}
	return callOn(h.t, h.cl, name, raw, nil)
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

func (h *harness) pollDone(jobID string) Status {
	h.t.Helper()
	// check_job's answer, read in process so its result keeps its Go type.
	for i := 0; i < 1000; i++ {
		snap, ok := h.jobs.Get(jobID)
		if !ok {
			h.t.Fatalf("check_job: job %s not found", jobID)
		}
		if st := statusOf(snap); st.State == "done" || st.State == "failed" || st.State == "cancelled" {
			return st
		}
		time.Sleep(2 * time.Millisecond)
	}
	h.t.Fatalf("job %s did not finish", jobID)
	return Status{}
}

// A render the server cancelled on its way out places no image and leaves no
// temporary file: no client is waiting for it (server-migration §5).
func TestACancelledRenderPlacesNothing(t *testing.T) {
	rend := &fakeRenderer{seed: 9}
	h := newHarness(t, rend)
	rend.afterRender = h.jobs.Stop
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

// A render that fails after the engine wrote its images leaves nothing: no
// image, no temporary file, no scratch directory.
func TestARenderThatFailsAfterWritingLeavesNothing(t *testing.T) {
	h := newHarness(t, &fakeRenderer{seed: 9, failAfterWrite: errors.New("sdcpp: generation failed")})
	root := seedWorkspace(t, "proj")
	out, err := h.call("generate", map[string]any{
		"workspace_id": "proj", "work_dir": root, "prompt": "a cat", "model": "sdxl", "batch": 3,
	})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if st := h.pollDone(out.(map[string]any)["job_id"].(string)); st.State != "failed" || st.Error.Code != toolerr.CodeRenderFailed {
		t.Fatalf("got %+v, want failed render_failed", st)
	}
	if left, _ := os.ReadDir(filepath.Join(root, "proj", "output")); len(left) != 0 {
		t.Errorf("a failed render left %v", left)
	}
}

// A batch the engine left an image short of places none of them: every
// image is read before any is placed, and the job reports no output.
func TestABatchWithAnUnreadableImagePlacesNone(t *testing.T) {
	h := newHarness(t, &fakeRenderer{seed: 9, unreadable: 2})
	root := seedWorkspace(t, "proj")
	out, err := h.call("generate", map[string]any{
		"workspace_id": "proj", "work_dir": root, "prompt": "a cat", "model": "sdxl", "batch": 3,
	})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if st := h.pollDone(out.(map[string]any)["job_id"].(string)); st.State != "failed" {
		t.Fatalf("got %+v, want failed", st)
	}
	if left, _ := os.ReadDir(filepath.Join(root, "proj", "output")); len(left) != 0 {
		t.Errorf("a batch that failed while placing left %v", left)
	}
}

// An upscale that fails after the engine wrote its file leaves nothing.
func TestAnUpscaleThatFailsAfterWritingLeavesNothing(t *testing.T) {
	h := newHarness(t, nil)
	h.ups.failAfterWrite = errors.New("esrgan: failed")
	root := seedWorkspace(t, "proj")
	if err := os.WriteFile(filepath.Join(root, "proj", "in.png"), []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := h.call("upscale", map[string]any{"workspace_id": "proj", "work_dir": root, "input": "in.png", "model": "x"})
	if err != nil {
		t.Fatalf("upscale: %v", err)
	}
	if st := h.pollDone(out.(map[string]any)["job_id"].(string)); st.State != "failed" {
		t.Fatalf("got %+v, want failed", st)
	}
	if left, _ := os.ReadDir(filepath.Join(root, "proj", "output")); len(left) != 0 {
		t.Errorf("a failed upscale left %v", left)
	}
}

// A batch cancelled while it rendered leaves none of its images either.
func TestACancelledBatchPlacesNothing(t *testing.T) {
	rend := &fakeRenderer{seed: 9}
	h := newHarness(t, rend)
	rend.afterRender = h.jobs.Stop
	root := seedWorkspace(t, "proj")
	if _, err := h.call("generate", map[string]any{
		"workspace_id": "proj", "work_dir": root, "prompt": "a cat", "model": "sdxl", "batch": 3,
	}); err != nil {
		t.Fatalf("generate: %v", err)
	}
	if !h.jobs.Wait(5 * time.Second) {
		t.Fatal("the cancelled job did not end")
	}
	if left, _ := filepath.Glob(filepath.Join(root, "proj", "output", "*")); len(left) != 0 {
		t.Errorf("a cancelled batch left %v", left)
	}
}

// An upscale the server cancelled on its way out places no image either, and
// leaves no temporary file.
func TestACancelledUpscalePlacesNothing(t *testing.T) {
	h := newHarness(t, nil)
	h.ups.afterUpscale = h.jobs.Stop
	root := seedWorkspace(t, "proj")
	if err := os.WriteFile(filepath.Join(root, "proj", "in.png"), []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := h.call("upscale", map[string]any{
		"workspace_id": "proj", "work_dir": root, "input": "in.png", "model": "realesrgan-x4plus",
	}); err != nil {
		t.Fatalf("upscale: %v", err)
	}
	if !h.jobs.Wait(5 * time.Second) {
		t.Fatal("the cancelled job did not end")
	}
	if left, _ := filepath.Glob(filepath.Join(root, "proj", "output", "*")); len(left) != 0 {
		t.Errorf("a cancelled upscale left %v", left)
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
	if sub["state"] != "queued" {
		t.Fatalf("submit state: %+v", sub)
	}
	jobID, _ := sub["job_id"].(string)
	if jobID == "" {
		t.Fatalf("no job_id: %+v", sub)
	}

	st := h.pollDone(jobID)
	if st.State != "done" {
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
	var te *mcptool.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodeModelRequired {
		t.Fatalf("want model_required, got %v", err)
	}
}

func TestGenerateDefaultModel(t *testing.T) {
	// With a configured default model, no model arg is needed.
	rend := &fakeRenderer{seed: 9}
	h := newHarnessWith(t, rend, func(d *Deps) { d.DefaultModel = "cfg-default" })
	root := seedWorkspace(t, "proj")
	out, err := h.call("generate", map[string]any{"workspace_id": "proj", "work_dir": root, "prompt": "x"})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	st := h.pollDone(out.(map[string]any)["job_id"].(string))
	if st.State != "done" {
		t.Fatalf("errored: %v", st.Error)
	}
	if rend.lastReq.Model != "cfg-default" {
		t.Errorf("model = %q, want cfg-default", rend.lastReq.Model)
	}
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
	h := newHarness(t, &fakeRenderer{failWith: mcptool.NewError(toolerr.CodeModelNotFound, "not installed")})
	root := seedWorkspace(t, "proj")
	out, err := h.call("generate", map[string]any{
		"workspace_id": "proj", "work_dir": root, "prompt": "x", "model": "ghost",
	})
	if err != nil {
		t.Fatalf("generate submit: %v", err)
	}
	st := h.pollDone(out.(map[string]any)["job_id"].(string))
	if st.State != "failed" || st.Error == nil || st.Error.Code != toolerr.CodeModelNotFound {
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
	var te *mcptool.Error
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
	var te *mcptool.Error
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
	if !errors.Is(err, mcptool.NewError(toolerr.CodeInvalidWorkspaceID, "")) {
		t.Fatalf("want invalid_workspace_id, got %v", err)
	}
}

func TestGenerateUnknownArgRejected(t *testing.T) {
	h := newHarness(t, nil)
	_, err := h.call("generate", map[string]any{
		"workspace_id": "proj", "prompt": "x", "model": "sdxl", "bogus": 1,
	})
	var te *mcptool.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodeInvalidArguments {
		t.Fatalf("want invalid_arguments for unknown field, got %v", err)
	}
}

func TestGenerateMissingArgs(t *testing.T) {
	h := newHarness(t, nil)
	if _, err := h.call("generate", map[string]any{"prompt": "x"}); !errors.Is(err, mcptool.NewError(toolerr.CodeMissingArgument, "")) {
		t.Fatalf("missing workspace_id: %v", err)
	}
	if _, err := h.call("generate", map[string]any{"workspace_id": "proj"}); !errors.Is(err, mcptool.NewError(toolerr.CodeMissingArgument, "")) {
		t.Fatalf("missing prompt: %v", err)
	}
}

// A job_id left out is missing_argument; an empty one is an argument error
// naming it (ADR-0013).
func TestCheckJobMissingArg(t *testing.T) {
	h := newHarness(t, nil)
	var te *mcptool.Error
	if _, err := h.call("check_job", map[string]any{}); !errors.As(err, &te) || te.Code != toolerr.CodeMissingArgument || te.Details["argument"] != "job_id" {
		t.Errorf("left out: %v, want missing_argument naming job_id", err)
	}
	if _, err := h.call("check_job", map[string]any{"job_id": ""}); !errors.As(err, &te) || te.Code != toolerr.CodeInvalidArguments || te.Details["argument"] != "job_id" {
		t.Errorf("empty: %v, want invalid_arguments naming job_id", err)
	}
}

func TestCheckJobNotFound(t *testing.T) {
	h := newHarness(t, nil)
	_, err := h.call("check_job", map[string]any{"job_id": "job_deadbeef"})
	if !errors.Is(err, mcptool.NewError(toolerr.CodeJobNotFound, "")) {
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
	var te *mcptool.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodeInvalidArguments || te.Details["argument"] != "scope" {
		t.Fatalf("want invalid_arguments naming scope, got %v", err)
	}
}

func TestGetUsage(t *testing.T) {
	h := newHarness(t, nil)
	out, err := h.call("get_usage", map[string]any{})
	if err != nil {
		t.Fatalf("get_usage: %v", err)
	}
	s, _ := out.(string)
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
	var te *mcptool.Error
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
	if sub["state"] != "queued" {
		t.Fatalf("submit state: %+v", sub)
	}
	st := h.pollDone(sub["job_id"].(string))
	if st.State != "done" {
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
	if _, err := h.call("upscale", map[string]any{"work_dir": root, "input": "in.png"}); !errors.Is(err, mcptool.NewError(toolerr.CodeMissingArgument, "")) {
		t.Fatalf("missing workspace_id: %v", err)
	}
	if _, err := h.call("upscale", map[string]any{"workspace_id": "proj", "work_dir": root}); !errors.Is(err, mcptool.NewError(toolerr.CodeMissingArgument, "")) {
		t.Fatalf("missing input: %v", err)
	}
}

func TestUpscaleInputNotFound(t *testing.T) {
	h := newHarness(t, nil)
	root := seedWorkspace(t, "proj")
	_, err := h.call("upscale", map[string]any{
		"workspace_id": "proj", "work_dir": root, "input": "missing.png", "model": "x",
	})
	var te *mcptool.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodeInputNotFound {
		t.Fatalf("want input_not_found, got %v", err)
	}
}

// TestToolsListed confirms all five tools register, in order.
func TestToolsListed(t *testing.T) {
	var got []string
	for _, tl := range newHarness(t, nil).ms.Tools() {
		got = append(got, tl.Name)
	}
	if strings.Join(got, ",") != "get_usage,generate,upscale,check_job,list_models" {
		t.Errorf("tools = %v", got)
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
	resolver := testResolver(srvDir)
	_, cl := serveTools(t, &Deps{DefaultModel: "m", WS: workspace.NewManager(resolver.CheckBeneath), WorkDir: resolver,
		Render: &fakeRenderer{seed: 1}})
	raw, _ := json.Marshal(map[string]any{"workspace_id": "proj", "work_dir": root, "prompt": "x", "init": "image-forge/config.toml"})
	_, err := callOn(t, cl, "generate", raw, nil)
	var te *mcptool.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodePathNotAllowed {
		t.Fatalf("generate with an init in a server directory = %v, want %s", err, toolerr.CodePathNotAllowed)
	}
	// The refusal names the input as given and says why: pathguard's reason
	// is carried, not dropped.
	const lead = `"image-forge/config.toml" is refused: `
	if !strings.HasPrefix(te.Message, lead) || len(te.Message) == len(lead) {
		t.Errorf("message = %q, want %s<pathguard's reason>", te.Message, lead)
	}

	// upscale reads its input through the same judgement.
	_, cl = serveTools(t, &Deps{WS: workspace.NewManager(resolver.CheckBeneath), WorkDir: resolver, Upscale: &fakeUpscaler{}})
	raw, _ = json.Marshal(map[string]any{"workspace_id": "proj", "work_dir": root, "input": "image-forge/config.toml", "model": "x"})
	_, err = callOn(t, cl, "upscale", raw, nil)
	if !errors.As(err, &te) || te.Code != toolerr.CodePathNotAllowed || !strings.HasPrefix(te.Message, lead) {
		t.Errorf("upscale of an input in a server directory = %v, want %s naming it", err, toolerr.CodePathNotAllowed)
	}
}

// upscale refuses an empty or malformed argument before anything is queued,
// naming the argument.
func TestUpscaleRefusesEmptyAndMalformedArguments(t *testing.T) {
	h := newHarness(t, nil)
	root := seedWorkspace(t, "proj")
	for _, c := range []struct {
		arg  string
		args map[string]any
	}{
		{"workspace_id", map[string]any{"workspace_id": "", "work_dir": root, "input": "in.png"}},
		{"input", map[string]any{"workspace_id": "proj", "work_dir": root, "input": ""}},
		{"output_name", map[string]any{"workspace_id": "proj", "work_dir": root, "input": "in.png", "output_name": "../up"}},
		{"output_name", map[string]any{"workspace_id": "proj", "work_dir": root, "input": "in.png", "output_name": "a/b"}},
	} {
		_, err := h.call("upscale", c.args)
		var te *mcptool.Error
		if !errors.As(err, &te) || te.Code != toolerr.CodeInvalidArguments || te.Details["argument"] != c.arg {
			t.Errorf("%v: err = %v, want invalid_arguments naming %s", c.args, err, c.arg)
		}
	}
}

// An upscale that fails says why in check_job's code: a code of its own is
// kept, a build without the runtime is no_runtime, anything else is
// render_failed.
func TestUpscaleErrorsAreMapped(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{mcptool.NewError(toolerr.CodeModelNotFound, "not installed"), toolerr.CodeModelNotFound},
		{fmt.Errorf("open: %w", engine.ErrNoRuntime), toolerr.CodeNoRuntime},
		{errors.New("esrgan: out of memory"), toolerr.CodeRenderFailed},
	} {
		h := newHarness(t, nil)
		h.ups.failWith = c.err
		root := seedWorkspace(t, "proj")
		if err := os.WriteFile(filepath.Join(root, "proj", "in.png"), []byte("img"), 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := h.call("upscale", map[string]any{"workspace_id": "proj", "work_dir": root, "input": "in.png", "model": "x"})
		if err != nil {
			t.Fatalf("upscale submit: %v", err)
		}
		st := h.pollDone(out.(map[string]any)["job_id"].(string))
		if st.State != "failed" || st.Error == nil || st.Error.Code != c.want {
			t.Errorf("%v: got %+v, want failed %s", c.err, st, c.want)
		}
		if left, _ := filepath.Glob(filepath.Join(root, "proj", "output", "*")); len(left) != 0 {
			t.Errorf("%v: a failed upscale left %v", c.err, left)
		}
	}
}

// A batch places one image per seed, base..base+N-1, each read from the name
// the engine wrote it under; no temporary file is left (it used to read a
// name the engine never writes for a batch, and fail).
func TestGenerateBatchPlacesEveryImage(t *testing.T) {
	h := newHarness(t, &fakeRenderer{seed: 100})
	root := seedWorkspace(t, "proj")
	out, err := h.call("generate", map[string]any{
		"workspace_id": "proj", "work_dir": root, "prompt": "x", "model": "sdxl", "batch": 3, "output_name": "cat",
	})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	st := h.pollDone(out.(map[string]any)["job_id"].(string))
	if st.State != "done" {
		t.Fatalf("state %s: %v", st.State, st.Error)
	}
	res := st.Result.(GenerateResult)
	if len(res.Outputs) != 3 {
		t.Fatalf("outputs = %+v", res.Outputs)
	}
	for i, o := range res.Outputs {
		if o.Seed != int64(100+i) || o.Path != filepath.Join("output", fmt.Sprintf("cat-%d.png", 100+i)) {
			t.Errorf("output %d = %+v", i, o)
		}
		if b, err := os.ReadFile(filepath.Join(root, "proj", o.Path)); err != nil || string(b) != fmt.Sprintf("PNGDATA-%d", i) {
			t.Errorf("output %d holds %q (%v)", i, b, err)
		}
	}
	if left, _ := os.ReadDir(filepath.Join(root, "proj", "output")); len(left) != 3 {
		t.Errorf("output/ holds %d entries, want the 3 images and nothing else", len(left))
	}
}

// batch is bounded before anything is queued: the engine holds a whole batch
// in memory, and the number is the model's to choose.
func TestGenerateRefusesABatchOutOfRange(t *testing.T) {
	h := newHarness(t, &fakeRenderer{seed: 1})
	root := seedWorkspace(t, "proj")
	for _, b := range []int{0, -1, maxBatch + 1, 1 << 40} {
		_, err := h.call("generate", map[string]any{
			"workspace_id": "proj", "work_dir": root, "prompt": "x", "model": "sdxl", "batch": b,
		})
		var te *mcptool.Error
		if !errors.As(err, &te) || te.Code != toolerr.CodeInvalidArguments || te.Details["argument"] != "batch" {
			t.Errorf("batch %d: err = %v, want invalid_arguments naming batch", b, err)
		}
	}
}

// A file of the caller's in output/ whose name looks like a temporary one —
// an earlier output named gen.tmp, say — survives a batch.
func TestABatchLeavesTheCallersFilesAlone(t *testing.T) {
	h := newHarness(t, &fakeRenderer{seed: 5})
	root := seedWorkspace(t, "proj")
	outDir := filepath.Join(root, "proj", "output")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mine := []string{"gen.tmp-0.png", "gen.tmp-1.png", "gen.tmp.png", "gen.png", "gen-0.png"}
	for _, name := range mine {
		if err := os.WriteFile(filepath.Join(outDir, name), []byte("mine"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := h.call("generate", map[string]any{"workspace_id": "proj", "work_dir": root, "prompt": "x", "model": "sdxl", "batch": 2})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if st := h.pollDone(out.(map[string]any)["job_id"].(string)); st.State != "done" {
		t.Fatalf("state %s: %v", st.State, st.Error)
	}
	for _, name := range mine {
		if b, err := os.ReadFile(filepath.Join(outDir, name)); err != nil || string(b) != "mine" {
			t.Errorf("%s = %q, %v; want the caller's file untouched", name, b, err)
		}
	}
}

// With output/ a link to another directory of the workspace, the job's
// scratch lands there, and a file of the caller's beside it survives.
func TestAnOutputLinkInsideTheWorkspaceReachesNoFurther(t *testing.T) {
	h := newHarness(t, &fakeRenderer{seed: 5})
	root := seedWorkspace(t, "proj")
	sub := filepath.Join(root, "proj", "sub")
	if err := os.MkdirAll(filepath.Join(sub, ".partial"), 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(sub, ".partial", "keep.txt")
	if err := os.WriteFile(keep, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Relative, so the containment root follows it (an absolute link is
	// refused outright).
	if err := os.Symlink("sub", filepath.Join(root, "proj", "output")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	out, err := h.call("generate", map[string]any{"workspace_id": "proj", "work_dir": root, "prompt": "x", "model": "sdxl"})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if st := h.pollDone(out.(map[string]any)["job_id"].(string)); st.State != "done" {
		t.Fatalf("state %s: %v", st.State, st.Error)
	}
	if b, err := os.ReadFile(keep); err != nil || string(b) != "mine" {
		t.Errorf("keep.txt = %q, %v; want the caller's file untouched", b, err)
	}
}

// A batch that fails while placing removes the images it created, and keeps
// one it wrote over: an earlier render under the same name is not lost.
func TestARollbackRemovesOnlyWhatTheJobCreated(t *testing.T) {
	h := newHarness(t, &fakeRenderer{seed: 9})
	root := seedWorkspace(t, "proj")
	outDir := filepath.Join(root, "proj", "output")
	if err := os.MkdirAll(filepath.Join(outDir, "gen-11.png"), 0o755); err != nil { // image 2 cannot be placed
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "gen-9.png"), []byte("earlier"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := h.call("generate", map[string]any{"workspace_id": "proj", "work_dir": root, "prompt": "x", "model": "sdxl", "batch": 3})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if st := h.pollDone(out.(map[string]any)["job_id"].(string)); st.State != "failed" {
		t.Fatalf("state %s, want failed", st.State)
	}
	if _, err := os.Stat(filepath.Join(outDir, "gen-9.png")); err != nil {
		t.Errorf("gen-9.png, which was there before, is gone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "gen-10.png")); !os.IsNotExist(err) {
		t.Errorf("gen-10.png, which the job created, was not taken back (stat: %v)", err)
	}
	if left, _ := filepath.Glob(filepath.Join(outDir, "*.tmp")); len(left) != 0 {
		t.Errorf("the failed placement left %v", left)
	}
}

// A name that held a link — even one leading nowhere — was there before: the
// rollback leaves what was written over it, as for any earlier file.
func TestARollbackCountsALinkAsThereBefore(t *testing.T) {
	h := newHarness(t, &fakeRenderer{seed: 9})
	root := seedWorkspace(t, "proj")
	outDir := filepath.Join(root, "proj", "output")
	if err := os.MkdirAll(filepath.Join(outDir, "gen-10.png"), 0o755); err != nil { // image 1 cannot be placed
		t.Fatal(err)
	}
	if err := os.Symlink("nowhere.png", filepath.Join(outDir, "gen-9.png")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	out, err := h.call("generate", map[string]any{"workspace_id": "proj", "work_dir": root, "prompt": "x", "model": "sdxl", "batch": 2})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if st := h.pollDone(out.(map[string]any)["job_id"].(string)); st.State != "failed" {
		t.Fatalf("state %s, want failed", st.State)
	}
	if _, err := os.Lstat(filepath.Join(outDir, "gen-9.png")); err != nil {
		t.Errorf("gen-9.png, a name that was there before, was taken back: %v", err)
	}
}

// The engine opens its files with plain os.Create, which follows a link at the
// name; the workspace is the caller's to write. So the engine is handed a name
// in a private directory outside the workspace, of its job's own, which is
// gone once the job ends — whatever links the caller planted in output/.
func TestTheEngineNeverWritesIntoTheWorkspace(t *testing.T) {
	rend := &fakeRenderer{seed: 5}
	h := newHarness(t, rend)
	root := seedWorkspace(t, "proj")
	outside := filepath.Join(t.TempDir(), "target.png")
	outDir := filepath.Join(root, "proj", "output")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"gen.png", "gen-0.png", "gen.tmp.png", "gen.tmp-0.png"} {
		if err := os.Symlink(outside, filepath.Join(outDir, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	var dirs []string
	for range 2 {
		out, err := h.call("generate", map[string]any{
			"workspace_id": "proj", "work_dir": root, "prompt": "x", "model": "sdxl", "batch": 2,
		})
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		if st := h.pollDone(out.(map[string]any)["job_id"].(string)); st.State != "done" {
			t.Fatalf("state %s: %v", st.State, st.Error)
		}
		dir := filepath.Dir(rend.lastReq.Output)
		if rel, err := filepath.Rel(root, dir); err == nil && !strings.HasPrefix(rel, "..") {
			t.Errorf("the engine was handed %s, inside the work directory", rend.lastReq.Output)
		}
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Errorf("the job's render directory %s survived it (lstat: %v)", dir, err)
		}
		dirs = append(dirs, dir)
	}
	if dirs[0] == dirs[1] {
		t.Errorf("two jobs rendered into the same directory %s", dirs[0])
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Errorf("a render reached the target of a link in output/ (stat: %v)", err)
	}
}

// upscale renders outside the workspace the same way.
func TestUpscaleNeverWritesIntoTheWorkspace(t *testing.T) {
	h := newHarness(t, nil)
	root := seedWorkspace(t, "proj")
	if err := os.WriteFile(filepath.Join(root, "proj", "in.png"), []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := h.call("upscale", map[string]any{"workspace_id": "proj", "work_dir": root, "input": "in.png", "model": "x"})
	if err != nil {
		t.Fatalf("upscale: %v", err)
	}
	if st := h.pollDone(out.(map[string]any)["job_id"].(string)); st.State != "done" {
		t.Fatalf("state %s: %v", st.State, st.Error)
	}
	dir := filepath.Dir(h.ups.lastReq.Output)
	if rel, err := filepath.Rel(root, dir); err == nil && !strings.HasPrefix(rel, "..") {
		t.Errorf("the engine was handed %s, inside the work directory", h.ups.lastReq.Output)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("the job's render directory %s survived it (lstat: %v)", dir, err)
	}
}

// A render's directory is private: another account on the machine cannot
// read or plant anything in it.
func TestTheRenderDirectoryIsPrivate(t *testing.T) {
	dir, cleanup, err := renderScratch()
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Errorf("render directory %s: %v, %v; want a 0700 directory", dir, fi, err)
	}
	cleanup()
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("cleanup left %s (lstat: %v)", dir, err)
	}
}

// Every image is read before any is placed: a batch the engine left short
// writes over nothing, so an earlier render under one of its names stays as
// it was.
func TestAShortBatchWritesOverNothing(t *testing.T) {
	h := newHarness(t, &fakeRenderer{seed: 9, unreadable: 3})
	root := seedWorkspace(t, "proj")
	outDir := filepath.Join(root, "proj", "output")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "gen-9.png"), []byte("earlier"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := h.call("generate", map[string]any{"workspace_id": "proj", "work_dir": root, "prompt": "x", "model": "sdxl", "batch": 3})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if st := h.pollDone(out.(map[string]any)["job_id"].(string)); st.State != "failed" {
		t.Fatalf("state %s, want failed", st.State)
	}
	if b, err := os.ReadFile(filepath.Join(outDir, "gen-9.png")); err != nil || string(b) != "earlier" {
		t.Errorf("gen-9.png = %q, %v; want the earlier render untouched", b, err)
	}
}
