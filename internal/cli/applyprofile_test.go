package cli

import (
	"slices"
	"testing"

	"github.com/nlink-jp/image-forge/internal/profile"
)

func TestApplyProfileSigmasAndScheduler(t *testing.T) {
	prof := profile.Profile{Sampler: "euler", Scheduler: "sgm_uniform", Steps: 30, CFG: 1,
		Sigmas: []float64{1, 0.9, 0.5, 0}}

	req := applyProfile("m", "", "p", 1, 1, "", 0.6, nil, "o.png", prof, genOverrides{})
	if !slices.Equal(req.Sigmas, prof.Sigmas) || req.Steps != 3 {
		t.Errorf("profile sigmas: got %v / %d steps, want the list and 3 steps", req.Sigmas, req.Steps)
	}
	if req.Scheduler != "sgm_uniform" {
		t.Errorf("scheduler = %q, want the profile's", req.Scheduler)
	}

	steps := 12
	req = applyProfile("m", "", "p", 1, 1, "", 0.6, nil, "o.png", prof, genOverrides{Steps: &steps})
	if req.Sigmas != nil || req.Steps != 12 {
		t.Errorf("a step count asked for drops the schedule: got %v / %d", req.Sigmas, req.Steps)
	}
}

func TestOverrideSchedulerDropsTheModelsSchedule(t *testing.T) {
	prof := profile.Profile{Sampler: "euler", CFG: 1, Sigmas: []float64{1, 0.9, 0.5, 0}}
	req := applyProfile("m", "", "p", 1, 1, "", 0.6, nil, "o.png", prof, genOverrides{})
	overrideScheduler(&req, "")
	if req.Sigmas == nil {
		t.Error("no scheduler asked for: the schedule must stay")
	}
	overrideScheduler(&req, "karras")
	if req.Sigmas != nil || req.Scheduler != "karras" || req.Steps != 3 {
		t.Errorf("scheduler asked for: got sigmas %v, scheduler %q, steps %d", req.Sigmas, req.Scheduler, req.Steps)
	}
}
