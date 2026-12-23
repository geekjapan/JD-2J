# 開発手順

1. [実装順](docs/ROADMAP.md) と [対象 Issue](https://github.com/geekjapan/JD-2J/issues) で対象と受入条件を確認し、作業ブランチを作る。並行作業は worktree で分ける。
2. 合成入力で再現するテストを追加する。エラー、中断、入力の欠落も確認する。通常の検証から第三者サイトやユーザーの設定にアクセスしない。
3. 動作、制限、未実施の項目を記録する。API や IR を破壊的に変更する場合は、先に ADR で互換性と移行手順を決める。
4. 対象 Issue、実行したコマンド、結果、残るリスクを PR に書く。変更者以外のレビューと対象 SHA の検証を受ける。計画書第24章の条件がそろうまで完了にしない。

調査資料の取り扱いは [SECURITY.md](SECURITY.md) に従う。新しい依存を追加する前に由来、適用条件とバージョン固定方法を確認する。

## クリーンな環境での検証

Git を導入し、[Python 3.13.17](https://www.python.org/downloads/)、[JDK 21](https://adoptium.net/temurin/releases/?version=21) と [Go 1.26.12](https://go.dev/dl/) の対象 OS 向けパッケージを入れる。CI は Temurin 21.0.13 系を使う。JRE だけでは javac が不足する。PATH に python3（Windows は python）、java、javac、go、gofmt、git を通す。

```sh
git clone https://github.com/geekjapan/JD-2J.git
cd JD-2J
python3 scripts/test/core.py --bench
python3 scripts/test/check.py
python3 scripts/test/interface.py
python3 -m tools.notices --prepare
python3 scripts/test/releases.py
```

Windows は `python3` を `python` に置き換える。PR 検証では対象のブランチまたは SHA を選んでから実行する。初回は Go のモジュールとチェックサムの取得が必要。取得後は環境変数 `GOPROXY=off` で再試験できる。

[画面試験](scripts/test/interface.py) は [デスクトップ版のビルド環境](docs/CONSOLE.md)、Chrome または Chromium とグラフィカルセッションが必要。Ubuntu の仮想ディスプレイでは `xvfb-run -a python3 scripts/test/interface.py` を使う。専用の一時領域とループバックの合成配信元で CLI、ブラウザー、WebView とネイティブ画面を動かす。試験中はウィンドウが開閉する。試験ビルドではループバックの配信元に専用の HTTPS 中継を置き、使い捨ての公開鍵を指定した自作 Crawler も承認・保存する。通常版には中継と試験鍵を含めない。常駐量の測定中は他の WebView を起動しない。ネイティブ画面は全 OS で CGO を使う。Windows では GCC 互換の C コンパイラも用意する。

[配布試験](scripts/test/releases.py)の前に、[表示用の依存ファイル](tools/candidate-notices.json)を `python3 -m tools.notices --prepare` で取得する。curl を使用し、SHA-256 が一致した文書を checkout 外に保管する。キャッシュを指定する変数は `JD2J_NOTICES`。配布試験は同じ画面環境で、ほかの画面試験とは時間を分けて実行する。展開後の検査には Node.js と、Linux・macOS では `lsof`、Windows では PowerShell の `Get-NetTCPConnection` を使う。[候補の確認範囲と復旧](docs/BETA.md)も参照。Ubuntu では `xvfb-run -a python3 scripts/test/releases.py`。GitHub CLI の `gh release create --help` で引数を照合する。CI では使い捨ての試験鍵だけで署名と拒否を検証する。Linux では Subversion を導入して `python3 scripts/test/updates_svn.py` も実行する。ループバック上に自作の3版を置き、読取り専用 svnserve と2経路の取得を検証する。公式の取得先と隔離コンテナはこの試験に使わない。[更新手順](docs/UPDATES.md) を参照。

[Core の検証](scripts/test/core.py) は Java を使わずにビルドし、合成配信元で CLI を別プロセスから操作する。短時間の検査は `--bench` を外す。CGO 対応環境では `CGO_ENABLED=1 go test -race ./...` で競合も調べる。

配布試験では展開した実物を使って [Java なしの転送と検査](tests/portable/portable_test.go) も実行する。手元でこの部分だけ試す場合は、検証済みの `jd2j` と `pluginctl` を置いたディレクトリの絶対パスを `BIN_DIR` に指定する。上流ソースやサイト接続は不要。

```sh
go test -v -count=1 -tags portable_check ./tests/portable -args -bin-dir "$BIN_DIR"
go test -run '^TestJSONLoadBoundaries$' -bench '^BenchmarkLoad$' -benchmem -cpu=1 -count=7 -benchtime=400ms ./runtime/dsl
```

[負荷試験](scripts/test/load.py)、[帯域試験](scripts/test/rate.py)、[旧版への復旧試験](scripts/test/recovery.py)は CI に含めず、画面試験と同じ環境で単独に実行する。復旧試験には、checkout の外に取り出した旧版のパスを渡す。[測定結果と手順](docs/verification/POST-M21.md)を参照。

[名前の試験](scripts/test/names.py)は、通常版のネイティブ画面を AT-SPI で読み、ボタン、入力欄、キューの行が支援技術へ伝える名前と説明を判定する。Linux 専用で、CI には含めない。GTK のビルド環境に加え、Ubuntu では `python3-gi`、`gir1.2-atspi-2.0`、`at-spi2-core`、`dbus-daemon` を導入する。`gi` は OS の Python に入るため、`xvfb-run -a /usr/bin/python3 scripts/test/names.py` と絶対パスで実行する。専用の D-Bus を自分で起動し、利用者のデスクトップには接続しない。読み上げの音声と、macOS・Windows の画面は対象外。

[M0 の回帰検査](scripts/test/check.py) は Python のコンパイル、合成データの単体・統合テスト、Java の警告をエラー扱いにした解析ツールのコンパイル、候補抽出・変換の成功と拒否、文書のリンクと依存関係を検査する。続いて CGO と Go workspace を無効にし、gofmt、モジュール照合、go vet、go test、依存ファイルの差分を検査する。POSIX 以外では非公開台帳の作成を拒否することを試す。

追加の静的解析はリポジトリ直下から実行する。GitHub の認証、実サイト、リリース用の鍵は不要。govulncheck は公開の脆弱性データベースを参照する。

```sh
ruff check tools tests scripts/test bridge compiler
shellcheck -x -P tools/m0/lab tools/m0/lab/*.sh tools/dependency-analysis/check.sh
actionlint .github/workflows/m0.yml
gitleaks dir --redact=100 --no-banner .
(cd tools/m0/stack && CGO_ENABLED=0 GOWORK=off govulncheck ./...)
```

[GitHub Actions](.github/workflows/m0.yml) は公開リポジトリの main 宛て PR と main 更新を対象に、標準の Linux、macOS、Windows ランナーで共通入口を実行する。Action はコミット単位で固定する。権限は contents の読取りのみ。checkout の認証を保持せず、上流の取得、付属物のアップロード、本番署名、配布を行わない。

[固定版の実験手順](docs/verification/M0-LAB.md) は通常テストと別に扱う。隔離と権利審査が済んだローカル環境だけで行い、提出時は全コミットの由来と差分を確認する。

[Legacy の検証手順](docs/LEGACY.md) は通常の自作 Java 試験と非公開の隔離実験に分かれる。前者は上記の2コマンドに含まれる。

[第2期の作業と受入条件](docs/PROJECT_PLAN_V2.md) では、ローカルの [個別比較](docs/COMPATIBILITY.md#study) と自作データの CI を分ける。通常のテストに非公開の入力は必要ない。表現の拡張時には、旧版の拒否と DSL・WASM の一致を両方確認する。
