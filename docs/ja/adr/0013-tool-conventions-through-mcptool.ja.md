# ADR-0013: ツールの作法を nlink-jp/mcptool にする

| 項目 | 値 |
|-------|-----|
| Status | **Accepted**（2026-11-29） |
| Date | 2026-11-29 |
| Binds | image-forge |
| Decision makers | nlink-jp maintainers |
| Triggered by | 組織 ADR-031（MCP のツールの作法を 1 つのモジュールに置き、サーバは写すのをやめる）。issue nlink-jp/image-forge#14 |

## Context

ADR-0012 で、プロトコル層を nlink-jp/mcp に移した。その上の作法は、このリポに写したままだった。
- `internal/mcp/mcpserver`（登録の API、`_meta` を ctx に載せる口、エラーの書き出し）と `internal/mcp/transport`
- `internal/mcp/tools` の `unmarshalStrict`（引数の読み取り。やめた `work_dir` の綴りを特別に扱う）
- `internal/mcp/toolerr` のエラーの型
- `internal/mcp/workdir`（pathguard の判定を `_meta` とエラーの型に取り次ぐ層）
- `internal/mcp/job`（ジョブの管理。三つ子の写し）
- `internal/cli` の起動の定型（`notifyContext`・`drainJobs`・`finishMCP`）と、標準出力を守る `redirectStdoutToStderr`

image-forge は、gem-scribe・voice-scribe と組む三つ子の 3 本目である。三つ子の 1 本目 gem-scribe の ADR-0006 と同じ形で移る（mcptool の移行の方針 §7）。

## Decision

mcptool の移行の方針（`docs/ja/migration.ja.md`、v0.1.5 まで）に従う。このリポに当てはまる項目は次のとおり。

1. **消すもの（方針 §1）**: `mcpserver`・`transport`・`workdir`・`job`・`unmarshalStrict`・`redirectStdoutToStderr`・`drainJobs`・`finishMCP`。`toolerr` はコードの定数だけの包みにする。エラーは `mcptool.NewError`・`Errorf`・`With` で作る。
2. **ツールの登録（方針 §2.1）**: `generate`・`upscale`・`check_job`・`list_models` は、引数の構造体を `mcptool.Add` で登録する。`get_usage` は `AddNoArgs` で登録し、説明書を `mcptool.Text` で返す。スキーマと構造体の名前の集合は一致していた（登録が確かめる）。
3. **ハンドラとエラー（方針 §2.2）**:
   - 必須の引数が無い・`null` のときは、mcptool が `missing_argument` で断る（`details.argument`）。`work_dir` だけは別で、`_meta` から読み、どちらも無ければ `work_dir_required` である（mcptool v0.1.5。組織 ADR-021 §2・§4）。
   - 空の `workspace_id`・`prompt`・`input`・`job_id` と、ハンドラの中の引数の検査（`init` の無い `mask`、`control_net` の無い `control`、`output_name`）は `invalid_arguments` にして、`details.argument` に名前を入れる。空の値は、いまは `missing_argument` で返していた。
   - `list_models` の未知の `scope` は、いまの `invalid_scope` ではなく `invalid_arguments`（`details.argument` は `scope`）になる。ハンドラの中の引数の検査だからである（方針 §2.2）。
   - `list_models` が、引数と関係の無い失敗（この組み立てでは一覧が無い、モデルの台帳が読めない）を `invalid_arguments` で返していた。どちらも `internal_error` にする（見つけた不具合）。
   - ほかのコード（`model_required`・`model_not_found`・`input_not_found`・`render_failed` など）は、いまのまま。
4. **ジョブ（方針 §2.5）**: `mcptool/job` の `Manager[Progress]` を `Runners: 1` で使う（いまの FIFO の 1 本と同じ。Metal のエンジンを 1 つのゴルーチンだけが動かすためである）。失敗と取り消しの `error` のコードは、いまと同じ `render_failed` である。
   - `check_job` の答えは、いまの形（`job_id`・`state`・`progress`・`result`・`error`・時刻）を `Snapshot` から組み立てる。
   - 状態の綴りだけが変わる。失敗は `error` から `failed` になる。サーバが止まるときに取り消したジョブは、`error`（`render_failed`）から `cancelled` になる。`error` の欄は、走っている間に取り消したジョブではいまと同じ文を持つ。始まる前に取り消したジョブでは「the server shut down before it started」と言う（いままでは、走っていないジョブも「走っている間」と記録していた。下の「見つけた不具合」）。
   - 生きているジョブ（待ちと実行中）が 128 あると、次の `generate`・`upscale` は `too_many_jobs` で断る。いまは、1 本が走り 128 本が待っているとき、次の `Submit` が待ったままになっていた（130 個目から）。止まる途中の `generate`・`upscale` は `shutting_down` で断る。
   - 「見つからない」の文は、いまのまま（「re-submit generate」。このサーバでは正しい。三つ子の残り 2 本はこの文を写し間違えていた）。
   - ジョブの中の panic は、プロセスを落とさず `failed` になる（mcptool が拾う）。
