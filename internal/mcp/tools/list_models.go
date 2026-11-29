package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nlink-jp/mcptool"
)

// listModelsArgs are list_models' arguments; their names are its schema's.
type listModelsArgs struct {
	Scope string `json:"scope"`
}

func registerListModels(ms *mcptool.Server, d *Deps) error {
	return mcptool.Add(ms, mcptool.Tool{
		Name: "list_models",
		Description: "List diffusion models as JSON. scope=installed (default) lists models ready to generate with; " +
			"scope=catalog lists the curated models available to pull (the user pulls them with the CLI); scope=all " +
			"lists both. Use this to pick a model name for generate's model parameter.",
		InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "scope": {"type": "string", "enum": ["installed", "catalog", "all"], "description": "which set to list (default: installed)"}
  },
  "additionalProperties": false
}`),
	}, func(_ context.Context, in listModelsArgs) (any, error) {
		scope := in.Scope
		if scope == "" {
			scope = "installed"
		}
		switch scope {
		case "installed", "catalog", "all":
		default:
			return nil, argErr("scope", fmt.Sprintf("invalid scope %q: want installed|catalog|all", scope))
		}
		// Neither failure is about the arguments: they are this server's own
		// (internal_error), not the caller's to fix (ADR-0013).
		if d.ListModels == nil {
			return nil, mcptool.NewError(mcptool.CodeInternal, "list_models is not available in this build")
		}
		listing, err := d.ListModels(scope)
		if err != nil {
			return nil, mcptool.Errorf(mcptool.CodeInternal, "list models: %v", err)
		}
		return listing, nil
	})
}
