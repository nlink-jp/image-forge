# ADR-0010: Leave path judgement to nlink-jp/pathguard — keep no copy

- Status: Accepted
- Date: 2026-09-22

> Note (2026-11-29): `internal/mcp/workdir` named here was replaced by nlink-jp/mcptool in ADR-0013 (organization ADR-031): the `work_dir` adapter (reading `_meta`, carrying pathguard's errors) is `mcptool/workdir`. This record's decision itself stands.

## Context

Since ADR-0009, `work_dir` validation (the credential-location check included) lived in
`internal/mcp/workdir`, a copy of voice-scribe's (the reference implementation of organization
ADR-021); seven other servers held the same copy. Every copy compared places **by name**. APFS is
case-insensitive by default, so `~/.SSH`, `.ENV` and `/USR/local` named the same places and passed
the checks. When the home directory could not be determined, the credential-location check returned "" and
passed everything.

The organization moved this judgement into one module (`nlink-jp/pathguard`, lib-series). It compares
places by file identity and by names folded the way the disk folds them, and it catches a place that
does not exist yet through the identity of its parent. It holds one list, the same as gem-agent's and
lagent's.

## Decision

- Depend on `github.com/nlink-jp/pathguard` v0.1.0. No code from outside this organization comes
  with it.
- `internal/mcp/workdir` becomes a **thin adapter**. It keeps only:
  - taking the request's `_meta` from the context and passing it to `pathguard/workdir`'s `Resolve`,
  - moving that `*workdir.Error` onto `toolerr` with the same code, message and details,
  - `NewResolver(serverDirs...)` — passing this server's own directories as protected places
    (`pathguard.ServerDir`), and its one sentence for `work_dir_required` as `RequiredHint`. Those are
    the data directory (`store.Home()`) and **the models directory (`store.ModelsDir()`)**, which
    `models_dir` can move outside the data directory and which was not protected until now. An empty
    or relative path refuses every call rather than protecting nothing,
  - `NewResolverFor(places...)` and `LocalPath` — naming its own places (a config file is protected as
    the file) and judging reads.
- The call sites (`Resolve`, `Validate`) do not change. What changes is the one line that builds the resolver (`internal/cli/mcp.go`) and the tests that built it as a zero value.
- **Raw paths an MCP call names are judged.** `loras` and `control_net` are installed names or raw
  paths (ADR-0006), and `hires_model` is an installed upscaler or a file; a raw path is read by the
  engine wherever it lies. None of them was checked, so a credential file could be loaded as a LoRA.
  Before the render — and before anything stats it, since a different stat result would say whether
  the file exists — every value the registry does not know is judged by the read guard, and a refused
  one returns `path_not_allowed`. The read guard is the floor plus the config directory (which may
  hold `hf_token`), not the models directory (LoRAs are read from it). An installed name is resolved
  by the registry to its own file, which is what is opened, so it is not judged as a path — judging a
  name as a path judges the server's working directory (a runtime started in `~/.claude` found every
  installed LoRA refused). The CLI and the GUI's `serve` loop are a person's own choice and are
  not judged.
- The tests of the judgement itself are in pathguard. What stays here are the adapter's tests (taking
  `_meta`, carrying the error across, the protected place, a zero value refusing) and the existing
  contract tests.

- The config files (`config.Path()`, and the legacy `config.toml` in the data directory) are protected
  as files; their directory only when it is image-forge's own (the default or `$XDG_CONFIG_HOME`
  form), so `IMAGE_FORGE_CONFIG=~/image-forge.toml` does not make the home directory a server
  directory. A relative `XDG_CONFIG_HOME` is ignored.
- Workspace inputs (`init`, `mask`, `control`, `input`) are judged, as the file they resolve to, with
  the work-directory resolver's `LocalPath`: a workspace that passed `CheckBeneath` may still contain a
  server directory (`work_dir=~/.local`, `workspace_id=share`).
- The wiring is one function, `mcpGuards`, which the tests use: the work-directory resolver (protecting
  the data, models and config directories), the workspace manager that judges every workspace with it,
  and the read guard.

## Consequences

The MCP server behaves differently (the CHANGELOG says so):

