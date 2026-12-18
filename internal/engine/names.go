package engine

import (
	"slices"
	"sort"
	"strings"
)

// sd.cpp stopped exporting its enum helpers in master-1258: sampler,
// scheduler and weight-type names are strings its option setters check. These
// lists are image-forge's own, copied from sd.cpp's tables
// (src/core/option_types.cpp) in the same order. The engine-build test sets
// every name and fails if sd.cpp rejects one; it cannot see a name sd.cpp adds,
// so compare the tables when the pin moves (ADR-0014).
var samplerNames = []string{
	"euler", "euler_a", "heun", "dpm2", "dpm++2s_a", "dpm++2m", "dpm++2mv2",
	"ipndm", "ipndm_v", "lcm", "ddim_trailing", "tcd", "res_multistep", "res_2s",
	"er_sde", "euler_cfg_pp", "euler_a_cfg_pp", "euler_ge", "dpm++2m_sde",
	"dpm++2m_sde_bt", "lms",
}

// schedulerNames ends with "normal", which sd.cpp accepts as "discrete".
var schedulerNames = []string{
	"discrete", "karras", "exponential", "ays", "gits", "sgm_uniform", "simple",
	"smoothstep", "kl_optimal", "lcm", "bong_tangent", "ltx2", "logit_normal",
	"flux2", "flux", "beta", "llada_image", "normal",
}

// wtypeNames maps the load-time weight types image-forge accepts (lowercase,
// as users type them) to ggml's names, which sd.cpp matches case-sensitively
// ("q4_K", not "q4_k").
var wtypeNames = map[string]string{
	"f32": "f32", "f16": "f16",
	"q8_0": "q8_0", "q5_0": "q5_0", "q5_1": "q5_1", "q4_0": "q4_0", "q4_1": "q4_1",
	"q2_k": "q2_K", "q3_k": "q3_K", "q4_k": "q4_K", "q5_k": "q5_K", "q6_k": "q6_K",
}

// Samplers returns the sampler names sd.cpp accepts; Schedulers the schedulers.
// Used for validation error messages and CLI help.
func Samplers() []string   { return slices.Clone(samplerNames) }
func Schedulers() []string { return slices.Clone(schedulerNames) }

// ValidSampler / ValidScheduler catch a typo with a clear error instead of an
// error from deep inside a render.
func ValidSampler(name string) bool   { return slices.Contains(samplerNames, name) }
func ValidScheduler(name string) bool { return slices.Contains(schedulerNames, name) }

// QuantTypes returns the weight-type names image-forge accepts, sorted, for
// `gen --wtype` and `models quantize --to` validation and help.
func QuantTypes() []string {
	out := make([]string, 0, len(wtypeNames))
	for k := range wtypeNames {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ValidWType reports whether name is a weight type image-forge accepts.
func ValidWType(name string) bool {
	_, ok := ggmlTypeName(name)
	return ok
}

// ggmlTypeName is ggml's name for a weight type image-forge accepts.
func ggmlTypeName(name string) (string, bool) {
	t, ok := wtypeNames[strings.ToLower(name)]
	return t, ok
}
