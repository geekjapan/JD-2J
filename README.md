# JD-2J

JD-2J は、Windows、macOS、Linux で動くダウンロードマネージャーです。Go で書いた転送エンジンを、コマンドライン、Web ブラウザー、デスクトップアプリから操作できます。通常の HTTP と HTTPS のダウンロードに、Java や外部の LLM は使いません。

JD-2J は、JDownloader の公式プロジェクトではありません。

> [!NOTE]
> JD-2J は開発中です。配布版はまだないので、ソースからビルドしてください。検証用の[ベータ版候補](docs/BETA.md)はありますが、一般配布は保留しています。

## できること

- 1つのファイルを最大16に分割して、並列に取得します。
- 直接の転送では、一時停止、強制終了、再起動の後に、保存済みの位置から再開します。サーバーが対応していない場合や、取得元のファイルが変わった場合は、最初から取り直します。
- 保存する前にサイズを検査します。SHA-256 の期待値を指定すると、一致した場合だけ保存します。同じ名前のファイルは上書きしません。
- 同時に処理する件数、優先度、全体の転送速度を指定できます。
- デーモンを使うと、画面を閉じても転送が続きます。複数の画面から同じキューを操作できます。
- 署名付きのプラグインでリンクを解決し、取得先を確認してから保存できます。

## 現在の制限

- 取得できるのは、公開されている HTTP または HTTPS の URL から GET で直接取得できるファイルです。サイトへのログインには対応していません。
- JDownloader 2 のプラグインは同梱していません。Java なしで動かすための変換を調査していますが、クラス全体の動作が一致すると確認できたプラグインはまだありません。[調査の到達点](docs/README.md#プラグイン互換性の到達点)を参照してください。
- 検証した環境は macOS arm64、Linux amd64、Windows amd64 です。[OS と CPU の条件](docs/BETA.md#検証対象の-os-と-cpu)を参照してください。

## ダウンロードしてみる

[Git](https://git-scm.com/downloads) と [Go 1.26](https://go.dev/dl/) を用意します。Java は不要です。

1. ソースを取得してビルドします。

   ```sh
   git clone https://github.com/geekjapan/JD-2J.git
   cd JD-2J
   go build -o jd2j ./cmd/jd2j
   ```

2. 自分だけが書き込める保存先を作ります。

   ```sh
   mkdir -m 700 downloads
   ```

3. ファイルを取得します。URL は例です。取得を許可されたファイルの URL に置き換えてください。

   ```sh
   ./jd2j get -dir downloads -parts 4 https://example.org/data.bin
   ```

Windows では、手順1の `git clone` と `cd` を済ませてから、PowerShell で次のように実行します。保存先には、ユーザープロファイル内に作った自分専用の NTFS フォルダーを使ってください。

```powershell
go build -o jd2j.exe ./cmd/jd2j
mkdir "$HOME\jd2j-downloads"
.\jd2j.exe get -dir "$HOME\jd2j-downloads" -parts 4 https://example.org/data.bin
```

保存先の条件、キューの操作、失敗したときの対処は [CLI ガイド](docs/CLI.md)にあります。

## 画面から操作する

画面を使うときは、転送を受け持つデーモンを先に起動します。デーモンは、端末で承認した接続だけを受け付けます。手順は[操作画面ガイド](docs/CONSOLE.md)にあります。

| 操作方法 | 特徴 |
|---|---|
| Web ブラウザー | デーモンの画面を開きます。追加のビルドは不要です |
| [デスクトップ版](docs/CONSOLE.md#デスクトップ版のビルド) | Web と同じ画面を専用のウィンドウで開きます。OS の WebView を使います |
| [ネイティブ画面](docs/CONSOLE.md#ネイティブ画面) | OS 標準の部品で作った画面です。WebView を使わず、完了した転送を1件表示した状態での[比較](docs/verification/M19.md)では、メモリの使用量が最も少ない結果でした。アカウントとプラグインの管理は、ほかの画面か CLI で行います |
| CLI の `remote` | 端末から1行ずつ指示します |

## 文書

| 目的 | 文書 |
|---|---|
| ダウンロードとキューの操作 | [CLI ガイド](docs/CLI.md) |
| 画面、権限、API | [操作画面ガイド](docs/CONSOLE.md) |
| 保存せずにリンクや応答を調べる | [検査ガイド](docs/NATIVE.md) |
| 署名付きプラグインの導入と更新 | [更新ガイド](docs/UPDATES.md) |
| 不具合からの復旧 | [異常時の復旧](docs/BETA.md#異常時の復旧) |
| プラグインの作成 | [Plugin Runtime API](docs/PLUGIN_API.md)、[DSL の仕様](docs/DSL_SPEC.md) |
| 設計、検証記録、計画 | [文書の一覧](docs/README.md) |

## 開発に参加する

テストの方法と PR に書く内容は[開発手順](CONTRIBUTING.md)にあります。作業の候補は [GitHub Issues](https://github.com/geekjapan/JD-2J/issues) で確認できます。脆弱性を見つけたときは、公開の Issue に詳細を書かずに、[セキュリティの報告手順](SECURITY.md)に従ってください。

## ライセンス

権利者が著作権を持つ自作部分に、[Apache License 2.0](LICENSE) を適用します。JDownloader と、それが使う AppWork のライブラリのソース、その変換物、第三者の素材、依存ライブラリは対象外です。

このリポジトリには、これらのソース、ビルド済みのプラグイン、変換で生成した中間表現、詳細な権利台帳、生ログを含めていません。[権利監査と公開範囲](docs/LICENSE_POLICY.md)を参照してください。
