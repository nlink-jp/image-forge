# ADR-0009: work dir は呼び出しごとの `work_dir` で受け取り、既定ルートと起動フラグを捨てる

- Status: Accepted —— その実装（work dir の検査）は ADR-0010（nlink-jp/pathguard）で置き換えた
- Date: 2026-09-13

> 追記（2026-11-29）: ここに出てくる `internal/mcp/workdir` は、ADR-0013（nlink-jp/mcptool への移行、組織 ADR-031）で mcptool に替わった。`work_dir` の取り次ぎ（`_meta` の読み取りと pathguard の誤りの写し）は `mcptool/workdir` が受け持つ。この ADR の決定そのものは変わらない。

## Context

組織 ADR-021（ファイル渡し MCP サーバーの work dir 契約）をこのサーバーに適用する。
参照実装は voice-scribe（ADR-0010）、絶対パス入力とブラックリストの形は
pcap-analyzer-mcp（ADR-0008）で確定済み。ここは受け取る側である。

このサーバーの出力先は 4 段のフォールバックを持っていた —— 呼び出しの
`workspace_root`、起動フラグ `--workspace-root`、config の `[mcp] workspace_root`、
そして最後に `~/.local/share/image-forge/mcp-workspaces`。後ろ 3 つはいずれも
**運用者が書いた場所**であり、呼び出し側がそこを読めるかは偶然でしかない。生成は
成功し、返ったパスだけが開けない、という形で失敗する。

4 ランタイム（Claude Code / ChatGPT Codex / gem-agent / lagent）の実測では、MCP の
`roots` も環境変数も半数には届かない。**呼び出しごとの引数だけが共通の経路**である。

## Decision

1. **引数は `work_dir`、`generate` と `upscale` で必須。** 意味は「呼び出し側が
   読み戻せる絶対パス」。ワークスペースは `<work_dir>/<workspace_id>/`。
2. **解決順は 引数 → `_meta["jp.nlink/work_dir"]` → エラー。**
3. **既定ルート・起動フラグ・config キーを全て削除する。** `--workspace-root` は
   ランタイム固有の値を起動行に埋める仕掛けであり、共有した登録ファイルでは
   未定義変数が無言で空文字に展開される。`[mcp] workspace_root` も同じ理由で消す。
4. **検証は閉じた一覧**（絶対 / `~` 無し / `..` 無し / 存在する dir / 書込可 /
   システム・資格情報の位置でない）。dir は作らない。**モデルストア
   （`store.Home()`）は拒否する** —— 生成画像がモデルの隣に落ちるのを防ぐ。
5. 入力画像（`init` / `mask` / `control`）は従来どおりワークスペース相対。
   `os.Root` によるカーネル封じ込めは変えない。
6. 強制はテスト: 旧綴りがスキーマに無いこと、`work_dir` を宣言したら必須であること、
   `_meta` 経路が通ること。

## Consequences

- **破壊的。** `workspace_root` を送る呼び出しは新しい名前を告げて拒否される。
  `[mcp] workspace_root` を書いた config は効かなくなる（キーは無視される）。
  *（2026-11-04 追記: config を nlink-jp/toml で厳格に読むようになったので、このキーは
  無視せず、起動時にこの ADR と `work_dir` を示して拒否する。）*
  `--workspace-root` を書いた登録行ではサーバーが起動しなくなる —— フラグが無くなった
  ため、`image-forge mcp` は「flag provided but not defined: -workspace-root」で終了する。
  登録行から削除すること
- `internal/mcp/workdir` は voice-scribe / pcap-analyzer / gem-scribe と同一ファイル
- 既定ルートが消え、`internal/mcp/workspace` は「呼び出し側 dir の下に作る」だけになる

## References

- 組織 ADR-021、voice-scribe ADR-0010（参照実装）、pcap-analyzer-mcp ADR-0008
- ADR-0003（MCP サーバーサブコマンド）— 既定ルートと呼び出しごとの `workspace_root` を
  導入した記録。本 ADR はその両方と、後から加わった `--workspace-root` フラグ・
  `[mcp] workspace_root` キーを撤回する
