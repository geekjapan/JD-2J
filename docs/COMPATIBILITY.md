# 互換性の確認と更新候補の選定

対象は [M0 の固定版](verification/M0-PLUGINS.md) と[変換が許可されたメソッド](COMPILER.md)。[集計の分母](ROADMAP.md#指標の読み方) は同じ上流版で固定する。

## 通信記録を共有する前に

[Record](../internal/broker/record.go) は、利用許可と記録範囲を確認した呼出し側から、HTTPS の単一オリジンと順序付きの `Sample` を受け取る。通信は自動記録せず、外部にも送信しない。入力はメモリ内で処理し、成功時の戻り値だけを私有領域に保存する。

- 対象は本文のない GET と本文のない応答。許可したヘッダー以外、認証ヘッダー、他オリジンへの移動、複数の Cookie、期限やドメインの指定を拒否する。実サイトの応答や個人データを CI に使わない。
- 元のオリジン、パス、クエリ、遷移先は登場順に `https://recording.invalid/item/1` などに置換する。セッションはルートパスで有効な1種類だけを許可し、名前も値も置換する。元の文字列と置換表はシリアライズしない。本文、認証情報、個人情報を含む入力を丸ごと保存する機能はない。
- 429 の `Retry-After` は0〜60秒の整数指定だけを検査する。次の要求までの記録済み待機が指定より短い場合は拒否する。再生ではヘッダーの文字列を捨て、実際の待機指示 `WaitMS` と応答コードを使う。通信のタイムアウトと接続障害は記録上で区別する。接続障害には接続失敗、応答前の切断（EOF）、ソケット操作の失敗を含める。認識できないエラーは記録しない。既に呼出し元の期限が切れた要求やキャンセル済みの要求は記録を拒否する。呼出し元の期限が残っている場合、どちらも通常の Broker と同じ `unavailable` を返す。隣り合う2要求の間の待機は合計60秒、1記録64要求まで。0秒待機と分割待機を許す。全待機時間を呼出し期限に算入する。SDK の短い個別期限は、同じ絶対期限を初めて渡した時点から他の待機も含めて経過時間を数える。1回の呼出しで個別期限は64種類まで。期限に収まらない待機は時計を進めずに拒否する。任意の Go コード内の時計やタイマーは仮想化しない。ヘッダーは置換前の合計バイト数だけを残し、再生時に同じメモリ予算を消費する。置換後のほうが大きくなる記録は拒否する。ヘッダー長の合計と待機時間も共有前に点検する。
- [OpenRecording](../internal/broker/record.go) は正規形と置換語彙を再検査する。再生は [Inspect](../internal/broker/replay.go) の通信先をメモリ上の応答列に固定し、2000年1月1日 UTC からの仮想時計を使う。待機、送信順、URL、Cookie が合わなければ比較に失敗する。テスト用の Java 観測には [既存の入力定義](../tools/m0/lab/replay.py) の固定時刻と固定乱数シードを使う。置換済みの記録は乱数を使わず、出現順で再現する。

## 固定版を一括で検査する

[非公開キャッシュの準備](verification/M0-LAB.md) を終えたローカルの検証環境でのみ実行する。`D` は所有者専用キャッシュ、`LEDGER` は直下の権利台帳、`INVENTORY` はキャッシュ内のインベントリ。それぞれ絶対パスを使用する。既存の実験名を再利用しない。

```sh
GOPROXY=off python3 -m compiler.batch "$D" "$LEDGER" "$INVENTORY" "$D/batch-01"
```

[処理](../compiler/batch.py) は入力2件の SHA-256 を [M0 の記録](verification/data/plugins.json) と突き合わせ、候補クラスを再分類する。登録がない候補も1クラスと数える。ソースの版・UUID・パス・ハッシュと権利台帳が一致しない場合や、事前に選んだメソッドに検証許可がない場合は停止する。

`batch-01-dsl` と `batch-01-wasm` で [比較](COMPILER.md) を独立に実行する。成功した生成物は版、API、ハッシュ、対象メソッドを照合し、固定観測のハッシュを確認し、合成した Hoster の計画から期待するメタデータを復元する。Java の詳細観測が復元結果とバイト単位で一致してから差分を再集計する。各ケースで実際に比較処理へ渡す DSL と、使用時は WASM のハッシュを `attempts.json` に記録し、生成報告と突き合わせる。一致の記録には全対象ケースでの照合が必要。変換失敗や差分があっても読み取れる結果を記録し、不合格で終了する。固定ソース・実行環境・Java 観測・変換入力の照合に失敗した場合は台帳を確定しない。観測ファイルがない場合は、対象を特定できる変換拒否の記録があるときだけ失敗台帳に残す。コンテナを起動できない場合などは単独の実験結果で未実行として確認する。

| 非公開ファイル | 読み方 |
|---|---|
| `batch-01/index.json` | 全対象のクラス、種別、登録名、上流版と最終変更版、ハッシュ、分類の根拠、機能・メソッド、未確認理由、実行方式・生成版・ケース別の結果 |
| `batch-01/summary.json` | 候補総数、分類、重複ありの未確認理由、方式別の対象数・生成・拒否・比較・要調査件数 |

`generated` は生成と形式検査が成功した状態。変換拒否は `refused`、生成を検証できなかったものは `not-run`。機能ごとに比較の差（`different`）、未対応（`unsupported`）、未実行（`not-run`）、全件一致（`equal`）を区別する。複数が混在する場合はこの順で機能の状態を決め、個別結果も保持する。実行件数は一致と差の和。Java の有効な観測に対するネイティブ実行時の拒否、上限超過や通信エラー（`runtime_`）は差に数える。変換拒否やロード拒否（`load_`）は未対応、実行プロセスを起動できない場合は未実行に数える。比較元の Java 観測が有効なとき、起動後のタイムアウト・異常終了・不正出力は `runtime_` の差に含め、下記の台帳で意味差と区別する。2方式で一致しても同じクラスは1回だけ数える。変換拒否や差分の調査が必要な件数と、更新に実際に手修正を施した件数は別に集計する。

## 修正から配布候補まで

[審査処理](../compiler/review.py) は信頼できる管理側から呼び出す。自動修正の提案先は Draft PR に限定する。

1. 未確認コードや変換物は私有領域に隔離したまま、開発者が自作実装の差分を用意する。AI が修正に関わる場合も同じ手順に従う。権利と公開許可を独立に確認した後、管理側が修正用のブランチと完全なコミット ID を照合する。
2. [修正用コマンド](../compiler/repair.py) で一括処理の失敗行を選び、`propose` に検証結果と公開を承認された修正コミットを渡す。許可された版だけに対し、固定リポジトリの `main` 宛てに Draft PR を生成する。入力文字列やソース、配布用の権限は引き渡さない。関数は push、マージ、配布を行わない。
3. 修正後の版で変換と回帰をやり直す。独立した担当者のレビュー、権利確認、3 OS CI、マージの証跡は修正者から隔離した管理側が検証する。修正者やプラグインから受け取った承認情報は使用禁止。レビュー時の `fingerprint` はコミット、ID、実行方式、台帳の全行情報と実ファイルのハッシュに結び付く。
4. 管理側が検証済みの `Approval`、版ごとの必須ケースと、自身がビルドした `cmd/compat` の絶対パスを `inspector` として供給する。`select` は全範囲の検証、必須ケースの過不足、版の前進、ソースと実ファイルの対応、証跡の一致を検査する。`-check-dsl` と `-check-wasm` は通常のローダーで読み込み、コードは実行せず Manifest を返す。ID、実行方式、版、API、機能、ソースの版とハッシュ、Manifest 全体を照合する。観測用 IR 1.1 は選外。欠落、改変、失敗、配布保留では既存の正常な候補をそのまま返す。初回なら候補なし。M0 上流由来の行は再配布保留のため候補にならない。署名、導入、配布は別工程。
5. `intervention` は更新 ID 単位で修正済み、無修正、不明を数える。欠測を成功に含めない。固定版のみで更新がないときの手動介入率は未測定。

事前確認はローカルで完結する。対象の実行方式と失敗したクラスを指定する。

```sh
python3 -m compiler.repair "$D/batch-01/index.json" "$CLASS" dsl --approved-head "$REVIEWED_COMMIT"
```

Draft の公開権限がある場合だけ `--submit-authorized` を追加する。GitHub CLI が固定リポジトリの `repair/` に続く先頭12桁のブランチを検査する。GitHub の [適用中のルール](https://docs.github.com/en/rest/repos/rules#get-rules-for-a-branch) と [更新・削除の制限](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/available-rules-for-rulesets) を照合する。リポジトリで更新と削除を両方とも禁止し、例外のない単一の有効なルールセットを確認できない場合、送信前に停止する。管理者は作成からレビューの終了まで保護を維持する。コマンド自体には保護の変更機能はない。完全なコミット ID が合えば作成する。作成後にもコミットと Draft 状態を照合する。API エラーやブランチ変更があれば、自動で再送せず GitHub 上の Draft とその履歴を確認する。

通常の CI では PR 作成先をメモリ上の受信関数に置換し、自作の Java・DSL・WASM と合成した承認例で検査する。外部サイト、第三者のコード、実リリースを使わない。

## 配布用バイナリと固定観測を比較する

[検査コマンド](NATIVE.md) と変換成果物を別々に評価する。上記 `batch-01` の実験後、同じ環境の所有者専用領域で次を実行する。`EDGES` は M0 の型付き辺 `edges.tsv`、`INSPECTOR` は検証済み ZIP から取り出した `pluginctl` の絶対パス、`DIGEST` は検証した実行ファイルの SHA-256。`settings.json` には `base` だけを置く。固定 Hoster の比較で使う候補の HTTPS 基底 URL を非公開の試験条件から指定する。結果に含まれる個別の候補、依存や通信記録は公開しない。

```sh
python3 -m compiler.coverage "$D" "$INVENTORY" "$LEDGER" "$EDGES" "$D/batch-01" \
  "$INSPECTOR" "$D/settings.json" "$D/native-01.json" --digest "$DIGEST"
```

[集計器](../compiler/coverage.py) は固定した権利・候補・型付き辺・Java の観測値と生成物を照合する。環境を空の PATH と JAVA_HOME に絞り、同じ合成応答で配布用の両方式を起動する。候補ごとの `api_surface` は静的な直接呼出し、生成、メソッド参照の宣言型と署名の集合。`scoped_references` は比較対象メソッド中の参照に限る。変換時の型付きファイルの SHA-256 を解析結果と比較インデックスに保持し、集計時に再照合する。ハッシュのない過去の実験は新しい作業ディレクトリで再生成する。実験用キャッシュと作業ツリーは互いに外側に置く。集計中は入力を変更しない。所有者専用の比較ディレクトリを検査し、配下に外部から書き込める項目、リンク、通常ファイルとディレクトリ以外の項目があれば拒否する。`signatures` は全体で同じ署名を1回と数える。`classes_with_other_calls` は候補ごとに、その候補の選択範囲にない署名を1つ以上参照する場合に1件と数える。別の候補で同じ署名を検証しても差し引かない。選択範囲に現れる署名の全用法を検証したことにはならない。

各候補は `coverage` に比較範囲、実行エラー、未対応、意味差、未実行、試験不足と権利判断を保持する。`partial` は対象機能の全ケースが変換・配布両方の DSL と WASM で一致したときだけ付く。比較ケースのない候補は `unmeasured` とする。対象ケースを実行できなかった場合の `not_run` とは分けて集計する。合格・保留のいずれもクラス全体の Java 必須性を断定しない。起動できなかったケースを未実行、起動後のタイムアウト・異常終了・出力不正を実行エラーに分ける。Cookie と要求系列の違いは内容を残さず意味差として数える。配布バイナリが標準出力に応答を書いた場合は、転送計画がなく、転送禁止と再生モードを示す完全な JSON 1件だけを受け付ける。数値は整数表記に限る。Java と共通の比較項目に加え、配布用の可用性と追従などのフラグが検査の仕様に合うことも確認する。途中で切れた出力など、この条件を確認できない応答は `runtime_unsafe_result` とし、終了コードによらず両方式の残りを実行しない。Java 観測の前に変換を明示的に拒否した方式は、対象を未対応、残りを未実行と記録し、その方式の配布バイナリを起動しない。拒否記録に観測・試行結果が混在する場合は台帳を確定しない。入力や証跡が一致しない場合は確定せず、比較での失敗は結果を記録して非ゼロで終了する。集計コマンドは入力不備や読取り失敗を分類名だけで報告し、作業パスや個別の内容は表示しない。

<a id="study"></a>

## メソッドごとの対象選定と比較

[第2期計画](PROJECT_PLAN_V2.md) の M11 以降は、前節で作成した3つの `batch-01` ディレクトリを基準にする。`EDGES` に固定版の `edges.tsv` の絶対パスを指定する。すべての作業先は checkout 外の所有者専用領域に限定する。

`python3 -m compiler.survey "$D" "$INVENTORY" "$LEDGER" "$EDGES" "$D/batch-01" "$D/survey-01.json"`

- [元の集計](verification/data/plugins.json) のハッシュ、元ファイル、権利台帳、過去の観測と生成物を再検査する。履歴を比較する3候補を最初に置き、残りはレベル順、同じレベルでは権利表示の手掛かりがあるものから並べる。次に直接と親の呼出し先署名の和集合の小さい順、分岐の少ない順、クラス名順にする。この順序に権限は伴わない。
- 署名別に直接の呼出し、コンストラクター、メソッド参照の箇所数と利用クラス数を数える。同一候補での重複を後者から除く。照合済みの型付き木の行と列から M0 の5メソッド内にある呼出しを取り出す。同じ署名でも選定メソッド内と外を分ける。同一クラスが両方の利用クラス数に入ることがある。これは静的な位置で、全分岐を実行したという意味はない。未解決の参照は別集計する。継承先を基本クラスの手前まで追う。親のコードは実行経路に含まれるとは限らない。インターフェースの既定メソッドや動的な呼出しの解決はこの指標に含めない。
- [追加審査](LICENSE_POLICY.md) でメソッドと合成入力を固定した場合だけ、入力計画の絶対パスを `STUDY`、対応する登録済みダイジェストを `DIGEST` として次を実行する。未入手の計画を推測で再構成しない。

`GOPROXY=off python3 -m compiler.cohort "$D" "$INVENTORY" "$LEDGER" "$EDGES" "$D/batch-01" "$STUDY" "$D/methods-01" --digest "$DIGEST" --level L1`

[専用ジョブ](../tools/m0/lab/features.py) は隔離環境を検査し、実 Java から戻り値と要求を取得する。各入力・対象・元ファイルのハッシュと観測値をまとめたダイジェストを照合し、別の試験結果との取り違えを検出する。ページ試験ではサーバーが送ったステータス、本文のハッシュと要求順を照合する。Java のループバックのオリジンを再生時に合成オリジンへ置換し、パスと本文を保つ。その他のメソッドでは模擬サーバーの要求が0件であることを検査する。変換物は DSL と WASM を個別に実行し、生成拒否、未実行、実行エラー、結果の差を分ける。実行器の起動失敗は未実行、時間超過や JSON の破損は実行エラー、要求・Cookie の相違は差分として記録する。変換器の異常終了、観測に許可していない転送計画、元ファイルや Java の基準記録の不整合では集計を中断する。

出力先の `results.json` は合成入力ごとの結果、`guard.json` は隔離条件、`dashboard.html` はクラス、機能、分類、種別、状態、失敗の理由で検索できる自己完結型の一覧。既存の3候補を含む。失敗時は部分集計を成功の証拠に使わない。再試行は別の新規ディレクトリに出力し、同じ計画の結果と各バイナリのハッシュを照合する。これらのファイルは非公開。

### 合成 HTTPS 本文の記録

[RecordSynthetic と OpenSynthetic](../internal/broker/fixture.go) は TLS のループバックに限り、呼出し側で別途用意した URL と受信した要求の URL を置換前に照合し、合成本文と受信した本文を比較する。200 または404の本文を各1〜65,536バイトの UTF-8 に限定する。記録には従来の置換済み要求列と、順番・置換前の合成 URL・本文を結び付けた SHA-256 列を含める。総当たり可能な秘密の保護には使えないので、審査した合成値だけを使用する。再生では期待する URL を同じ規則で置き換えて照合し、同じ順序のステータス、待ち時間、ヘッダー長、合成本文が必要。既存の `Record` は引き続き本文を受け取らない。署名や送信元の真正性の確認には使わない。[往復試験](../internal/broker/fixture_test.go) は Java の模擬サーバー試験と独立している。

<a id="entries"></a>

## L1 の入口を調べる

固定した `EDGES` の継承関係と [型付き宣言](../tools/m0/lab/Analyze.java) を照合する。104候補の各クラスから利用できる public・protected のインスタンスメソッドを `javac` の `getAllMembers` で列挙する。コンストラクター、静的メソッド、非公開の補助処理、`java.lang.Object` 自体の宣言は対象外。共通の `Plugin` も含め、継承先ごとに実装元、型、宣言位置と試験範囲を記録する。インターフェース由来のメソッドも列挙し、ソース収集範囲外なら `interface_not_indexed` としてファイルと位置を未確認のまま残す。

このうち転送とリンク展開を担う基本クラスの5契約を一括変換の調査対象にする。Hoster はメタデータ、無料転送、アカウント転送、Crawler は入力型の異なる2つの `decryptIt`。[互換ブリッジ](../tools/m0/lab/Bridge.java) が使う URL 正規化や Browser 作成など、準備・補助・設定等の処理も `other_methods` に含む。今回の変換専用審査からは除外し、既存の比較対象は `tested_signatures` に分ける。これら5契約の生成だけで一連の処理を実行できるとは判定しない。

`javac` の `overrides` で共変戻り値を含む実装を特定し、承認と再生成の照合には実際の宣言元・名前・型消去後の引数と戻り値を使う。型の診断、宣言の重複、実装元や契約の欠落を検出した場合は停止する。

上の M11 の入力計画を `STUDY`、[別途審査](LICENSE_POLICY.md) した変換専用の計画を `ENTRY_REVIEW` に設定する。両方のダイジェストを照合する。新しい出力先を指定して実行する。

`GOPROXY=off python3 -m compiler.entries "$D" "$INVENTORY" "$LEDGER" "$EDGES" "$D/batch-01" "$ENTRY_REVIEW" "$STUDY" "$D/entries-01"`

- `entries-01/index.json` に104候補の宣言、各入口の実装元、権利判断、型、位置、変換結果と主な停止理由を保存する。権利保留を優先し、その他は表記した入口順（Crawler は2引数から）の最初の未対応理由を採る。基本クラスの既定動作だけが残る場合も別に数える。
- `entries-01-translation` は許可された宣言だけを静的変換する。Java の対象メソッドを呼び出さない。承認した型・位置で Java 側の宣言を選び、その応答と原本、変換結果または診断を照合する。選択に失敗した場合は集計を中断する。未対応なら理由とソース位置を残す。生成時は IR・DSL・WASM の再生成を検査する。
- `entries-01-regression` は M11 の対象だけで回帰を確認する。入口との重複分は生成物のハッシュも突合する。生成成功と機能試験の合格を別々に数え、クラス全体は未検証とする。別の出力名で繰り返し、3ディレクトリ全体を相対パスと SHA-256 で照合する。公開するのは件数と集計結果だけとする。

合成入力だけの検査は `python3 -m unittest discover -s tests/compiler -p test_entries.py -v` で実行できる。

<a id="progress"></a>

## 選定した機能の検査結果をまとめる

[入口の照合](#entries) と同じ入力を使う。`STUDY` は M11、`L2_STUDY` は追加審査した L2 の非公開の比較計画。承認範囲を変更せず、事前に登録したダイジェストと照合する。出力先は毎回新規にする。

`GOPROXY=off python3 -m compiler.progress "$D" "$INVENTORY" "$LEDGER" "$EDGES" "$D/batch-01" "$ENTRY_REVIEW" "$STUDY" "$L2_STUDY" "$D/progress-01"`

- `progress-01-baseline` とその DSL・WASM の計3ディレクトリで、M0 の審査済み8入力について現行の実装で隔離 Java と両方式の比較をやり直す。固定記録と候補台帳・集計のハッシュが異なる場合は停止する。
- `progress-01-entries` とその変換・回帰の計3ディレクトリで、L1 の入口と M11 の比較を再生成する。`progress-01-l2` で新しい対象の Java 実行を観測し、DSL・WASM の全入力を照合する。実行しなかった入力や意味差を成功に加算しない。
- `progress-01/index.json` は同じ1,782候補について、M11 までの機能一致と M14 での累計、対象メソッド数（M0 の準備用メソッドを含む）、入力数、権利、未確認の理由を記録する。`translated_classes` は1つでも変換成功、`refused_only` は変換を試みて全件拒否、`not_attempted` は変換試行なし。拡張前は `translated_before`、`refused_only_before`、`not_attempted_before` で対応する候補数を保持する。M13 で同じクラスの他の入口が拒否された数も残す。機能を比較できた候補でも、クラス全体の互換性と Java 必須性は未測定のまま扱う。
- 8ディレクトリを別名で再生成し、相対パス・ハッシュと各試験の件数を照合する。`progress-01/dashboard.html` は[ローカルの一覧](#study)と同じ操作で絞り込める。実行の有無、登録の有無、権利判断は異なる軸。未試験理由の集計では権利保留を優先し、画面の状態欄では未登録を優先する。いずれも外部公開しない。
- 合成データの検査には `python3 -m unittest discover -s tests/compiler -p test_progress.py -v` を使う。

各追加計画のオプションは1回ずつ指定する。同じオプションを複数回指定した場合、最後の値で上書きせず、比較前に `duplicate_study` で停止する。

### 追加の識別子取得を含める場合

`IDENTIFIER_STUDY` に[追加審査](verification/data/studies.json)の `L2-identifiers` に対応する非公開の計画を指定する。M14 の `L2_STUDY` も必要になる。

```sh
GOPROXY=off python3 -m compiler.progress "$D" "$INVENTORY" "$LEDGER" "$EDGES" "$D/batch-01" "$ENTRY_REVIEW" "$STUDY" "$L2_STUDY" "$D/progress-02" --identifiers "$IDENTIFIER_STUDY"
```

追加分は L2 Hoster の `getFID` に限る。既存の審査計画を差し替えたり、既に検査したクラスを重ねたり、変換専用の宣言位置や署名を指定したりすると、追加の Java 実行前に停止する。

`progress-02-identifiers` を含む9ディレクトリを新規に生成する。集計の `before` は M14 までの機能一致を表す。オプションを省略すると従来の8ディレクトリと M11 基準の集計を再生成できる。どちらも `reviews` には実際に使った計画のダイジェストだけを残す。

### L3 と L4 の識別子取得を含める場合

`--extended-identifiers` に、個別審査した L3 と L4 の計画をこの順で指定する。上の L2 計画も必要になる。引数を入れ替えたり、計画が欠けたりした場合は実行を止める。

```sh
GOPROXY=off python3 -m compiler.progress "$D" "$INVENTORY" "$LEDGER" "$EDGES" "$D/batch-01" "$ENTRY_REVIEW" "$STUDY" "$L2_STUDY" "$D/progress-03" \
  --identifiers "$IDENTIFIER_STUDY" --extended-identifiers "$L3_IDENTIFIERS" "$L4_IDENTIFIERS"
```

`progress-03-l3-identifiers` と `progress-03-l4-identifiers` を加えた11ディレクトリを再生成する。各計画を別のダイジェストで照合し、元の分類に属する Hoster の `getFID` だけを許可する。すでに検証したクラスを追加分へ重ねない。集計の `before` は L2 の追加比較までの累計。L3・L4 のラベルはクラス単位の移植の難しさを表す。単一メソッドの結果で分類を変更したり、Java が不要と判断したりしない。

### Crawler の応答コード判定を含める場合

`--crawler-status` に、個別審査した Crawler の `isOffline` 用計画を指定する。L2・L3・L4 の識別子取得の計画も必要になる。

```sh
GOPROXY=off python3 -m compiler.progress "$D" "$INVENTORY" "$LEDGER" "$EDGES" "$D/batch-01" "$ENTRY_REVIEW" "$STUDY" "$L2_STUDY" "$D/progress-04" \
  --identifiers "$IDENTIFIER_STUDY" --extended-identifiers "$L3_IDENTIFIERS" "$L4_IDENTIFIERS" \
  --crawler-status "$CRAWLER_STATUS_STUDY"
```

追加するのは L1・L2・L4 の未試験クラスで、応答コードだけを読む宣言に限る。各メソッドで同じ合成本文に 200、403、404、410、502 を順に付け、毎回新しい状態で検査する。隔離した Java はループバックの `/page` を1回だけ GET し、DSL・WASM は同じ応答をメモリから再生する。真偽値、要求内容と回数、応答コード、本文の SHA-256 を照合する。認証や再試行、通常の転送、合成 HTTPS 記録用 API の許可範囲は変更しない。

`progress-04-crawler-status` を含む12ディレクトリを再生成する。各計画の集計前に Java の個別記録から戻り値と通信を再照合する。`before` は L3・L4 の識別子取得を含む検証までの累計。M13 の L1 入口調査で当時試験したメソッドはそのまま保持する。

### URL の末尾で終わる識別子を含める場合

`--end-anchors` には、`getFID` が URL の末尾を `$` で指定する Hoster の個別審査計画を渡す。先行する比較をすべて再実行し、`progress-05-end-anchors` を含む13ディレクトリを新たに作る。`before` は Crawler の応答コード判定までの累計。

```sh
GOPROXY=off python3 -m compiler.progress "$D" "$INVENTORY" "$LEDGER" "$EDGES" "$D/batch-01" "$ENTRY_REVIEW" "$STUDY" "$L2_STUDY" "$D/progress-05" \
  --identifiers "$IDENTIFIER_STUDY" --extended-identifiers "$L3_IDENTIFIERS" "$L4_IDENTIFIERS" \
  --crawler-status "$CRAWLER_STATUS_STUDY" --end-anchors "$END_ANCHOR_STUDY"
```

対象は L2・L3・L4 の自クラス宣言に限定する。式とフラグを組で照合し、末尾指定を保持する。Java の `$` は最終改行の直前にも一致し得るため、この指定を含む変換物には入力全体を ASCII の `!` から `~` までに制限する条件を付ける。文字列中の `\$` は従来どおり文字として扱う。本文や任意の文字列には適用しない。

末尾指定を含む式では、先頭以外の開始アンカーと括弧の外の選択を拒否する。各メソッドに、一致する2入力、どちらかの末尾に文字を加えた不一致、別の不一致を順に与える。初回の比較と再集計の両方で Java の戻り値が順に文字列、文字列、`null`、`null` となることを要求する。URL は文字列としてのみ使い、要求が0件であることも照合する。

### 利用区分による再開可否を含める場合

`--resume-policy` に、L2・L4 の Hoster が自クラスで宣言する `isResumeable` の個別審査計画を指定する。先行計画をすべて再実行し、`progress-06-resume-policy` を含む14ディレクトリを新規に作る。`before` は URL の末尾指定の比較までの累計。

```sh
GOPROXY=off python3 -m compiler.progress "$D" "$INVENTORY" "$LEDGER" "$EDGES" "$D/batch-01" "$ENTRY_REVIEW" "$STUDY" "$L2_STUDY" "$D/progress-06" \
  --identifiers "$IDENTIFIER_STUDY" --extended-identifiers "$L3_IDENTIFIERS" "$L4_IDENTIFIERS" \
  --crawler-status "$CRAWLER_STATUS_STUDY" --end-anchors "$END_ANCHOR_STUDY" --resume-policy "$RESUME_POLICY_STUDY"
```

アカウントなし（`GUEST`）と合成した `FREE`、`PREMIUM`、`LIFETIME` の順で4条件を固定する。Java の戻り値に真と偽の両方があり、通信要求と応答がともに空であることを確認する。再集計でも個別の Java 記録を照合し、両方式で4件すべてが一致したメソッドを数える。[変換範囲](COMPILER.md#利用区分による再開可否)は試験用の判定に限る。実サイトでの認証状態、転送、再開の成否は測定しない。

再開可否と分割数の比較では、[型解析と生成](COMPILER.md#分割数の戻り値)が通った計画上の位置だけを別の隔離環境に渡す。両方の環境で固定した入力と隔離条件を照合する。拒否したメソッドは個別試験の `results.json` に変換拒否の理由、Java の `reference: not-run`、空の観測値と応答、DSL・WASM 各4件の未実行を記録する。すべて拒否された場合は Java の参照環境を起動しない。一部でも一致が欠けた場合は個別の一覧と結果を残し、累計を更新しない。参照環境が異常終了した場合、診断に使う出力は比較先の名前に `-references` を付けた同じ私有領域のディレクトリに残る。再実行は新しい出力先を使う。

### 分割数の比較を含める場合

`--chunk-policy` に、L2・L3・L4 の Hoster が自クラスで宣言する [`getMaxChunks(Account)`](COMPILER.md#分割数の戻り値) の審査計画を指定する。再開可否までの比較を再実行し、`progress-07-chunk-policy` を含む15ディレクトリを新規に作る。

```sh
GOPROXY=off python3 -m compiler.progress "$D" "$INVENTORY" "$LEDGER" "$EDGES" "$D/batch-01" "$ENTRY_REVIEW" "$STUDY" "$L2_STUDY" "$D/progress-07" \
  --identifiers "$IDENTIFIER_STUDY" --extended-identifiers "$L3_IDENTIFIERS" "$L4_IDENTIFIERS" \
  --crawler-status "$CRAWLER_STATUS_STUDY" --end-anchors "$END_ANCHOR_STUDY" --resume-policy "$RESUME_POLICY_STUDY" \
  --chunk-policy "$CHUNK_POLICY_STUDY"
```

4区分の順序は再開可否と同じ。各メソッドについて Java が少なくとも2種類の整数を返し、通信要求と応答がともに空であることを確認する。両方式で戻り値の型と値を比較し、集計時にも元の観測記録と照合する。`before` は再開可否までの累計。分割転送や実サイトの制限は検査対象外とする。

再開可否と分割数の試験では、隔離環境が型解析の出力、拒否理由、実行環境の記録、Java の観測記録の書き込み時に SHA-256 を計算する。起動側は標準出力から受け取った照合値を非公開で保持し、読み込むデータを照合する。生成した IR・DSL・WASM、比較結果と画面用 HTML も、生成時のバイト列から計算した値で集計時に再確認する。保存済みファイルだけで過去の実行を認証する仕組みはない。

解析データが壊れている場合は試験を中断する。深さ制限を超える場合、4区分で到達できない分岐がある場合、全区分の戻り値が同じ場合は変換を拒否し、Java・DSL・WASM の比較を未実行として残す。
