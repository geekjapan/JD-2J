# 次世代軽量ダウンロードマネージャー開発計画書

**Version:** 0.1.0  
**Status:** Draft  
**Project Name:** TBD  
**Development Model:** Open Source / AI-Assisted Development  
**Repository:** GitHub  
**Target Platforms:** Windows / macOS / Linux

---

## 1. プロジェクト概要

本プロジェクトは、JDownloader 2が有する豊富なダウンロードプラグイン資産を活用しながら、Javaへの依存を段階的に解消し、軽量、高速、安全かつ拡張性の高い次世代ダウンロードマネージャーを開発することを目的とする。

JDownloaderの単純なフォークや別言語への機械的な移植ではなく、ダウンロードマネージャー本体をGoで再実装し、既存Javaプラグインを継続的にネイティブ環境へ移植するためのコンパイラ、互換ランタイム、テスト基盤を構築する。

既存プラグインとの互換性を維持しながら、段階的にJavaランタイムを不要とするアーキテクチャへ移行する。

## 2. プロジェクト目標

### 2.1 主要目標

- Javaに依存しない軽量なダウンロードマネージャーの開発
- JDownloaderの既存プラグイン資産の活用
- Javaプラグインの自動変換基盤の構築
- JDownloader上流リポジトリへの継続的な追従
- クロスプラットフォーム対応
- プラグインと本体の独立した更新
- セキュアなプラグイン実行環境の構築
- GUI、Web UI、CLI、APIへの対応
- AIエージェントによる開発・保守の効率化

### 2.2 最終到達目標

- Javaランタイムへの必須依存を完全に排除する。
- 既存プラグインの可能な限り多くを自動変換する。
- 上流プラグインの変更を継続的に検知し、自動変換、テスト、配布できるようにする。
- ダウンロード処理においてAIや外部LLMを必要としない。
- プラグインの追加・更新に本体の再コンパイルを必要としない。

### 2.3 非目標

- Java Virtual Machineそのものの再実装
- Java標準ライブラリ全体の再実装
- JDownloader GUIの完全な再現
- 初期リリース時点での全プラグイン対応
- DRM、アクセス制御、サービス提供者の利用制限の不正な回避
- JDownloader公式サービスへの依存を前提とした設計

## 3. 基本設計方針

以下の設計原則を採用する。

1. Native First：可能な限りネイティブ環境で処理する。
2. Compatibility Second：既存プラグインとの互換性を確保する。
3. Java as Fallback：Javaは必要な場合にのみ利用する。
4. Security by Design：プラグインを信頼境界の外側に配置する。
5. Separation of Concerns：UI、ダウンロードエンジン、プラグイン実行環境を分離する。
6. Deterministic Execution：実行結果の再現性を確保する。
7. Upstream Tracking：上流プロジェクトへの継続的な追従を可能にする。
8. AI-Assisted Development：AIは開発、変換、テスト、保守に利用し、通常の実行時には利用しない。
9. Open Standards：可能な限り標準化された技術を採用する。
10. Minimal Dependencies：外部依存関係を最小化する。

## 4. システムアーキテクチャ

### 4.1 全体構成

```
+----------------------------------------------------------+
|                    User Interfaces                       |
|        Desktop GUI / Web UI / CLI / REST API             |
+-----------------------------+----------------------------+
                              |
+-----------------------------v----------------------------+
|                  Native Core (Go)                        |
|                                                          |
|  Queue Manager       Scheduler       Download Engine     |
|  Account Manager     State Manager   Link Analyzer       |
|  Event Bus           Storage         Plugin Manager      |
|  Network Broker      Secret Broker   Update Manager      |
+-----------------------------+----------------------------+
                              |
                     Plugin Runtime API
                              |
       +----------------------+----------------------+
       |                      |                      |
+------v-------+      +-------v------+      +--------v-------+
| DSL Runtime  |      | WASM Runtime |      | Legacy Bridge  |
|              |      |              |      |                |
| Declarative  |      | Sandboxed    |      | Java Sidecar   |
| Plugins      |      | Plugins      |      | On-demand      |
+------+-------+      +-------+------+      +--------+-------+
       |                      |                      |
+------v-------+      +-------v------+      +--------v-------+
| DSL Plugins  |      | WASM Plugins |      | JDownloader    |
|              |      |              |      | Java Plugins   |
+--------------+      +--------------+      +----------------+
```

### 4.2 Native Core

Goによって実装するダウンロードマネージャーの中核部分とする。

主要コンポーネント：

- Download Engine：HTTP/HTTPS通信、ファイル転送
- Queue Manager：ダウンロードキュー管理
- Scheduler：並列処理、優先順位、帯域制御
- Link Analyzer：URL解析、プラグイン選択
- Plugin Manager：プラグイン管理
- Account Manager：アカウント管理
- State Manager：ダウンロード状態管理
- Storage Manager：永続化、ファイル管理
- Network Broker：プラグインの通信制御
- Secret Broker：認証情報へのアクセス制御
- Event Bus：コンポーネント間イベント連携
- Update Manager：本体およびプラグインの更新
- Extraction Manager：アーカイブ展開
- API Server：GUI、CLI、外部システムとの連携

コアはGUIを持たないHeadlessモードで独立して実行できるものとする。

## 5. 技術スタック

| 分類 | 採用候補 |
|---|---|
| コア言語 | Go |
| デスクトップGUI | Wails |
| フロントエンド | Svelte / TypeScript |
| Web UI | Svelte |
| CLI | Cobra |
| HTTPエンジン | Go net/http |
| HTML解析 | goquery |
| JSON処理 | Go encoding/json |
| 永続化 | SQLite |
| SQLiteドライバ | Pure Go対応ドライバを優先 |
| WASMランタイム | wazero |
| 宣言型プラグイン | 独自DSL |
| 中間表現 | Plugin IR |
| Javaソース解析 | JavaParser / Eclipse JDT |
| Java型・依存関係解析 | JavaParser Symbol Solver等 |
| Java互換ランタイム | OpenJDK |
| Javaランタイム縮小 | jlink |
| プロセス間通信 | Protobuf / gRPC |
| API | REST / OpenAPI |
| イベント通知 | SSE / WebSocket |
| 認証情報管理 | OS Keychain / Credential Store |
| 動画処理 | FFmpeg（オプション） |
| ログ | Go slog |
| テスト | Go Testing / Golden Test |
| ファジング | Go Fuzzing |
| CI/CD | GitHub Actions |
| リリース | GitHub Releases |
| ビルド・配布 | GoReleaser等 |
| SBOM | SPDX / CycloneDX |
| ライセンス監査 | ScanCode Toolkit / ORT |
| 脆弱性検査 | govulncheck / Trivy |
| シークレット検出 | Gitleaks |
| 署名・来歴証明 | Sigstore / Cosign / SLSA |

