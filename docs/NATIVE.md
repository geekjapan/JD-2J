# 検査ガイド

`pluginctl inspect` は、URL の候補、メタデータ、リンク、応答の状態を調べます。Java は不要です。ファイルは保存せず、キューにも送りません。検査結果の URL は、未確認の入力として扱ってください。

ファイルを取得する場合は、[jd2j](CLI.md) を使います。

## 用意する

リポジトリの直下でビルドします。

```sh
go build -o pluginctl ./cmd/pluginctl
```

以下の例では、`pluginctl` が PATH にあるものとします。URL とファイルの情報は試験用の例です。実サイトのアカウント、Cookie、署名付き URL は入力しないでください。

## 通信せずに試す

### メタデータを調べる

次の JSON を `check.json` に保存します。

```json
{
  "method": "fetch_metadata",
  "url": "https://source.example/item",
  "output_origin": "https://target.example",
  "file": {
    "base": "https://files.example/doc",
    "group": "group",
    "object": "item",
    "version": "v1",
    "name": "example.bin",
    "size": 4096
  }
}
```

同じ入力を、2つの実行方式で試せます。既定は `dsl` です。

```sh
pluginctl inspect < check.json
pluginctl inspect -runtime wasm < check.json
```

どちらの結果も、`result.url` が `https://target.example/item`、`candidate` が `https://files.example/doc/group/item/v1`、`transfer_allowed` が `false` になります。候補が実在するかどうかを、ネットワークで確認したわけではありません。

### リンクを抽出する

1回の GET に対する合成応答から、エスケープ表現を保った `https://target.example/a%2Fb` を `result.links` に返します。

```json
{
  "method": "crawl_links",
  "url": "https://source.example/start",
  "output_origin": "https://target.example",
  "replay": {
    "clock_ms": 1,
    "steps": [
      {"url": "https://source.example/start", "code": 302, "location": "https://target.example/a%2Fb"}
    ]
  }
}
```

### 応答の状態を調べる

同じオリジンで Cookie を再送し、429 に対して `temporary` と `retry_after_ms=3600000` を返します。実際には、待機も再試行もしません。

```json
{
  "method": "check_availability",
  "url": "https://source.example/start",
  "replay": {
    "clock_ms": 1,
    "steps": [
      {"url": "https://source.example/start", "code": 302, "location": "/end", "set_cookie": "test=demo; Path=/"},
      {"url": "https://source.example/end", "code": 429, "cookie": "test=demo"}
    ]
  }
}
```

## 入力の規則

標準入力から、1 MiB 以下の UTF-8 の JSON を1件受け取ります。

- 未知の項目、重複するキー、キーの大文字表記、`null`、ペアを成さないサロゲートのエスケープを拒否します。任意の項目に値がないときは、項目自体を省いてください。
- `url` は HTTP または HTTPS です。認証情報、クエリ、フラグメントを含めないでください。
- オリジンには、小文字のスキームとホスト、必要ならポートを書きます。末尾の `/` は省きます。

## 操作ごとの動作

### `fetch_metadata`

ホストを、同じスキームの `output_origin` に置き換えます。

- `previous_name` と `previous_size` があれば、それぞれを優先します。サイズの単位はバイトです。
- `base` は HTTPS です。候補を作るときに短縮される連続スラッシュや、`.` と `..` の区間は拒否します。残る3要素には、区切りやエスケープが不要な識別子を使います。
- 識別子が欠けている場合は `not-found`、危険な要素や不正なファイル名はエラーになります。
- `exclusive`、`follow`、`available` は、入力した情報に基づくセッションの方針と後続処理の可否です。転送の許可を与えるものではありません。

### `crawl_links`

リダイレクトには追従しません。302 の絶対 URL を、入力元か、指定した `output_origin` に限って返します。200、404、Location のない302は `not-found` です。その他の応答では、結果の JSON を返しません。`unsupported` と表示し、0以外で終わります。

### `check_availability`

同じオリジンに、最大4回の要求を送ります。

| 最終応答 | `result.status` | `available` |
|---|---|---|
| 200 | `ok` | 真 |
| 429 | `temporary` | 偽 |

その他の最終応答では、結果の JSON を返しません。`unsupported` と表示し、0以外で終わります。

## 合成応答の再生

`replay` を指定すると、[Broker](COMPATIBILITY.md) が合成応答の順序と Cookie を確認します。

- 再生する URL の日本語のパスは、送信時と同じ表記に変換します。`%2F` と `/` は区別します。
- 結果の `requests` と `cookie` は、再生したときだけ読んでください。`replay` が `false` の結果には、通信履歴や Cookie の観測値がありません。

## 結果と終了コード

- 結果がある検査は、終了コード0で終わります。成否は `result.status` で区別します。
- 入力の不正、権限の不足、再生の不一致、未対応、上限の超過では、0以外で終わります。別の実行方式での再試行は行いません。
- 出力には、転送先やパスが含まれることがあります。公開のログに流さないでください。

## 許可済みの接続先を調べる

利用する権限を確認した公開の接続先は、実際の通信で調べられます。対象は `crawl_links` と `check_availability` です。JSON から `replay` を省き、`-live` で接続先を指定します。

```sh
pluginctl inspect -live "$ORIGIN" < check.json
```

- `ORIGIN` には、入力の URL と同じオリジンを1回だけ指定します。`replay` との併用、空の値、`"replay": null` は、通信する前に拒否します。
- パスは JSON の `url` に含めます。送信する前に確認してください。
- `output_origin` はリンクを返すときに使います。別のサーバーへの追従を許可するものではありません。

自動試験では、実サイトに接続しません。

[実行の上限と命令](DSL_SPEC.md)、[設計の判断](adr/0010-native-inspection.md)、[検証済みの範囲](COMPATIBILITY.md)も参照してください。
