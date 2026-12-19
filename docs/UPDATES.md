# 上流追跡と署名付き更新

この開発版で検証できるのは、自作データの更新とローカルの配布準備までです。公開 Registry、配布鍵、配布版はありません。上流由来の成果物の再配布は[保留中](LICENSE_POLICY.md)です。

## 上流の変更を調べる

1. 私有の開発環境で `python3 -m compiler.track trunk` を実行し、[固定版](../upstream/manifests/snapshots.json)との版差を確認します。1回の照会で終了します。認証情報を保存しません。SVN の応答だけで版を信頼せず、取得元・UUID・リビジョン・件数・全ファイルの集約 SHA-256 を独立に確認します。
2. [M0 の隔離環境](verification/M0-LAB.md)にある固定版の依存関係を使います。新旧の版ごとに、checkout の外にある所有者専用の別ディレクトリを用意します。初回は取得先をまだ作成せず、信頼した制御プロセスから `compiler.track.follow(lab, before, after, old_pin, new_pin, store, recipes)` を呼びます。`lab` は固定環境のルート、`store` はその直下のリモートなしの bare Git です。パスは `pathlib.Path`。新旧の pin には `url`、`uuid`、`revision`、`files`、`sha256` を渡します。既存の `git` と `ref` があれば一緒に照合します。
3. 初回の各 SVN コマンドには15分の上限を設けています。すべての照合が済んだ時点で一時ディレクトリを取得先へ移すため、中断時には同じ引数で再試行できます。直接 export、作業コピー経由の export、ファイル一覧と版を照合し、SVN の版ごとに不変の Git 参照を作ります。固定した隔離環境の javac で `jd/plugins/` と `org/jdownloader/plugins/` の Java ファイル（ide・test・tests ディレクトリを除く）を解析し、旧版と新版の逆依存をたどります。削除は `retire` に記録します。コメントだけの変更も `rights_review` に残ります。未解決の型、未解析の変更ファイル、Java 以外の変更では停止し、依存関係と範囲を再審査します。
4. `recipes` はクラス名から [Recipe](../compiler/crawler.py) への対応です。信頼した側で、対象の全ツリー、権利、クラス全体の対象範囲、Java の比較結果を固定します。更新対象は `normalize(String)` で同一 HTTPS 配信元のリンクを1件返す Crawler に限定しています。選んだクラスの型付き構文木も同じ隔離環境で抽出し、DSL と WASM を通常の実行環境に読み込んで各入力を比較します。未審査や不一致は保留です。取得物から認可やテストの期待値を生成しません。
5. 結果には非公開のパスや生成物が含まれます。記録は隔離領域に限定し、公開用の集計を分けます。照会開始からの所要時間と、SVN の `svn:date` から検証済み更新の生成までの追従時間を区別します。後者はサーバーと端末の時計に依存します。時刻が逆転した場合や生成成功が0件の場合は未測定です。検知や変換だけでは署名できません。

## プラグインの審査と利用

[審査処理](../compiler/review.py)には対象の PR、コミット、作成者と別の確認者、3 OS の試験、全対象ケース、権利判断、マージの事実を信頼した側から渡します。`compiler.distribution.package` は記録とバイト列を再照合し、署名対象を独立の署名処理に渡します。鍵の供給・管理や GitHub 上の承認の取得は呼出側の責任です。配布物から鍵や承認を取り込まないでください。

以下は独立に確認した公開鍵と配布物がある場合の POSIX シェルの例です。`QUEUE` は既存の専用ディレクトリ、`NEW_DIR` はまだ存在しないローカルの出力先です。ダウンロード先に配布物や信頼情報を置かないでください。

```sh
go build -o pluginctl ./cmd/pluginctl
set -- -dir "$QUEUE" -id "$ID" -runtime dsl -key "$PUBLIC_HEX" -origin https://files.example
./pluginctl install "$@" < "$SIGNED_PACKAGE"
./pluginctl crawl "$@" https://files.example/old/a
./pluginctl stage "$@" "$NEW_DIR"
```