技術選定はM0において検証し、必要に応じてADR（Architecture Decision Record）によって変更する。

Go本体は可能な限りCGO非依存とする。ただし、GUIやOS固有機能に必要な依存関係については個別に評価する。

## 6. ダウンロードエンジン

### 6.1 基本機能

- HTTP/HTTPSダウンロード
- HTTP Rangeによる分割ダウンロード
- 並列ダウンロード
- ダウンロードの一時停止・再開
- 中断状態の永続化
- リトライ制御
- 帯域制限
- 優先順位制御
- プロキシ対応
- Cookie管理
- HTTPヘッダー管理
- リダイレクト処理
- ファイル名の自動判定
- ファイルサイズの確認
- ハッシュ検証
- 重複ファイル検出
- 一時ファイル管理
- ダウンロード完了時のアトミックなファイル確定

### 6.2 拡張機能

- アーカイブ自動展開
- パスワード付きアーカイブ対応
- HLS対応
- MPEG-DASH対応
- FFmpeg連携
- クリップボード監視
- URL一括登録
- ダウンロードパッケージ管理
- スケジュール実行
- アカウント別ダウンロード制御
- OS通知
- Webhook連携

分割ダウンロードの再開時には、ETag、Last-Modified、ファイルサイズ等を用いてダウンロード対象の同一性を確認する。

## 7. プラグインアーキテクチャ

### 7.1 プラグインの分類

以下のプラグイン種別を定義する。

| 種別 | 役割 |
|---|---|
| Hoster | サイト固有のダウンロード処理 |
| Crawler | URL解析、リンク展開 |
| Authentication | 認証・セッション管理 |
| Resolver | ダウンロードURLの解決 |
| Media | 動画・音声形式の解析 |
| Extractor | アーカイブ展開 |
| Integration | 外部サービス連携 |

### 7.2 実行方式

プラグインは以下の3方式で実行する。

#### A. DSL Runtime

単純なプラグイン向けの宣言型実行環境。

- HTTP GET/POST
- 正規表現
- HTML解析
- JSON解析
- 変数管理
- 条件分岐
- 制限付きループ
- Cookie管理
- URL変換
- メタデータ抽出
- ダウンロード要求
- リトライ制御

任意のシステムコマンド実行機能は提供しない。

#### B. WASM Runtime

DSLでは表現できない複雑なプラグイン向けの実行環境。

- wazeroによるWASM実行
- プラグイン単位のメモリ制限
- 実行時間制限
- 実行キャンセル
- ホスト関数による機能提供
- ファイルシステムへの直接アクセス禁止
- ネットワークへの直接アクセス禁止
- プロセス起動禁止

必要な機能はNative Coreが提供するホストAPIを経由して実行する。

#### C. Legacy Java Runtime

未移植のJDownloaderプラグインを実行するための互換環境。

- 独立したJavaサイドカープロセス
- 必要時のみ起動
- アイドルタイムアウトによる自動停止
- OpenJDKの最小構成を検討
- OSレベルのサンドボックス
- Native CoreとのIPC通信
- プラグイン依存関係の管理
- Javaプラグインのバージョン管理

Javaランタイムはオプショナルコンポーネントとして提供し、通常のダウンロード処理では起動しない。

互換性確保のため、初期段階ではJDownloaderの内部ランタイムを広く再利用する方式も許容する。ただし、ライセンス監査および権限分離を前提とする。

### 7.3 プラグイン選択順序

```
1. 対象URLに対応するDSLプラグインを検索
2. 対応するWASMプラグインを検索
3. 対応するLegacy Javaプラグインを検索
4. 汎用HTTPダウンロードとして処理可能か判定
5. 未対応URLとして処理
```

プラグインの実行方式は設定によって変更可能とする。

実行失敗時に無条件で別ランタイムへフォールバックしてはならない。認証、課金、副作用の発生可能性、リトライ可否を確認した上でフォールバックする。

## 8. Plugin Runtime API

各ランタイムで共通のプラグインAPIを定義する。

### 8.1 基本インターフェース

- MatchURL
- NormalizeURL
- ResolveLink
- CrawlLinks
- FetchMetadata
- Authenticate
- RefreshSession
- CheckAvailability
- PrepareDownload
- HandleDownloadError
- GetPluginCapabilities
- GetRateLimit
- GetAccountStatus

### 8.2 ホストAPI

- HTTP Request
- Cookie Management
- Session Management
- HTML Parsing
- JSON Parsing
- Regular Expression
- Cryptographic Primitives
- Secure Random
- Temporary Storage
- Secret Reference
- Logging
- Download Request
- Clock
- Sleep
- Rate Limiting
- Cancellation

### 8.3 ダウンロード計画

プラグインは可能な限り、ファイル本体を直接ダウンロードするのではなく、Native CoreにDownload Planを返す。

Download Planには以下を含める。

- ダウンロードURL
- HTTPメソッド
- HTTPヘッダー
- リクエストボディへの参照
- Cookieセッションへの参照
- ファイル名
- ファイルサイズ
- MIME Type
- 有効期限
- 分割ダウンロード可否
- 再開可否
- 同時接続数
- レート制限
- 期待されるハッシュ
- 必要な後処理

セッション、ストリーミング、独自転送方式等の理由でDownload Planに抽象化できないプラグインについては、明示的な拡張インターフェースまたはLegacy Runtime内での転送を許容する。

