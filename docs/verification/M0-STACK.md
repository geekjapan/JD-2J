# M0-13　技術選定

2026-12-19 時点。M1 で検証する組み合わせは **Go 標準ライブラリと modernc.org/sqlite**。M0 の試験は [専用の Go モジュール](../../tools/m0/stack/go.mod) に閉じた。製品が検証用の依存をすべて引き継ぐ必要はない。

## 実測したこと

| 試験 | 結果 | 残る課題 |
|---|---|---|
| [SQLite](../../tools/m0/stack/main.go) | 3.54.1。実ファイルで WAL を有効化。未コミット値の不可視性、別接続の SQLITE_BUSY、ロールバック、再オープン後の値を確認 | M1 で強制終了と電源断相当の試験、書込み頻度、チェックポイントと一時ファイルの順序を検証 |
| [wazero](../../tools/m0/stack/main.go) | 自作の最小モジュールが42を返した。未提供 import を拒否。上限1ページで1ページを許可し2ページを拒否。50 ms の期限で無限ループの終了理由とインスタンスの閉鎖を確認 | M6 でホスト関数の資源消費、WASI 無効時の権限、署名済み macOS 版の動作、競合と停止遅延を検証 |
| JDK 21 のコンパイラ API | [静的解析](M0-PLUGINS.md) と [5メソッドの変換](M0-POC.md) を同じ型情報で実施。対象解析で未解決の記録0件 | リフレクション先、実行時の差し替え、新しい Java 構文は別途検証 |
| Java 側との通信 | 1回1 JVM の標準入出力で日本語のファイル名、エラー、待機時間、期限超過、異常終了を再現 | バージョン交渉、IPC の相互認証、多重化、過大な入力を読む前の拒否は M2・M3 |

次のバイト数は SQLite と wazero を両方リンクした単一の試験プログラム。Go 1.26.12 で `CGO_ENABLED=0 GOWORK=off` を指定し、[モジュール](../../tools/m0/stack/) 直下から各 GOOS と GOARCH でビルドした。`go build -mod=readonly -buildvcs=false -trimpath -ldflags="-s -w" -o OUTPUT .` を使用。JVM、GUI、アセット、デバッグ情報を含めていない。

| GOOS | GOARCH | バイト | ローカルでの結果 |
|---|---|---:|---|
| darwin | arm64 | 9,108,226 | 実行成功 |
| linux | arm64 | 9,109,666 | Linux コンテナで実行成功 |
| linux | amd64 | 9,461,922 | クロスビルド、形式確認 |
| windows | amd64 | 9,488,896 | クロスビルド、形式確認 |

ホスト CI での各 OS のテストは [受入記録](M0.md) に分けた。上表から製品の30 MB 達成や常駐メモリは推定しない。GUI、別ドライバ、Java 同梱版、署名済みインストーラーのサイズは未測定。

## 候補の比較と見直し条件

製品に付属するライブラリとツールの利用条件は、配布前に対象版・依存を含めて[再確認](../LICENSE_POLICY.md)する。各リンクは選定時の仕様やライセンス表示の参照先。

