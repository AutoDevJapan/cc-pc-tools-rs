# 共有ToDo

既存のToDoコマンド、スケジューラー、管理画面から同じタスクを扱うための保存サーバーとPC接続アダプターです。
タスクは認証後にだけ表示します。完了履歴、ID、依存関係、既存の未知のJSON項目と型を保ちます。

## サーバー

```text
go test ./...
go build ./cmd/shared-todo
```

環境変数:

| 変数 | 用途 |
| --- | --- |
| `TODO_DATA_DIR` | 永続ディスク上の保存先（必須） |
| `TODO_ADMIN_TOKEN` | 管理画面のパスワード。32文字以上のランダムな値 |
| `TODO_SYNC_TOKEN` | PC同期専用の別の認証値。32文字以上 |
| `TODO_PUBLIC_URL` | 管理画面のHTTPS origin |
| `PORT` | 待受ポート。省略時8080 |
| `TODO_LISTEN_HOST` | 待受アドレス。PC内テストでは`127.0.0.1`を指定 |
| `TODO_DEPARTMENT_ORDER` | 部署名の表示順を指定するJSON配列。未指定なら配属データから取得 |
| `TODO_ALLOW_LOCAL_HTTP` | `1`のとき、使い捨てのPC内テストでHTTPを使う |

同じデータディスクを複数のサーバープロセスで共有せず、レプリカ数は1にします。
DockerfileとRailway設定を同梱しています。`/data`を永続ディスクへマウントしてから配備してください。
`/healthz`は保存先が利用可能なときだけ200を返します。
認証値、データ、移行ファイルをソース管理へ含めないでください。
登録済みのPCからブラウザーへ接続する場合は、`/connect`に表示された接続番号を、管理者認証付きの`POST /api/v1/connect/{id}/approve`で確認します。
その後、同じブラウザーで「接続を確認」を押します。番号だけではログインできず、ブラウザー固有の秘密と管理者による確認の両方が必要です。

## PC接続と移行

`todo-cloud-migrate export`で既存のバイトロックを使って原本と参照資産を取得し、`upload`で送信し、`verify`で転送結果を照合します。
存在しない参照先を空ファイルで埋めず、未取得の状態と元の参照を保持します。
初回の取り込みは空の台帳に限り、転送済みの処理を再送しても重複しません。

`todo-cloud-bridge configure --config <path>`は標準入力の接続設定をWindowsユーザー単位のDPAPIで保護します。
設定には`baseURL`、`syncToken`、`clientId`、`cachePath`を指定します。
認証値をコマンドの引数へ含めません。
すべての読み書きプログラムを更新してから`cutover --config <path> --bridge <absolute-path>`で最後のPC上の差分を反映し、接続を有効にします。
切替後の`todo.json`はキャッシュです。サーバーへの書き込みが失敗した際にPCだけへ保存する動作は行いません。
切替では初回取り込みの版（通常1）を照合し、その後にWebで変更があった場合は上書きせず照合へ戻します。
結果が不確定だった切替を再実行する場合は、保存結果を確認してから`--expected-cloud-revision`でその版を指定します。

PCの1バイトロックとサーバーの期限付きリースで、既存のCLIトランザクションを保ちます。
`todo.exe current-note <ID>` は指定した1件の現在のnoteと、そのUTF-8 SHA-256をJSONで返します。
出力は`id`、`note`、`noteSha256`です。
リモート接続では、認証済みの単一件読取を使い、同じ読取時点の`revision`と`stateId`も返します。
APIは`GET /api/v1/items/{id}/note`で、既存の同期認証を使用し、同じ5項目だけを返します。
noteが未設定またはnullなら空文字のdigestを返し、文字列以外や読取失敗ではエラーにします。
この読取は将来の更新を予約しません。更新時は`edit --expected-note-sha256`に取得したdigestを指定し、別の変更が入っていないことを確認してください。
サーバーまたはPC側のbridgeが旧版で対応していない場合は失敗し、古いキャッシュを現在値として返しません。
更新はサーバー、bridge、CLIの順に行い、既存の読み書きが正常であることを確認してからこのコマンドを使います。
管理画面の保存は表示時の版を確認し、別の更新が入った場合は409、PCが更新中の場合は423を返します。
同一操作IDの再送は保存済みの結果を返します。
部署と担当Agentの台帳はタスク原本と別に保存し、実行中、配属済、未照合、完了履歴を区別します。

