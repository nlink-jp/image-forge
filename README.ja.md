# image-forge

macOS（Apple Silicon）向けのローカル拡散画像生成エンジン兼モデル運用 CLI。アニメ系
（Animagine XL / Illustrious / Pony 系）から汎用高品質（FLUX / SD3.5 / Z-Image / Qwen-Image-2.1）まで、
**内部設定を一切触らずに** ローカルで動かす。

モデルごとの落とし穴（CLIP-skip、SDXL fp16-fix 専用 VAE、native 解像度、sampler/steps、
予測方式）は **モデルプロファイル** に隠蔽して自動適用する。`image-forge` は `gem-image`
（クラウド Gemini）に対するローカル拡散版の対。

中核は [stable-diffusion.cpp](https://github.com/leejet/stable-diffusion.cpp)
（ggml/Metal）で、Go 単一バイナリに静的リンク。

## 動作要件

- **Apple Silicon（arm64）の macOS** + Metal。
- **メモリ: 16GB ベースライン（最低）/ 32GB 以上推奨。** SDXL / Z-Image / Anima は 16GB
  で快適。FLUX / SD3.5 は 16GB では Q4 量子化前提、32GB+ で快適。
- ビルドツールチェーン（エンジンビルド時のみ）: `cmake`、Xcode の **Metal Toolchain**、
  CGO 有効な Go 1.26+。

モデル本体は **同梱しない**。各自でダウンロードする（カタログが各モデルのライセンスと
コンテンツ格付けを表示する）。

## インストール / ビルド

```sh
brew install cmake
xcodebuild -downloadComponent MetalToolchain
make build-engine            # dist/image-forge に単一バイナリ

make build                   # ランタイム無しのスキャフォールドバイナリ（開発用）
```

## クイックスタート

```sh
# 1. モデル取得 — チェックポイント＋専用VAEをDLしプロファイル登録:
image-forge models pull animagine-xl-4 --allow-nsfw

# 2. 生成 — CLIP-skip / VAE / 1024 / sampler はプロファイルが自動で埋める:
image-forge gen -m animagine-xl-4 -p "1girl, cherry blossoms, masterpiece" -o out.png
```

## プロファイルの仕組み

各モデルは、良い出力に必要な設定（アーキ、CLIP-skip、専用VAE、native解像度、sampler、
steps、CFG、プロンプト前置）を encode した **プロファイル** を持つ。`gen -m <name>` は
それを自動適用し、明示的に渡したフラグが上書きする。これにより、Pony/Animagine の SDXL
モデルが CLIP-skip 2・1024 キャンバス・fp16-fix VAE を必要とすることを知らなくても、
正しく動かせる。

## コマンド

### `gen` — 生成

| フラグ | 意味 |
| --- | --- |
| `-p` | プロンプト（必須） |
| `-n` | ネガティブプロンプト |
| `-m` | インストール済みモデル名（`models list` 参照） |
| `--model-path` | モデルファイルの直接指定（レジストリを迂回） |
| `-o` | 出力パス（既定 `out.png`、バッチは連番付与） |
| `--seed` | シード（既定 42、`-1` = ランダム） |
| `--count` | 生成枚数。`--seed -1` と併用で各画像に別々のランダムseed（ファイル名は `<out>-<seed>.png`、seedを表示） |
| `--steps` `--cfg` `-W` `-H` `--sampler` `--scheduler` `--clip-skip` | プロファイルを上書き（`--scheduler`: discrete / karras / exponential / ays / …） |
| `--vae` | 外部 VAE（プロファイルを上書き） |
| `--prediction` | `eps` / `v`（v-prediction）/ `auto` を強制。既定はモデルプロファイル |
| `--batch` | 1回あたりの生成枚数（sd.cpp batch、連番seed） |
| `--init` `--strength` | img2img: 初期画像＋denoise強度（0..1、低いほど初期画像寄り） |
| `--mask` | inpaint（`--init` と併用）: マスクの白領域のみ再生成（init と同サイズ） |
| `--lora <name\|path>:<weight>` | LoRA 適用（複数指定可）。インストール済み LoRA はレジストリ名で解決、パスも可。レンダごとに適用＝**モデル再ロードなし** |
| `--control-net <name\|path>` `--control <image>` | ControlNet: 制御画像で生成を誘導（`--control-strength`、`--canny` でエッジ前処理）。**ControlNet を変えるとベースモデルが再ロードされる** |
| `--guidance` | Flux distilled guidance（**flux1-dev**、既定3.5）。大きいほどプロンプト追従。flux1-dev で最重要のツマミ |
| `--flow-shift` | flow-matching の timestep shift（Flux / SD3.5、既定: モデル任せ） |
| `--slg-scale` | **SD3.5** の skip-layer guidance: 0=off、~2.5 が良い値（layer 7–9 をスキップ）。txt2img 専用で、`--init`/`--mask`・ControlNet・hires.fix との併用や SD3.5 以外のモデルでは断る |
| `--img-cfg` | img2img / instruct 編集用の別 image CFG（既定: `--cfg` と同じ） |
| `--hires auto\|on\|off` | hires.fix（生成→拡大→ディテール付与の2nd img2imgパス）。`auto`(既定)はプロファイルに従う、`on`/`off`で強制 |
| `--hires-scale` `--hires-denoise` `--hires-upscaler latent\|lanczos\|nearest\|model` `--hires-model <name\|path>` | hires 微調整（既定: scale 1.5 / denoise 0.5。アップスケーラはプロファイル、無ければ設定の `[hires] upscaler` — `auto` なら ESRGAN（`[upscaler] default_model`、無ければ唯一インストール済みのもの）、無ければ latent） |
| `--no-metadata` | プロンプト/パラメータ/モデルを PNG に埋め込まない |

進捗は stderr への JSON 行ストリーム（`load` / `progress` / `done` / `error`）、
1 行 1 イベント。出力パスは stdout に表示。`progress` の割合は、`--batch`・`--count` の全画像と
hires.fix の工程を通して上がるだけで、メッセージは工程を示す（`image 2/3: step 5/20`・
`hires step 3/10`・`decoding the image`。`upscale` では `tile 3/16`）。`--count` では、
各回の先頭に `image i/N`（`--batch` のときは `render i/N`）が付く。

**メタデータ埋め込み**: 生成PNGは既定でプロンプト・パラメータ・モデルをテキストチャンクに
記録する — **AUTOMATIC1111互換の `parameters` チャンク**（Civitai/A1111 が解釈）＋
**`image-forge` JSON** チャンク。日本語等のUnicodeプロンプトは `iTXt`(UTF-8) で文字化けなし。
`--no-metadata` または config `[metadata] embed = false` でオフ（共有画像にプロンプトを
残したくない場合など）。

**ファイルパスは一切埋め込まない**。モデルは識別子（インストール済みならレジストリ名、
なければファイルのベース名）で記録するため、共有画像からディレクトリ構成やユーザー名が
漏れることはなく、`"loras": ["lcm-lora-sdxl:1"]` はそのまま再実行できる。入力画像
（img2img の init、ControlNet の control）は**記録しない** — 生成に効いたパラメータ
（`strength`、`canny`）だけを残す。

**クレジット表記**。クレジットが必要なモデルを使った場合、`image-forge` JSON に
`credit` フィールドが付き、レンダリングに関与した全モデル（ベースモデル + LoRA）の
クレジットが連結される。画像を共有する人がライセンスの求めるクレジットを付けられるように
するための**記録**であり、画素へは一切焼き込まない。寛容なモデルだけの生成では `credit`
は書かれない。各モデル自身のクレジットは `models list --json` にも `license_flags` と
並んで `attribution` として公開される。

### `upscale` — 画像の超解像

```sh
image-forge upscale <input> -o <output> [--scale N] [--model <name> | --model-path <path>]
```

既存画像に独立した Real-ESRGAN パス（通常4x）を実行。ESRGAN モデルはインストール済みの
`upscaler` 種別モデル（`--model`、例 `realesrgan-x4plus` / `realesrgan-x4-anime` を
`models pull`）か直 `--model-path` から解決。どちらも無ければ config `[upscaler]
default_model` かインストール済みが1つならそれを使用。進捗は stderr に JSON、出力パスは
stdout に表示。

### `models` — モデル運用

```sh
image-forge models list [--catalog|--all] [--json] [--kind K]   # インストール済み(既定)/カタログ/両方
image-forge models pull <name | hf:owner/repo/file | civitai:<versionId> | url> [--allow-nsfw] [--name N] [--kind K] [--arch A] [--trigger "a,b"]
image-forge models open <name> [--print]                        # モデルの Civitai / HF ページを開く（--print は URL のみ）
image-forge models import <path> [--name N] [--arch A] [--vae V] [--kind K] [--trigger "a,b"]
image-forge models quantize <name> --to <type> [--name N]
image-forge models relocate [--apply] [--to DIR]                # モデルディレクトリ移動後にレジストリを張り替える（--apply 無しは dry-run）
image-forge models rm <name> [--purge]                          # --purge は重みファイルも削除
image-forge models gc [--force]                                 # 孤立ファイルを回収（--force 無しは dry-run）
```

`models open <name>` はモデルのソースページ（Civitai モデルページ or Hugging Face リポジトリ）
をブラウザで開くので、わざわざ検索しなくてもモデルカードを読める（`--print` は開かずに URL を出力）。
同じ URL は `models list --json` に `page_url` として出るので、GUI の「モデルページを開く」導線も
これを読んでいる。

#### モデルを別ディスクへ移す

`config.toml` の `models_dir` が効くのは**これから pull するファイルの保存先**だけ。
インストール済みモデルはレジストリに絶対パスで記録されているので、`models_dir` を
書き換えても既存エントリは古い場所を指したままになる。移動は 3 ステップで行う:

```sh
mv /old/models/* /Volumes/Big/image-forge/models/   # 1. ファイルを移す
$EDITOR ~/.local/share/image-forge/config.toml      # 2. models_dir を設定
image-forge models relocate                         # 3. プレビュー → --apply
image-forge models relocate --apply
```

`models relocate` が記録パスを `<models_dir>/<同じファイル名>` へ書き換えるのは、
記録パスが**存在せず、かつ**その候補が存在する場合だけ。今のパスで解決できるモデルは
触らないし、候補が見つからない不在ファイルは推測せず「未解決」として報告する。
`--to DIR` で別ディレクトリを指定でき、これが取り消し手段でもある（旧ディレクトリを
`--to` に指定して再実行）。

実行するまでの間、`models list` は該当モデルを `MISSING` と表示し、生成も同じ案内を
出して拒否する。ロードできないモデルを黙って提示することはない
（[ADR-0008](docs/ja/adr/0008-models-dir-relocation.ja.md)）。同じ検査は「外付けボリュームが
未マウント」も捕まえるが、その場合は relocate ではなくマウントすること。

`models rm --purge` は重みファイルも削除するが、他のインストール済みモデルと共有する
ファイル（共通 VAE / テキストエンコーダ）と、管理下のモデルディレクトリ外のファイル
（in-place で import したもの）は残す。`models gc` はどのモデルも参照していないファイル
（DL 中断の `.part`、`--purge` 無しの `rm` で残ったファイル）をモデルディレクトリから回収する。
`--force` を付けるまでは報告のみ。

**どちらの削除も、実行前に必ず確認する。** `gc --force` と `rm --purge` は対象ファイルと
合計サイズを一覧表示し、インタラクティブ端末で `yes` の入力を要求する。stdin が端末でない
場合（スクリプト・パイプ・テスト）は拒否し、何も削除しない（＝自動化からの消去は不可能）。
唯一の例外は `--confirmed-by-frontend` で、信頼された front-end（GUI）が**自前の確認
ダイアログでユーザーに確認した後**に渡す。スクリプト用ではなく front-end 専用。

レジストリは 4 つの **kind**（`--kind diffusion|lora|controlnet|upscaler`）を持ちます。
ベースの拡散モデルに加え、単体では描画できない補助モデル 3 種です。LoRA と
ControlNet は学習時のベース**アーキテクチャ**を記録するため、非互換な組み合わせを
事前に弾けます（ADR-0006）。`gen`・`serve`・MCP サーバーは、インストール済みの
モデルと別のアーキテクチャ向けのインストール済み LoRA / ControlNet を、何かを読み込む前に
拒否します。比べるのは事実であるアーキテクチャだけ —— カタログ自身のものか、`--arch` で
指定したもの（検証あり: `sd15|sdxl|sd35|flux|flux2|zimage|anima|qwenimage21`。Pony・Illustrious・NoobAI は
`sdxl`）です。`--arch` を付けずに登録したものは登録名（`--name`、無ければファイル名）からの
推測を記録しており、比べません。
誤りと分かっている記録を覆すときは、`--arch` を付けて登録し直すか、LoRA / ControlNet の
ファイルをパスで渡してください。`models list --json` は各モデルの `arch_trusted`
（事実かどうか）を出すので、フロントエンドも同じ規則で絞り込めます。

```sh
image-forge models pull lcm-lora-sdxl          # LoRA も他のモデルと同じように取得
image-forge models list --kind lora --json     # フロントエンドが列挙する対象
image-forge gen -p "a red apple" -m animagine-xl-4 \
  --lora lcm-lora-sdxl:1.0 --steps 6 --cfg 1.5 --sampler lcm

image-forge models pull controlnet-canny-sdxl  # ControlNet（SDXL）
image-forge gen -p "a house at night, snow" -m juggernaut-xl-v9 \
  --control-net controlnet-canny-sdxl --control photo.png --canny

# カタログ外の LoRA は kind を明示する。無いとベースモデルとして登録される（ADR-0007）
image-forge models pull hf:owner/repo/lora.safetensors \
  --kind lora --arch sdxl --trigger "trigger_word" --name my-lora
```

**ControlNet** は **SD1.5**（`controlnet-canny-sd15`）と **SDXL**
（`controlnet-canny-sdxl`）の両方を同梱。エンジンは original 形式と **diffusers 形式の
SDXL ControlNet** の両方をロードできる（ロード時に名前変換）ため、多くの
canny/depth 等の ControlNet を `models import <path> --kind controlnet` で
（描画確認のうえ）登録できる。

多くの LoRA は効果を出すために**トリガーワード**をプロンプトに含める必要がある
（無いと LoRA はロードされるだけで**黙って何もしない**）。カタログに記録し、インストール時に
レジストリへ引き継ぎ、`pull` / `import` の完了時に表示し、`models list --json` では
`trigger_words` として公開する（フロントエンドが表示・自動挿入できる）。ローカルファイルの
登録時、およびカタログ外 ref の `pull` 時は `--trigger "a,b"` で指定する。

- **list**: 既定では**インストール済み**モデルを表示（名前・アーキ・格付け・
  ライセンス・パス）。pull した ESRGAN アップスケーラもアーキ `upscaler` として並ぶ。
  `--catalog` はカタログ（`installed` 列付き）、`--all` は両方をセクション分けで表示。
  いずれも `--json` で機械可読出力（各エントリに `kind`＝`""`/diffusion・`lora`・
  `controlnet`・`upscaler` のいずれか；installed→配列、catalog→`installed` フラグ付き配列、
  `--all`→`installed`/`catalog` 配列を持つオブジェクト）。
- **pull**: カタログ名をソースに解決し、チェックポイントと（カタログエントリなら）
  専用 VAE を DL してプロファイル登録。生の `hf:owner/repo/file` 参照、
  `civitai:<versionId>` 参照（Civitai モデルのダウンロードURLの数字。`CIVITAI_TOKEN` 必須）、
  直 URL も可。**多コンポーネントモデル**（FLUX等）は diffusion + テキストエンコーダ +
  VAE の全ファイルを自動でDL。ダウンロードはレジューム＋リトライ対応（大容量DL中に接続が
  切れても最初からやり直さない）。既に手元にある同一ファイル（別名で登録済みでも）は
  再ダウンロードせず再利用する。カタログ名は kind・アーキ・トリガーワードを自前で持つが、
  **カタログ外 ref**（生の `hf:`/`civitai:`/URL）は持たないため既定ではベース拡散モデル扱いになる。
  `--kind lora|controlnet|upscaler`（必要に応じ `--arch` / `--trigger`）で正しく登録すること。
  指定しないと LoRA が黙ってベースモデルとして入る（ADR-0007）。カタログ名に対する上書きは
  無視され（その旨を通知）、カタログが常に正となる。
- **import**: 手元のモデルファイルを登録。アーキは名前から自動判定（`--arch
  sdxl|sd15|sd35|flux|flux2|zimage|anima|qwenimage21` で上書き）。`--kind` / `--trigger` でローカルの
  LoRA/ControlNet/upscaler に印を付けられる（`pull` と同じ）。
- **quantize**: 登録済みモデルを `--to` ∈
  `q8_0 q5_0 q5_1 q4_0 q4_1 q2_k q3_k q4_k q5_k q6_k f16 f32` の GGUF に変換し、VAE を
  bake、`<name>-<type>` として登録。q8_0 ≈ ほぼ無劣化で約半分、q4_* ≈ 約1/3（省メモリ）。

### `serve` — 常駐モード

モデルを一度ロードして多数のリクエストを処理する（モデル変化時のみ再ロード）。毎回の
モデルロード＋Metal 初期化を回避。

```sh
image-forge serve < requests.jsonl
```

**入力** — stdin に 1 行 1 JSON:

```json
{"prompt":"1girl, cherry blossoms","model":"animagine-xl-4","seed":1,"output":"a.png"}
```

フィールド: `prompt`（必須）；`model` または `model_path`；任意で `negative`, `seed`,
`steps`, `cfg`, `width`, `height`, `sampler`, `scheduler`, `prediction`,
`clip_skip`, `batch`, `init`, `mask`, `strength`, `loras`（`["path:weight", ...]`）,
`control_net`, `control`, `control_strength`, `canny`, `output`, `vae`。任意
フィールドが無ければプロファイル既定にフォールバック。`seed: -1` でランダムseed（`done`
イベントで報告）。

**出力** — stdout に 1 行 1 イベント:
開始時 `{"kind":"ready"}`、（再）ロード時 `{"kind":"load","message":"<path>"}`、
進むごとに `{"kind":"progress","progress":0.5,"message":"step 4/8"}`（`gen` と同じく上がるだけで工程を示す）、画像毎 `{"kind":"done","output":"a.png"}`、
失敗時 `{"kind":"error","message":"..."}`。

### `mcp` — MCP サーバー（AIから使う）

画像生成を MCP（stdio 上の JSON-RPC 2.0）で AI に公開する。常駐エンジンを再利用。

```sh
image-forge mcp
```

voice-/video-studio の MCP サーバー同様 **file-mediated**（ツールは画像bytesではなく
ファイル**パス**を返す）。呼び出しごとに `work_dir`（呼び出し側が読み戻せる絶対パス）を
指定し、ワークスペースは `<work_dir>/<workspace_id>/`。生成PNGはその `output/` に出力。
フラグも既定値も無い — サーバーが選んだディレクトリは呼び出し側が開けるとは限らず、
返したパスが役に立たなくなるため。システム領域、ホームディレクトリそのもの、資格情報・エージェント制御の
場所、このサーバー自身のデータ・モデル・設定のディレクトリを `work_dir` にすると拒否し、そうした場所に入る
ワークスペース `<work_dir>/<workspace_id>` も拒否する。資格情報・エージェント制御の場所、このサーバーの設定
ディレクトリを生のパスで指した LoRA・ControlNet・hires のモデルと `.env` も拒否する（導入済みの名前は登録簿が
解決する）。ワークスペース内の入力画像も、`.env`、このサーバー自身のディレクトリ内、資格情報ディレクトリ直下の
リンクの行き先なら拒否する。これらと生のパスのモデルは、ファイルがあってもなくても拒否する。いずれも、
どんな綴りで渡しても（判定は [nlink-jp/pathguard](https://github.com/nlink-jp/pathguard)
が行う）。読み込むモデルのファイルを除き、サーバーが触るパスはすべてカーネルがそのワークスペース内に
封じ込める。ワークスペース
ディレクトリ自体も `work_dir` 配下の実ディレクトリでなければならない —
`<work_dir>/<workspace_id>` にシンボリックリンクが仕掛けられていれば、それを辿らずに
拒否するので、指定したディレクトリの外には何も書かれない。
生成は1〜2分かかるため**非同期** — `generate` は即座に `job_id` を返し、クライアントが
ポーリングする。
別の Unicode 正規化の名前とハードリンクはまだ通る。限界は [ADR-0010](docs/ja/adr/0010-pathguard.ja.md) に挙げる。

ツール:

- **`get_usage`** — 操作マニュアル（ワークスペースモデル・パラメータ・jobライフサイクル・
  リカバリ表）。最初に呼ぶ。
- **`generate`** — 生成を投入: `workspace_id` + `prompt`（必須）、任意で `model`,
  `negative`, `seed`, `steps`, `cfg`, `width`, `height`, `sampler`, `scheduler`,
  `clip_skip`, `batch`, `init`/`mask`/`strength`（img2img/inpaint、ワークスペース相対
  パス）, `loras`（`["name-or-path:weight"]`）, `control_net` + `control`（制御画像、
  ワークスペース相対）+ `control_strength` + `canny`, `hires`(auto/on/off) +
  `hires_scale`/`hires_denoise`/`hires_upscaler`/`hires_model`, `output_name`。
  `batch` は 1〜8 で、バッチの各画像が seed + 添字の出力として 1 件ずつ返る。`job_id` を返す。
- **`upscale`** — ワークスペース画像の Real-ESRGAN 拡大を投入: `workspace_id` +
  `input`（必須）、任意で `model`/`scale`/`output_name`。`job_id` を返す。
- **`check_job`** — `job_id` をポーリング: `state`（`queued`・`running`・`done`・`failed`、
  サーバが止まるときに止めたジョブは `cancelled`）・進捗、
  完了時に出力PNGパスとseed。
- **`list_models`** — インストール済み / カタログ（`scope`）。`models list --json` と同一ビュー。

エラーは構造化 `{code, message, details}`。クライアントには `image-forge` バイナリを
`mcp` 引数付きで登録する。設計は ADR-0003 を参照。

MCP の新旧両方の時代を話します。2026-07-28 版（`server/discover` で探る
クライアント）と、それより前の `initialize` の握手（2025-11-25・2025-06-18・
2024-11-05）を、組織の共通モジュール [nlink-jp/mcp](https://github.com/nlink-jp/mcp)
で話します。SIGINT・SIGTERM で、動いているジョブを取り消してきれいに止まります。
パイプで流し込んだ要求には、入力の終わりで終了する前にすべて答えます。
（[ADR-0012](docs/ja/adr/0012-mcp-through-nlink-jp-mcp.ja.md)）

ツールの作法は [nlink-jp/mcptool](https://github.com/nlink-jp/mcptool) から取ります。
引数はツールが動く前に読み（名前は大文字小文字まで一致させる）、引数の誤りは
`invalid_arguments`（無いときは `missing_argument`）で、`details.argument` に名前が
入ります。`check_job` の状態は `queued`・`running`・`done`・`failed`・`cancelled`
です。待ちと実行中が 128 あると、`generate`・`upscale` は `too_many_jobs` を返します。
（[ADR-0013](docs/ja/adr/0013-tool-conventions-through-mcptool.ja.md)）

## モデルとコンテンツ格付け

カタログは各エントリに `content_rating`（`safe` / `questionable` / `explicit`）と
`license` を付与する。questionable/explicit のモデルは明示オプトイン（`--allow-nsfw`）が
必要。最終判断は利用者に委ねる。

`license` には `license_source` が併記される —— **その条項をどのカードまたは
listing から読んだか**である。多くのエントリはバイト自体は量子化リポやミラーから
取得しており、そこは別のライセンスを宣言していることも、何も宣言していないことも、
条項の異なる基盤モデルのものであることもある。だから「どのカードを読んだか」を
記録してある。条項を自分で確かめるときに開くべきはそのカードである。

ダウンロード元は Hugging Face / Civitai / 直 URL。トークンは `HF_TOKEN` /
`CIVITAI_TOKEN`（環境変数）で渡す — **絶対にコミットしない**。

> **v-prediction 系モデル**（NoobAI v-pred）も動作する。モデルのプロファイルが
> v-prediction を自動設定する（`--prediction v|eps|auto` で上書き可）。eps 系
> （Animagine XL 4.0、Illustrious v1 / v2、Pony）も同様に動作する。

### Qwen-Image-2.1

```sh
image-forge models pull qwen-image-2.1        # 約 10 GB: DiT（Q4_K）＋ Qwen3-VL-8B ＋ 専用 VAE
image-forge gen -m qwen-image-2.1 -o cat.png \
  -p "a lovely cat holding a sign that says 'image-forge', photo, soft daylight"
```

- **text-to-image のみ。** 参照画像を使う画像編集にはまだ対応していない。
- **速いのは `qwen-image-2.1-turbo`**: モデル専用の固定の sigma 列で 8 ステップ、
  CFG 1。M2 Max で 1024x1024 が 20 分ではなく約 2 分で済む。エンコーダと VAE は
  `qwen-image-2.1` と共通なので、そちらを入れてあれば DiT（7.3 GB）だけを取得する。
  `--steps` か `--scheduler` を指定すると固定の sigma 列は使われなくなるが、
  その組み合わせを Qwen は評価していない。研究目的限定の条項とサイズの上限は同じ。
- **研究・評価目的に限る。** 重みは Qwen Research License で、商用利用は不可。
  生成した画像を例外とする条項もない。条項と帰属表示は `models list` に出る。
- **遅い。** プロファイルの既定値（1024x1024・40 ステップ・CFG 6・euler）で
  M2 Max では約 20 分かかる。`--flash-attn` で 1 割ほど縮む。蒸留モデルでは
  ないので、ステップを減らすと画質が落ちる。
- **画像は 2,097,152 画素まで**（1440x1440、あるいは 1920x1088）。幅と高さは
  32 の倍数に切り上げられる。この面積を超えると、ぼやけて縞の入った、プロンプトを
  無視した絵になる（1536x1536 と 2048x2048 は 35 分・51 分かけてそうなった）。
  そのため `gen`・`serve`・MCP サーバーは、これより大きいサイズ（初期画像や制御画像を渡したときはその画像のサイズ）と、拡大後が
  これを超える hires.fix を、何も読み込む前に拒否する。1024x1024・
  1280x1280・1440x1440 は正しく生成できることを確かめてある。
- **アニメ調**: `anime-fusal-qwen-image-2.1` はこのモデル用の LoRA（取得には
  `--allow-nsfw` が要る。条項は同じく研究目的限定）。強度は 0.6〜0.8、作者の
  指定どおり `--cfg 1 --steps 25` で使う。この設定なら 1 枚およそ 7 分になる:

  ```sh
  image-forge models pull anime-fusal-qwen-image-2.1 --allow-nsfw
  image-forge gen -m qwen-image-2.1 --lora anime-fusal-qwen-image-2.1:0.7 \
    --cfg 1 --steps 25 -o girl.png \
    -p "fusal style. A girl with long silver hair on a seaside road at dusk, anime illustration"
  ```

### Anima-Gem-2.9B

```sh
image-forge models pull anima-gem     # 約 7.3 GB: DiT 5.8 GB ＋ 共通の Qwen3-0.6B エンコーダと Qwen-Image VAE
image-forge gen -m anima-gem -W 1152 -H 896 --scheduler sgm_uniform -o ride.png \
  -p "1girl, solo, cycling, countryside road, bright blue sky, crisp summer clouds, pure 2D anime illustration, detailed background" \
  -n "worst quality, low quality, watermark, signature, text, 3d, 2.5d, bad anatomy, bad hands"
```

- **2.9B の Anima。** CircleStone の Anima のブロックを 28 から 40 に増やした
  Anima-2.9B を、さらに追加学習したもの。ほかの Anima エントリは 2B だが、
  これも同じ `anima` アーキテクチャとして読み込まれる（ブロック数は重みから
  読み取る）。エンコーダと VAE はほかの Anima エントリと共通なので、どれかを
  入れてあれば DiT だけをダウンロードする。
- **蒸留モデルではない。** プロファイルは CFG 4.5・28 ステップに設定してある。
  モデルカードがベンチマークに使った値である（推奨は CFG 3.5〜5・28〜50 ステップ）。
  ネガティブプロンプトを使うこと。カードは `--scheduler sgm_uniform` を勧めている。
- **場面を書き込む。** カードによれば、短いプロンプトでは明るく簡素な背景に
  寄る。背景・光・色合いを書くこと。
- **重みは非商用。** CircleStone Labs Non-Commercial License v1.2 —— 重みは
  非商用・非本番の利用に限られ、生成した画像は商用に使ってよい。カードは
  基盤モデル Cosmos の NVIDIA Open Model License にも服すると書いている。
  条項と帰属表示は `models list` に出る。
- **版を名前で固定してある。** `anima-gem` は v1.1 で、第三者の重みを含まない
  作者の版。`anima-gem-v2` は第三者による Anima の調整版（SilvermoonMix。同じ
  CircleStone のライセンス）の上に学習してある。`anima-gem-v3` は作者がいま生成用に
  勧める版で、v2 を土台に別の第三者（`_Luner_`）の重みも混ぜている。その重み自体の
  条件はカードに書かれていないので、`review` フラグを付けてある。どれも
  ファイルを名前で取るので、入れたモデルが知らないうちに変わることはない。
- **負荷。** M2 Max で 1152x896・28 ステップの 1 枚に約 5 分半（同じ設定の 2B の
  `anima-yume` の約 1.35 倍）、メモリの最大使用量は約 8 GB。

### FLUX.2 [klein] 4B

```sh
image-forge models pull flux2-klein-4b     # 約 13 GB: DiT（Q8_0）＋ Qwen3-4B ＋ FLUX.2 の VAE
image-forge gen -m flux2-klein-4b -o apple.png -p "a red apple on a wooden table, photo"
```

- **Apache-2.0** で、商用利用も可（9B の klein は非商用なので、カタログに入れていない）。
- **`flux2-klein-4b` はステップ蒸留版**: CFG 1・4 ステップで、ネガティブプロンプトは
  効かない。M2 Max で 768x768 が約 25 秒。**`flux2-klein-base-4b`** は蒸留していない版で、
  CFG 4・28 ステップ、ネガティブプロンプトが効く。エンコーダと VAE は共通。
- **独自のアーキテクチャ（`flux2`）。** FLUX.1 の LoRA・VAE・エンコーダは使えない。
  Qwen3-4B のエンコーダは `z-image-turbo` と同じファイルで、入っていれば使い回す。

## 設定

- **データディレクトリ**: `$IMAGE_FORGE_HOME`（既定 `~/.local/share/image-forge`）に
  モデルレジストリ（`registry.json`）と DL 済みモデルファイル（`models/`）を格納。
- **モデルディレクトリ**（大容量ディスク向け）: config の `models_dir`（または
  `$IMAGE_FORGE_MODELS_DIR`）で数GBのモデルファイルを別の場所に置ける。**新規** pull に
  適用され、インストール済みモデルはレジストリの絶対パスを保持するため両方の場所が共存する。
  既存のモデルを移す場合はファイルを移動したうえで
  [`models relocate --apply`](#モデルを別ディスクへ移す) を実行する。
  小さな `registry.json` はデータディレクトリに残る。
- **設定ファイル**（任意）: `~/.config/image-forge/config.toml`（`$XDG_CONFIG_HOME` /
  `$IMAGE_FORGE_CONFIG` を尊重）。`default_model` / `output` / `allow_nsfw` /
  フォールバックトークン、hires アップスケーラ方針（`[hires] upscaler` 既定 `"auto"`＝
  `[upscaler] default_model` の ESRGAN、無ければ唯一インストール済みのもの、それも無ければ内蔵
  latent）を設定。
  [`config.example.toml`](config.example.toml) をコピーして編集。（v0.5前の場所
  `$IMAGE_FORGE_HOME/config.toml` も後方互換で読む。）設定ファイルにある知らないキー
  （打ち間違いなど）は黙って無視せず、そのキー名を示してエラーにする。
- **Flash attention**（opt-in）: `[performance] flash_attn = true`（または `gen
  --flash-attn`）。Apple Silicon では native 解像度で中立、**大きい/hires** 描画でのみ
  わずかに高速。出力が少し変わるため、同一 seed の出力を安定させるべく既定はオフ。
- **VAE タイル分割デコード**（opt-in）: `[performance] vae_tiling = true`（または `gen
  --vae-tiling`）。最終 latent を重なりのある 256px タイルに分けてデコードし、VAE デコード
  時のメモリを抑える。これにより、通常 VAE デコード段でメモリ不足になる **高解像度/hires**
  描画（16 GB 機での典型的な失敗点）が完走できる。わずかに遅くなり、ほぼ見えない継ぎ目が
  出るため既定はオフ。高解像度描画がデコード段で落ちる場合に有効化する。
- **ロード時の重み量子化**: `[performance] wtype = "q4_k"`（または `gen --wtype q4_k`）。
  f16 チェックポイントの重みを**読み込み時に量子化**し、事前変換した GGUF やディスク上の
  2つ目のコピー無しで、より大きなモデルを 16/32 GB に載せられる。`models quantize` の型
  （`q8_0`…`q4_0`、`f16`/`f32` はフル精度）が使える。空=元の重みのまま。品質と引き換えの
  メモリ節約で、変更するとモデルが再ロードされる。
- **トークン**: `HF_TOKEN`（gated HF リポ）、`CIVITAI_TOKEN`（Civitai DL）。環境変数が
  設定ファイルより優先。**トークンは絶対にコミットしない。**

## 開発

```sh
make build          # スキャフォールドバイナリ（ランタイム無し）
make build-engine   # sd.cpp ランタイム込みの完全版
make test           # go test（third_party 除外）
make vet
make verify-vendor   # 同梱ランタイムが「固定した上流＋third_party/patches」であることの検査
make test-engine     # リンクしたランタイムに対するエンジンのテスト（Makefile を参照）
```

同梱の stable-diffusion.cpp は、固定した上流のコミットに `third_party/patches/` のパッチを
当ててビルドする（[ADR-0011](docs/ja/adr/0011-vendored-patch-fp8-metal.ja.md)、
[ADR-0014](docs/ja/adr/0014-sdcpp-options-api-and-dgl.ja.md)）。`make deps` は並列 4 ジョブで
コンパイルする。変えるときは `SD_JOBS` を指定する。

**util-series** の一員。構造と注意点は [AGENTS.md](AGENTS.md)、カタログへのモデル追加は
[docs/ja/adding-a-model.ja.md](docs/ja/adding-a-model.ja.md)、設計全体は
[docs/ja/image-forge-rfp.ja.md](docs/ja/image-forge-rfp.ja.md) を参照。

## ライセンス

MIT — [LICENSE](LICENSE) を参照。

配布バイナリは [stable-diffusion.cpp](https://github.com/leejet/stable-diffusion.cpp)
（MIT, © 2023 leejet）と [ggml](https://github.com/ggml-org/ggml)（MIT,
© 2023–2026 The ggml authors）を静的リンクしている。モデルの重みは同梱せず、各モデルは
それぞれのライセンスに従う（`models list` で表示）。
