# ADR 0008　転送プロセスと操作画面の分離

2026-12-19 採択。[既存のキュー](0002-transfer.md) に対して、デーモンがワーカーを保持する。Web とデスクトップは同じ HTML、CSS、JavaScript を使い、CLI は `remote` で同じ REST API を操作する。従来の CLI も維持する。

## 表示と配信

- 画面は小さく、編集対象がフォームとキューに限られる。標準の DOM、Fetch、[Server-Sent Events](https://developer.mozilla.org/en-US/docs/Web/API/Server-sent_events/Using_server-sent_events) で実装する。Svelte や TypeScript のビルド工程は導入しない。表示はテキストとして追加し、取得先の HTML を解釈しない。操作ボタンのフォーカス維持のため、同じ ID のジョブは行を再利用する。
- デスクトップは [Wails v3.1.0](https://github.com/wailsapp/wails/releases/tag/v3.1.0) を別モジュールに固定し、OS の WebView にローカルの画面を表示する。アプリ独自のネイティブ呼出し機能を登録しない。Windows のみ CGO 無効、Linux は GTK 3 向けのタグを使用する。[標準ビルドとの違い](https://v3.wails.io/guides/build/cross-platform/) を含めた手順は [操作ガイド](../CONSOLE.md) に記す。第三者のバイナリはリポジトリに同梱しない。
- 進捗通知は永続キューの最新状態に基づく。再接続で欠落した状態遷移を個別に再生しない。全件走査のため、多数の履歴を保持する構成はページ分割と変更番号による通知を検討する。配信先は最大8本。読取り期限、書込み期限、ヘッダー・本文の上限を設ける。

## 接続と認可

[OWASP REST Security](https://cheatsheetseries.owasp.org/cheatsheets/REST_Security_Cheat_Sheet.html) と [CSRF 対策](https://cheatsheetseries.owasp.org/cheatsheets/Cross-Site_Request_Forgery_Prevention_Cheat_Sheet.html) を参照した。端末操作者を承認者とし、HTTP だけでは権限を取得できない。セッションの秘密は要求したクライアントに一度だけ渡し、サーバーはハッシュを保持する。承認コードを知っても HTTP の認証には使えない。承認待ちを含む全体の同時セッションと要求頻度を制限する。悪意あるクライアントが枠を使い切る可能性があるため、待受け範囲を最小限にする。

送信先の Host と送信元の Origin を検査する。書込みは独自ヘッダーと JSON に限定し、認証にブラウザーの自動送信情報を使わない。平文の待受けとデスクトップの表示先はループバックのみ。WebKit が同一オリジンの POST に対して `Origin: null` を送る現象をローカルで確認した。参照元送信ポリシーを `same-origin` に設定し、受信時の `null` 拒否を維持する。クエリを含む画面 URL を拒否し、異なるオリジンには参照元を送らない。

[API 定義](../../api/openapi/console.yaml) の契約は [OpenAPI 3.1.1](https://spec.openapis.org/oas/v3.1.1.html) を使用する。API v1 のアカウントはキューの操作権限。サイト認証と Secret Broker は [ADR 0004](0004-contracts.md) の制限に従う。スクリプトで実在アカウントに接続しない。

## 検証条件

[画面試験](../../scripts/test/interface.py) は OS ごとに CLI、ブラウザー、デスクトップの3経路を操作する。合成の配信元を許可し、画面内のテストドライバーを読み込む入口は、タグ付きの [試験専用バイナリ](../../tests/ui/main.go) にだけ置く。認証と承認、API、Web 資産、キュー、転送処理は通常版と共有する。[WCAG 2.2](https://www.w3.org/TR/WCAG22/) を参考にフォームのラベル、フォーカス、通知と進捗の名前、狭い画面の折返しを確認する。適合認証や音声読み上げの実機試験は含まない。

常駐メモリはウィンドウ、デーモン、子プロセスを合算する。macOS では起動前後に新しく現れた WebKit 専用プロセスも数える。複数アプリが同時に起動した場合の誤算入や共有ページの重複計上があり得る。性能目標の見直しは同じ条件の3 OS 測定を基に行う。