## 9. JDownloader互換レイヤー

### 9.1 対象クラス

初期調査対象として以下のクラスおよび関連APIを分析する。

- Plugin
- PluginForHost
- PluginForDecrypt
- Browser
- BrowserAdapter
- DownloadLink
- DownloadInterface
- Account
- AccountInfo
- PluginClassLoader
- PluginException
- FilePackage
- CryptedLink
- ProgressController

上記は初期候補であり、公式ソースコードの静的解析結果に基づいて確定する。

### 9.2 互換性調査

全プラグインを対象に以下を調査する。

- プラグイン数
- Hoster/Crawlerの分類
- Javaクラス依存関係
- JDownloader内部API利用頻度
- AppWorkUtils依存関係
- JDBrowser依存関係
- Java標準ライブラリ利用状況
- 正規表現の利用状況
- リフレクションの利用状況
- 動的クラスロードの利用状況
- GUI依存関係
- ネイティブライブラリ依存関係
- JavaScript実行の利用状況
- 認証・セッション管理方式
- CAPTCHA関連依存関係
- 他プラグインへの依存関係
- 外部ライブラリ依存関係

### 9.3 移植可能性の分類

| Level | 分類 | 方針 |
|---|---|---|
| L0 | 汎用HTTP処理 | Native Coreで処理 |
| L1 | 単純なURL変換・抽出 | DSLへ自動変換 |
| L2 | 条件分岐・セッション処理 | DSLまたはWASMへ変換 |
| L3 | 複雑なアルゴリズム | WASMへ変換 |
| L4 | 高度なJava依存 | Legacy Runtimeで実行 |
| L5 | 互換性・権利上の問題あり | 対応保留 |

各レベルの判定基準を明文化し、自動分類できるようにする。

## 10. Plugin IR

### 10.1 概要

Javaプラグインと各ランタイムの間に、言語非依存の中間表現（Plugin Intermediate Representation）を定義する。

Plugin IRはDSLやWASMを直接生成するための共通基盤とする。

### 10.2 設計要件

- バージョン管理されたスキーマ
- 型情報
- 変数およびスコープ
- 制御フロー
- 条件分岐
- ループ
- 関数呼び出し
- 例外処理
- HTTP通信
- セッション管理
- メタデータ操作
- エラー処理
- ダウンロード要求
- リソース制限
- 権限要求
- ソースマッピング
- 上流リビジョン情報
- 著作権・ライセンス情報
- 未対応命令の明示
- 決定論的なシリアライズ

### 10.3 IRの生成形式

- JSON：標準シリアライズ形式
- YAML：人間による確認・編集用
- JSON Schema：構造検証
- Protobuf：必要に応じてIPC用

IRからのコード生成は決定論的かつ再現可能であることを要求する。

### 10.4 DSLの例

```yaml
schema_version: "0.1"

plugin:
  id: example-host
  type: hoster
  version: "1.0.0"

  domains:
    - example.com

  permissions:
    network:
      - example.com

  match:
    regex: 'https://example\.com/file/(\w+)'

  steps:
    - http.get:
        url: "${input.url}"

    - extract.regex:
        pattern: 'filename="([^"]+)"'
        output: filename

    - extract.regex:
        pattern: 'downloadUrl: "([^"]+)"'
        output: download_url

    - download:
        url: "${download_url}"
        filename: "${filename}"
        resume: true
        chunks: 4
```

上記は概念設計であり、実際のDSL仕様はM2で確定する。

## 11. Javaプラグイン自動変換基盤

### 11.1 コンパイラ構成

```
JDownloader Official SVN
            |
            v
     Source Collector
            |
            v
       Git Mirror
            |
            v
      Java AST Parser
            |
            v
      Symbol Resolver
            |
            v
    Dependency Analyzer
            |
            v
     Semantic Analyzer
            |
            v
       Plugin IR
            |
            v
       IR Optimizer
            |
    +-------+--------+
    |       |        |
    v       v        v
   DSL     WASM    Legacy
 Backend  Backend  Fallback
    |       |        |
    +-------+--------+
            |
            v
   Differential Testing
            |
            v
   Compatibility Registry
            |
            v
  Signed Plugin Repository
```

### 11.2 変換処理

1. Javaソースコードの取得
2. AST生成
3. 型解決
4. 依存関係解決
5. 制御フロー解析
6. JDownloader API呼び出しの抽象化
7. Java標準ライブラリ操作の変換
8. Plugin IR生成
9. IR検証
10. IR最適化
11. バックエンド選択
12. DSLまたはWASM生成
13. コンパイル
14. 静的解析
15. 差分テスト
16. プラグインパッケージ生成

### 11.3 Javaとの意味論的互換性

以下について単純な構文変換ではなく、意味論的な互換性を評価する。

- nullの取り扱い
- 文字列とUnicode
- Javaの数値型とオーバーフロー
- 例外処理
- コレクション
- オブジェクトの同一性
- URLエンコード
- HTMLエンティティ
- Cookie処理
- HTTPリダイレクト
- 時刻とタイムゾーン
- 正規表現
- 暗号処理
- 並行処理
- リフレクション
- 動的クラスロード

特にJavaの正規表現とGo標準のRE2には互換性がない。

先読み、後読み、後方参照等について、互換エンジンの採用、変換、Legacy Runtimeへのフォールバックを検討する。

バックトラッキング型正規表現を利用する場合は、ReDoS対策として入力サイズおよび実行時間を制限する。

### 11.4 変換失敗時の処理

変換できないコードを推測で補完してはならない。

以下の状態を明示的に記録する。

- Unsupported Syntax
- Unsupported API
- Unresolved Dependency
- Semantic Mismatch
- Security Policy Violation
- License Restriction
- Test Failure
- Manual Review Required

変換に失敗したプラグインはLegacy Runtimeへのフォールバック候補とする。

AIエージェントによる修正はPull Requestを経由し、テストとレビューによる検証を必須とする。

### 11.5 コンパイラのJava依存

JavaParserやEclipse JDT等を利用する場合、プラグイン変換基盤にはJavaが必要となることを許容する。

