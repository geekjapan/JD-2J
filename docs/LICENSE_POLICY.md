# 権利監査と公開範囲

**公開するのは、提供者が公開を許可した計画書、新規に作成した文書・検証コード・合成入力、出所を示せる測定値と集計事実に限る。** 上流由来の実装、画像、実行物、URL パターン、詳細一覧、生成した IR とログはローカルで管理する。依存の取得先と検証用ハッシュを記録し、ライブラリ自体は同梱しない。

公開リポジトリに適用する OSS ライセンスは未決定。新規 Core の候補は MIT と Apache-2.0。権利者の選択、依存条件、配布境界の確定までプロジェクト全体への許諾を表示しない。[GitHub のライセンス案内](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/customizing-your-repository/licensing-a-repository)も参照。

## M0-04 の調査結果

[固定版](../upstream/manifests/snapshots.json)の全9,850ファイルを [rights.py](../tools/m0/rights.py) で調べた。[集計結果](verification/data/rights.json) の単位はファイル。詳細台帳には UUID、取得版、最終変更版、パス、SHA-256、著作権表示の行番号と連絡先をマスクした表示、条件の手掛かり、隣接ファイル、アーカイブのメンバーとハッシュ、配布判定を記録する。申告された権利者と真の権利帰属を区別する。

- Java 6,607件のうち3,851件に検出規則に該当する著作権行があり、2,750件はライセンス表示を分類できなかった。両者は異なる検査である。プラグイン探索対象1,798件では、GPL-3.0-or-later の手掛かりのみ1,670件、複数条件1件、未判定127件。
- JAR 94件、ZIP 20件の中身39,320ファイルを展開せずにハッシュ化した。通常のライセンス・NOTICE 名を持つ JAR は14件。ネイティブファイル候補は外側45件、内部99件。画像拡張子のファイル905件、test または tests ディレクトリ内のファイル332件を含む。分類には重なりがある。
- ヘッダー・ファイル名・コメントの機械検出は候補抽出に使う。未検出、複数条件、独自条件、参照だけの表示、第三者コード、アーカイブの再帰調査、権利者からの個別許諾は手作業で確認する。現在、上流資産の配布承認は **0件**。

### 主な根拠と判断

パスは [4プロジェクトの取得単位](verification/M0-UPSTREAM.md) からの相対パス。trunk、browser、MyJDownloaderClient は r54386、utils は r4860。以下は M0 のリスク評価で、許諾の確定は配布物を決めた段階で行う。

| 対象と根拠 | 調査で分かったこと | 必要な対応 |
|---|---|---|
| trunk の `src/jd/plugins/Plugin.java`、`hoster/{HightailCom,AmazonCloud,DirectHTTP}.java`、`decrypter/PinterestComShorturl.java`、browser の `src/jd/http/Browser.java` 冒頭 | JD-Team の表示と GPL 第3版以降の記載 | 変更表示、ライセンスと著作権表示、対応するソースとビルド情報、結合範囲を確認。[GPL 本文](https://jdownloader.org/gpl) |
| browser の `src/jd/parser/Regex.java:2–7` | AppWork UG の表示と Artistic-2.0 | 標準版と改変版を区別し、通知と配布形式を[原文](https://opensource.org/license/Artistic-2.0)で照合 |
| utils の `License AppWork Utilities.txt:14–37` と MyJDownloaderClient の `License My JDownloader Client.txt:13–36` | AppWork の製品別条件。ヘッダーや付随ファイルで対象を指定し、文中で定義する商用利用に有償許諾を求め、非商用利用に AGPLv3 を参照 | 利用者、運用形態、ネットワークでの提供、他条件との整合を個別確認。開発・配布を一括許諾済みにしない。[AGPLv3](https://spdx.org/licenses/AGPL-3.0-only.html)、[サービス規約](https://my.jdownloader.org/legal/terms.html) |
| trunk の `src/jd/plugins/hoster/WebShareCz.java:450,481` 周辺、utils の `Xml2Json.java` | 前者は BSD 系・Beerware の記述を含む。後者には第三者 LGPL 表示が併存 | 対象箇所と版、権利者、改変条件、差し替えやソース提供の条件を部品別に突合 |
| `browser/libs/brotli.jar` と `trunk/ressourcen/libs/laf/synthetica.license:2` | 前者は [org.brotli:dec:0.1.2](https://central.sonatype.com/artifact/org.brotli/dec/0.1.2) と SHA-256 が一致し MIT 表示。後者は公式版に配布を限定 | 前者は表示同梱を確認。後者は除外。許諾キーやライセンス本文を転記しない |
| `trunk/ressourcen/libs/sevenzipjbinding*.jar` 11件と FFmpeg の各 `.info` | 7-Zip の同梱ネイティブ部品と、FFmpeg の OS 別ビルドに差異 | [7-Zip-JBinding](https://sevenzipjbind.sourceforge.net/) の各部品と [FFmpeg](https://ffmpeg.org/legal.html) のビルド設定・対応ソースを確認。M0 では再配布しない |
| テーマの `.license`、`Icons8_Paid_License.pdf`、ロゴ、名称、説明書、`utils/src/org/appwork/remoteapi/test/resources/index.html` など | 画像の使用権、素材自体の再配布、商標、文書・試験データは別の確認対象 | [Icons8](https://icons8.com/license) と [ロゴに関する上流案内](https://jdownloader.org/hosterlogos?do=show) を参照。ロゴ・スクリーンショット・サイト複製を除外し、名称は比較対象の識別に限る |

## 成果物の判断

| 成果物 | 今回の扱い | 次の審査 |
|---|---|---|
| 計画書、新規検証ツール、集計報告 | 由来と公開許可を確認してソースのみ公開 | 第三者の文章やコードが入った場合は個別審査 |
| 新規 Go Core | M0 では独立した技術試験のみ。配布版は未作成 | 直接・推移依存とリンク条件、NOTICE、SBOM、採用ライセンスを確認 |
| Java 互換ブリッジ | 独自試験コードのみ公開。JDK、クラス、JAR、構成済みイメージは除外 | 適用条件、IPC の結合度、対応ソース、ブランドと有償許諾を確認。別プロセスだけで独立と判定しない |
| IR・DSL・WASM | 原作から生成した結果はすべて保留。今回生成した IR は隔離領域のみ | 変換元ごとの権利・表示・改変履歴・ソース提供範囲と互換性を再審査。変換や AI 編集で義務が消えると扱わない |
| 詳細台帳、ミラー、ログ、リプレイ | ローカル限定。公開証跡は集計値と合成転送の観測に限定 | 個人情報、認証情報、ドメイン一覧、著作物の混入と再識別リスクを点検 |

[配布許可台帳](../upstream/manifests/redistribution.json) は空。`python -m tools.m0.release_gate DIRECTORY` は展開済みパッケージの全パス、内容の SHA-256、許可、ライセンス、レビューコミットの形式を照合する。未登録物の追加・変更、許可漏れ、リンクは拒否する。台帳の署名やレビュー内容の真正性を検証する機能は M9 の課題。承認単位はファイル全体で、アーカイブの承認には全メンバーを含む別途の審査が必要。M0 に配布ジョブはない。
