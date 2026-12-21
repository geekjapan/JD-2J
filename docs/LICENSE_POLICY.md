# 権利監査と公開範囲

**公開するのは、提供者が公開を許可した計画書、新規に作成した文書・検証コード・合成入力、出所を示せる測定値と集計事実に限る。** 上流由来の実装、画像、実行物、URL パターン、詳細一覧、生成した IR とログはローカルで管理する。依存の取得先と検証用ハッシュを記録し、ライブラリ自体は同梱しない。

公開リポジトリに適用する OSS ライセンスは未決定。新規 Core の候補は MIT と Apache-2.0。権利者の選択、依存条件、配布境界の確定までプロジェクト全体への許諾を表示しない。[GitHub のライセンス案内](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/customizing-your-repository/licensing-a-repository)も参照。

## M0-04 の調査結果

[固定版](../upstream/manifests/snapshots.json)の全9,850ファイルを [rights.py](../tools/m0/rights.py) で調べた。[集計結果](verification/data/rights.json) の単位はファイル。詳細台帳には UUID、取得版、最終変更版、パス、SHA-256、著作権表示の行番号と連絡先をマスクした表示、条件の手掛かり、隣接ファイル、アーカイブのメンバーとハッシュ、配布判定を記録する。申告された権利者と真の権利帰属を区別する。

- Java 6,607件のうち3,851件に検出規則に該当する著作権行があり、2,750件はライセンス表示を分類できなかった。両者は異なる検査である。プラグイン探索対象1,798件では、GPL-3.0-or-later の手掛かりのみ1,670件、複数条件1件、未判定127件。
- JAR 94件、ZIP 20件の中身39,320ファイルを展開せずにハッシュ化した。通常のライセンス・NOTICE 名を持つ JAR は14件。ネイティブファイル候補は外側45件、内部99件。画像拡張子のファイル905件、test または tests ディレクトリ内のファイル332件を含む。分類には重なりがある。
- ヘッダー・ファイル名・コメントの機械検出は候補抽出に使う。未検出、複数条件、独自条件、参照だけの表示、第三者コード、アーカイブの再帰調査、権利者からの個別許諾は手作業で確認する。現在、上流資産の配布承認は **0件**。

<a id="ledger"></a>

### ファイルごとの判定方法

インベントリの `ledger_path` から trunk の同じ取得版の行を引き、SHA-256 を照合する。台帳の `review.basis` はこの節を指す。`rules` は調査の手掛かりであり、表示があっても適用範囲が確定するまで保留する。`notice` で権利者名、原文の表示、変更の記載を確認対象にし、手掛かりがなければ表示義務自体を未解決とする。

