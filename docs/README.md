# 文書の一覧

利用者向けのガイドは「です・ます」調、仕様と記録は「である」調で書いています。

## 用語

| 用語 | 意味 |
|---|---|
| Core | 転送、キュー、保存先、通信、権限を管理する JD-2J の本体 |
| 上流 | JDownloader と、それが使う AppWork のライブラリのソース。[4つのプロジェクトの版を固定](verification/M0-UPSTREAM.md)して調べています |
| Hoster | サイト固有のダウンロード処理を受け持つプラグイン |
| Crawler | URL を解析し、リンクを展開するプラグイン |
| IR | プラグインの処理を表す中間表現 |
| Broker | プラグインの代わりに通信し、宛先と権限を検査する仕組み |
| Legacy | Java のプラグインを隔離して動かす方式。通常版には含めていません |
| L1〜L5 | 固定版の候補を、[移植の調査対象として分類した段階](verification/M0-PLUGINS.md)。L1 は小規模な候補です。変換の成功や互換性を表す値ではありません |

## 使う

| 文書 | 内容 |
|---|---|
| [CLI ガイド](CLI.md) | ファイルの取得、キューの操作、再試行と再開 |
| [操作画面ガイド](CONSOLE.md) | デーモンの起動、接続の承認、Web・デスクトップ・ネイティブ画面、API |
| [検査ガイド](NATIVE.md) | ファイルを保存せずに、リンク、メタデータ、応答の状態を調べる方法 |
| [更新ガイド](UPDATES.md) | 署名付きプラグインの導入、更新、復旧と、配布物の準備 |
| [ベータ版候補](BETA.md) | 対象の OS と CPU、配布前の確認、本体の復旧 |

## プラグインを作る

| 文書 | 内容 |
|---|---|
| [Plugin Runtime API 1.0](PLUGIN_API.md) | 操作、権限、転送計画、エラーの契約 |
| [DSL](DSL_SPEC.md) | プラグインを書く形式と命令 |
| [Plugin IR](PLUGIN_IR.md) | 検証と実行に使う中間表現 |
| [WASM](WASM.md) | 中間表現から生成するモジュールと、実行方式の選択 |

自作の例は [Hoster と Crawler の Go 実装](../plugins/examples/plugins.go)、[直接転送の DSL](../plugins/examples/direct.yaml)、[セッション付き抽出の DSL](../plugins/examples/session.yaml) にあります。

中間表現の版は用途ごとに分かれています。通常の転送に使うのは 1.0 です。

| 版 | 用途 | 使う場所 |
|---|---|---|
| 1.0 | 転送計画の作成、リンクの抽出 | 通常の転送と署名付きプラグイン |
| 1.1 | Java との比較 | 開発用の比較環境だけ |
| 1.2 | リンク、メタデータ、応答の検査 | `pluginctl inspect` |
| 1.3 | 選んだ Java メソッドとの比較 | 開発用の比較環境だけ |

## 設計を知る

| 文書 | 内容 |
|---|---|
| [アーキテクチャ](ARCHITECTURE.md) | 構成要素の責務と境界 |
| [脅威モデル](THREAT_MODEL.md) | 守る対象、脅威、対策 |
| [権利監査と公開範囲](LICENSE_POLICY.md) | ライセンスの適用範囲、上流に由来する資料の扱い |
| [Java からの変換](COMPILER.md) | Java のメソッドから中間表現を作る条件 |
| [互換性の確認](COMPATIBILITY.md) | 比較の対象、手順、集計方法 |
| [Legacy 互換性の試験](LEGACY.md) | Java のプラグインを隔離して動かす試験 |

### 判断記録

設計上の判断は、理由とともに ADR に残しています。

- [0001　上流版と配布権の分離](adr/0001-provenance.md)
- [0002　転送の所有者と副作用の扱い](adr/0002-transfer.md)
- [0003　実行方式とバージョン互換性](adr/0003-runtime.md)
- [0004　プラグイン契約 1.0 と操作の受付](adr/0004-contracts.md)
- [0005　Legacy の起動条件と照合不能な操作](adr/0005-legacy.md)
- [0006　型を解決した Java から観測用 DSL を生成する](adr/0006-typed-translation.md)
- [0007　検証した IR から生成する WASM と実行方式の選択](adr/0007-wasm.md)
- [0008　転送プロセスと操作画面の分離](adr/0008-console.md)
- [0009　確認済みの版と個別に署名した更新](adr/0009-signed-updates.md)
- [0010　転送権限を持たないネイティブ検査](adr/0010-native-inspection.md)
- [0011　Java メソッドの戻り値を隔離して比較する](adr/0011-feature-observations.md)
- [0012　タイトルの空白処理と欠損の観測](adr/0012-title-observations.md)
- [0013　分割数を符号付き整数のまま比較する](adr/0013-integer-observations.md)
- [0014　導入した Crawler と転送権限を分離する](adr/0014-installed-crawler.md)
- [0015　署名対象と端末の履歴を別々に確認する](adr/0015-update-trust.md)