ただし、エンドユーザー向けのNative Core、DSL Runtime、WASM RuntimeにはJavaを必須としない。

Java依存の完全排除とは、原則としてエンドユーザー実行環境におけるJava依存の排除を意味する。

## 12. 上流ソースコード管理

### 12.1 公式ソースコード

取得候補：

```
svn://svn.jdownloader.org/jdownloader/trunk
svn://svn.jdownloader.org/jdownloader/browser
svn://svn.appwork.org/utils
svn://svn.jdownloader.org/jdownloader/MyJDownloaderClient
```

取得先、必要コンポーネント、ライセンスはM0において公式開発ドキュメントと照合する。

### 12.2 上流管理方針

- git-svnによる履歴保持を検討する。
- SVNリビジョンとGitコミットの対応を保持する。
- 上流ミラーと独自開発コードを分離する。
- 上流ミラーへの直接修正は禁止する。
- 取得時のハッシュ、取得元、取得日時を記録する。
- プラグイン単位でソースコードの来歴を追跡する。
- 暗号化された取得経路を優先する。
- 取得元の信頼性と完全性を確認する。
- 公開ミラーはライセンス監査完了後に作成する。

## 13. 上流自動追従パイプライン

### 13.1 処理フロー

```
Upstream Change Detection
            |
            v
      Source Sync
            |
            v
       AST Diff
            |
            v
 Dependency Impact Analysis
            |
            v
    Automatic Translation
            |
            v
 Static / Security Analysis
            |
            v
    Differential Testing
            |
      +-----+-----+
      |           |
    PASS         FAIL
      |           |
      |     AI-Assisted Repair
      |           |
      |       Pull Request
      |           |
      |       Human Review
      |           |
      +-----+-----+
            |
            v
   Verified Plugin Build
            |
            v
     Sign and Publish
```

### 13.2 更新管理

- 定期的な上流更新確認
- 更新されたプラグインの特定
- 依存関係を含む影響範囲の分析
- 変更対象のみの再変換
- 回帰テスト
- 互換性レジストリの更新
- プラグインの署名
- 段階的配布
- 問題発生時のロールバック

検証に失敗した場合は既存の正常なバージョンを維持する。

上流ソースコードの変更を無条件でエンドユーザー環境に配布してはならない。

## 14. プラグインパッケージ仕様

プラグインは本体と独立した配布単位とする。

```
plugin-package/
├── manifest.json
├── plugin.wasm
├── plugin.ir.json
├── permissions.json
├── provenance.json
├── checksums.json
├── LICENSE
├── NOTICE
└── signature
```

実行方式に応じて不要なファイルは省略できる。

### 14.1 Manifest

以下の情報を保持する。

- Plugin ID
- Plugin Version
- Plugin Type
- Runtime Type
- Runtime API Version
- Supported Domains
- URL Patterns
- Permissions
- Resource Limits
- Dependencies
- Source Repository
- Upstream Revision
- Source Hash
- Build Hash
- License
- Copyright
- Compatibility Status

### 14.2 Compatibility Registry

全プラグインについて以下を管理する。

- プラグインID
- 対応ドメイン
- 上流バージョン
- 移植バージョン
- 実行ランタイム
- 自動変換可否
- テスト結果
- 既知の制限事項
- 最終検証日
- ライセンス状態
- セキュリティ状態

互換性レジストリから、自動変換率、ネイティブ対応率、Java依存率を集計可能とする。

## 15. セキュリティ設計

### 15.1 信頼境界

Native Core、プラグイン、外部Webサイト、更新基盤、ユーザーインターフェースをそれぞれ独立した信頼境界として扱う。

プラグインは、公式上流由来であっても無条件には信頼しない。

### 15.2 プラグイン権限制御

- ネットワークアクセスは許可されたドメインに限定する。
- CDNや認証プロバイダー等へのアクセスは明示的な権限として管理する。
- DNS解決結果および接続先IPアドレスを検証する。
- リダイレクトごとにアクセス制御を再評価する。
- DNS Rebinding対策を実装する。
- プライベートIP、ループバック、リンクローカル、クラウドメタデータサービスへのアクセスは原則禁止する。
- ファイルシステムへの直接アクセスを禁止する。
- 任意のプロセス起動を禁止する。
- 認証情報への直接アクセスを禁止する。
- 他プラグインのセッションへのアクセスを禁止する。
- CPU、メモリ、実行時間、通信量を制限する。
- ログ出力時に認証情報をマスキングする。

### 15.3 Legacy Java Runtimeの分離

- Native Coreとは別プロセスで実行する。
- 利用者のホームディレクトリへのアクセスを制限する。
- 専用の一時ディレクトリを利用する。
- OSレベルのネットワーク制御を適用する。
- IPCの認証とアクセス制御を実装する。
- プロセスおよび子プロセスのリソース制限を行う。
- 実行終了時に一時データを適切に処理する。
- Java Security Managerに依存しない。

各OSで実現可能なサンドボックス方式を調査する。

十分な隔離を実現できない環境では、Legacy Runtimeの実行をデフォルトで無効化することを検討する。

### 15.4 ダウンロードファイルの安全性

- Path Traversal対策
- ファイル名のサニタイズ
- シンボリックリンク攻撃対策
- 意図しないファイル上書きの防止
- アーカイブ展開時のZip Slip対策
- Decompression Bomb対策
- ディスク容量制御
- 自動実行の禁止
- ダウンロードファイルと実行可能プラグインの分離
- 必要に応じたOS標準のマルウェア対策との連携

### 15.5 APIセキュリティ

- デフォルトではループバックインターフェースにバインドする。
- 認証および認可を実装する。
- 外部公開時にはTLSを必須とする。
- CSRF対策を実装する。
- OriginおよびHostヘッダーを検証する。
- レート制限を実装する。
- 管理APIの監査ログを記録する。
- 認証なしでファイル操作を実行できないようにする。

### 15.6 サプライチェーンセキュリティ