- `install` は標準入力、または `-registry https://registry.example` の直下にある `ID.RUNTIME.jd2j` を読みます。レジストリ用の通信は公開 HTTPS に限定し、転送先の変更は拒否します。プラグインがネットワークを利用する権限はありません。
- `-cohort` は 0〜99。既定値 99 は全体配布まで待ちます。10% の配布では 0〜9 が先に対象になります。グループを端末ごとに外部で固定してください。パッケージの有効期間は最長31日です。
- `crawl` は1件のリンクを JSON で表示します。取得も自動実行もしません。インストール後も公開鍵、ID、方式、配信元と時刻を再検証します。画面の組込みプラグインとは独立しています。
- `stage` は有効な署名付きパッケージを新しいディレクトリにだけ書きます。終了コードを確認し、失敗したディレクトリを利用しないでください。Registry への掲載は別途承認が必要です。掲載時は隔離領域で再検証し、公開用 HTTPS サーバーの同名ファイルを一括で置換し、別クライアントで読み戻します。
- 転送中断、署名不一致、試験失敗時は更新しません。適用後の復旧は、直前の正常な内容に新しい連番を付け、`rollback_of` に取り消す版番号を入れて再署名します。通常配布は `rollback_of=0` です。待機組も同じ復旧版で有効期間を更新し、取り消した版までの再導入を拒否します。初回導入には通常配布が必要です。通常更新は適用・取消済みの最高版を超える版に限ります。同一内容の再署名も、より大きい連番が必要です。保存済みの DB を消すと履歴も失われます。

## 3 OS の配布準備

[ビルド環境](../CONTRIBUTING.md)で、変更のない同一コミットから OS ごとに `python3 -m tools.distribution NEW_DIRECTORY` を実行します。出力先はリポジトリ外です。開発用 ZIP は再配布不可の表示を含み、署名用の本番鍵を使いません。各 OS の ZIP は CLI、daemon、desktop、pluginctl、NOTICE、SBOM、来歴の7ファイルを含みます。掲載前には実行せずに Go のビルド情報を読み直し、Git リビジョン、変更の有無、OS・CPU・ビルド設定・依存モジュールとハッシュを SBOM・来歴に照合します。WebView と OS の動的ライブラリは同梱しません。

将来、公開が許可された場合も以下の審査を経る必要があります。

1. 依存関係と ZIP 内の全ファイルを審査し、公開条件を満たす別ビルドに切り替えます。内部検証用の ZIP は公開用の審査で拒否します。ビルド署名者は `ZIP.sha256` に用途を付けて署名し、64バイトの `ZIP.sha256.sig` を作ります。別経路で信頼した検証ツールで `pluginctl verify -key "$BUILD_PUBLIC_HEX" "$ZIP"` を実行してから展開します。
2. 独立した審査者は、タグ、コミット、ビルド公開鍵、3 OS の ZIP・チェックサム・署名の計9ファイルを照合します。承認記録は `tag`、`head`、`key`、`files` を含み、各ファイル名に `sha256`、`review_commit`、`license`、`decision` を対応付けます。現時点で配布案の検査が扱う識別子は[新規 Core の候補](LICENSE_POLICY.md)の `MIT` と `Apache-2.0` に限ります。これらの採用や公開許諾は未決定です。[実装](../tools/distribution.py)の `encoded` による JSON の前に、審査専用の64バイトの署名を付けます。
3. ローカルで審査対象タグを確認し、下記で [GitHub CLI](https://cli.github.com/manual/gh_release_create) の引数案だけを出力します。タグ作成、登録、アップロードは実行しません。実行前には、リモートタグが審査済みコミットを指すこと、専用ディレクトリが不変であることを確認します。実際の掲載は別途承認を受け、非公開の下書きの資産を照合してから行います。

```sh
python3 -m tools.distribution "$ASSETS" --draft-plan "$REVIEW" --verifier "$TRUSTED_PLUGINCTL" \
  --tag "$TAG" --public "$BUILD_PUBLIC_HEX" --reviewer "$REVIEW_PUBLIC_HEX"
```

## 隔離経路の回帰検査

固定した M0 環境を持つ開発者は、`python3 scripts/test/updates_svn.py --lab "$LAB"` で自作データに対しても隔離経路を検証できます。ローカル SVN の版をテスト用の固定座標にし、収集した2経路のキャッシュをそのまま再検証します。3版を使い、追加・変更・削除を伴う更新と、共有親だけが変わる更新を比較します。各版の影響解析、対象クラスの型解析はそれぞれ独立のネットワークなしのコンテナで実行します。別途 `python3 -m tools.m0.run_lab "$LAB" impact "$LAB/NEW_RESULT"` で公式固定版の宣言を再集計できます。両方とも出力を私有領域の外へ持ち出さないでください。

[設計判断と信頼の前提](adr/0009-signed-updates.md)も確認してください。
