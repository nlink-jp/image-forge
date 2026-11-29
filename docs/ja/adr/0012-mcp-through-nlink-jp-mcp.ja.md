# ADR-0012: MCP のプロトコル層を nlink-jp/mcp にする — 新旧両方の時代を話す

| 項目 | 値 |
|-------|-----|
| Status | **Accepted**（2026-11-28） |
| Date | 2026-11-28 |
| Binds | image-forge（`image-forge mcp`） |
| Decision makers | nlink-jp maintainers |
| Triggered by | 組織 ADR-030（MCP の実装は新旧両方の時代を話し、プロトコル層は nlink-jp/mcp だけから取る）。issue nlink-jp/image-forge#13 |

## Context

`internal/mcp/mcpserver`・`internal/mcp/transport`・`internal/mcp/jsonrpc` は、手書きの stdio MCP サーバだった。
版は固定の 2024-11-05 で、旧方式（`initialize` の握手）だけを話す。そのため、2026-07-28 版の新方式専用のクライアント
からはつながらない。image-forge は家系 C（mcpserver。nlink-jp/mcp の文書 server-migration §1）に属し、兄弟の
gem-scribe・voice-scribe も同じ決定をする。家系の参照実装は data-toolbox-mcp（同リポの ADR-0013）である。実際の
相手の測り直し（2026-11-27、ADR-030 §7）は asn-lookup の ADR-0001 にある。Claude Code 2.1.311・gem-agent・lagent は、
どれも両対応だった。

## Decision

> この ADR の `mcpserver`・`transport`・stdout の付け替え・引数の読み取りの決定は、ADR-0013 で置き換えた。サーバは mcptool の `New`・`Add` と `serve.Run` で動き、stdout は `serve.GuardStdout` が守り、ジョブは mcptool/job が受け持つ。

共通の方針（nlink-jp/mcp の `docs/ja/server-migration.ja.md`、v0.3.0）に従う。このリポに当てはまる項目は次のとおり。

1. **外から見える形は変えない（方針 §2）。** `mcpserver.New(name, version, transport, logger)`・`RegisterTool`・
   `Tools`・`Call`・`SetInstructions`・`RequestMeta`・`WithRequestMeta`・`RawResult`・`ContentBlock` を残し、足す
   ものは無い。`Serve(ctx)` は、登録順に `AddTool` してから `ToolServer.Serve` を呼ぶ。ハンドラの値は、これまでと
   同じ形の結果に写す。`req.Meta` は ctx に載せる。`Call` は、ツールの試験が使うプロセス内の道として残す。
2. **transport（方針 §2）**: `transport.NewStdioTransport(in, out)` は、入出力の入れ物として残す（`In`・`Out`）。
   1 MiB の `bufio.Scanner` と、読み書きの処理は消す。stdout の確保（fd 1 を stderr に向け、プロトコルは専用の複製に
   流す）はそのまま。`internal/mcp/jsonrpc` は消す。
3. **選択肢（方針 §2）**: `Workers` は 1（呼び出しは 1 つずつ処理していた）、`QueueDepth` は 256。ロガーが無ければ、
   `New` は Warn 以上を stderr に出す（これまでは捨てていた）。
4. **信号（方針 §2）**: SIGINT・SIGTERM は `signal.NotifyContext` が受け取っていたが、旧のループは行と行の間でしか ctx を見なかった。そのため、入力を待っている間の信号は、stdin が閉じるまで放っておかれた。常駐のエンジンも、そのときになって初めて手放された。いまは、それらがサーバの ctx を、ひいてはジョブのマネージャの ctx を、読み取りの途中でも取り消す。`Serve` はモジュールのシャットダウンの猶予（5 秒）のうちに戻り、エンジンは閉じられる。
5. **変わる振る舞い（方針 §4）**:
   - 未知のツールは -32601 から -32602 になる。`ping` には -32601 ではなく `{}` を返す。
   - initialize の前の `tools/*` は -32602 になる。オブジェクトでない `arguments` も -32602 になる。
   - `"id":null` の要求は -32600 になる（これまでは通知として黙っていた）。
   - 1 行の上限は 1 MiB から 16 MiB になる。上限を超えた行は -32600 を返して読み続ける（これまでは止まった）。
     空行には答えなくなる（これまでは -32700）。
   - stdout への書き込みの失敗で止まる（これまではログに出して読み続けた）。
   - ツールの panic には -32603 を返し、サーバは動き続ける（これまではプロセスが終わった）。
   - 版は 2024-11-05 固定から、旧方式の交渉と新方式に変わる。
