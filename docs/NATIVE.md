# Java なしで利用できる機能

直接取得できるファイルには [jd2j の GET とキュー](CLI.md) を使う。URL の候補、メタデータ、応答状態を調べる場合は `pluginctl inspect` を使う。検査結果の URL は未確認の入力として扱う。検査はファイルを保存せず、キューにも送らない。

## 通信せずに試す

以下の JSON を `check.json` に保存する。URL とファイル情報は試験用の例で、実サイトのアカウント、Cookie、署名付き URL は入力しない。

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

```sh
pluginctl inspect < check.json
pluginctl inspect -runtime wasm < check.json
```

既定は `dsl`。どちらも `result.url` が `https://target.example/item`、`candidate` が `https://files.example/doc/group/item/v1`、`transfer_allowed` が `false` になる。候補の存在をネットワークで確認したわけではない。

同じコマンドで次の入力も試せる。1回の GET に対する合成応答から、エスケープ表現を保った `https://target.example/a%2Fb` を `result.links` に返す。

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

次の例では同じオリジンで Cookie を再送し、429 に対して `temporary` と `retry_after_ms=3600000` を返す。実際には待機も再試行もしない。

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

## 入力と結果

- 標準入力は1 MiB 以下の UTF-8 JSON 1件。未知の項目、重複キー、キーの大文字表記、`null`、ペアを成さないサロゲートのエスケープを拒否する。任意項目の値がないときは項目自体を省く。入力の `url` は HTTP/HTTPS で、認証情報、クエリ、フラグメントを含めない。オリジンは小文字のスキームとホスト、必要ならポートを含め、末尾の `/` を省く。
- `fetch_metadata` は同じスキームの `output_origin` にホストを置換する。`previous_name` と `previous_size` があればそれぞれ優先する。サイズはバイト単位。`base` は HTTPS。候補の作成で短縮される連続スラッシュや `.`・`..` の区間は拒否する。残る3要素は区切りやエスケープ不要の識別子。識別子の欠落は `not-found`、危険な要素や不正なファイル名はエラーになる。`exclusive`、`follow`、`available` は入力情報に基づくセッション方針・後続処理の可否で、転送の許可を与えない。
- `crawl_links` は追従せず、302 の絶対 URL を入力元か指定した `output_origin` に限って返す。200、404、302 の Location 欠落は `not-found`。`check_availability` は同一オリジンで最大4要求、200 は `ok` で `available` が真、429 は上記の一時エラーで偽。その他の最終応答は `unsupported` として停止する。
- `replay` を指定すると [Broker](COMPATIBILITY.md) が合成応答の順序と Cookie を確認する。再生 URL の日本語パスは送信時と同じ表記に変換する。`%2F` と `/` は区別する。`requests` と `cookie` は再生時だけ読む。`replay: false` の場合、通信履歴や Cookie の観測値は提供しない。出力は転送先やパスを含み得るため公開ログに流さない。
- 結果のある検査は終了コード0。`result.status` で成否を区別する。入力不正、権限不足、再生の不一致、未対応や上限超過は非ゼロで終了する。別ランタイムへの再試行は行わない。

## 許可済みの接続先を調べる

`crawl_links` と `check_availability` に限り、利用権限を確認した公開先で `replay` を省き、`pluginctl inspect -live "$ORIGIN" < check.json` と指定する。`ORIGIN` は入力の URL と同じオリジンを1回だけ指定する。再生との併用や空の値、`"replay": null` は通信前に拒否する。パスは JSON の `url` に含め、送信前に確認する。`output_origin` はリンクの返却用で、別のサーバーへの追従許可には使わない。自動試験では実サイトに接続しない。

[実行上限と命令](DSL_SPEC.md)・[設計判断](adr/0010-native-inspection.md)・[検証済み範囲の集計](COMPATIBILITY.md) を参照。