5. **work_dir（方針 §2.4）**: `mcptool/workdir.New(pgwd.Options{…})` にする。このサーバの場所（データ・モデル・設定）を守ることと、`work_dir_required` の一文はそのまま渡す。LoRA・ControlNet・hires のモデルの読み取りを守る 2 つめのリゾルバも、同じく `mcptool/workdir.New` で作る。`LocalPath` が `(reason, why)` を返すので、呼ぶ側は `why` を使う。`generate`・`upscale` は作業ディレクトリを `Resolve` だけから得る。
6. **起動（方針 §2.3）**: `runMCP` は `mcptool.New` でサーバを作り、`serve.Run` で動かす。標準出力は `serve.GuardStdout` で守る（いまの `redirectStdoutToStderr`）。ジョブは `serve.Options.Background` で止めて待つ（`DrainTimeout` はいまの 30 秒）。エンジンは、ジョブが待ち時間のうちに止まったときだけ `serve.Options.AfterDrain` で放す（止まらなかった描画がまだ使っているかもしれないため。いまの `finishMCP` と同じ）。ロガーは、いまと同じ Info 以上を stderr に出すものを `mcptool.Options` と `serve.Options` に渡す。サーバの名前は、いまと同じ `image-forge-mcp`。`instructions` は作るときに `mcptool.Info` に入れる。
7. **試験（方針 §5）**: ツールの試験は `tooltest` の上に書き直す。`tooltest.ProbeMatrix` を 1 本と、`tooltest.SchemaContract`（パスを返し `work_dir` を取る `generate`・`upscale` を名指し。`check_job` もパスを返すが、`work_dir` を取らない。ジョブの id から引くからである）を 1 本置く。コードは丸ごと比べる。移行の前後は `mcpsnap` で突き合わせる（前の記録は v0.32.0）。実物のエンジンの試験は、手元のモデルで動き、外へは何も出ない。
8. **依存**: `github.com/nlink-jp/mcptool` v0.1.5 を足す（`work_dir` を取るサーバの下限。ADR-031 §3）。
9. **版**: minor を上げる（v0.33.0）。

## 外から見える変化（mcptool の詳細設計 §5.1 から）

- `<`・`>`・`&` が逃がされずに届く。たとえば prompt の `&` が `\u0026` ではなく `&` で届く。値は同じ。
- 未知の名前・型の誤りの文言が、`invalid arguments: json: unknown field "…"` から `unknown argument "…"`・`argument "…" must be …` になり、`details.argument` に名前が入る。コードは、いまと同じ `invalid_arguments`。
- **大文字小文字の違う名前を断る。** いままでは、`Prompt` が `prompt` として通っていた。
- **やめた `work_dir` の綴り**（`workspace_root`・`workspaceRoot`・`workspace_dir`）は、`work_dir_required` の案内ではなく、ほかの未知の名前と同じ `invalid_arguments` になる（組織 ADR-021 §4 の 1 リリースの猶予は過ぎた）。
- 必須の欠けの `missing_argument` に `details.argument` が入る。空の値は `invalid_arguments` になる（上の 3）。
- 誤りが重なった呼び出しで、最初に返す誤りが変わりうる（未知 → 必須 → 型の順）。
- `list_models` の未知の `scope` が `invalid_arguments` になる。引数と関係の無い `list_models` の失敗は `internal_error` になる（上の 3）。
- ジョブの失敗の状態が `failed`、サーバが止まるときの取り消しが `cancelled` になる。`check_job` の説明も、この状態を挙げる。生きているジョブが 128 あると、次の `generate`・`upscale` は `too_many_jobs` で断る（上の 4）。

これらの変化は 1 つのコミットにまとめる。どれも殻を mcptool に替えたことから生じ、ほかと切り離しては得られない。

## 見つけた不具合（移行で閉じる）