## 検証結果を調べる

検証記録は、記載した版と条件での結果です。現在の動作は各ガイドを参照してください。`M0` から `M21` は開発の段階を表します。

### 画面のメモリ使用量

完了した転送を1件表示した状態で、3つの画面構成を3 OS で計30回ずつ測定しました。合計が 150 MB 以内に収まったのは、ネイティブ画面で30回、デスクトップ版の小型の構成（800×560）で0回、大型の構成（1,130×760）で0回でした。括弧の中は、ウィンドウの初期サイズです。条件と機能の差は [M19](verification/M19.md) にあります。

転送中と大量の履歴を含む結果は [M21 後の検証](verification/POST-M21.md)にあります。macOS のネイティブ画面は、2件を同時に転送している間に 150 MB を超えます。[この超過を受け入れた判断](adr/0008-console.md#2026-12-25-macos-の転送中のメモリの受入れ)も記録しています。

### プラグイン互換性の到達点

JDownloader の版を固定し、Hoster と Crawler の候補を1,782クラス確認しました。自作の合成入力を使った比較の結果は次のとおりです。

- [共通親のページ抽出](verification/M17.md)までに389クラスを試験しました。受信クラスとメソッドの組では391組、合成入力では1,301件です。
- 未試験は1,393件です。内訳は、権利の確認を保留したものが123件、未登録が1件、審査済みの比較ケースがないものが1,269件です。
- [クラス単位の比較](verification/M18.md)では、自作の Hoster と Crawler の各1件が Java なしで動きました。固定版では9件に未対応の入口があり、クラス全体の一致を確認したものは0件です。
- 固定版のクラスに Java が必要かどうかは未測定です。
- [最初の実験](verification/M0.md)では、3クラスから選んだ5メソッドで、Java と変換後の実行結果が合成入力8件で一致しました。
- プラグイン全体の互換率は未測定です。

### 段階ごとの受入記録

| 段階 | 記録 |
|---|---|
| 調査 | [M0 実現性と受入記録](verification/M0.md) |
| 転送と契約 | [M1 転送と再開](verification/M1.md)、[M2 プラグイン契約](verification/M2.md) |
| プラグインの実行と変換 | [M3 Java 互換処理](verification/M3.md)、[M4 DSL 実行](verification/M4.md)、[M5 変換と比較](verification/M5.md)、[M6 WASM](verification/M6.md)、[M7 一括検証](verification/M7.md) |
| 画面と更新 | [M8 操作画面](verification/M8.md)、[M9 署名付き更新](verification/M9.md)、[M10 Java なしの実行](verification/M10.md) |
| 第2期 | [M11 代表10件の比較](verification/M11.md)、[M12 取得計画の承認と保存](verification/M12.md)、[M13 L1 の入口調査](verification/M13.md)、[M14 L2 と全候補の集計](verification/M14.md)、[M15 ベータ版候補の判定](verification/M15.md) |
| 第3期 | [M16 署名付き Crawler からの保存](verification/M16.md)、[M17 共通親での比較](verification/M17.md)、[M18 クラス単位の判定](verification/M18.md)、[M19 ネイティブ画面の操作とメモリ](verification/M19.md)、[M20 更新と復旧](verification/M20.md)、[M21 配布候補と再現性](verification/M21.md) |
| その後 | [M21 後に残った検証](verification/POST-M21.md) |

### 個別の調査

- M0 の詳細: [初回調査](verification/M0-discovery.md)、[調査用の固定版](verification/M0-UPSTREAM.md)、[登録・依存・API の集計](verification/M0-PLUGINS.md)、[互換実験と性能](verification/M0-POC.md)、[技術選定](verification/M0-STACK.md)、[実行ファイルのサイズ](verification/M0-SIZES.md)、[実験の再現手順](verification/M0-LAB.md)
- 機能ごとの比較: [識別子の取得](verification/IDENTIFIERS.md)、[L3 と L4 の識別子](verification/EXTENDED_IDENTIFIERS.md)、[URL 末尾の識別子](verification/ANCHORED_IDENTIFIERS.md)、[Crawler の状態判定](verification/CRAWLER_STATUS.md)、[再開の可否](verification/RESUME_POLICY.md)、[分割数](verification/CHUNK_POLICY.md)

## 計画をたどる

- [開発計画書 v0.1.0 Draft](PROJECT_PLAN.md) は、提供された原文です。現在の判断は[アーキテクチャ](ARCHITECTURE.md)とロードマップに記録しています。
- [M1〜M10 のロードマップ](ROADMAP.md)、[第2期計画](PROJECT_PLAN_V2.md)、[第3期計画](PROJECT_PLAN_V3.md)に、実装の順序と受入条件があります。
- [M0 の18件](milestones/M0-ISSUES.md)と [GitHub Issues](https://github.com/geekjapan/JD-2J/issues?q=is%3Aissue+M0-) で、M0 の作業範囲を確認できます。