| 分野 | 判断と候補 | OS・依存・保守上の条件 |
|---|---|---|
| Core | [Go](https://go.dev/doc/devel/release) 1.26.12 を試験用に固定。BSD 系。net/http、encoding/json、log/slog と標準テストを優先 | 3 OS で CGO、Java とも不要なビルドを維持する。[最小 OS 要件](https://go.dev/wiki/MinimumRequirements) は macOS 12 が1.26系、13が1.27系、Windows 10以降。対象 OS とサポート期間、セキュリティ更新ごとに更新する |
| データ保存 | [modernc.org/sqlite v1.64.0](https://pkg.go.dev/modernc.org/sqlite@v1.64.0) は BSD-3-Clause、CGO 不要。SQLite 本体の[権利表示](https://www.sqlite.org/copyright.html)も確認 | 3 OS 対応、Java 不要。上流指定の libc v1.80.1 をそろえて固定。競合、破損、バイナリ肥大、保守の遅延があれば比較を再開 |
| 代替ドライバ | [ncruces/go-sqlite3](https://github.com/ncruces/go-sqlite3) は MIT、wasm2go を利用。[mattn/go-sqlite3](https://pkg.go.dev/github.com/mattn/go-sqlite3) は MIT、CGO と C コンパイラが必要 | いずれも Java 不要。前者は v0 系 API とロック変更、後者は OS ごとの C ツールチェーンが保守対象。どちらも今回は文献比較 |
| WASM | [wazero v1.12.0](https://pkg.go.dev/github.com/tetratelabs/wazero@v1.12.0) は Apache-2.0、Go だけで動作。M6 の候補 | 3 OS で Java・CGO 不要。署名配布や CPU によってコンパイル方式の制約があればインタープリターも同条件で測る |
| GUI | [Wails v3](https://github.com/wailsapp/wails/releases) は MIT。Svelte と TypeScript の Web UI と表示部を共有する案を M8 で試す | [標準ビルド](https://v3.wails.io/guides/build/cross-platform/) は Windows で WebView2 と CGO 無効、macOS で Xcode CLT・WebKit と CGO、Linux で GTK4・WebKitGTK 6 と CGO。[導入条件](https://v3.wails.io/getting-started/installation/) とディストリビューションの対応範囲、WebView 込み150 MB を確認。Java 不要。Node はフロントエンドのビルド時のみ |
| Java 解析 | 追加の解析依存がない [JDK コンパイラ API](https://docs.oracle.com/en/java/javase/21/docs/api/jdk.compiler/com/sun/source/util/JavacTask.html) を使用。[JavaParser Symbol Solver](https://central.sonatype.com/artifact/com.github.javaparser/javaparser-symbol-solver-core) 3.29.0 は Apache-2.0 または LGPL、[Eclipse JDT Core](https://central.sonatype.com/artifact/org.eclipse.jdt/org.eclipse.jdt.core) 3.48.0 は EPL-2.0 | 解析機に JDK。型解決の失敗、部分解析、言語レベルの問題が広がれば同じ標本で比較。代替2種は未実行 |
| 互換実行 | OpenJDK 21 を調査専用に利用。[jlink](https://docs.oracle.com/en/java/javase/21/docs/specs/man/jlink.html) は M3 まで保留 | JVM はオプションの Java 実行に限る。OS・CPU 別のモジュール選定、更新と [GPL と Classpath 例外の適用範囲](https://github.com/openjdk/jdk/blob/master/LICENSE) を JDK 配布物ごとに確認 |
| IPC | [Protobuf Go](https://pkg.go.dev/google.golang.org/protobuf) は BSD-3-Clause。[gRPC-Go](https://pkg.go.dev/google.golang.org/grpc) と [Java 実装](https://github.com/grpc/grpc-java) は Apache-2.0。M2 で決める | Go 側は JVM 不要。Java 側は JVM、輸送実装によってネイティブ依存もある。3 OS の接続認証、取消し、生成器と[実行時の互換性](https://protobuf.dev/support/cross-version-runtime-guarantee/)を確認してから導入 |

## そのほかの候補

- M1 の CLI はまず標準パッケージで検証する。サブコマンド、補完、設定の重複が増えたら Cobra を比較する。HTTP サーバーはテスト用のループバックに限る。
- M2 で Plugin IR の JSON とスキーマ、権限と互換性を定める。M4 で独自 DSL、goquery、標準の正規表現を比較し、許可する構文を絞る。Java との意味差が解消できない式は拒否する。
- M8 の管理 API は REST と OpenAPI を候補とする。進捗の一方向通知には SSE を先に検証し、双方向制御が必要な場合に WebSocket を比較する。秘密は OS の資格情報ストアと参照で管理する。FFmpeg は形式・部品ごとの権利確認と隔離が終わるまで同梱しない。
- Go Testing、Java と Python の合成テスト、固定結果との比較、GitHub Actions を M0 で使用。Go Fuzzing は M1 の URL・保存パス・Range 解析で導入する。今回の静的検査は go vet、javac、Ruff、ShellCheck、actionlint、依存検査は govulncheck、秘密検査は Gitleaks。検査の範囲を超えて安全性を推定しない。
- 権利台帳を自動検出だけで確定しない。M7〜M9 で ScanCode Toolkit と ORT の識別精度、Trivy の成果物検査、SPDX と CycloneDX の表現範囲を比較する。GitHub Releases、GoReleaser、Sigstore と Cosign、SLSA の来歴、TUF の更新メタデータは、権利・署名・復旧試験がそろうまで配布に使わない。
