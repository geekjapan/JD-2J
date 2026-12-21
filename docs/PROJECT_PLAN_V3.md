# JD-2J 第3期開発計画

[原計画](PROJECT_PLAN.md)と[第2期](PROJECT_PLAN_V2.md)を引き継ぐ。開始点は [9e8812f](https://github.com/geekjapan/JD-2J/commit/9e8812f271898f3935364ac92c607b615aa3c086)。自作の署名付き更新を実際の転送に接続し、Java を必要とする範囲を測り、3 OS の配布候補を用意する。既存の CLI・Web・デスクトップを維持する。

| 段階 | 前提 | 到達点 |
|---|---|---|
| [M16](https://github.com/geekjapan/JD-2J/issues/106) | M9・M12 | 導入した Crawler の結果を利用者が確認し、1件だけキューに入れる。更新と復旧の前に出した承認で新規送信しない |
| [M17](https://github.com/geekjapan/JD-2J/issues/107) | M13・M14・[#104](https://github.com/geekjapan/JD-2J/issues/104) | 共通親と実際の受信クラスを区別して検証し、未試験の Crawler に比較を広げる |
| [M18](https://github.com/geekjapan/JD-2J/issues/108) | M17 | Hoster と Crawler の入口・準備・失敗をクラス単位で評価し、Java が必要な範囲を示す |
| [M19](https://github.com/geekjapan/JD-2J/issues/109) | M15・M16 | ネイティブ画面から承認・転送・設定を操作する。初回と再起動を各5回測り、合計150 MB以内の達成数を示す |
| [M20](https://github.com/geekjapan/JD-2J/issues/110) | M16〜M18 | 承認した版の追従から検査、署名、端末更新、保存と復旧までを自作データで検証する |
| [M21](https://github.com/geekjapan/JD-2J/issues/111) | M16〜M20 | 自作部分の Apache-2.0 適用範囲と第三者表示を確定し、配布候補、署名、復旧と公開手順を検証する |

## 共通の受入条件

- 各 Issue と[第24章](PROJECT_PLAN.md)に従う。実装 SHA、手元の検証、変更者以外による仕様・品質レビュー、最終 PR の SHA と Linux・macOS・Windows の CI を対応付ける。各段階の記録を `docs/verification/` に残し、マージ後の main も検証する。
- 固定版 r54386 の1,782候補を維持する。個別審査した対象だけを通信遮断下で比較し、未試験・保留・差異を分母に残す。メソッドの比較、クラス単位の機能、実サイト、再配布の判断は別々に記録する。
- [権利方針](LICENSE_POLICY.md)に従い、公開する実装・試験は自作物に限る。上流の個別調査結果は集計のみを公開する。原本、変換物、入力、本文、個別台帳はローカルの非公開領域に置く。実サイト・実アカウントを使わない。
- 公開準備は使い捨ての試験鍵とローカル検証までとする。実際の配信、本番署名、タグ作成、Release 掲載は別途承認と公開時の照合を要する。
