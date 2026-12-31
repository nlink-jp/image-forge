package tools

import (
	"errors"
	"testing"
	"time"

	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/tooltest"

	"github.com/nlink-jp/image-forge/internal/mcp/toolerr"
)

// ADR-030 §7: the server against the three probe clients.
func TestAgainstTheProbeClients(t *testing.T) {
	tooltest.ProbeMatrix(t, func(t testing.TB) *mcptool.Server {
		jobs := NewJobs()
		t.Cleanup(func() { jobs.Stop(); jobs.Wait(5 * time.Second) })
		return buildServer(t, &Deps{WorkDir: testResolver(t.TempDir()), Jobs: jobs, Render: &fakeRenderer{}, Upscale: &fakeUpscaler{}})
	})
}

// ADR-021 §10: generate and upscale return paths and require work_dir, and no
// schema or description holds a retired spelling. (Closed schemas, naming
// exactly their argument structs, are checked when the tools are registered.)
func TestTheSchemaContract(t *testing.T) {
	tooltest.SchemaContract(t, newHarness(t, nil).ms, tooltest.Contract{PathTools: []string{"generate", "upscale"}})
}

// Arguments are refused by name before any work: an unknown name, one in
// another case (the old decoder let Prompt through as prompt), a wrong type,
// a required one left out, an empty value and the handlers' own checks.
// Codes are compared whole (ADR-0013).
func TestArgumentsAreRefusedByName(t *testing.T) {
	h := newHarness(t, nil)
	root := seedWorkspace(t, "proj")
	g := func(extra map[string]any) map[string]any {
		m := map[string]any{"work_dir": root, "workspace_id": "proj", "prompt": "x", "model": "sdxl"}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	for _, c := range []struct {
		tool string
		args map[string]any
		code string
		arg  string
	}{
		{"generate", g(map[string]any{"speed": 2}), toolerr.CodeInvalidArguments, "speed"},
		{"generate", map[string]any{"work_dir": root, "workspace_id": "proj", "Prompt": "x"}, toolerr.CodeInvalidArguments, "Prompt"},
		{"generate", g(map[string]any{"prompt": 7}), toolerr.CodeInvalidArguments, "prompt"},
		{"generate", map[string]any{"work_dir": root, "workspace_id": "proj"}, toolerr.CodeMissingArgument, "prompt"},
		{"generate", g(map[string]any{"prompt": ""}), toolerr.CodeInvalidArguments, "prompt"},
		{"generate", g(map[string]any{"workspace_id": ""}), toolerr.CodeInvalidArguments, "workspace_id"},
		{"generate", g(map[string]any{"mask": "m.png"}), toolerr.CodeInvalidArguments, "mask"},
		{"generate", g(map[string]any{"control": "c.png"}), toolerr.CodeInvalidArguments, "control"},
		{"generate", g(map[string]any{"output_name": "../x.png"}), toolerr.CodeInvalidArguments, "output_name"},
		{"upscale", map[string]any{"work_dir": root, "workspace_id": "proj", "input": ""}, toolerr.CodeInvalidArguments, "input"},
		{"check_job", map[string]any{}, toolerr.CodeMissingArgument, "job_id"},
		{"list_models", map[string]any{"scope": "everything"}, toolerr.CodeInvalidArguments, "scope"},
		{"get_usage", map[string]any{"verbose": true}, toolerr.CodeInvalidArguments, "verbose"},
	} {
		_, err := h.call(c.tool, c.args)
		var te *mcptool.Error
		if !errors.As(err, &te) || te.Code != c.code || te.Details["argument"] != c.arg {
			t.Errorf("%s %v: %v, want %s naming %q", c.tool, c.args, err, c.code, c.arg)
		}
	}
	if !h.jobs.Wait(0) {
		t.Error("a refused call started a job")
	}
}

// list_models' failures that are not about its arguments are this server's
// (internal_error), where they were answered invalid_arguments (ADR-0013).
func TestListModelsFailuresAreNotArgumentErrors(t *testing.T) {
	for name, edit := range map[string]func(*Deps){
		"not wired": func(d *Deps) { d.ListModels = nil },
		"listing fails": func(d *Deps) {
			d.ListModels = func(string) (any, error) { return nil, errors.New("registry unreadable") }
		},
	} {
		h := newHarnessWith(t, nil, edit)
		_, err := h.call("list_models", map[string]any{})
		var te *mcptool.Error
		if !errors.As(err, &te) || te.Code != mcptool.CodeInternal {
			t.Errorf("%s: %v, want %s", name, err, mcptool.CodeInternal)
		}
	}
}

// Beyond 128 live jobs a render is refused at once rather than left waiting,
// and after the server stops none is taken (ADR-0013).
func TestTooManyJobsAndShuttingDown(t *testing.T) {
	release := make(chan struct{})
	h := newHarness(t, &fakeRenderer{seed: 1, afterRender: func() { <-release }})
	root := seedWorkspace(t, "proj")
	args := map[string]any{"work_dir": root, "workspace_id": "proj", "prompt": "x", "model": "sdxl"}
	for i := 0; i < 128; i++ {
		if _, err := h.call("generate", args); err != nil {
			t.Fatalf("job %d: %v", i, err)
		}
	}
	_, err := h.call("generate", args)
	var te *mcptool.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodeTooManyJobs {
		t.Errorf("the 129th: %v, want %s", err, toolerr.CodeTooManyJobs)
	}
	close(release)
	h.jobs.Stop()
	if !h.jobs.Wait(10 * time.Second) {
		t.Fatal("the jobs did not end")
	}
	if _, err := h.call("generate", args); !errors.As(err, &te) || te.Code != toolerr.CodeShuttingDown {
		t.Errorf("after stopping: %v, want %s", err, toolerr.CodeShuttingDown)
	}
}

// A render that panics fails its job; the server and the next job go on
// (mcptool/job recovers it; ADR-0013).
func TestAPanicFailsTheJobOnly(t *testing.T) {
	once := true
	h := newHarness(t, &fakeRenderer{seed: 1, afterRender: func() {
		if once {
			once = false
			panic("boom")
		}
	}})
	root := seedWorkspace(t, "proj")
	args := map[string]any{"work_dir": root, "workspace_id": "proj", "prompt": "x", "model": "sdxl"}
	out, err := h.call("generate", args)
	if err != nil {
		t.Fatal(err)
	}
	if st := h.pollDone(out.(map[string]any)["job_id"].(string)); st.State != "failed" || st.Error == nil || st.Error.Code != toolerr.CodeRenderFailed {
		t.Fatalf("status = %+v", st)
	}
	out, err = h.call("generate", args)
	if err != nil {
		t.Fatal(err)
	}
	if st := h.pollDone(out.(map[string]any)["job_id"].(string)); st.State != "done" {
		t.Errorf("the next job: %+v", st)
	}
}