- SBOM生成
- 依存関係のバージョン固定
- ビルド成果物の署名
- プラグインの署名検証
- ビルド来歴の証明
- 再現可能なビルド
- CI/CD権限の最小化
- GitHub Actions依存関係の固定
- シークレット検出
- 脆弱性検査
- ライセンス検査
- 更新失敗時のロールバック
- 不正なダウングレードの防止

署名付き更新メタデータについては、TUF等の既存フレームワークの利用を検討する。

## 16. ライセンスおよび知的財産権

### 16.1 基本方針

JDownloaderのソースコード、依存ライブラリ、プラグイン、画像、ロゴ等のライセンスは個別に確認する。

ソースコードの公開と再配布の許諾を同一視しない。

### 16.2 調査対象

- JDownloader
- AppWorkUtils
- JDBrowser
- MyJDownloaderClient
- 各Javaプラグイン
- 同梱JAR
- 外部ライブラリ
- ネイティブライブラリ
- 画像・ロゴ
- 商標
- ドキュメント
- テストデータ

### 16.3 ライセンス分離

Native Coreは独立した新規実装とし、可能であればMITまたはApache-2.0等のライセンスを採用する。

ただし、最終的なライセンスは依存関係、互換APIの設計、コードの由来、配布方法等を評価した上で決定する。

JDownloaderの既存コードから変換されたDSL、IR、WASMについては、元のコードに由来するライセンス義務を継承する可能性がある。

言語変換、自動変換、AIによる書き換えによって著作権やGPL等の義務が消滅することはない。

Native CoreとLegacy Runtimeを別プロセスに分離することのみを理由として、ライセンス上の独立性が確保されたとは判断しない。

必要に応じてクリーンルーム再実装を採用する。

### 16.4 公開条件

以下を満たすまで、上流コードおよび変換成果物の公開・再配布を行わない。

- 対象コードのライセンス確認
- 著作権表示の確認
- 再配布条件の確認
- ライセンス互換性の確認
- ソースコード提供義務の確認
- 商標および名称の利用条件の確認
- 未確認ファイルの除外

ライセンス上の判断および根拠は記録として保持する。

## 17. GitHubリポジトリ構成

### 17.1 初期開発方針

開発初期はモノレポを採用する。

コア、ランタイム、コンパイラ、テスト基盤を同一リポジトリで管理し、インターフェース変更時の整合性を確保する。

上流コードについては別リポジトリまたは隔離された管理領域で管理する。

### 17.2 ディレクトリ構成

```
project-root/
├── README.md
├── LICENSE
├── NOTICE
├── SECURITY.md
├── CONTRIBUTING.md
├── AGENTS.md
├── CHANGELOG.md
├── Makefile
├── go.mod
├── go.sum
│
├── cmd/
│   ├── downloader/
│   ├── daemon/
│   ├── cli/
│   ├── pluginctl/
│   └── compiler/
│
├── internal/
│   ├── core/
│   ├── download/
│   ├── scheduler/
│   ├── queue/
│   ├── storage/
│   ├── network/
│   ├── accounts/
│   ├── secrets/
│   ├── events/
│   ├── extraction/
│   ├── updater/
│   └── security/
│
├── pkg/
│   ├── pluginapi/
│   ├── pluginir/
│   ├── protocol/
│   ├── manifest/
│   └── sdk/
│
├── runtime/
│   ├── dsl/
│   ├── wasm/
│   └── legacy/
│
├── compiler/
│   ├── frontend/
│   │   └── java/
│   ├── analyzer/
│   ├── semantic/
│   ├── ir/
│   ├── optimizer/
│   └── backend/
│       ├── dsl/
│       └── wasm/
│
├── bridge/
│   └── jdownloader/
│       ├── adapter/
│       ├── runtime/
│       └── protocol/
│
├── plugins/
│   ├── native/
│   ├── dsl/
│   ├── wasm/
│   ├── registry/
│   └── examples/
│
├── api/
│   ├── openapi/
│   └── protobuf/
│
├── frontend/
│   ├── desktop/
│   └── web/
│
├── schemas/
│   ├── plugin-ir/
│   ├── plugin-manifest/
│   └── permissions/
│
├── upstream/
│   ├── metadata/
│   └── manifests/
│
├── tools/
│   ├── upstream-sync/
│   ├── dependency-analysis/
│   ├── license-audit/
│   ├── plugin-classifier/
│   └── compatibility-report/
│
├── tests/
│   ├── unit/
│   ├── integration/
│   ├── compatibility/
│   ├── differential/
│   ├── regression/
│   ├── security/
│   ├── benchmark/
│   ├── fixtures/
│   └── mockserver/
│
├── docs/
│   ├── PROJECT_PLAN.md
│   ├── ARCHITECTURE.md
│   ├── ROADMAP.md
│   ├── PLUGIN_API.md
│   ├── PLUGIN_IR.md
│   ├── DSL_SPEC.md
│   ├── THREAT_MODEL.md
│   ├── LICENSE_POLICY.md
│   ├── TEST_STRATEGY.md
│   ├── COMPATIBILITY.md
│   ├── adr/
│   ├── milestones/
│   └── verification/
│
├── scripts/
│   ├── build/
│   ├── test/
│   └── release/
│
└── .github/
    ├── workflows/
    ├── ISSUE_TEMPLATE/
    └── PULL_REQUEST_TEMPLATE.md
```

### 17.3 将来的なリポジトリ分割

プロジェクトが成熟した段階で、必要に応じて以下を独立させる。

- Native Core
- Plugin SDK
- Plugin Compiler
- Plugin Registry
- Legacy Java Bridge
- Upstream Mirror
- Documentation

特にPlugin Compilerは、ダウンロードマネージャー本体とは独立したOSSとして発展させることを検討する。

## 18. テスト戦略

### 18.1 テスト分類

- Unit Test
- Integration Test
- End-to-End Test
- Compatibility Test
- Differential Test
- Regression Test
- Golden Test
- Property-Based Test
- Fuzz Test
- Security Test
- Performance Benchmark
- Cross-Platform Test

### 18.2 差分テスト

同一の入力およびHTTP応答を用いて、既存Javaプラグインと変換後プラグインの結果を比較する。