## テスト

```text
go test -race -timeout 120s ./...
go vet ./...
```

架空データで、同時更新、期限切れ、結果不明時の再送、認証、CSRF、検索、移行中の破損検出、原本の未知項目の保持を確認します。
PCへの有効化と本番データの転送は通常のテストでは行いません。

### Windowsで旧ペアに戻す前の履歴回収

候補のCLIとブリッジを使い、読み手の端末ごとに必要な各ToDoの内部IDを指定します。
次は合成台帳のID 1の例です。

```powershell
todo.exe restore-history 1
if ($LASTEXITCODE -ne 0) { throw '履歴の回収に失敗しました' }
todo.exe history 1 --offset 0 --limit 100
if ($LASTEXITCODE -ne 0) { throw '履歴の読み取りに失敗しました' }
```

`restore-history` は `--apply` を付けずに実行します。
退避ファイルを手元に取得して検証し、共有台帳は変更しません。
`restored_entries` は退避分の件数で、`history` の `total` には台帳内の履歴も含まれます。
`history` は表示範囲のファイルだけを読みます。
各ページで終了コードを確認し、`next_offset` が `null` になるまで次の `--offset` にその値を指定して、順序と重複を確認します。

失敗したら切替を進めず、同じ端末とIDで原因を解消して再確認します。
保存結果が未確定の[終了コード76](internal/transport/README.md#transaction-and-recovery)では、同じ作業領域で結果を照合するまで更新を繰り返しません。
別端末の退避で総件数が同じまま参照が増えることがあります。
切替直前にも各IDを再確認し、旧ペアに戻したら同じ作業領域で読み返します。
台帳内に戻すと64 MiBを超える場合は参照と取得済みファイルを残します。
[隔離したWindows環境での回帰テスト](internal/transport/README.md#windows-history-rollback)に、必要な4本と実行方法をまとめました。

## Windows容量テストの成果物

Windowsジョブは、テストに使った `todo.exe` と `todo-cloud-bridge.exe`、確定済みの `windows-capacity-manifest.json` を照合します。
`main` へのpushでは、その照合が成功した場合だけ3件をアップロードし、1日保持します。

ログの `shared_todo_windows_artifact_verified=` は、保存したZIPとmanifestを読み返した記録です。
引き渡すときは、記録にある成果物IDから既存の `gh` でZIPを取得し、run ID、attempt、成果物IDとそのZIPのパスを指定します。
引き渡しには `gh api --help` に `--allow-escape-sequences` が表示されるGitHub CLIを使います。
PowerShell 7.4以降で `shared-todo-cloud` ディレクトリに移動し、次のブロックを実行します。
PowerShell 7.4以降では `>` がネイティブコマンドの標準出力をバイト列のまま保存します。Windows PowerShell 5.1の `>` はZIPをテキストとして扱い、SHA-256が変わります。[PowerShellのリダイレクト仕様](https://learn.microsoft.com/powershell/module/microsoft.powershell.core/about/about_redirection#example-7-redirecting-binary-data-from-a-native-command)

```powershell
& {
    if ($PSVersionTable.PSVersion -lt [version]'7.4') {
        throw 'PowerShell 7.4以降で実行してください。'
    }
    gh.exe api --hostname github.com --method GET repos/AutoDevJapan/cc-pc-tools-rs/actions/artifacts/ARTIFACT_ID/zip > ZIP_PATH
    if ($LASTEXITCODE -ne 0) {
        throw '成果物のZIPを取得できませんでした。'
    }
    go run ./internal/capacityartifacts handoff RUN_ID ATTEMPT ARTIFACT_ID ZIP_PATH
}
```

同じrun・attemptのWindowsジョブと読み返しステップが成功し、成果物IDとZIP・manifestのSHA-256が記録と一致した場合だけ、`shared_todo_windows_artifact=` を出力します。
