# Plugin Runtime API 1.0

[Go の公開型](../pkg/pluginapi/api.go) と [権限検査](../pkg/pluginapi/policy.go) を全方式で共有する。受信時に版を照合し、実行権限は Core が決める。自作の組込み実装は [SDK](../pkg/sdk/sdk.go) から呼び出す。外部 Go コードの読込みは許可しない。

## 呼出し

`Manifest()` は契約情報、`Invoke(ctx, request, host)` は1回の実行を表す。`Request` には `api`、`method`、`url` を指定する。認可済みの操作 ID やアカウント参照が必要な機能は専用アダプターを経由する。`Result` は同じ版を返し、操作に応じて URL、リンク列、メタデータ、状態、待ち時間、転送計画を持つ。

| 操作名 | 期待する結果 |
|---|---|
| `match_url`、`normalize_url` | 適合の真偽、正規化後 URL |
| `resolve_link`、`crawl_links` | 取得先候補、順序付きリンク列 |
| `fetch_metadata`、`check_availability` | 名前・サイズ・MIME、利用可否 |
| `prepare_download`、`handle_download_error` | 転送計画、分類した失敗と待ち時間 |
| `get_plugin_capabilities`、`get_rate_limit` | 機能列、制限情報 |
| `authenticate`、`refresh_session`、`get_account_status` | 認証済みの参照、状態 |

表は語彙を定義する。各実装は提供する機能だけを `methods` に宣言する。未宣言の機能は `unsupported` で停止する。公開サンプルは [Hoster と Crawler](../plugins/examples/plugins.go) の2実装で、`prepare_download` と `crawl_links` を個別に宣言した。合成 URL から同じ計画を得る。リンクを返せるのは Crawler だけ。実サイトの認証、支払い、外部への書込みを行うアダプターは含まない。

## Manifest と権限

`schema` と `api` は文字列 `1.0` に固定する。ID、実装版、種別、実行方式、URL 全体に適用する Go 正規表現、操作、権限、制限とソース来歴を必須にする。実装版は非負10進数3項。依存 ID は任意。ソースの由来、版、ファイル、SHA-256、権利表示は記録用で、公開の許可は別に審査する。

- 操作名、オリジン、機能、依存 ID は ASCII 昇順で重複を禁止する。オリジンは小文字化したスキームとホストに明示ポートを保持する。末尾スラッシュ、ワイルドカード、資格情報は許さない。ポートの省略と明示は別の許可として扱う。
- `origins` のみでは通信を許さない。`http` と `session` は Broker、`download` は Core による転送、`links` と `metadata` は結果、`sleep` は待ちを許可する。`authenticate`、`charge`、`write` は別の承認内容が必要。`secret`、`log`、`temporary`、`random` は予約済みで、参照の解決やホスト関数を自動的に与えない。
- `limits` は呼出しのミリ秒、メモリバイト、命令数、HTTP 要求数、応答合計バイト。上限は60秒、256 MiB、10万命令、64要求、16 MiB。転送ファイル本体は別の Core 制限を使う。SDK は協調的に期限を渡し、要求数と応答容量を検査する。外部コードの隔離には個別ランタイムの強制制限が必要。
- 利用者とシステム双方の現在の許可、導入した Manifest のダイジェスト、上限を Core が認証済み主体ごとに照合する。過大な宣言は受け付けない。実行前後、各要求、転送開始時、再試行とリダイレクトで再照合する。DNS・接続先は [通信制御](../internal/network/client.go) で別に検査する。許可設定のない CLI で再起動しても、プラグインの計画を一般 HTTP に切り替えない。

## Download Plan

計画は転送の候補。`api`、`url`、`method`、`name`、`expires_ms`（UTC Unix ミリ秒）、`split`、`resume`、`connections`、`bytes_per_second`、`retryable` と `retries` が必須。サイズは未知と0を区別する。SHA-256 は小文字の16進表記。MIME は参考値。ファイル名とサイズ、ハッシュは [CLI](CLI.md) と同じ検査を通す。

1.0 の直接転送は、再実行可能な GET に限定する。消費型 URL と副作用を伴う処理は対象外。クエリ、任意ヘッダー、本文・セッション参照、後処理を要求する計画は拒否する。分割には再開を要する。同時接続は1〜16、再試行は0〜10で、ワーカー側の上限も適用する。上限速度0は計画側で制約なし。正の値を指定した場合はワーカーの共有上限が同等以下でなければ受け付けない。要求先への送信を許す前に期限を検査し、処理中も期限で打ち切る。

## 受付と復旧

[ADR 0002](adr/0002-transfer.md) に従う。以下は認証済みの Core 内部操作であり、プラグインに公開しない。

1. 利用者の新たな確定ごとに `sdk.Begin` で128ビットの乱数を生成する。呼出元は保存コールバックで永続化を完了してからキーを受け取る。応答消失時は保存したキーと承認内容を読み戻す。キーがない場合は要照合で停止する。
2. [Reserve](../internal/download/accept.go) で認証済み主体と受付キーのハッシュに一意制約を設け、Core 発行 ID と承認内容を結び付ける。転送計画と外部作用のどちらか一方だけを持つ。外部作用には種類、対象、ジョブ、アカウント参照、期限、課金なら最小通貨単位の金額と通貨を含める。予約自体は何も送信しない。
3. `Accept` で予約を受付済みにし、転送時には同じ ID のジョブも同一トランザクションで登録する。応答はコミット後。再受付時も権限・期限・承認内容を照合し、既存 ID、状態、試行番号を返す。受理済み計画の転送状態は ID で `Get` に問い合わせる。未決の操作に時間だけを理由とする削除はない。

DB は初回起動時に版1から版2へ更新する。既存のジョブと区間を維持し、操作表を追加する。旧版は版2を拒否する。旧版に戻す必要がある環境では停止中に専用ディレクトリ全体を退避する。新しい外部作用があれば、古いコピーから再送せず先に照合する。

## エラー

`invalid` は形式、`unknown_version` は版、`unsupported` は未実装、`denied` は権限、`expired` は期限、`retry_unsafe` は再実行不能、`intent_conflict` は承認内容相違、`unknown_operation` は照合不能、`needs_reconciliation` は結果不明を表す。`limit`、`cancelled`、`unavailable` は制限、取消し、利用不能。失敗時は結果を空にして公開用の分類だけを返す。生の例外、秘密や URL をエラー文に展開しない。
