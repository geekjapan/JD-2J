# ローカル実験の再現

[通常のテスト](../../CONTRIBUTING.md) には上流コードも Docker も不要。以下は固定した実装を調べるための追加実験である。[権利条件](../LICENSE_POLICY.md)と[脅威モデル](../THREAT_MODEL.md)に照らして利用できる場合に限る。実際のアカウント、サイト、インストール済みのアプリを使わない。

## 調査用の入力

リポジトリ直下で実行する。観測環境は macOS arm64、Subversion 1.15.0、Git、Python 3.13.12、JDK 21、ローカル Docker Desktop の Linux arm64。Dockerfile は arm64 用。複数の作業コピーとビルドを保持できる空き領域を確保する。キャッシュはリポジトリの外側、本人だけが読める新しい場所に作る。シェルの `D` は以下の手順を通じて同じ値を使う。

```sh
set -eu
umask 077
work=$(mktemp -d)
D="$work/private"
python3 -m tools.m0.acquire "$D"
python3 -m tools.m0.mirror "$D" --pins upstream/manifests/snapshots.json > "$D/import.json"
git --git-dir="$D/mirror.git" fsck --full --strict
python3 -m tools.m0.rights "$D" "$D/rights.jsonl" > "$D/rights.json"
cmp docs/verification/data/rights.json "$D/rights.json"
java tools/dependency-analysis/PluginCandidates.java "$D/full/trunk/src" > "$D/candidates.tsv"
```

保存した SVN 作業コピーの情報には絶対パスが入る。作業中に移動した場合は同じ固定版で取り直す。比較や取得に失敗した場合はそのまま保全し、原因を調べる。ハッシュを期待値に合わせて書き換えない。台帳とハッシュの照合が済むまで上流コードを実行しない。

## 隔離ビルドと試験

Docker の context がローカルで、一般ユーザーが実行することを前提とする。イメージ作成時は Ubuntu のパッケージ取得が必要であり、ビルドコンテキストにプロジェクトのファイルを渡さない。APT の更新やビルド日時でイメージ ID が変わり得る。

実験時の ID は `sha256:876a66d9f2faa8a058c2b081140301ae92d609de59faf50ff276df5468d54433`。起動前に `jdk.iid` と照合し、コンテナのエントリーポイントを固定する。別の ID は既定で拒否する。再ビルドした場合は、ベースのダイジェスト、Dockerfile、依存の配布元・版、ビルド記録を確認し、承認した完全な ID を各 `run_lab` 呼び出しの末尾で `--image-id` に指定する。キャッシュにある値を無条件で渡さない。

```sh
docker build --iidfile "$D/jdk.iid" - < tools/m0/lab/Dockerfile
python3 -m tools.m0.run_lab "$D" build "$D/runtime" > "$D/build.log" 2>&1
```

ここで停止し、ビルドの記録を確認する。既定のランタイムと異なる場合、実験の続きをそのまま実行すると拒否される。[独立ビルドの比較](M0-UPSTREAM.md) と同様に、入力とツールの版、出力パス、差分のある全ファイル、JAR 内の順序・各項目の内容とメタデータを調べる。確認できない差分が残れば使用しない。別途承認したツリーの SHA-256 はキャッシュとは独立に保管し、以後の各 `run_lab` 呼び出しの末尾で `--runtime-sha256` に指定する。`build.log` の末尾や `runtime-hashes.json` から自動で値を渡さない。

```sh
python3 -m tools.m0.run_lab "$D" registry "$D/registry" > "$D/registry.log" 2>&1
python3 -m tools.m0.run_lab "$D" analyze "$D/analysis" > "$D/analysis.log" 2>&1
python3 -m tools.m0.report "$D/analysis" "$D/registry/registry.tsv" "$D/rights.jsonl" "$D/candidates.tsv" "$D/report"
cmp docs/verification/data/plugins.json "$D/report/summary.json"
python3 -m tools.m0.run_lab "$D" diff "$D/comparison" > "$D/diff.log" 2>&1
cmp "$D/comparison/java.json" "$D/comparison/native.json"
python3 -m tools.m0.run_lab "$D" baseline "$D/bench" > "$D/benchmark.log" 2>&1
python3 -m tools.m0.measurements "$D/bench/baseline.json"
python3 -m tools.m0.measurements "$D/bench/baseline.json" --public > "$D/trials.json"
```

出力先は毎回未作成の直下ディレクトリを指定する。ビルドは `runtime` を固定名とし、別のビルドは新しい作業領域で行う。ソースとランタイムの固定ハッシュは起動前に再確認する。配布可否は別の検査で扱う。現在の空の許可台帳では `python3 -m tools.m0.release_gate "$D/runtime/standalone/dist"` が失敗することが正しい。

### ローカル出力

| ファイル | 内容 |
|---|---|
| `rights.jsonl` | 取得ファイルの権利根拠、最終変更版、ハッシュ、関連表示、メンバーと[用途別の判定](../LICENSE_POLICY.md#ledger) |
| `registry/registry.tsv` | クラス、表示名、対応先、UTF-8 のパターンを Base64 にした値、登録版 |
| `analysis/{nodes,edges,errors}.tsv` | 型と宣言、呼び出し・参照の位置、コンパイラの診断 |
| `report/inventory.jsonl` | 除外を含む全クラス、ファイルと版、登録、判定理由と権利状態 |
| `report/graph-nodes.json` | 全端点の型種別、宣言または参照位置、解析範囲、集計上の所属。未解決なら理由 |
| `report/{reverse,inheritance,metrics}.json` | 逆向きの依存、継承、型・メソッド・機能単位の件数と標本 |
| `comparison/` | Java 観測、生成した IR、IR 実行結果、意図的な不一致の検出結果 |
| `bench/baseline.json` | プロファイル別の JVM 起動、メモリ、転送時間とローカルサーバーのイベント |

共有親クラスから継承だけを逆引きする例。通常参照も調べる場合は `reverse.json` に切り替える。

```sh
python3 - "$D/report" <<'PY'
import json, pathlib, sys
from tools.m0.report import impact
p = pathlib.Path(sys.argv[1])
graph = {k: set(v) for k, v in json.loads((p / "inheritance.json").read_bytes()).items()}
rows = [json.loads(r) for r in (p / "inventory.jsonl").read_text().splitlines()]
active = {r["class"] for r in rows if r["status"] == "candidate"}
print(len(impact(graph, "org.jdownloader.plugins.components.XFileSharingProBasic") & active))
PY
```

個別ファイルと生ログは GitHub に添付しない。公開用の比較証跡には、値や URL を含む IR と応答を入れずにハッシュと判定名を記録する。計測値は `--public` で各回の数値だけを抽出する。所要時間とメモリにはばらつきがあり、ファイルのバイト一致は求めない。

集計時は [解析入力のハッシュ](data/plugins.json) を照合する。差分試験では [固定した3件の IR と両実行結果](data/comparison.json) に一致することも要求する。異なる入力や新しい版では失敗を保持し、出所と差分を調べ、期待値の更新を独立したレビューにかける。
