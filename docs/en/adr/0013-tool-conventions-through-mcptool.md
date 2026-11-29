# ADR-0013: The tool conventions come from nlink-jp/mcptool

| Field | Value |
|-------|-------|
| Status | **Accepted** (2026-11-29) |
| Date | 2026-11-29 |
| Binds | image-forge |
| Decision makers | nlink-jp maintainers |
| Triggered by | Organization ADR-031 (the MCP tool conventions live in one module; the servers stop copying them). Issue nlink-jp/image-forge#14 |

The Japanese version (`docs/ja/adr/0015-tool-conventions-through-mcptool.ja.md`) is the source.

## Context

ADR-0012 moved the protocol layer onto nlink-jp/mcp. The conventions on top of it stayed copied here:
- `internal/mcp/mcpserver` (the registration API, carrying `_meta` on the ctx, writing errors) and `internal/mcp/transport`;
- `internal/mcp/tools`' `unmarshalStrict` (argument decoding, with the retired `work_dir` spellings treated specially);
- `internal/mcp/toolerr`'s error type;
- `internal/mcp/workdir` (the layer carrying pathguard's judgement onto `_meta` and the error type);
- `internal/mcp/job` (the job manager, the trio's copy);
- `internal/cli`'s serving boilerplate (`notifyContext`, `drainJobs`, `finishMCP`) and `redirectStdoutToStderr`, which guards stdout.

image-forge is the third of the trio with gem-scribe and voice-scribe, and moves the way the first, gem-scribe, did in its ADR-0006 (mcptool's migration policy §7).

## Decision

This follows mcptool's migration policy (`docs/en/migration.md`, up to v0.1.5). What applies here:

1. **What goes (policy §1)**: `mcpserver`, `transport`, `workdir`, `job`, `unmarshalStrict`, `redirectStdoutToStderr`, `drainJobs` and `finishMCP`. `toolerr` becomes a package of code constants only; errors are made with `mcptool.NewError`, `Errorf` and `With`.
2. **Registering tools (policy §2.1)**: `generate`, `upscale`, `check_job` and `list_models` are registered with their argument structs through `mcptool.Add`; `get_usage` through `AddNoArgs`, answering the manual through `mcptool.Text`. Each schema and struct name the same set (registration checks it).
3. **Handlers and errors (policy §2.2)**:
   - a required argument absent or `null` is refused by mcptool as `missing_argument` (`details.argument`); `work_dir` alone is read from `_meta`, and with neither is `work_dir_required` (mcptool v0.1.5; organization ADR-021 §2 and §4);
   - an empty `workspace_id`, `prompt`, `input` or `job_id` and the handler's own argument checks (`mask` without `init`, `control` without `control_net`, `output_name`) are `invalid_arguments` with the name in `details.argument`; an empty value is `missing_argument` today;
   - `list_models`' unknown `scope` becomes `invalid_arguments` (`details.argument` `scope`) instead of `invalid_scope`: it is an argument check inside a handler (policy §2.2);
   - `list_models` answered two failures unrelated to its arguments (no listing in this build, an unreadable model registry) as `invalid_arguments`; both become `internal_error` (a defect found);
   - the other codes (`model_required`, `model_not_found`, `input_not_found`, `render_failed` and the rest) stay.
4. **Jobs (policy §2.5)**: `mcptool/job`'s `Manager[Progress]` with `Runners: 1` (today's single FIFO worker, so that the Metal engine is only ever driven by one goroutine); a failure's and a cancellation's `error` code stays `render_failed`:
   - `check_job` builds today's answer (`job_id`, `state`, `progress`, `result`, `error`, the times) from the `Snapshot`;
   - only the state spellings change: a failure becomes `failed` instead of `error`, and a job cancelled as the server stops becomes `cancelled` instead of `error` (`render_failed`); its `error` field keeps today's sentence for a job cancelled while it ran, and says "the server shut down before it started" for one cancelled before it started (until now a job that never ran was recorded as cancelled while it ran; see Defects found);
   - with 128 jobs live (queued and running), the next `generate` or `upscale` is refused as `too_many_jobs`; today, with one running and 128 queued, the next `Submit` waits (from the 130th). A `generate` or `upscale` while the server is stopping is `shutting_down`;
   - the "not found" sentence stays ("re-submit generate", right for this server; the trio's other two had copied it by mistake);
   - a panic in a job becomes `failed` instead of ending the process (mcptool recovers it).
5. **The work directory (policy §2.4)**: `mcptool/workdir.New(pgwd.Options{…})`, passing the protection of this server's places (data, models, configuration) and the `work_dir_required` sentence as today. `generate` and `upscale` get their work directory only from `Resolve`. The second resolver, guarding LoRA, ControlNet and hires model reads, is built with `mcptool/workdir.New` too; `LocalPath` returns `(reason, why)`, and the callers use `why`.
6. **Serving (policy §2.3)**: `runMCP` builds the server with `mcptool.New` and runs it with `serve.Run`; stdout is guarded by `serve.GuardStdout` (today's `redirectStdoutToStderr`); the jobs are stopped and waited for through `serve.Options.Background` (`DrainTimeout` today's 30 s), and the engine is freed through `serve.Options.AfterDrain` only when they stopped in time (a render that did not may still be using it; today's `finishMCP`). The logger, Info and above to stderr as today, goes to `mcptool.Options` and `serve.Options`; the server's name stays `image-forge-mcp`. `instructions` go into `mcptool.Info` at creation.
7. **Tests (policy §5)**: tool tests are rewritten on `tooltest`; one `tooltest.ProbeMatrix` and one `tooltest.SchemaContract` naming `generate` and `upscale`, which return paths and take `work_dir` (`check_job` returns paths too, but takes no `work_dir`: it looks the job up by id). Codes are compared whole. Before and after are compared with `mcpsnap` (the before record is v0.32.0). The real-engine tests run on local models and send nothing out.
8. **Dependency**: `github.com/nlink-jp/mcptool` v0.1.5 (the floor for a server taking `work_dir`, ADR-031 §3).
9. **Version**: a minor bump (v0.33.0).

## Changes clients will see (from mcptool's design §5.1)

- `<`, `>` and `&` arrive unescaped — an `&` in a prompt arrives as `&`, not `\u0026`. The values are the same.
- An unknown name or a wrong type is worded `unknown argument "…"` / `argument "…" must be …` instead of `invalid arguments: json: unknown field "…"`, with the name in `details.argument`. The code stays `invalid_arguments`.
- **A name in another case is refused.** Until now `Prompt` passed as `prompt`.
- **The retired `work_dir` spellings** (`workspace_root`, `workspaceRoot`, `workspace_dir`) are `invalid_arguments` like any unknown name, not `work_dir_required` with a pointer to the new name (organization ADR-021 §4's one-release grace is over).
- `missing_argument` for a required argument left out carries `details.argument`; an empty value is `invalid_arguments` (3 above).
- With several problems in one call, the first one reported may change (unknown → missing → type).
- `list_models`' unknown `scope` is `invalid_arguments`, and its failures unrelated to the arguments `internal_error` (3 above).
- A failed job's state is `failed`, one cancelled as the server stops `cancelled`, and `check_job`'s description names these states; with 128 live jobs the next `generate` or `upscale` is refused as `too_many_jobs` (4 above).

These changes share one commit: each follows from swapping the shell for mcptool, and none can be had without the others.

## Defects found (closed by the migration)

- A name in another case was accepted (policy §4; 8 in family C).
- Jobs (policy §4; the trio): a panic ended the process; queued jobs stayed "queued" after a cancellation; a `generate` or `upscale` after stopping returned a `job_id` whose job stayed queued (and waited for ever with the queue full); a job that never ran was recorded as "cancelled while it ran"; from the 130th, a `Submit` waited.

Found by the pre-release verification, apart from the migration (each closed in a `fix:` commit of its own):

- `generate` with `batch` above 1 always ended in `render_failed`: the engine writes `<name>-<index>`, while the handler read only the single-image name. Each image is now placed with seed + its index and returned as its own entry in `outputs`. The engine's naming rule (`engine.OutputPath`) is exported, and both use it.
- `batch` had no bound, though the engine holds a whole batch in memory and the number is the model's to choose. Outside 1 to 8 it is refused as `invalid_arguments` (`details.argument` `batch`). 9 and above always failed until now (every batch above 1 did); 0 and below used to pass as 1 and are now refused, so a meaningless value is not silently read as another.
- For a batch, the single-image name the engine might write was not cleared first: had sd.cpp returned a count other than the one asked for, the engine could have written through a link planted there. The engine now writes nothing when the count differs (the CLI's `gen --batch` and `serve` go through the same engine and fail the same way).
- The temporary names (`output/<name>.tmp-<index>.png`) could be a file of the caller's (an earlier output named `gen.tmp`, say), which a batch then overwrote and deleted. The engine, which opens its files with plain `os.Create` (it follows a link at the name), now never writes into the workspace, which is the caller's to write: each job renders into a private directory of its own in the system temporary directory (0700, a random name, removed when the job ends), and only the finished images reach `output/`, through the containment root. Two scratch directories in the workspace were tried first and dropped after review: a shared `output/.partial`, emptied per job, let two servers on one workspace wipe each other's render and removed a caller's directory through a relative `output/` link; a per-job directory under it was left behind by a killed server, blocked every job when `.partial` was a file, and removed a caller's link.
- A batch that failed part-way through placing left the images it had placed, unreported. A batch now reads every image before it places any, and one that still fails while placing removes the images it created; a name that was there before (an earlier render of the same seed, or a link) keeps what was written over it. Placing a file wrote through a fixed temporary name, `<name>.tmp`, so a link the caller left there was followed; the temporary name is now random and created exclusively (`O_EXCL`), and only it is removed when the write fails.
- `upscale` still placed its image after the server cancelled the job on its way out, and left its temporary file when the engine failed.
- The manual's `invalid_arguments` row was split by a bare `|` in a table cell.

## Consequences

- `internal/mcp` keeps only the tools, their schemas, the list of codes and the workspaces.
- A defect in a convention is fixed once in mcptool and reaches this server by a floor raise. The trio's three servers (gem-scribe, voice-scribe, image-forge) now have the same shape.

## Alternatives considered

| Alternative | Why not |
|---|---|
| Keep the job manager and move the rest | The trio's copy and its defects stay (policy §2.5) |
| Keep the pointer for the retired spellings | Organization ADR-021 §4's grace was one release; by the owner's decision (2026-11-28) they get no special treatment |

## References

- Organization ADR-031, ADR-030, ADR-021 §2 and §4
- nlink-jp/mcptool v0.1.5: `docs/en/migration.md`, `docs/en/design.md` §2.3 and §5
- ADR-0011 (pathguard), ADR-0012
- Issue nlink-jp/image-forge#14
