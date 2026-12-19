# M0-13　構成別の実行ファイルサイズ

Go 1.26.12、CGO 無効、2026-12-19 の実測。各列の単位はバイト。7種類の小さなプログラムをそれぞれ単独でビルドした。

| 入力 | macOS arm64 | Linux amd64 | Windows amd64 |
|---|---:|---:|---:|
| 空の main | 1,161,906 | 1,200,290 | 1,197,568 |
| JSON の標準入出力 | 2,061,058 | 1,974,434 | 2,067,456 |
| Protobuf の標準入出力 | 3,485,570 | 3,567,778 | 3,723,264 |
| gRPC サーバーの生成と停止 | 10,014,706 | 10,277,026 | 10,680,320 |
| wazero ランタイムの生成と終了 | 2,612,978 | 2,556,066 | 2,674,176 |
| modernc.org/sqlite の版取得 | 6,350,418 | 6,533,282 | 6,498,304 |
| ncruces/go-sqlite3 の版取得 | 7,392,434 | 7,680,162 | 7,922,176 |

macOS で7本を実行し、JSON と Protobuf の文字列の往復、SQLite の実行時の版 3.54.1 と 3.55.0 を確認した。Linux と Windows のこの表はクロスビルド。gRPC はポートを開かず、Java 側、生成したサービス、認証、実際の通信は含めていない。wazero の行もプラグイン実行を含まない。同等の機能を比較できるのは2種類の SQLite による同じクエリなどに限られる。共通ランタイムやリンク時の未使用コード削除があるため各行は加算できない。

最小プログラムでは modernc が3構成とも小さかった。M1 では実際の SQLite 競合・永続化試験も通った modernc を先に評価する。gRPC は通信前のサーバー生成だけでも10 MB 以上になった。M2 では切断検知、認証と複数要求の必要性を確認し、単一プロセス間の通信で足りれば標準入出力と長さ付きメッセージを先に試す。

## 再現手順

3 OS 分をビルドする。初回は追加の Go モジュールを取得する。リポジトリのルートから一時領域に [試験モジュール](../../tools/m0/stack/go.mod) の依存定義を複製して実施した。製品モジュールの依存には加えない。

```sh
set -eu
export CGO_ENABLED=0 GOWORK=off GOTOOLCHAIN=go1.26.12
work=$(mktemp -d)
cp tools/m0/stack/go.mod tools/m0/stack/go.sum "$work"
cd "$work"
go mod edit -require=github.com/ncruces/go-sqlite3@v0.39.0 \
  -require=google.golang.org/grpc@v1.86.0 \
  -require=google.golang.org/protobuf@v1.36.12
python3 - <<'PY'
from pathlib import Path

def program(name, imports, body):
    folder = Path(name)
    folder.mkdir()
    deps = f'import ({imports})\n' if imports else ''
    (folder / 'main.go').write_text('package main\n' + deps + 'func main(){' + body + '}\n')

program('base', '', '')
program('stdio', '"os";"encoding/json"',
        'var v string; if json.NewDecoder(os.Stdin).Decode(&v)!=nil { panic("json") }; '
        'if json.NewEncoder(os.Stdout).Encode(v)!=nil {panic("output")}')
program('pb', '"os";"io";"google.golang.org/protobuf/proto";"google.golang.org/protobuf/types/known/wrapperspb"',
        'b,err:=io.ReadAll(os.Stdin); if err!=nil {panic(err)}; var v wrapperspb.StringValue; '
        'if proto.Unmarshal(b,&v)!=nil {panic("protobuf")}; b,err=proto.Marshal(&v);'
        'if err!=nil{panic(err)};os.Stdout.Write(b)')
program('grpc', '"google.golang.org/grpc"', 's:=grpc.NewServer();s.Stop()')
program('wazero', '"context";"github.com/tetratelabs/wazero"',
        'ctx:=context.Background();r:=wazero.NewRuntime(ctx);r.Close(ctx)')
for name, driver, pkg in [('modernc', 'sqlite', 'modernc.org/sqlite'),
                          ('ncruces', 'sqlite3', 'github.com/ncruces/go-sqlite3/driver')]:
    program(name, '"database/sql";_ "' + pkg + '"',
            'db,err:=sql.Open("' + driver + '",":memory:"); if err!=nil{panic(err)};'
            'defer db.Close(); var ver string; '
            'if db.QueryRow("select sqlite_version()").Scan(&ver)!=nil || ver==""{panic("version")};println(ver)')
PY
go mod tidy
go mod verify
shasum -a 256 go.mod go.sum
for os in darwin linux windows; do
  arch=amd64
  if [ "$os" = darwin ]; then arch=arm64; fi
  for name in base stdio pb grpc wazero modernc ncruces; do
    GOOS="$os" GOARCH="$arch" go build -mod=readonly -buildvcs=false \
      -trimpath -ldflags="-s -w" -o "$os-$name" "./$name"
    wc -c "$os-$name"
  done
done
```

実測時の go.mod は SHA-256 `96b192c5783dbc5fe9119923e4a87e9eb113fd58e156dfdc30b300a0f7f125a0`、go.sum は `89ef8f34fc7ecddef425d03bdfa954ab5effa47538a6b61d6b0193fdaa8e7f21`。異なるツールチェーンや依存に更新した場合は別の測定として扱う。