6. **取り消し（方針 §5）**: `notifications/cancelled` で呼び出しの ctx が取り消され、モジュールはその呼び出しには
   答えない。`generate` and `upscale` は、いつもサーバの寿命の ctx のジョブとして動くので、それを出した呼び出しを取り消しても
   止まらない。同期のツールは読むだけである。信号はジョブを取り消す。
7. **依存**: `github.com/nlink-jp/mcp` を足す。
8. **版**: minor を上げる（v0.32.0）。

## 見つけた不具合（別の fix コミットで直した）

- **入力の終わりで、動いている描画が使っているエンジンを解放していた。** EOF で、ジョブがまだ `generate_image` の中に
  いる間に `Serve` が戻り、後回しにした `re.Close()` が、その描画が使っている `sd_ctx` を解放していた。ネイティブの
  メモリを解放後に使うことになり、`.tmp.png` が残ることもありえた。モジュールで信号がすぐに `Serve` を終わらせるように
  なると、信号でも同じ解放に至る。いまは、`Serve` が戻ったら、信号でも EOF でも（stdin を閉じたクライアントは、もう
  結果を受け取れない）ジョブを取り消し、動いている描画が止まるまで最大 30 秒待ってからエンジンを閉じる（`drainJobs`・
  `Manager.Wait`。別のコミットで直した。試験つき）。
- **入力を待っている間の信号が無視されていた。** `signal.NotifyContext` が受け取っていたが、行と行の間でしか見ないので、
  stdin が閉じたときに効いていた。モジュールの `Serve` は、それですぐに戻る（項目 4）。
- **待ち行列のジョブが、取り消しの後に始まることがあった。** 働き手の `select` は、空いた待ち行列と取り消された ctx の
  どちらも選びうるので、取り消しの後に待ち行列のジョブを取って始めることがあった。そのとき取ったジョブは、もう始めない
  （50 回まわす試験つき）。
- **待ちが時間切れになっても、エンジンを解放していた。** 30 秒の待ちのうちに描画が止まらなければ（モデルの読み込みは
  止められない）、いまはエンジンを解放せず、プロセスの終わりに任せる（`finishMCP`。どちらの場合も試験で確かめる）。描画の途中で取り消されたジョブは画像を置かず、
  一時のファイルを消す。
- **サーバが取り消したジョブを、「context canceled」という失敗として記録していた。** いまは「the job was cancelled: the
  server shut down while it ran」と記録する。

## Consequences

- 新方式専用のクライアントからもつながる。旧方式のクライアントには、これまでどおり答える。
- 試験はモジュールの `client` で動かす（`internal/mcp/mcpserver` と、`mcp` サブコマンドの試験）。探りのクライアント
  3 種の組み合わせと、信号の試験を足した。ツールの試験は、これまでどおり `Call` でハンドラをプロセス内で呼ぶ。

## Alternatives considered

| 案 | 採らない理由 |
|---|---|
| `mcpserver` を消し、ツールを直接モジュールに登録する | ツールと試験の登録の形がすべて変わる。薄い層を残せば、ツールは変わらない |

## References

- 組織 ADR-030、ADR-025
- nlink-jp/mcp v0.3.0: `docs/ja/server-migration.ja.md`
- data-toolbox-mcp ADR-0013（家系 C の参照実装）
- asn-lookup ADR-0001（実際の相手の測り直し）
- issue nlink-jp/image-forge#13
