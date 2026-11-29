// Package toolerr holds the stable codes of this server's tool errors. The
// error type itself is nlink-jp/mcptool's (mcptool.NewError, Errorf, With;
// organization ADR-031, ADR-0013): this package is the list of codes only,
// which stays with each server. The values are string literals, which
// usage_test.go reads.
package toolerr

// Stable error codes used across the tool implementations. Adding a new code
// is a no-op for older clients (they fall back to inspecting Message), but
// renaming an existing code is a breaking change.
const (
	CodeInvalidArguments   = "invalid_arguments"
	CodeMissingArgument    = "missing_argument"
	CodeInvalidWorkspaceID = "invalid_workspace_id"
	CodePathNotAllowed     = "path_not_allowed"
	CodeWorkspaceFailed    = "workspace_failed"
	CodeJobNotFound        = "job_not_found"
	// The job manager's refusals (mcptool/job, ADR-0013): too many jobs
	// queued or running, and a generate or upscale while the server stops.
	CodeTooManyJobs  = "too_many_jobs"
	CodeShuttingDown = "shutting_down"

	// Work directory, per organization ADR-021. Split out of path_not_allowed
	// so a caller can tell "you did not pass one" from "it is not there" from
	// "this server refuses to write there".
	CodeWorkDirRequired    = "work_dir_required"
	CodeWorkDirInvalid     = "work_dir_invalid"
	CodeWorkDirNotFound    = "work_dir_not_found"
	CodeWorkDirNotWritable = "work_dir_not_writable"
	CodeWorkDirDenied      = "work_dir_denied"

	// Generation-specific.
	CodeModelRequired = "model_required"  // no model given and no default_model configured
	CodeModelNotFound = "model_not_found" // named model is not installed
	CodeNoRuntime     = "no_runtime"      // built without the cgo_sdcpp diffusion runtime
	CodeInputNotFound = "input_not_found" // init/mask referenced but missing from the workspace
	CodeRenderFailed  = "render_failed"   // the engine failed to render
)