| `source_review` | 条件と確認する事項 |
|---|---|
| `corresponding-source-and-build` | [GPL-3.0-or-later](https://spdx.org/licenses/GPL-3.0-or-later.html) の対象を実行形式で渡す場合の対応ソース、ビルド手順と提供方法 |
| `version-library-source-and-relink` | LGPL の版と対象部品。ライブラリの改変、ソース提供、利用者による差し替え・再リンクの条件を [2.1](https://spdx.org/licenses/LGPL-2.1-only.html) と [3.0](https://spdx.org/licenses/LGPL-3.0-only.html) で区別 |
| `modified-version-options` | Artistic-2.0 における標準版との相違と、改変版の提供方法の選択肢 |
| `commercial-terms-or-agpl-network-scope` | AppWork Utilities と My JDownloader Client の個別条件。商用該当性、AGPL の適用と改変版へのネットワーク経由のアクセスを確認 |
| `covered-file-scope` | MPL の版と対象ファイル。該当時のソース提供範囲と入手先の通知を[原文](https://www.mozilla.org/en-US/MPL/2.0/)で確認 |
| `inspect-exact-grant` | [Apache-2.0](https://www.apache.org/licenses/LICENSE-2.0) の変更・NOTICE、[MIT](https://opensource.org/license/mit)・[BSD](https://opensource.org/license/bsd-3-clause) 系の表示、Beerware の個別文面、`NOASSERTION` の根拠を確認。ソース提供の要否を推定で埋めない |

`pending` は全行で配布範囲と互換性を未確定とし、権利者表示や条件の欠落、条件の混在、独自条件、アーカイブの内容、ネイティブ部品、図版、付随表示の確認事項を追加する。手作業で確認した標本の根拠を次表に示す。

`inspection` は固定入力のローカル調査に限定した。`compatibility` で直接試験の対象にしたのは次表の Hoster 3件と Crawler 1件。`translation` には DirectHTTP を除く3件の5メソッドだけを列挙した。ほかの9,846件には固定版のビルドや登録調査で必要な依存も含まれる。個別の互換実行・変換は保留し、全9,850件の `redistribution` は一律 `HOLD` とした。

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

[配布許可台帳](../upstream/manifests/redistribution.json) は空。`python -m tools.m0.release_gate DIRECTORY` は展開済みパッケージの全パス、内容の SHA-256、許可、ライセンス、レビューコミットの形式を照合する。未登録物の追加・変更、許可漏れ、リンクは拒否する。この M0 検査単体では署名やレビュー内容の真正性を検証しない。承認単位はファイル全体で、アーカイブの承認には全メンバーを含む別途の審査が必要。M0 に配布ジョブはない。

[更新と配布準備](UPDATES.md) では、別の公開鍵による審査記録とビルド署名を検証する。内部検証用の ZIP は掲載を拒否する。試験で許可するものは自作の合成入力だけ。通常の CI は配布物・審査記録を送信せず、本番鍵を取り扱わない。実際の許諾内容、ライセンス原文・NOTICE の過不足、ソース提供範囲は公開前に人が審査する。

## 追加のローカル比較

旧台帳の判定は保存する。追加する審査単位はリビジョン、UUID、パス、原本 SHA-256、宣言メソッド、役割、入力、許可するパターンとフラグの組。審査済みの非公開計画全体の [ダイジェスト](verification/data/studies.json) を固定し、[照合処理](../compiler/cohort.py) と実行直前の隔離環境で確認する。計画だけの変更、別ファイルへの差し替えや過去の審査範囲の上書きは認めない。

M11 では固定版 L1 の104ファイルを原本と照合した。JD-Team の著作権表示、GPL 第3版以降の記載を確認した102件中、選定した10件のメソッドだけを所有者の許可に基づいて非公開の比較試験に加えた。他の92件は追加審査待ち。表示を確認できない2件は保留。[上流の GPL 本文](https://jdownloader.org/gpl) 第2節の手元での作業と、第4〜6節の第三者への提供を区別し、依存物は従来と同じ隔離済み開発環境だけで使用する。プロジェクト全体のライセンス、結合物の配布権、第三者の許諾をこの検査で確定しない。上流由来の全ファイル、変換物、詳細台帳は引き続き再配布保留とする。

M13 では、L1 の104候補について型と実装元を調べた。自クラスで定義する10ファイルの12メソッドについて、固定版、UUID、原本、著作権表示、GPL 第3版以降の表示、対象の型・位置と機能を個別に照合した。うち2メソッドは M11 の対象と重なる。これら12メソッドの[変換専用の審査記録](verification/data/studies.json)は、ネットワークを遮断した所有者専用環境で静的に変換を試す範囲に限る。追加入力による実行、親クラスや基本クラスへの権限の継承、実際の認証や転送、上流由来の成果の再配布は含めない。M11 の比較はそのままの範囲で再検査する。

M14 では L2 の930候補を照合し、権利表示などの確認を要する54件を保留した。表示の確認を行った876件のうち、追加試験に選んだ Hoster 3件と Crawler 3件に限り、固定したリビジョン・UUID・ファイルのダイジェスト、著作権表示、GPL 第3版以降の表示、対象機能、登録条件と合成入力を個別に審査した。[L2 の試験計画](verification/data/studies.json) は外部通信を遮断したローカルでの変換・比較に限る。M0 で比較した2件の範囲に変更はない。依存コードの公表、サービスの利用や再配布の許諾は含めない。

[#94](https://github.com/geekjapan/JD-2J/issues/94) では、未試験の L2 Hoster のうち145件で r54386 の UUID、原本と台帳の SHA-256、著作権表示、GPL 第3版以降の表示、自クラスに宣言した `getFID`、正規表現と合成入力を個別に照合した。所有者専用の外部通信遮断環境で、各3入力の比較に限って扱う。追加の[計画](verification/data/studies.json)は M14 と分ける。公開対象は自作の実装・合成試験、計画全体のダイジェストと集計結果に限る。個別の審査記録、上流のソース、観測値と変換物は非公開とし、再配布判断は全件保留する。

[#96](https://github.com/geekjapan/JD-2J/issues/96) の対象は同じ固定版の L3 Hoster 10件と L4 Hoster 115件。各クラスで上記と同じ項目を個別に確認し、`getFID` の各3入力を所有者専用の外部通信遮断環境で比較する。審査計画はレベルごとに分ける。L2 の承認を引き継がず、同じクラスの他の機能や依存先には範囲を広げない。公開と再配布の制限は #94 と同じ。

[#98](https://github.com/geekjapan/JD-2J/issues/98) は r54386 の Crawler 12件で、自クラスの `isOffline` 宣言、真偽値の分岐、合成入力と上記の出所・権利表示を個別に確認した。L1 が2件、L2 が3件、L4 が7件。権限は所有者専用・外部通信遮断の環境で行う5種類の合成応答による比較に限る。識別子取得とは別の計画を固定し、実サービスの呼び出しや再配布を許可しない。公開対象は #94 と同様に制限する。

[#100](https://github.com/geekjapan/JD-2J/issues/100) は固定版 r54386 の Hoster 13件で、UUID、原本と台帳の SHA-256、著作権表示、GPL 第3版以降の表示、自クラスの `getFID` 宣言、正規表現とフラグ、合成 URL 各4件を個別に確認した。L2 が3件、L3 が1件、L4 が9件。審査は所有者専用の外部通信遮断環境で行う識別子取得の比較に限る。上流の実装、個別の式・入力・観測値、詳細台帳と変換物は非公開とする。再配布判断は全件保留のまま維持する。

[#102](https://github.com/geekjapan/JD-2J/issues/102) は r54386 の Hoster 29件（L2 が23件、L4 が6件）について、取得元と UUID、原本と台帳の SHA-256、著作権表示、GPL 第3版以降の表示、自クラスの `isResumeable` 宣言、区分の参照と分岐、合成入力を個別に確認した。許可範囲は所有者専用の外部通信遮断環境で行う真偽値の比較に限る。実アカウント、認証、転送には使用しない。公開は自作実装と合成試験、審査計画のダイジェストと集計に限り、上流由来の原本・変換物、個別記録と詳細台帳は非公開、再配布は全件保留とする。

[#104](https://github.com/geekjapan/JD-2J/issues/104) では同じ固定版の未試験 Hoster 34件（L2 が26件、L3 が1件、L4 が7件）について、出所・UUID・ダイジェスト・権利表示を #102 と同じ基準で個別に照合した。自クラスの `getMaxChunks(Account)` 宣言、区分の参照と分岐、整数の戻り値、4種類の合成入力を別の計画で固定した。所有者専用の外部通信遮断環境での比較に限定する。取得や配布の権限に変更はなく、個別の入力・記録や上流由来の成果物は引き続き非公開とする。

[#107](https://github.com/geekjapan/JD-2J/issues/107) は固定版 r54386 で、共通親1件と Crawler 12件（L1 が6件、L2 と L4 が各3件）の出所・UUID・原本と権利台帳の SHA-256・著作権表示・GPL 第3版以降の表示を確認した。子の登録と初期化、直親の抽出メソッド1件、型付き依存と合成ページだけを非公開比較の対象とした。権利表示を確認できない別の親は保留した。原本、個別の識別子、入力、変換物、観測、詳細台帳は公開しない。Git に残す審査計画のダイジェストは全体の照合用であり、再配布の許可を表さない。
