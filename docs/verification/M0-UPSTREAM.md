# M0-02〜04　調査用の固定版

## 取得結果

[公式の開発手順](https://support.jdownloader.org/en/knowledgebase/article/setup-ide-eclipse)と[単体ビルド手順](https://support.jdownloader.org/en/knowledgebase/article/self-compiled-standalone-build)で4ルートを照合した。プロジェクト全体のファイルが対象。リポジトリ UUID、取得版、URL、ファイル数、SHA-256、Git の参照名・コミットを [snapshots.json](../../upstream/manifests/snapshots.json) に固定した。最終変更版はファイルごとに別途記録する。

| 公式 URL | 取得版 | ファイル | 初回取得 UTC | 比較用取得 UTC |
|---|---:|---:|---|---|
| `svn://svn.appwork.org/utils` | 4860 | 1,990 | 07:55:35–07:55:42 | 07:57:15–07:57:24 |
| `svn://svn.jdownloader.org/jdownloader/browser` | 54386 | 63 | 07:56:59–07:57:03 | 07:57:03–07:57:07 |
| `svn://svn.jdownloader.org/jdownloader/MyJDownloaderClient` | 54386 | 165 | 07:57:07–07:57:10 | 07:57:10–07:57:15 |
| `svn://svn.jdownloader.org/jdownloader/trunk` | 54386 | 7,632 | 07:57:25–08:00:54 | 08:00:54–08:04:20 |

日付は全て2026-12-19。SVN 1.15.0 の export と、独立した checkout の BASE からの export を比較した。双方で外部参照とキーワード展開を無効にし、4件の `svn list -R` と作業コピーのパス・最終変更版を照合した。リモートの再帰的なプロパティ取得は時間がかかり中断し、取得した全作業コピーに対して `svn propget -R svn:externals` を実行。外部参照の宣言は0件。全9,850ファイルのハッシュが一致し、シンボリックリンクは検出しなかった。履歴全体、サービス側の設定、公式配布版の追加ダウンロードは取得していない。

**取得経路の限界**　匿名 HTTPS は JDownloader 側で 401、AppWork 側で証明書名が一致しなかった。公式の `svn://` から取得したため、同一経路のすり替えや上流自体の侵害は排除できない。2回の照合で確認できるのは入力の一致まで。信頼済みの配布元として扱わず、権利を確認した調査範囲に絞って [閉じた実験環境](../THREAT_MODEL.md) で検証した。内容、UUID、パス、版、外部参照に差異が出たらその入力と派生結果は隔離し、前の記録を上書きしない。新しい版を自動で許可しない。

## 追跡方法

[mirror.py](../../tools/m0/mirror.py) はパス順に並べた `SHA-256  相対パス` の各行を LF で終え、全体を UTF-8 で SHA-256 にかける。UUID、URL のハッシュ接頭辞、リビジョンを参照名にし、完全な URL をコミット本文に含める。私有の bare リポジトリは remote を持たない。ファイルは Git の通常ファイルとして格納し、空ディレクトリ、実行属性、SVN プロパティ、変更者履歴は再現しない。合成の日時と著者を使うため、実際の取得時刻は上表を参照する。

4件とも再同期で同じ SHA と参照名を得た。`git fsck --full --strict` に成功した。合成試験では追加・変更・削除の検出、異なる UUID、同じ版の競合拒否、異なるハッシュの拒否、前版の読出しを確認した。履歴を必要とする M9 で git-svn と全差分の追跡を再評価する。

## ビルドで見つかった差

最初の Ant ビルドは成功したが、キーワード未展開のままでは登録4,605件中4,604件の版が `-1` になった。trunk/src の checkout と export の差は1,812ファイル。最終変更版による SVN の Revision キーワード展開で差分が説明できた。ビルド時だけ [展開済みツリーのハッシュ](../../upstream/manifests/trunk-src-expanded.sha256) を検証した checkout の src を読み取り専用で使う。静的解析の起点は展開前のスナップショットである。

2回目は OpenJDK 21.0.13.1 と Ant 1.10.14 で公式 `build/newBuild/build_standalone.xml` を実行した。Java 8 ターゲットの警告は残る。ネットワークなしで4プロジェクトをコンパイルできた。生成した5,206ファイルの SHA-256 一覧と、[起動側](../../tools/m0/run_lab.py) で固定したツリー全体の SHA-256 を併せて検証する。キャッシュ内の実体と一覧を同時に置き換えた場合も拒否する。

### ビルドを独立に反復した結果

同じ入力・イメージで別の作業領域に再ビルドした。初回の検証用ランタイムは `423a8cc9442c2537248080f32647ae66f8036910be9cc28d34508790abb12cb9`、再ビルドは `00098a64c083110035af1683c4271942177f41ca1e3748aad7a53c23d686e7d2`。この2回でバイト単位の再現性は得られなかった。

- 全パスと5,188ファイルの内容は一致した。残りは `build.json` の `buildDate` と17個の JAR。
- 17個の JAR のメンバーは重複名なし。順序と全14,503項目の内容が一致し、12,728項目で時刻が違った。展開後の内容だけでは JAR を承認しない。
- 既定のハッシュでは別ビルドの使用を拒否した。差分の確認後、そのビルドのハッシュを明示して隔離実行し、3件の IR と両実行結果を含む差分試験出力が一致した。配布は保留する。

| 実行入力 | 今回の SHA-256 |
|---|---|
| Core.jar | `887681052e790bc24b30eb16eb1d93f38e51c9c65d2a379fbe604469f69b5c11` |
| JDownloader.jar | `ad03a5fdf77bd016f2352cb25623cbd648100ceb9215350a84a5f762b52f8176` |
| HightailCom.class | `cdbfa00cb01877f485d7478664810453fd7576fe87bb3f56d847ea8990887f9c` |
| PinterestComShorturl.class | `80d6526e452568f7b67c845b6a8bd5e1149d271204d12c96d860374058f4964b` |
| AmazonCloud.class | `32811e41da580a9ee5389b3edec62cdb526d9b4a7a0cc973f0e627bf4655754b` |
| DirectHTTP.class | `fb3425665f7b1c3047e0ffd6de14d1a467b38718259d7758f1b7983fedf05273` |

取得とビルドの再現方法は [M0 実験手順](M0-LAB.md)、台帳と保留事項は [権利監査](../LICENSE_POLICY.md) に記載する。