比較対象：

- URL正規化結果
- リンク抽出結果
- ダウンロードURL
- ファイル名
- ファイルサイズ
- Cookie状態
- HTTPリクエスト内容
- HTTPリクエスト順序
- 認証状態
- エラー分類
- リトライ条件
- 待機時間
- ダウンロード計画

動的トークン、タイムスタンプ等については、明示的な正規化規則を適用する。

### 18.3 HTTP Record/Replay

外部Webサイトの状態変化に依存しないテストを実現するため、HTTP Record/Replay基盤を構築する。

- HTTP通信の記録
- HTTPレスポンスの再現
- Mock HTTP Server
- Cookie状態の再現
- 固定時刻
- 固定乱数
- エラー応答の再現
- タイムアウトの再現
- レート制限の再現

認証情報、Cookie、個人情報、署名付きURL等はテストデータへ保存する前に除去または置換する。

第三者コンテンツの記録・再配布についても権利および利用条件を確認する。

### 18.4 外部サイトへのテスト

実サイトへのテストは、必要な権限および利用条件を確認した範囲に限定する。

通常のCIではMock Serverと記録済みテストデータを優先する。

自動テストによって第三者サービスに過度な負荷を与えない。

## 19. 性能目標

以下は初期の設計目標であり、実測値ではない。

| 指標 | 目標 |
|---|---:|
| Headlessアイドル時メモリ | 50 MB以下 |
| GUI込みアイドル時メモリ | 150 MB以下 |
| Headless起動時間 | 500 ms以下 |
| コアバイナリサイズ | 30 MB以下 |
| Java常駐プロセス数 | 0 |
| ネイティブダウンロード時のJava起動 | 0 |
| 通常実行時のLLM依存 | 0 |
| プラグイン更新 | 本体から独立 |
| ダウンロード処理 | I/Oボトルネックを優先 |
| 最終的なJava必須依存 | 0 |

### 19.1 性能測定条件

- Windows / macOS / Linuxで測定
- CPUアーキテクチャを記録
- OSバージョンを記録
- プラグイン登録数を記録
- プロセスツリー全体のメモリ使用量を測定
- GUIのWebView関連プロセスを含める
- Cold StartとWarm Startを分離
- Java利用時と非利用時を分離
- 単一および並列ダウンロードを測定
- 同一条件でJDownloaderと比較

性能目標はM0およびM1のベンチマーク結果に基づいて見直す。

## 20. プロジェクトKPI

| KPI | 定義 |
|---|---|
| Plugin Inventory Coverage | 調査済みプラグイン数 / 対象プラグイン総数 |
| Automatic Translation Rate | 自動変換成功数 / 自動変換対象数 |
| Native Compatibility Rate | DSL/WASM等で検証済みのプラグイン数 / 対象総数 |
| Legacy Dependency Rate | Java必須プラグイン数 / 対象総数 |
| Differential Test Pass Rate | 差分テスト合格数 / 実行テスト数 |
| Upstream Tracking Latency | 上流更新から検証済み更新生成までの時間 |
| Manual Intervention Rate | 手動修正が必要な更新数 / 更新総数 |
| Runtime Memory | 実行環境全体のメモリ使用量 |
| Startup Latency | 起動から利用可能になるまでの時間 |
| Download Throughput | 単位時間当たりの転送量 |
| Security Findings | 未解決のセキュリティ指摘数 |

互換性はプラグイン単位だけではなく、認証、リンク解析、ダウンロード、再開等の機能単位でも評価する。

変換成功と動作互換を区別する。

## 21. 開発ロードマップ

### M0：Discovery and Feasibility

目的：技術的実現可能性とライセンス上の成立条件を明確化する。

実施項目：

- 公式ソースコード取得
- 上流ソースコード管理方式確立
- ライセンス監査
- 全プラグインのインベントリ生成
- 依存関係分析
- JDownloader内部API利用頻度集計
- プラグインの複雑度分類
- 代表プラグインの選定
- Java互換ブリッジの最小PoC
- JavaからIRへの最小変換PoC
- JDownloaderの性能ベースライン測定
- 脅威モデル作成
- ADR作成
- GitHubリポジトリ初期化

成果物：

- Plugin Inventory
- Dependency Graph
- API Usage Report
- License Audit Report
- Feasibility Report
- Benchmark Baseline
- Threat Model
- Architecture Decision Records

完了条件：

- 対象プラグイン全体の構造を定量的に説明できる。
- 主要な再配布上の制約を特定できている。
- 代表的なプラグインで互換実行方式と変換方式を検証できている。
- 実現困難な領域および未解決事項が明文化されている。
- 後続マイルストーンの実施可否を判断できる。

### M1：Native Download Engine

目的：Java非依存の基本ダウンロードエンジンを完成させる。

実施項目：

- Goプロジェクト構築
- HTTP/HTTPSダウンロード
- Range Request対応
- 分割ダウンロード
- 並列ダウンロード
- 一時停止・再開
- リトライ制御
- キュー管理
- SQLiteによる状態管理
- ファイル整合性検証
- CLI実装
- Mock Server構築
- 性能測定

完了条件：

- Javaなしで基本ダウンロード処理が実行できる。
- プロセス再起動後にダウンロードを再開できる。
- 基本的な異常系テストに合格する。
- Windows、macOS、LinuxでCIが成功する。

### M2：Plugin API and IR

目的：プラグイン実行環境の共通仕様を確立する。

実施項目：

- Plugin Runtime API定義
- Download Plan仕様定義
- Plugin Manifest定義
- Plugin IRスキーマ定義
- 権限モデル定義
- Protobuf仕様定義
- DSL仕様定義
- Plugin SDKの初期実装
- サンプルプラグイン作成

完了条件：

- APIおよびIR仕様が文書化されている。
- バージョン管理されたスキーマが存在する。
- サンプルプラグインが共通インターフェースを利用できる。
- 互換性および権限管理の方針が確定している。

### M3：Legacy Java Bridge

目的：既存JDownloaderプラグインを利用する互換環境を構築する。

