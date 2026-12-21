# JD-2J

JD-2J は Windows、macOS、Linux で動く開発中のダウンロードマネージャーです。Go 製の転送エンジンを CLI、Web ブラウザー、Wails、[ネイティブ画面](docs/CONSOLE.md#ネイティブ画面)から操作できます。一般の HTTP/HTTPS 転送と下記の検査は Java や外部 LLM を使わずに実行できます。

検証用の[ベータ版候補](docs/BETA.md)は、macOS arm64、Linux amd64、Windows amd64 で[再ビルド、転送、復旧](docs/verification/M21.md)を確認しました。一般配布は保留中です。

完了した転送を1件表示し、3 OS で各構成を計30回測定しました。150 MB 以内に収まったのはネイティブで30回、小型 Wails で0回、大型 Wails で0回でした。[測定条件と機能差](docs/verification/M19.md)を参照してください。

## ファイルをダウンロードする

Go 1.26 でビルドし、自分だけが書き込める既存のディレクトリを指定してください。Java は不要です。以下の URL は例示用です。取得を許可されたファイルの URL に置き換えてください。

```sh
go build -o jd2j ./cmd/jd2j
mkdir -m 700 downloads
./jd2j get -dir downloads -parts 4 https://example.org/data.bin
```

[デーモンに接続](docs/CONSOLE.md) すると、Web・デスクトップの「リンクを追加」や CLI の `remote` で、保存名と取得先を確認してからキューに登録できます。画面を閉じても転送は続きます。上の `get` はすぐに取得を開始します。

Windows では `go build -o jd2j.exe ./cmd/jd2j` で作成します。一括登録、別プロセスからの停止・再開、保存先と通信の制限は [CLI ガイド](docs/CLI.md) にまとめています。

## プラグインで検査する

[検査ガイド](docs/NATIVE.md) の JSON を使うと、`pluginctl inspect` でメタデータ、リンク抽出、可用性を通信せずに試せます。検査結果を自動で転送キューに入れることはありません。

署名付きの自作 Crawler を導入し、[デーモンで信頼先を指定](docs/CONSOLE.md)すると、CLI・ブラウザー・デスクトップ・ネイティブ画面から利用できます。取得先と保存条件を確認して承認すると、Core が1接続で保存します。更新や復旧後は再承認が必要です。初回導入と検証鍵の変更には、別経路で確認した署名済みファイルの SHA-256 が必要です。[更新の試験結果と制限](docs/verification/M20.md)を確認してください。

固定版の1,782候補のうち、[共通親のページ抽出](docs/verification/M17.md)までに389クラス、受信クラスとメソッドの組で391組を合成入力1,301件で検証しました。未試験の1,393件は、権利保留123件、未登録1件、審査済みの比較ケースなし1,269件です。[クラス単位の比較](docs/verification/M18.md)では自作の Hoster と Crawler 各1件が Java なしで動作しました。固定版では9件に未対応の入口があり、クラス全体の一致を確認したものは0件です。固定版での Java の必要性は未測定です。上流由来の変換物は同梱していません。

| 用途 | 入口と仕様 |
|---|---|
| 通常の転送 | [Runtime API](docs/PLUGIN_API.md) と [Plugin IR](docs/PLUGIN_IR.md) 1.0。自作の [Hoster・Crawler](plugins/examples/plugins.go) と [DSL の例](plugins/examples/direct.yaml) で確認できます |
| Java との比較 | [開発用の変換試験](docs/COMPILER.md) では IR 1.1 と [選定メソッドの比較用 IR 1.3](docs/adr/0011-feature-observations.md) を観測専用の環境で使います。通常版は上流の Java クラスを実行しません |
| 選定機能の検査 | IR 1.2 で記述した自作の処理を [DSL](docs/DSL_SPEC.md) または [WASM](docs/WASM.md) で実行します |
| 署名付きの更新 | [更新と配布準備](docs/UPDATES.md) では `pluginctl` でリンク変換を検証・導入し、問題が起きた場合に復旧できます。配布物は検証用です |

## 開発の受入記録

- [M1 転送](docs/verification/M1.md) ・ [M2 契約](docs/verification/M2.md) ・ [M3 Java 互換試験](docs/verification/M3.md)
- [M4 DSL 実行](docs/verification/M4.md) ・ [M5 変換と比較](docs/verification/M5.md) ・ [M6 WASM](docs/verification/M6.md) ・ [M7 一括検証](docs/verification/M7.md)
- [M8 操作画面](docs/verification/M8.md) ・ [M9 署名付き更新](docs/verification/M9.md) ・ [M10 Java なしでの実行](docs/verification/M10.md)
- [第2期計画](docs/PROJECT_PLAN_V2.md) ・ [M11 代表10件の比較](docs/verification/M11.md) ・ [M12 取得計画の承認と保存](docs/verification/M12.md) ・ [M13 L1 の入口調査](docs/verification/M13.md) ・ [M14 L2 と全候補の集計](docs/verification/M14.md) ・ [M15 ベータ版候補の判定](docs/verification/M15.md)
- [第3期計画](docs/PROJECT_PLAN_V3.md) ・ [M16 署名付き Crawler からの保存](docs/verification/M16.md) ・ [M17 共通親での比較](docs/verification/M17.md) ・ [M18 クラス単位の判定](docs/verification/M18.md) ・ [M19 ネイティブ画面の操作とメモリ](docs/verification/M19.md) ・ [M20 更新と復旧](docs/verification/M20.md) ・ [M21 配布候補と再現性](docs/verification/M21.md)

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

上流ソース、ビルド済みプラグイン、生成した IR、詳細な権利台帳、生ログはこのリポジトリに含めません。権利者が著作権を持つ自作部分には [Apache-2.0](LICENSE) を適用します。上流由来の実装・変換物、第三者の素材や依存物は対象外です。[権利監査](docs/LICENSE_POLICY.md)、[脅威モデル](docs/THREAT_MODEL.md)、[セキュリティ報告](SECURITY.md) も参照してください。
