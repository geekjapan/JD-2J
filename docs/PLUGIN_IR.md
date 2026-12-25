# Plugin IR 1.0

プラグインの処理を表す中間表現（IR）の仕様。変換器と実行環境の間で、プラグインの処理をこの形式で受け渡す。人が編集するときは [DSL](DSL_SPEC.md) を使う。版ごとの用途は[文書の一覧](README.md#プラグインを作る)にある。

[Go のモデルと検証器](../pkg/pluginir/program.go) を Core、変換器、実行環境の境界に置く。M0 の `m0.1` は実験用で、この形式への暗黙の読替えは行わない。API・版の扱いは [ADR 0003](adr/0003-runtime.md) に従う。

## 文書の形

`schema` は文字列 `1.0`。`manifest` は [API 1.0](PLUGIN_API.md) の Manifest。`functions` は宣言した `methods` と同じ順序・件数で、各要素に `method` と空でない `body` を持つ。関数の入口は呼び出す操作で一意に決まる。

式や文には `at`、`op`、`type` を必ず付ける。`at.line` と `at.column` は Manifest の `source.file` 上の1始まりの位置。生成器は入力の位置、元ファイルのハッシュ、リビジョン、権利情報を保持する。

[JSON Schema 2020-12](https://json-schema.org/draft/2020-12) の構造検査を先に行える。外部参照は以下のファイルをローカルで解決する。スキーマ ID は取得先を示さない。実行時は構造検査に加え、型・スコープ・権限と現在の許可の照合が必要。

| 文書 | スキーマ |
|---|---|
| 権限 | [permissions](../schemas/permissions/1.0.json) |
| 宣言 | [plugin-manifest](../schemas/plugin-manifest/1.0.json) |
| v1 で転送できる計画 | [download-plan](../schemas/download-plan/1.0.json) |
| IR | [plugin-ir](../schemas/plugin-ir/1.0.json) |
| DSL の JSON 表現 | [dsl](../schemas/dsl/1.0.json) |

## 正規化と検証

正規形は UTF-8、改行なし、余分な空白なしの JSON。フィールドは Go 構造体の宣言順、マップキーは文字列昇順、エスケープは Go 1.26 の `encoding/json.Marshal` の規則に従う。`omitempty` の空値は省略し、配列は原順を保持する。操作名と許可集合は重複のない昇順。Unicode の正規化や URL のデコードは行わない。

受信したバイト列をデコード後の再出力と比較する。重複キー、大小文字の誤り、未知フィールド、別のエスケープ、末尾データ、精度を失う数値をそのまま受理しない。数値リテラルは符号付き10進表記の文字列で、先頭の `+`、不要なゼロ、負のゼロ、範囲外は禁止。文字列が空の場合は `text` を省略する。編集用表現は [DSL 仕様](DSL_SPEC.md) を参照。

文書は1 MiB、命令は4,096個、入れ子は深さ32まで。命令の入力は順序付き `args`。`body` と `else` は文の列。

未対応命令、引数の数・型の不一致、未定義変数、権限不足、制限超過は失敗とする。命令に由来する診断は元位置と固定の分類を持つ。構文として読めない文書では元位置を推測しない。

## Protobuf フレーム

[定義](../api/protobuf/frame.proto) と [Go コーデック](../pkg/protocol/frame.go) はバージョン1。フィールド番号順に `version`、`request_id`、`kind`、`canonical_json`、必要時の `authentication` を1回ずつ記録する。`kind` は `ir`、`manifest`、`plan`、`request`、`result`、`error` のいずれか。JSON 本体を共通にして、型ごとに別の正規化方式が生じるのを防ぐ。

[Protobuf のエンコーディング](https://protobuf.dev/programming-guides/encoding/) のうちこのプロトコルで認めるのは1通りだけ。未知の番号・版、重複、順序違反、短い入力、非最短表現は拒否する。上限は1 MiBと256バイト。

認証欄はオフラインの往復検査では省略できる。32バイトの欄が存在するだけでは認証済みにならない。実際の IPC では別途認証と要求 ID の照合を要する。転送や操作を許すかどうかは [Core の受付](../internal/download/accept.go) で決める。

[契約試験](../tests/contracts/contracts_test.go) は [protocompile](https://pkg.go.dev/github.com/bufbuild/protocompile@v0.14.1) で原定義をコンパイルし、公式 Go ランタイムの動的メッセージと手書きの固定フレームのバイト列を照合する。[JSON Schema 検証器](https://pkg.go.dev/github.com/santhosh-tekuri/jsonschema/v6@v6.0.3) と protocompile は試験でのみ使用する。

## 1.1　観測用の拡張

[スキーマ](../schemas/plugin-ir/1.1.json) は Manifest 1.0 と同じ出所・権利情報を保持する。[DSL 1.1](DSL_SPEC.md) に対応する。通常の1.0実行器では1.1を、観測用入口では1.0を拒否する。観測用の操作は依存なしの単一の normalize_url、fetch_metadata、crawl_links、check_availability のいずれか。権限は metadata、links、http、session の部分集合。実行するための許可はプログラムの宣言と別に決める。

[変換器](COMPILER.md) は出所への照合を済ませた型付きの木を入力に、条件式の順序、変数の有効範囲、呼出し先、終了点を保持する。正規 JSON と DSL を保存し、畳み込んだ命令の元位置も別に記録する。代入を認めるフィールドと対象メソッド、例外の種類を限定する。1.1 の観測結果は本体への転送指示として受け付けない。

## 1.2　ネイティブ検査

[スキーマ](../schemas/plugin-ir/1.2.json) は依存なしの単一操作を定義する。Hoster は `fetch_metadata` か `check_availability`、Crawler は `crawl_links` に限定する。スキーマは形を定め、[検証器](../pkg/pluginir/program.go) が種別、操作と権限の組合せ、命令の型と資源枠を確認する。API と Manifest は1.0を維持する。

1.0 の命令から転送・待機を除き、セッション付きの追従、正規化結果と状態の返却を加える。`metadata` はメタデータ取得だけ、`links` はリンク抽出だけに付与できる。1.1 の私有状態、候補 URL を設定する観測命令、外部プラグインのロードには対応しない。[検査用の生成元](../internal/inspect/inspect.go) はプログラム内で組み立てるため位置を1行1列に固定し、生成元ファイル全体のハッシュを記録する。

## 1.3　非公開のメソッド比較

[ADR 0011](adr/0011-feature-observations.md) に従い [スキーマ 1.3](../schemas/plugin-ir/1.3.json) と専用の `LoadFeature` を追加する。1.1 の観測命令を引き継ぎ、型付きの単一の戻り値を [DSL の追加命令](DSL_SPEC.md#feature) で記録できる。権限は 1.1 の部分集合に限定し、1.0、1.1、1.2 のローダーはすべて 1.3 を拒否する。`cmd/compat -feature` がメモリ上で応答を再生し、DSL と WASM の出力を同じ形式で返す。通常の更新・転送では実行しない。

[タイトルの処理](adr/0012-title-observations.md) と [符号付き整数の記録](adr/0013-integer-observations.md) の追加命令は、非公開の 1.3 の型検査と両実行器だけが受理する。従来の 1.3 の入力は変更不要。新版で生成した追加命令を扱えない場合は検査を停止し、他の形式へ自動変換しない。