実施項目：

- Javaサイドカー実装
- JDownloader内部APIアダプター実装
- IPC実装
- プラグインロード機構
- Javaプロセスのオンデマンド起動
- アイドル時停止
- エラー変換
- セッション管理
- サンドボックスPoC
- 代表プラグイン動作確認

完了条件：

- 代表的なHosterおよびCrawlerプラグインが実行できる。
- Javaプロセスが必要時のみ起動する。
- ネイティブ処理時にはJavaを必要としない。
- 未対応APIを明確に検出できる。
- 権限分離の成立条件が確認できている。

### M4：DSL Runtime

目的：単純なプラグインをJavaなしで実行可能にする。

実施項目：

- DSLパーサー
- スキーマ検証
- DSL実行エンジン
- HTTP操作
- HTML/JSON解析
- 正規表現
- 変数管理
- 制御フロー
- セッション管理
- リソース制限
- サンプルプラグイン
- セキュリティテスト

完了条件：

- 代表的な単純プラグインがJavaなしで実行できる。
- 権限違反およびリソース超過を検出・停止できる。
- DSLの実行結果を再現できる。

### M5：Java-to-IR Compiler

目的：Javaプラグインの自動変換を実現する。

実施項目：

- Java AST Parser
- Symbol Resolver
- Dependency Analyzer
- Control Flow Analyzer
- Semantic Analyzer
- Plugin IR Generator
- IR Validator
- IR Optimizer
- DSL Backend
- 変換非対応検出
- ソースマッピング
- 変換結果レポート

完了条件：

- 対象としたJavaプラグインを自動的にIRへ変換できる。
- IRからDSLを生成できる。
- 未対応構文およびAPIを明示できる。
- 変換済みプラグインの差分テストを実行できる。
- 同一入力から同一成果物を生成できる。

### M6：WASM Runtime and Compiler Backend

目的：複雑なプラグインのネイティブ実行を実現する。

実施項目：

- wazero統合
- WASM Host API実装
- メモリ制限
- 実行時間制限
- キャンセル処理
- WASM Backend実装
- Plugin SDK拡張
- サンプルプラグイン
- DSL/WASM選択機構
- セキュリティテスト

完了条件：

- 複雑な代表プラグインがJavaなしで実行できる。
- WASMプラグインの直接的なネットワークおよびファイルアクセスが制限されている。
- リソース超過時に安全に停止できる。
- Java実装との互換性を検証できる。

### M7：Automatic Migration and Testing

目的：大規模なプラグイン移植を可能にする。

実施項目：

- プラグイン一括分類
- 自動変換パイプライン
- Differential Test基盤
- HTTP Record/Replay
- Compatibility Registry
- 変換失敗レポート
- AIエージェント修正ワークフロー
- Pull Request自動生成
- 回帰テスト
- KPI集計

完了条件：

- 複数プラグインを一括変換できる。
- 自動変換率とネイティブ互換率を測定できる。
- テストに失敗した成果物の配布を防止できる。
- 自動生成された変更をレビュー可能な状態にできる。

### M8：User Interfaces

目的：実用的なユーザーインターフェースを提供する。

実施項目：

- REST API
- OpenAPI仕様
- Desktop GUI
- Web UI
- CLI拡張
- ダウンロードキュー表示
- 進捗表示
- リンク追加
- プラグイン管理
- アカウント管理
- 設定管理
- ログ表示
- 通知機能
- Headlessモード

完了条件：

- GUI、Web UI、CLIから主要機能を操作できる。
- UIなしでもNative Coreが動作する。
- API認証およびアクセス制御が実装されている。
- GUIとCoreが分離されている。

### M9：Upstream Synchronization and Distribution

目的：上流プラグインへの継続追従と配布を自動化する。

実施項目：

- SVN更新検知
- Gitミラー同期
- AST差分検出
- 依存関係影響分析
- 自動再変換
- 自動回帰テスト
- プラグインパッケージ生成
- 署名
- Plugin Registry公開
- 更新クライアント実装
- 段階的配布
- ロールバック
- GitHub Releases
- SBOM生成
- ビルド来歴証明

完了条件：

- 上流変更から検証済みプラグイン生成までを自動化できる。
- 署名されていないプラグインの導入を拒否できる。
- 更新失敗時に正常なバージョンへ復旧できる。
- 各プラットフォーム向けの配布物を生成できる。

### M10：Java Dependency Elimination

目的：Javaへの依存を継続的に削減する。

実施項目：

- Legacy依存プラグインの分析
- 未対応Java APIの追加対応
- Plugin IR拡張
- DSL機能拡張
- WASM Backend改善
- 自動変換率向上
- 手動移植
- 性能最適化
- メモリ最適化
- プラグインロード最適化
- Legacy Runtimeのオプション化

完了条件：

- Javaなしで実用的な運用が可能である。
- Java依存の残存理由を定量的に説明できる。
- 主要な利用対象プラグインがネイティブ実行可能である。
- Legacy Runtimeを導入しない構成で本体を配布できる。

全プラグインのJava依存解消は継続的な最終目標とし、未達の状態を隠して完了扱いにしない。

## 22. 開発体制

AIエージェントによる分業を前提として、以下の役割を定義する。

| Role | 責務 |
|---|---|
| Project Director | 全体方針、優先順位、マイルストーン管理 |
| Architect | アーキテクチャ、API、ADR管理 |
| Core Engineer | Native Core、ダウンロードエンジン |
| Compiler Engineer | Java解析、IR、コード生成 |
| Runtime Engineer | DSL、WASM実行環境 |
| Compatibility Engineer | JDownloader互換レイヤー |
| Frontend Engineer | GUI、Web UI |
| Security Engineer | 脅威分析、セキュリティ設計、監査 |
| QA Engineer | テスト、互換性、回帰検証 |
| DevOps Engineer | CI/CD、ビルド、リリース |
| Documentation Engineer | 仕様書、開発者向け文書 |
| Reviewer | 独立レビュー、受入条件確認 |

実装担当とレビュー担当は可能な限り異なるエージェントとする。

## 23. AIエージェント開発ルール

