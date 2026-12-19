# M0 初回調査記録

2026-12-19 JST の初回調査を記録する。以下は全量取得とビルドを行う前の状態である。その後の検証は [M0 受入記録](M0.md) にまとめた。

## 結論

固定版のソースから **Hoster 1,124クラス、Crawler 658クラス** を抽出した。これは構文上の候補数である。動的な登録名、実際のロード可否、対応ドメイン、Java なしで動く割合は未確定。第20章の互換率を計算する分母にはまだ使わない。

次は M0-04 でブリッジに必要なファイルの権利を調べ、M0-05 で複数名を登録するクラスを分解する。M0-14 で実行条件を決めるまで上流コードは静的解析に限る。

| Issue | 今回確認したこと | 残る検証 |
|---|---|---|
| M0-01 | 2026-12-19 に [geekjapan/JD-2J](https://github.com/geekjapan/JD-2J) を非公開で作成し、`origin` に登録。管理者権限、既定ブランチ名 `main`、`git ls-remote origin` の成功を確認。[原文](../PROJECT_PLAN.md)と[Issue 案](../milestones/M0-ISSUES.md)はローカル保存 | 初回 push 前のためリモートブランチは0件。ブランチ保護と CI は未検証 |
| M0-02 | 4件の src を初回と再取得で照合し、さらに文末の手順で再現。各版のハッシュが一致 | 取得元の真正性、外部参照、同梱物、完全ビルド |
| M0-04 | ライセンス文書2件と Java ヘッダー2件を確認 | 全ファイルの適用条件、変換物・再配布の判断 |
| M0-05 | 非公開の候補一覧と再生成手順を作成 | 継承と型の解決、登録名・ドメイン、動的登録、実行時との照合 |
| M0-13 | JDK 21 の標準コンパイラ API で構文解析を実行 | 他の解析器との比較、型解決、3 OS の検証 |

## 取得元と範囲

[公式 Eclipse 手順](https://support.jdownloader.org/en/knowledgebase/article/setup-ide-eclipse)と[公式 Standalone 手順](https://support.jdownloader.org/en/knowledgebase/article/self-compiled-standalone-build)の4件は計画第12章と一致した。公式のビルド手順では4プロジェクトを同じ親ディレクトリに置き、Ant でビルドする。対象は Java 8。公式記事の記載範囲は JDK 8〜26。取得した `trunk/build/newBuild/build_standalone.xml` の3〜9行、47〜48行、57〜74行でも依存とターゲットを確認した。ブリッジの最小依存は未確定。

初回取得は 2026-12-19 07:11:23〜07:11:34 UTC。再取得は 07:14:21〜07:14:30 UTC。SVN 1.15.0 を一時ディレクトリに展開して使用した。各行の r は取得に使ったリビジョンで、最終変更版とは区別する。

| 識別名 | 公式 SVN ルート | 取得版 | 最終変更版 | src 全ファイル | うち Java |
|---|---|---:|---:|---:|---:|
| trunk | `svn://svn.jdownloader.org/jdownloader/trunk` | 54386 | 54386 | 4,572 | 4,514 |
| browser | `svn://svn.jdownloader.org/jdownloader/browser` | 54386 | 54334 | 55 | 55 |
| MyJDownloaderClient | `svn://svn.jdownloader.org/jdownloader/MyJDownloaderClient` | 54386 | 53272 | 158 | 158 |
| utils | `svn://svn.appwork.org/utils` | 4860 | 4860 | 1,896 | 1,879 |

先頭3件のリポジトリ UUID は `ebf7c1c2-ba36-0410-9fe8-c592906822b4`。utils は `21714237-3853-44ef-a1f0-ef8f03a7d1fe`。上流との対応には UUID、パス、取得版を組み合わせる。SVN から Git への履歴同期は未実施。

HTTPS で同じパスを匿名確認すると、JDownloader 側は HTTP 401、AppWork 側は証明書名が一致しなかった。証明書検証を無効にせず、公式指定の `svn://` で匿名取得した。2回の一致は取得内容の再現性を示す。通信相手の真正性を独立には確認できていない。ソースは作業ツリー外に隔離した。外部参照の展開、上流のビルドスクリプトやプラグインの実行、公開はしていない。

### SHA-256

src は相対パス順のファイル別ハッシュ一覧を SHA-256 で集約した。末尾の再現手順で再計算できる。単体ファイルは取得したバイト列の SHA-256 を示す。

| 対象 | SHA-256 |
|---|---|
| trunk/src | `63b3d5a1c55ff4fcf6ee639ead3288558066a82c4690e9f7451630657c4f7e72` |
| browser/src | `7df932d00145a8095cce523f6d4f0a1faec224603775e9d9ea755442a4fe377b` |
| MyJDownloaderClient/src | `34aa981e6ff1778be7a8fff08e372888af4cd1d012ea5c9333609d2d1cf90cce` |
| utils/src | `6e37395c37f70ce86b24da6cf7e3289a21fdcfdf9fc1becdb53e71687fad1510` |
| trunk/build/newBuild/build_standalone.xml | `48356e774be25a5f5563a78d6c46f4ee07e72e1e76491036d9608431cdf52f6c` |
| utils/License AppWork Utilities.txt | `66f7f38f275bef6fc1b362f31058b13be1352a8a933cf218693ac3f832b4e571` |
| MyJDownloaderClient/License My JDownloader Client.txt | `8124eefd7ac0bac3f458b7549d3a01ce48560c30726d83393d062222adf146b0` |
| plugin-candidates-r54386.tsv | `b3eae3b9e5452d3a52e5bfdf2793dfe1c7f7107335c072329b303014e104d02f` |

## ライセンスの初期所見

| 根拠 | ファイルに記載された条件 | 未決事項 |
|---|---|---|
| trunk/src/jd/plugins/Plugin.java と browser/src/jd/http/Browser.java、各1〜15行 | GPL 第3版以降の表示。参考に[公式掲載の GPL 本文](https://jdownloader.org/gpl)を確認 | ほかのファイル、個々のプラグイン、変換成果物への適用範囲 |
| utils/License AppWork Utilities.txt、14〜37行 | 商用の定義と有償許諾、非商用の場合の AGPL への言及。適用対象をファイルヘッダーや付随情報で指定 | 実際に参照するクラスとその表示、利用目的、第三者条件 |
| MyJDownloaderClient/License My JDownloader Client.txt、13〜36行 | 商用と非商用について別々の条件を記載。個別ファイルや外部ライブラリに別条件があり得る | ブリッジに必要な範囲、配布可能性、組み合わせの整合性 |

この標本から全体のライセンスや再配布可否を確定できない。Native Core のライセンスも未決定。個別の表示、依存 JAR、画像、商標、変換物の提供条件を確認するまで公開対象に含めない。

## プラグイン候補の数え方

上流の `trunk/src/org/jdownloader/plugins/controller/` で次の処理を確認した。

- `host/HostPluginController.java:260,276,304-305` と `crawler/CrawlerPluginController.java:31,231-232,391` が探索先と注釈を決め、必要に応じて名前や URL をメソッドから取得する。
- `PluginScannerNIO.java:145` と `PluginScannerFiles.java:140` が抽象クラスを除外し、Plugin 型への代入可否を調べる。
- 例として `trunk/src/jd/plugins/hoster/ARDMediathek.java:74-75` では、1クラスに複数の名前がある。

[集計ツール](../../tools/dependency-analysis/PluginCandidates.java)は探索先直下の Java ファイルを JDK の `JavacTask.parse()` で読み、トップレベルの class 宣言を1行ずつ TSV に出す。注釈処理は無効。抽象クラスを先に除き、対応する注釈名がある具象クラスを候補にする。型解決は行わないため、同名注釈や継承関係による誤判定は残り得る。TSV の kind は探索先に対応する注釈名を表す。

| 探索先 | Java ファイル | candidate | abstract | unmarked |
|---|---:|---:|---:|---:|
| jd/plugins/hoster | 1,136 | 1,124 | 11 | 1 |
| jd/plugins/decrypter | 662 | 658 | 4 | 0 |
| 合計 | 1,798 | 1,782 | 15 | 1 |

今回の版では出力のファイル集合と探索先の Java ファイル集合が一致し、完全修飾クラス名は全件一意だった。注釈なしの1件は `jd.plugins.hoster.LZString`。区分は変換可否や動作互換を示さない。

## 再現手順

macOS arm64、OpenJDK 21.0.12.1、SVN 1.15.0、Python 3.13.12 で確認した。リポジトリのルートで実行する。ローカルの[自己テスト](../../tools/dependency-analysis/check.sh)は SVN や上流ソースを必要としない。具象、抽象、文字列中の注釈、完全修飾した注釈と、構文エラー時に部分出力しないことを確認する。

```sh
sh tools/dependency-analysis/check.sh
```

次の手順では空の作業領域に固定版を取得する。入力の出所とハッシュを確認し、上流の実行ファイルを起動しない。

```sh
set -eu
work=$(mktemp -d)
for project in trunk browser MyJDownloaderClient utils; do
    url="svn://svn.jdownloader.org/jdownloader/$project"
    rev=54386
    if [ "$project" = utils ]; then
        url=svn://svn.appwork.org/utils
        rev=4860
    fi
    svn --non-interactive --no-auth-cache export --ignore-externals --ignore-keywords \
        -r "$rev" "$url/src@$rev" "$work/$project"
done
python3 - "$work" <<'PY'
from hashlib import sha256
from pathlib import Path
import sys
for src in sorted(Path(sys.argv[1]).iterdir()):
    digest = sha256()
    paths = sorted(p.relative_to(src).as_posix() for p in src.rglob('*') if p.is_file())
    for name in paths:
        digest.update((sha256((src / name).read_bytes()).hexdigest() + '  ' + name + '\n').encode())
    print(src.name, len(paths), digest.hexdigest())
PY
```

上表と一致した場合、同じシェルで候補一覧を照合する。

```sh
java tools/dependency-analysis/PluginCandidates.java "$work/trunk" > "$work/candidates.tsv"
python3 -c 'import hashlib,sys; assert hashlib.sha256(open(sys.argv[1],"rb").read()).hexdigest()=="b3eae3b9e5452d3a52e5bfdf2793dfe1c7f7107335c072329b303014e104d02f"' "$work/candidates.tsv"
awk -F '\t' 'NR > 1 {n[$1 " " $2]++} END {for (i in n) print i, n[i]}' "$work/candidates.tsv" | sort
```

初回は各パスを `svn list -R` と突合し、別ディレクトリへの再取得後に `diff -qr` と `cmp` で照合した。さらに上記の手順を通して3回目の取得を行い、4つのハッシュと候補一覧の一致を確認した。集計ツールは `javac -Xlint:all -Werror` と自己テストを通過した。

今回の対象外は Ant ビルド、Java ブリッジ、Java から IR への変換、差分実行、性能計測、GitHub CI と配布である。