- **Refused now**: a LoRA, ControlNet or hires model given as a raw path in a credential or
  agent-control location (`path_not_allowed`); the models directory moved by `models_dir`, as a
  `work_dir`; the real places under your home from the runtimes' list (`~/.kube`,
  `~/.config/gh`, `~/.azure`, `~/.terraform.d`, `~/.gemini`, `~/.config/mcp-bridge`, `~/.netrc`,
  `~/.npmrc`, `~/.pypirc`, `~/.git-credentials`, `~/.vault-token`, `~/.docker/config.json`,
  `~/.claude.json`, `~/.bash_history`, `~/.zsh_history`); every spelling of any floor place — case
  variants, links, firmlinks; wherever a link directly inside one of those directories points (a
  `~/.ssh/config` that links into a sync folder protects the file it points at); when `$HOME` names
  another directory than the account's home, both.
- A relative `XDG_DATA_HOME` is ignored, as the XDG spec says (it put the data directory under the
  working directory; now a server directory that is not absolute would refuse every call).
- **An unknown home refuses every `work_dir`.** It used to pass them.
- `work_dir_denied` carries `reason` in its `details`.
- One check costs about 2 ms (measured in pathguard) — nothing next to a render.

With no copy here, a fix to the judgement is a pathguard release and a one-line dependency update.

## Amendment (2026-09-22): judge the directory actually used

An independent review found that checking only `work_dir` let `work_dir=~/.config` with
`workspace_id=gh` make the workspace `~/.config/gh`; the hole dates from the ADR-0009 copy.
`workspace.NewManager(check)` takes the judgement as a required argument, and `EnsureUnder` judges
`<work_dir>/<workspace_id>` with `workdir.Resolver.CheckBeneath` (pathguard v0.2.0) before making or
using it. A Manager without one refuses every workspace. pathguard v0.2.0 also refuses a path holding
a NUL byte.

## Amendment (2026-09-22, v0.29.1): whether a file exists never changes the answer

Workspace input images (`init`, `mask`, `control`, upscale `input`) were checked for existence with
`VerifyRegular` before the floor judged them. A workspace can contain places on the floor
(`work_dir=~/.local` with `workspace_id=share` holds this server's data directory; a `.env`; the
target of a link in `~/.ssh` when the workspace is in that sync folder), so such an input got
`path_not_allowed` when it was there and `input_not_found` when it was not — the answer told the
caller which of them exist. It is the class the independent reviews of slack-mcp-extender and
chrome-pilot-mcp found; here it was measured with the home directory redirected to a temporary one
(6 of 10 pairs got different answers; the 4 planted links out of the workspace were refused by the
`os.Root` whether or not their targets existed).

- `resolveInput` judges the file it will read (`ws.Path(rel)`) before `VerifyRegular`. pathguard
  follows the links on the path itself, so no separate placement is needed.
- Raw LoRA, ControlNet and hires model paths were already judged before anything opens them
  (`mcpReadRefused`); `TestModelPathExistenceIsNotRevealed` pins that 15 pairs get the same answer,
  and `TestTheRendererAnswersModelPathsAlike` that the renderer's answer does too (a hires model is
  stat'ed when it is resolved, so the order matters).
- `TestExistenceIsNotRevealed` (internal/mcp/tools) calls `generate` and `upscale` with the same path
  while a file is there and after it is removed and compares the whole answer. Four mutations (the
  input check's old order and the input floor removed, caught there; the model floor removed and the
  hires model resolved before it is judged, caught in internal/cli) all fail by assertion.
- Known limits in pathguard, recorded for its next release:
  - A `..` that climbs out through an entry of a credential directory — in the path, or in the target
    of a planted link — is judged where it leads, not where it passes, so the answer can still show
    whether that entry is a link and where its target lies: pathguard judges cleaned forms, not the
    directories a walk passes through.
  - `work_dir` is validated by pathguard/workdir in the order organization ADR-022 §4 sets (not found
    before denied), so a `work_dir` naming a credential directory is answered by whether it exists.
  - A link target with a non-ASCII name spelled in another Unicode normalisation is found by identity
    only while it exists (pathguard does not normalise). A hard link made elsewhere is refused only when
    it is to a file that is itself a place on the floor (`~/.netrc`, `~/.docker/config.json`, …), and
    only while it exists; one to a file inside a credential directory (`~/.ssh/id_rsa`) or to a `.env`
    is not refused at all — a directory is compared by its own identity, not by its files'.
- The judgement and the read are two steps, and a link swapped in between them is followed: a
  check-to-use race, not closed here (closing it means judging what was opened, by its descriptor).

## References

- Organization ADR-021 (the work-dir contract of the file-mediated MCP servers)
- ADR-0009 (work-dir contract): the closed list of checks — whose implementation this replaces
- nlink-jp/pathguard's RFP (`docs/en/pathguard-rfp.md`)