- AGENTS.mdを全エージェント共通の指示書とする。
- PROJECT_PLAN.mdをプロジェクトの基本方針とする。
- ARCHITECTURE.mdを技術設計の基準とする。
- ADRを設計判断の記録とする。
- GitHub Issueを作業単位とする。
- 各Issueに目的、対象範囲、依存関係、受入条件を定義する。
- 原則としてIssue単位でブランチを作成する。
- 並行開発にはGit Worktreeの利用を推奨する。
- 実装はPull Requestを経由する。
- テストを省略して実装完了としてはならない。
- 未検証の機能を完成扱いにしてはならない。
- 既存の正常な機能を無断で削除してはならない。
- エラーや制約を隠蔽してはならない。
- APIやIRの破壊的変更にはADRを必要とする。
- ライセンス未確認のコードを無断で取り込んではならない。
- 実行時に外部LLMを必要とする設計を無断で採用してはならない。
- 未承認の外部公開、課金、シークレット操作を行ってはならない。

## 24. Definition of Done

各Issueは以下を満たした場合に完了とする。

- 要求された機能が実装されている。
- 受入条件を満たしている。
- Unit Testが存在する。
- 必要なIntegration Testが存在する。
- 異常系テストが存在する。
- 既存テストが成功する。
- 静的解析が成功する。
- 重大なセキュリティ問題がない。
- ライセンス条件を満たしている。
- 必要なドキュメントが更新されている。
- 変更内容および制約が記録されている。
- CI/CDが成功している。
- レビューが完了している。
- 関連するコミットSHAおよび検証証跡が記録されている。

マイルストーンの完了時には、docs/verification/配下に受入記録を作成する。

## 25. 主要リスク

| リスク | 影響 | 対応方針 |
|---|---|---|
| Javaプラグインの内部API依存が想定以上に大きい | 高 | M0で依存関係分析、互換PoC |
| 自動変換率が低い | 高 | API利用頻度に基づく優先実装 |
| JavaとGo/WASMの意味論的差異 | 高 | IR、差分テスト |
| 上流プラグインの頻繁な変更 | 高 | 自動同期、差分変換 |
| ライセンス不整合 | 高 | 公開前監査、配布範囲分離 |
| プラグイン由来の任意コード実行 | 高 | WASM、OSサンドボックス |
| SSRFや認証情報漏えい | 高 | Network Broker、Secret Broker |
| GUIによるメモリ消費増加 | 中 | Headless分離、性能測定 |
| AI生成コードの品質低下 | 高 | 独立レビュー、回帰テスト |
| 外部サイトに依存したテスト不安定性 | 高 | Record/Replay、Mock Server |
| DSLの過度な複雑化 | 中 | WASMとの責任分界 |
| 独自コンパイラの開発規模拡大 | 高 | 対応言語範囲を限定 |
| Java互換ランタイムの隔離不足 | 高 | OSレベルの分離、実行制限 |
| 不正なプラグイン更新 | 高 | 署名、来歴証明、ロールバック |

## 26. 最初に実施するタスク

開発開始時はM0を以下のIssueに分割する。

| Issue ID | Title |
|---|---|
| M0-01 | Initialize GitHub Repository |
| M0-02 | Acquire Official JDownloader Sources |
| M0-03 | Establish SVN-to-Git Tracking |
| M0-04 | Perform License and Copyright Audit |
| M0-05 | Generate Plugin Inventory |
| M0-06 | Analyze Plugin Dependency Graph |
| M0-07 | Analyze JDownloader API Usage Frequency |
| M0-08 | Classify Plugins by Migration Complexity |
| M0-09 | Prototype Legacy Java Bridge |
| M0-10 | Prototype Java-to-IR Translation |
| M0-11 | Establish Differential Test PoC |
| M0-12 | Measure JDownloader Performance Baseline |
| M0-13 | Evaluate Technology Stack |
| M0-14 | Create Threat Model |
| M0-15 | Define Architecture Decision Records |
| M0-16 | Establish CI and Development Environment |
| M0-17 | Define M1-M10 Backlog and Acceptance Criteria |
| M0-18 | Complete M0 Feasibility Review |

M0の完了前に大規模なプラグイン移植を開始してはならない。

代表プラグインには、単純なURL解決、HTML解析、認証、セッション管理、複雑な制御フロー、プラグイン間依存を持つものを含める。

## 27. 参考情報

- JDownloader公式サイト  
  https://jdownloader.org/

- JDownloader開発環境構築  
  https://support.jdownloader.org/en/knowledgebase/article/setup-ide-eclipse

- JDownloader Standalone Build  
  https://support.jdownloader.org/en/knowledgebase/article/self-compiled-standalone-build

- Go  
  https://go.dev/

- wazero  
  https://github.com/tetratelabs/wazero

- Wails  
  https://wails.io/

- JavaParser  
  https://javaparser.org/

- Eclipse JDT  
  https://eclipse.dev/jdt/

- Protocol Buffers  
  https://protobuf.dev/

- Sigstore  
  https://www.sigstore.dev/

- The Update Framework  
  https://theupdateframework.io/

- SLSA  
  https://slsa.dev/

- SPDX  
  https://spdx.dev/

- CycloneDX  
  https://cyclonedx.org/

- ScanCode Toolkit  
  https://github.com/aboutcode-org/scancode-toolkit

- OSS Review Toolkit  
  https://github.com/oss-review-toolkit/ort

## 28. プロジェクト成功の定義

本プロジェクトの成功は、単にJDownloaderの代替となるダウンロードマネージャーを開発することではない。

JDownloaderが長年蓄積してきたプラグイン資産を、Javaに依存しない軽量な実行環境へ継続的かつ安全に移植できる仕組みを確立することにある。

Native Core、Plugin IR、Plugin Compiler、Sandboxed Runtime、Compatibility Testing、Upstream Synchronizationを独立した技術基盤として設計し、長期的に保守可能なエコシステムを構築する。

Javaは移行期間における互換性確保のための手段であり、最終的なシステムの必須構成要素とはしない。

---

End of Project Plan.