# Legacy 互換性の試験

JDownloader の仕組みで動く Java のプラグインを隔離して動かす試験の説明。JD-2J の通常版は、この機能を含まない。

通常のダウンロードに Java は不要。M3 は [隔離条件](adr/0005-legacy.md) の下で、M0 のホスト処理3件、リンク抽出3件、再試行判定2件を [アダプター](../bridge/jdownloader/Offline.java) から実ローダーに渡す。検査はメタデータ、正規化された URL、リンク、エラー、待ち時間、HTTP の順序・Cookie に限定する。認証情報と本体ファイルの転送は扱わない。

## 通常の回帰試験

[開発手順](../CONTRIBUTING.md) の2コマンドで実行する。最初の実行では Java を使わず、[送信の並行制御と強制終了](../internal/download/effect_test.go) を合成環境で確認する。後の実行では [OS ごとの制限](../scripts/test/legacy.py) と [テスト専用の Java プロセス](../tests/legacy/Probe.java) を使い、IPC、遅延起動、終了、子の回収を検査する。信頼する自作コードだけを実行する。

POSIX の検査では [CPU とアドレス空間の上限](https://docs.python.org/3.13/library/resource.html) を子だけに設定する。アドレス空間の上限を設定できない場合は `unsupported`、設定後も確保できた場合は `ineffective` と区別する。通常のループバック接続と、利用できるホスト制限下での接続も区別する。Windows は Job Object でプロセスを回収し、専用の子でメモリの確保拒否と CPU 時間超過を調べる。どの試験も製品版の外部通信やホームへのアクセスを許可する根拠には使わない。

## 固定版だけの非公開実験

[M0 の隔離手順](verification/M0-LAB.md) で別途照合したイメージとランタイムがある環境でだけ実行する。変数 `D` は checkout 外の所有者専用キャッシュの絶対パス。ホストは Python 3.13 と Go 1.26 が動き、必要なモジュールを取得済みの環境を使う。通常の CI に持ち込まない。

```sh
python3 -m tools.legacy.probe "$D"
JD2J_VERIFIED_CACHE="$D" GOPROXY=off go test -count=1 -v -timeout=8m -tags legacy_lab -run '^TestOffline$' ./runtime/legacy
```

最初のコマンドは CPU 0.25、128 MiB、20 PID の専用コンテナで、CPU の抑制、メモリ超過による子の終了、子の生成上限と回収を確認する。

上限を検出できない場合はここで停止する。

次のコマンドはローダーを使う別のコンテナを起動する。M3 で M0 のケースを再実行した際にクラスの読込みを観測した5つの JAR のうち、除外試験後に残った4つを [起動スクリプト](../bridge/jdownloader/launch.sh) で指定し、展開済みクラスと関連データを専用の一時領域に配置する。

別の上流版や他のプラグインに同じ集合で足りる保証はない。Docker のソケットを扱う親と、その作業コピーおよびキャッシュの管理者を信頼する。

キャッシュを他者と共有したり実験中に変更したりしない。イメージ、クラス、生成物を Git や公開ログへ移さない。