- 大文字小文字の違う名前を受け入れていた（方針 §4、家系 C の 8 本）。
- ジョブ（方針 §4、三つ子）: panic でプロセスが終わる。取り消しの後、待ち行列に残ったジョブが「待ち」のまま残る。止まった後の `generate`・`upscale` が `job_id` を返し、そのジョブが「待ち」のまま残る（待ち行列が満ちていればいつまでも待つ）。走っていないジョブを「走っている間に取り消された」と記録する。130 個目からの `Submit` が待つ。

リリース前の検証で、移行とは別に見つけた不具合（それぞれ別の `fix:` コミットで閉じる）:

- `generate` の `batch` が 2 以上だと、必ず `render_failed` になっていた。エンジンは `<名前>-<添字>` で書くのに、ハンドラは 1 枚用の名前だけを読んでいた。各画像を seed + 添字で置き、1 枚ずつ `outputs` に返す。エンジンの名前の規則（`engine.OutputPath`）を公開し、両方がそれを使う。
- `batch` に上限が無かった。エンジンはバッチ全体をメモリに持ち、その数はモデルが選ぶ。1〜8 の外は `invalid_arguments`（`details.argument` は `batch`）で断る。9 以上は、いままでも必ず失敗していた（2 以上はすべて失敗していた）。0 以下は、いままでは 1 として通っていたが、これからは断る。意味の無い値を黙って読み替えないためである。
- バッチのとき、エンジンが書きうる 1 枚用の名前を、先に消していなかった。sd.cpp が求めたのと違う枚数を返すと、そこに置かれたリンクをたどって書きうる。エンジンは、枚数が違えば何も書かない（CLI の `gen --batch` と `serve` も同じエンジンを通るので、同じく失敗になる）。
- 一時ファイルの名前（`output/<名前>.tmp-<添字>.png`）が、利用者のファイルと重なりえた（たとえば前の `output_name` が `gen.tmp` の出力）。バッチがそれを上書きして消していた。エンジンはファイルを素の `os.Create` で開く（その名前のリンクをたどる）。ワークスペースは呼び出し側が書ける場所なので、エンジンはもうワークスペースに書かない。ジョブごとに、システムの一時ディレクトリに自分だけのディレクトリ（0700、名前は乱数、ジョブが終われば消す）を作ってそこへ描き、仕上がった画像だけを閉じ込めのルート越しに `output/` へ置く。ワークスペースの中の作業ディレクトリを 2 通り試し、レビューで取りやめた。ジョブごとに空にする共有の `output/.partial` は、同じワークスペースの 2 つのサーバが互いの描画を消し、相対の `output/` リンク越しに利用者のディレクトリを消した。その下にジョブごとのディレクトリを作る形は、落ちたサーバの分が残り、`.partial` がファイルだとどのジョブも失敗し、利用者のリンクを消した。
- バッチを置く途中で失敗すると、それまでに置いた画像が報告されないまま残っていた。これからは、どの画像も読み終えてから置く。それでも置く途中で失敗したジョブは、自分が新しく作った画像を消す。前からあった名前（同じ seed で前に描いた画像や、リンク）は、上書きしたまま残す。ファイルを置くときの一時名が `<名前>.tmp` に決まっていたので、呼び出し側がそこに置いたリンクをたどって書いていた。一時名は乱数にして排他的に作り（`O_EXCL`）、書き込みに失敗したときはそれだけを消す。
- `upscale` が、サーバが止まって取り消した後も画像を置き、エンジンの失敗では一時ファイルを残していた。
- 説明書の `invalid_arguments` の行が、素の `|` で表の欄を割っていた。

## Consequences

- `internal/mcp` には、ツール・スキーマ・コードの一覧・ワークスペースだけが残る。
- 作法の不具合は mcptool の 1 回の修正で直り、下限を上げれば届く。三つ子の 3 本（gem-scribe・voice-scribe・image-forge）が同じ形にそろう。

## Alternatives considered

| 案 | 採らない理由 |
|---|---|
| ジョブの管理を残し、ほかだけ mcptool にする | 三つ子の写しとその不具合が残る。方針 §2.5 |
| やめた綴りの案内を残す | 組織 ADR-021 §4 の猶予は 1 リリース。利用者の判断（2026-11-28）で特別扱いはしない |

## References

- 組織 ADR-031、ADR-030、ADR-021 §2・§4
- nlink-jp/mcptool v0.1.5: `docs/ja/migration.ja.md`、`docs/ja/design.ja.md` §2.3・§5
- ADR-0011（pathguard）、ADR-0012
- issue nlink-jp/image-forge#14
