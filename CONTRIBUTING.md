# 開発手順

## 変更を提案する

1. [ロードマップ](docs/ROADMAP.md)と[対象の Issue](https://github.com/geekjapan/JD-2J/issues) で、対象と受入条件を確認します。
2. 作業ブランチを作ります。並行する作業は worktree で分けます。
3. 合成入力で再現するテストを追加します。エラー、中断、入力の欠落も確認します。通常の検証から、第三者のサイトや利用者の設定にアクセスしないでください。
4. 動作、制限、未実施の項目を記録します。
5. PR に、対象の Issue、実行したコマンド、結果、残るリスクを書きます。
6. 変更した人以外のレビューと、対象コミットの検証を受けます。[計画書](docs/PROJECT_PLAN.md)第24章の条件がそろうまで、完了にしません。

次の変更には、先に済ませる作業があります。

- API や中間表現を破壊的に変更する場合は、先に [ADR](docs/README.md#判断記録) で互換性と移行手順を決めます。
- 依存を追加する場合は、先に由来、適用条件、バージョンの固定方法を確認します。
- 調査資料を扱う場合は、[セキュリティの規則](SECURITY.md#調査資料を扱う)に従います。

## 環境を用意する

次のパッケージを、対象の OS に合わせて入れます。

| パッケージ | 必要な版 | CI で使う版 |
|---|---|---|
| [Python](https://www.python.org/downloads/) | 3.13 | 3.13.17 |
| [JDK](https://adoptium.net/temurin/releases/?version=21) | 21。JRE には javac がないので使えません | Temurin 21.0.13 系 |
| [Go](https://go.dev/dl/) | 1.26。[配布試験](#配布物を試験する)には 1.26.12 が必要です | 1.26.12 |
| Git | 指定なし | ランナーに付属の版 |

PATH に `python3`、`java`、`javac`、`go`、`gofmt`、`git` を通します。Windows では `python3` を `python` に読み替えてください。

## テストを実行する

まず、画面の環境がなくても動く2本を実行します。

```sh
git clone https://github.com/geekjapan/JD-2J.git
cd JD-2J
python3 scripts/test/core.py --bench
python3 scripts/test/check.py
```

PR を検証するときは、対象のブランチかコミットを選んでから実行します。初回は Go のモジュールとチェックサムを取得します。取得した後は、環境変数 `GOPROXY=off` を付けて再試験できます。通常のテストには、[上流](docs/README.md#用語)のソース、Docker、実アカウントは不要です。

- [core.py](scripts/test/core.py) は Java を使わずにビルドし、合成配信元で CLI を別プロセスから操作します。短時間で済ませるときは `--bench` を外します。
- [check.py](scripts/test/check.py) は次を検査します。Go の検査は最後に行います。
  - Python のコンパイル、合成データの単体テストと統合テスト
  - Java の警告をエラーとして扱う解析ツールのコンパイル、候補の抽出と変換の成功と拒否
  - 文書のリンクと依存関係
  - CGO と Go workspace を無効にした gofmt、モジュールの照合、`go vet`、`go test`、依存ファイルの差分

  POSIX 以外では、非公開台帳の作成を拒否することも試します。
- CGO を使える環境では、`CGO_ENABLED=1 go test -race ./...` で競合も調べます。

### 画面を試験する

```sh
python3 scripts/test/interface.py
```

[デスクトップ版のビルド環境](docs/CONSOLE.md#デスクトップ版のビルド)、Chrome または Chromium、グラフィカルセッションが必要です。Ubuntu の仮想ディスプレイでは `xvfb-run -a python3 scripts/test/interface.py` を使います。

- [画面試験](scripts/test/interface.py)は、専用の一時領域とループバックの合成配信元で、CLI、ブラウザー、WebView、ネイティブ画面を動かします。試験中はウィンドウが開閉します。
- 試験ビルドは、ループバックの配信元に専用の HTTPS 中継を置きます。使い捨ての公開鍵を指定した自作 Crawler も承認し、保存します。通常版には中継と試験鍵を含めません。
- 常駐量を測定している間は、ほかの WebView を起動しないでください。
- ネイティブ画面は、すべての OS で CGO を使います。Windows では GCC 互換の C コンパイラも用意します。

### 配布物を試験する

```sh
python3 -m tools.notices --prepare
python3 scripts/test/releases.py
```

最初のコマンドは、[表示用の依存ファイル](tools/candidate-notices.json)を curl で取得し、SHA-256 が一致した文書を checkout の外に保管します。保管先は環境変数 `JD2J_NOTICES` で指定できます。

[配布試験](scripts/test/releases.py)は画面試験と同じ環境で、時間を分けて実行します。Ubuntu では `xvfb-run -a python3 scripts/test/releases.py` を使います。次のツールも必要です。

- Node.js と [GitHub CLI](https://cli.github.com/)。GitHub CLI は `gh release create --help` で引数を照合するために使います。
- 待受先を調べる `lsof`（Linux と macOS）。Windows では PowerShell の `Get-NetTCPConnection` を使います。

Linux では Subversion を入れて、`python3 scripts/test/updates_svn.py` も実行します。この試験はループバックに自作の3版を置き、読取り専用の svnserve と2経路の取得を検証します。公式の取得先と隔離コンテナは使いません。

CI は使い捨ての試験鍵だけで、署名と拒否を検証します。[候補の確認範囲と復旧](docs/BETA.md)と[更新手順](docs/UPDATES.md)も参照してください。

配布試験は、展開した実物で [Java なしの転送と検査](tests/portable/portable_test.go)も実行します。この部分だけを試すときは、検証済みの `jd2j` と `pluginctl` を置いたディレクトリの絶対パスを `BIN_DIR` に指定します。上流のソースやサイトへの接続は不要です。

```sh
go test -v -count=1 -tags portable_check ./tests/portable -args -bin-dir "$BIN_DIR"
go test -run '^TestJSONLoadBoundaries$' -bench '^BenchmarkLoad$' -benchmem -cpu=1 -count=7 -benchtime=400ms ./runtime/dsl
```

### CI に含めない試験を実行する

次の3本は、画面試験と同じ環境で1本ずつ実行します。[測定結果と手順](docs/verification/POST-M21.md)を参照してください。

- [負荷試験](scripts/test/load.py)
- [帯域試験](scripts/test/rate.py)
- [旧版への復旧試験](scripts/test/recovery.py)。checkout の外に取り出した旧版のパスを渡します。

[名前の試験](scripts/test/names.py)は Linux 専用です。通常版のネイティブ画面を AT-SPI で読み、ボタン、入力欄、キューの行が支援技術に伝える名前と説明を判定します。

```sh
xvfb-run -a /usr/bin/python3 scripts/test/names.py
```

- GTK のビルド環境に加え、Ubuntu では `python3-gi`、`gir1.2-atspi-2.0`、`at-spi2-core`、`dbus-daemon` を入れます。`gi` は OS の Python に入るので、Python は絶対パスで指定します。
- 試験は専用の D-Bus を起動します。利用者のデスクトップには接続しません。
- 読み上げの音声と、macOS と Windows の画面は対象外です。

### 静的解析を実行する

リポジトリの直下で実行します。GitHub の認証、実サイト、リリース用の鍵は不要です。govulncheck は公開の脆弱性データベースを参照します。

```sh
ruff check tools tests scripts/test bridge compiler
shellcheck -x -P tools/m0/lab tools/m0/lab/*.sh tools/dependency-analysis/check.sh
actionlint .github/workflows/m0.yml
gitleaks dir --redact=100 --no-banner .
(cd tools/m0/stack && CGO_ENABLED=0 GOWORK=off govulncheck ./...)
```

## CI の範囲

[GitHub Actions](.github/workflows/m0.yml) は、公開リポジトリの `main` 宛ての PR と `main` の更新を対象に、標準の Linux、macOS、Windows ランナーで `core.py`、`check.py`、画面試験、配布試験を実行します。Linux では `updates_svn.py` も実行します。

- Action はコミット単位で固定します。権限は contents の読取りだけで、checkout の認証は保持しません。
- 上流のソースの取得、付属物のアップロード、本番署名、配布は行いません。

## 非公開の比較試験

次の試験は、隔離と権利審査が済んだローカル環境だけで行います。通常のテストに非公開の入力は不要です。提出するときは、全コミットの由来と差分を確認してください。

- [固定版の実験手順](docs/verification/M0-LAB.md)
- [Legacy の検証手順](docs/LEGACY.md)。通常の回帰試験は、`core.py` と `check.py` に含まれます。自作の Java を使うのは `check.py` です。
- [第2期の作業と受入条件](docs/PROJECT_PLAN_V2.md)にある、ローカルの[個別比較](docs/COMPATIBILITY.md#study)。自作データを使う CI とは分けて扱います。

中間表現を拡張するときは、旧版が新しい表現を拒否することと、DSL と WASM の結果が一致することを両方確認します。
