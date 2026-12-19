# JD-2J

JD-2J は、Java を常駐させずに動く軽量なダウンロードマネージャーを目指すプロジェクトです。Windows、macOS、Linux を対象に、Go での転送と既存プラグインの段階的な移植を検証しています。現在の成果物は調査用ツールです。配布用のダウンローダーはまだありません。

## M0 で分かったこと

固定した上流版で Hoster と Crawler の候補を **1,782クラス** 確認しました。3クラスから選んだ5メソッドでは、Java と変換後の実行結果が合成入力8件で一致しました。プラグイン全体の互換率は未測定です。

- [実現性と受入記録](docs/verification/M0.md) から [登録・依存・API 集計](docs/verification/M0-PLUGINS.md)、[互換実験と性能](docs/verification/M0-POC.md)、[技術評価](docs/verification/M0-STACK.md) を参照できます。
- [開発計画書 v0.1.0 Draft](docs/PROJECT_PLAN.md) は提供された原文です。現在の判断は [アーキテクチャ](docs/ARCHITECTURE.md) と [ロードマップ](docs/ROADMAP.md) に記録しています。
- [M0 の18件](docs/milestones/M0-ISSUES.md) と [GitHub Issues](https://github.com/geekjapan/JD-2J/issues?q=is%3Aissue+M0-) で作業範囲と受入条件を確認できます。

## 手元で検証する

Git、Python 3.13、JDK 21、Go 1.26 を用意し、リポジトリのルートで実行します。初回は Go の依存モジュールを取得します。

```sh
python3 scripts/test/check.py
```

Windows では `python scripts/test/check.py` を使えます。[開発手順](CONTRIBUTING.md) に固定バージョンと検査範囲を記載しています。通常のテストには上流コード、Docker、実アカウントは不要です。

## 公開範囲

上流ソース、ビルド済みプラグイン、生成した IR、詳細な権利台帳、生ログはこのリポジトリに含めません。新規コードの配布ライセンスは未決定です。[権利監査](docs/LICENSE_POLICY.md)、[脅威モデル](docs/THREAT_MODEL.md)、[セキュリティ報告](SECURITY.md) も参照してください。
