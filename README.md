# JD-2J

JD-2J は、Java を常駐させずに動く軽量なダウンロードマネージャーを目指すプロジェクトです。Windows、macOS、Linux を対象に、Go での転送と既存プラグインの段階的な移植を検証しています。開発版では CLI、Web ブラウザー、デスクトップから HTTP/HTTPS の転送を管理できます。

## ファイルをダウンロードする

Go 1.26 でビルドし、自分だけが書き込める既存のディレクトリを指定してください。Java は不要です。以下の URL は例示用です。取得を許可されたファイルの URL に置き換えてください。

```sh
go build -o jd2j ./cmd/jd2j
mkdir -m 700 downloads
./jd2j get -dir downloads -parts 4 https://example.org/data.bin
```

画面から操作する場合は [接続と操作のガイド](docs/CONSOLE.md) を参照してください。デーモンを起動して端末で接続を承認すると、画面を閉じた後も転送を続けられます。

Windows では `go build -o jd2j.exe ./cmd/jd2j` で作成します。一括登録、別プロセスからの停止・再開、保存先と通信の制限は [CLI ガイド](docs/CLI.md) にまとめています。

## プラグインの仕様と検証

[Runtime API](docs/PLUGIN_API.md)、[Plugin IR](docs/PLUGIN_IR.md)、[DSL](docs/DSL_SPEC.md) は版1.0です。自作の [Hoster・Crawler](plugins/examples/plugins.go) と [DSL の例](plugins/examples/direct.yaml) を使って、許可範囲とデータの往復を検証できます。受入結果は [M1 の転送](docs/verification/M1.md)、[M2 の契約](docs/verification/M2.md)、[M3 の Java 互換試験](docs/verification/M3.md)、[M4 の DSL 実行](docs/verification/M4.md)、[M5 の変換と比較](docs/verification/M5.md)、[M6 の WASM](docs/verification/M6.md)、[M7 の一括検証](docs/verification/M7.md)、[M8 の操作画面・メモリ測定](docs/verification/M8.md)、[M9 の署名付き更新](docs/verification/M9.md) に記録しています。通常版では上流 Java クラスの実行を無効にしています。

[Java からの変換試験](docs/COMPILER.md) には IR 1.1 と DSL・[WASM](docs/WASM.md) の観測専用の入口を使います。合成応答で属性や抽出結果を比較でき、ファイルの転送はできません。

[更新と配布準備](docs/UPDATES.md)では、署名付きのリンク変換を `pluginctl` で検証・導入し、問題が起きた場合に独立して復旧できます。現在の配布物はローカル検証用です。

## M0 で分かったこと

固定した上流版で Hoster と Crawler の候補を **1,782クラス** 確認しました。3クラスから選んだ5メソッドでは、Java と変換後の実行結果が合成入力8件で一致しました。プラグイン全体の互換率は未測定です。

- [実現性と受入記録](docs/verification/M0.md) から [登録・依存・API 集計](docs/verification/M0-PLUGINS.md)、[互換実験と性能](docs/verification/M0-POC.md)、[技術評価](docs/verification/M0-STACK.md) を参照できます。
- [開発計画書 v0.1.0 Draft](docs/PROJECT_PLAN.md) は提供された原文です。現在の判断は [アーキテクチャ](docs/ARCHITECTURE.md) と [ロードマップ](docs/ROADMAP.md) に記録しています。
- [M0 の18件](docs/milestones/M0-ISSUES.md) と [GitHub Issues](https://github.com/geekjapan/JD-2J/issues?q=is%3Aissue+M0-) で作業範囲と受入条件を確認できます。

## 手元で検証する

Git、Python 3.13、JDK 21、Go 1.26 を用意し、リポジトリのルートで実行します。初回は Go の依存モジュールを取得します。

```sh
python3 scripts/test/core.py
python3 scripts/test/check.py
```

Windows では `python scripts/test/check.py` を使えます。[開発手順](CONTRIBUTING.md) に固定バージョンと検査範囲を記載しています。通常のテストには上流コード、Docker、実アカウントは不要です。

## 公開範囲

上流ソース、ビルド済みプラグイン、生成した IR、詳細な権利台帳、生ログはこのリポジトリに含めません。新規コードの配布ライセンスは未決定です。[権利監査](docs/LICENSE_POLICY.md)、[脅威モデル](docs/THREAT_MODEL.md)、[セキュリティ報告](SECURITY.md) も参照してください。
