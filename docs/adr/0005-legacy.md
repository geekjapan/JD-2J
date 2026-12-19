# ADR 0005　Legacy の起動条件と照合不能な操作

2026-12-19 採択。[0002](0002-transfer.md)、[0003](0003-runtime.md)、[0004](0004-contracts.md) のうち、隔離された実験での起動と IPC、Core の送信権を決める。

## 起動条件

通常ビルドでは全 OS で起動を拒否する。検証用 Java コードの起動と、上流クラスの起動を分ける。後者は `legacy_lab` を明示した開発ビルドだけで、照合済みの固定入力に限る。実行環境はローカルの [Docker の none ネットワーク](https://docs.docker.com/engine/network/drivers/none/) を使った Linux。Windows の [Job Object](https://learn.microsoft.com/en-us/windows/win32/procthread/job-objects) によるプロセス管理や macOS の個別制限が通っても、AppContainer や署名済み [App Sandbox](https://developer.apple.com/documentation/security/app-sandbox) の代替として製品を有効化しない。

[起動前検査](../../tools/legacy/sandbox.py) はローカル Unix ソケット、非特権ユーザー、作業領域、固定イメージ、全ランタイムのツリーを照合する。起動ごとに別のコンテナを作り、外部のホーム領域と書込み可能なホスト領域は渡さない。ルートと入力は読取り専用。専用 tmpfs 以外にユーザーデータを保存しない。権限の追加、権限昇格、外部通信、ポート公開、イメージ取得は禁止。[リソース制約](https://docs.docker.com/engine/containers/resource_constraints/) は2 CPU、2 GiB、128 PID、スワップなし。JVM を起動する前に [M0 ガード](../../tools/m0/lab/guard.py) と [追加検査](../../bridge/jdownloader/limits.py) の両方を通す。

[監督処理](../../runtime/legacy/supervisor.go) は最初の要求で起動し、同じ主体・同じ Manifest にだけプロセスを再利用する。同時呼出しには利用不能を返す。主体または版の変更、通信失敗、期限切れ、アイドル5秒でコンテナごと回収する。外側の制限は120秒で、回収エラーを検出した監督処理は以降の起動を拒否する。同期処理に要する時間は呼出しの期限を超える場合がある。

## IPC

親子の非公開パイプを使い、起動ごとに Go が生成する32バイトの一時鍵を最初に標準入力に渡す。引数、環境、ファイル、ログには入れない。その後は4バイトのビッグエンディアン長と、最大65,536バイトの [Protobuf フレーム](../PLUGIN_IR.md)。認証欄を除いた正規フレームに対して HMAC-SHA-256 を計算する。フレームの種類、本文と `r1` からの連番が認証対象となる。[Java 実装](../../bridge/jdownloader/Wire.java) と [Go 実装](../../runtime/legacy/channel.go) は改変、順序違反、要求と応答の取り違え、未知の型、過大なメッセージを拒否する。

認証はパイプ上の相手とメッセージを照合する。JVM 内のコードや返値の正しさは保証しない。Core で改めて権限を照合し、実験は固定入力、ループバックの合成応答、結果の読取りだけを許可する。上流の例外内容や資格情報を公開エラーに転記しない。

## 結果不明の停止

[ExecuteEffect](../../internal/download/effect.go) は Core 内の信頼する送信担当だけが使う。送信担当には同じ操作 ID を渡し、リダイレクトや内部再送を禁止する。Java と試験プラグインに送信権を渡さない。確認済みの受付に対し、SQLite で `accepted` かつ試行0の1行だけを試行1に変更する。この保存を済ませた担当だけが権限と期限を再検査し、送信できる。

送信中は、他のすべての担当や再起動後から見える状態を先に `needs_reconciliation` にする。送信前に異常終了しても二重送信を避けられる。成功応答を確認し記録できた場合だけ `completed` にする。確定できなければ自動再試行は行わない。外部サービスの結果照会や利用者による照合は未実装。実際の支払いを扱う経路はない。
