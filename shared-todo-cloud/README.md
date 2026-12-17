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

## Windowsで旧ペアに戻す前の履歴回収

旧CLIと旧ブリッジに戻すと、手元にファイルがない退避済みの履歴は読めません。
切替を担当する人は、旧ペアで読む端末ごとに、候補のCLIとブリッジを使って次の手順で回収します。
通常の閲覧や編集ではこの手順は不要です。

1. 対象プロジェクトで `todo.exe list demo --all` を実行し、完了済みも含めて読み手が使う項目の左端の内部IDを確認します。ここでは合成プロジェクト `demo` のID 1と2を例にします。一覧にはメモなども含まれるため、端末内で確認し、出力をログに残さないでください。
2. 各IDで `restore-history` を **`--apply` なし** で実行します。参照されている退避ファイルを手元に取得して検証し、台帳には書き戻しません。`restored_entries` が1以上の項目には退避ファイルへの参照（`note_history_archives`）があります。同じIDでも端末が違えば個別に確認します。
3. `history` で最後のページまで読みます。同じ文章や同じ退避ファイルを繰り返し参照する履歴も、その順序と件数を保ちます。同文を取り除かず、ページのつながりと、台帳内の履歴を含む `total` を確かめます。

ID 1が103件なら、先頭の100件に続いて `--offset 100` で残り3件を読みます。

<details>
<summary>PowerShell 7で全ページを照合し、IDと件数だけを表示する例</summary>

`todo.exe` の出力はUTF-8です。PowerShellがCP932で読み取ると、JSONの解析に失敗したり、件数が合っていても本文が文字化けしたりします。
この例では読み取り中だけ `[Console]::OutputEncoding` をUTF-8に設定し、エラー時も元に戻します。
Windows PowerShell 5.1は `ConvertFrom-Json -AsHashtable` に対応していません。

```powershell
$previousEncoding = [Console]::OutputEncoding
try {
    [Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)
    foreach ($id in 1, 2) {
        $raw = todo.exe restore-history $id
        if ($LASTEXITCODE -ne 0) { throw "ID $id の回収に失敗しました" }
        $r = $raw | ConvertFrom-Json -AsHashtable -ErrorAction Stop
        if ($r.id -isnot [long] -or $r.id -ne $id -or $r.apply -isnot [bool] -or $r.apply -or
            $r.saved -isnot [bool] -or $r.saved -or $r.restored_entries -isnot [long] -or $r.restored_entries -lt 0) {
            throw "ID $id の回収結果を確認してください"
        }

        $offset = 0
        $total = $null
        while ($true) {
            $raw = todo.exe history $id --offset $offset --limit 100
            if ($LASTEXITCODE -ne 0) { throw "ID $id の読み取りに失敗しました" }
            $p = $raw | ConvertFrom-Json -AsHashtable -ErrorAction Stop
            if ($null -eq $total) { $total = $p.total }
            if ($p.id -isnot [long] -or $p.id -ne $id -or $p.offset -isnot [long] -or
                $p.offset -ne $offset -or $p.total -isnot [long] -or $p.total -ne $total -or
                $total -lt $r.restored_entries -or
                $p.entries -isnot [array] -or !$p.ContainsKey('next_offset')) {
                throw "ID $id のページが一致しません"
            }
            $offset += $p.entries.Count
            if ($null -eq $p.next_offset) { break }
            if ($p.entries.Count -eq 0 -or $p.next_offset -isnot [long] -or
                $p.next_offset -ne $offset -or $offset -ge $total) {
                throw "ID $id の次ページの位置が不正です"
            }
        }
        if ($offset -ne $total) { throw "ID $id の総件数が一致しません" }
        "ID $id  退避分 $($r.restored_entries) 件  合計 $total 件"
    }
} finally {
    [Console]::OutputEncoding = $previousEncoding
}
```

</details>

別端末で退避が進むと、総件数が同じでも必要なファイルが増えます。
切替直前に書き込みが止まった状態で各IDを再確認し、切替後も同じ作業領域で `history` を最後まで読み返します。
台帳内に戻すと64 MiBを超える場合は参照と取得済みファイルを残します。

### 途中で失敗した場合

原因を解消し、同じ端末とIDで確認が済むまで切替を進めません。

- **旧ペアでファイルがない場合**　履歴読み取りの `os error 2` は、候補ペアでそのIDの回収をやり直します。番号206はパスの長さに関する別のエラーです。
- **取得に失敗した場合**　`todo_remote_operation_failed` は接続先や通信状況を確認し、復旧後に候補ペアで再実行します。検証済みのファイルを残し、不足分を取得します。
- **手元の内容が一致しない場合**　`archive bytes differ` は再実行だけでは直りません。対象IDの `note-history-v1/<ID>-<SHA-256>.json` について、ファイル名にあるSHA-256と実際に計算した値を照合します。破損ファイルを特定できた場合に限り、読み書きを止めて元の内容を別の場所へ上書きせずに退避し、候補ペアで再取得します。破損した元ファイルは削除せずに保管します。
- **保存結果が未確定の場合**　台帳への復元を別途 `--apply` 付きで行い、[終了76](internal/transport/README.md#transaction-and-recovery)で `todo_remote_commit_unconfirmed` が返ったら、更新を再送しません。同じ作業領域で接続復旧後に `todo.exe list demo` などの通常読み取りを行い、終了0と履歴の内容を確認します。`capacity-status` だけでは保留中の結果は照合されません。

## テスト

```text
go test -race -timeout 120s ./...
go vet ./...
```

架空データで、同時更新、期限切れ、結果不明時の再送、認証、CSRF、検索、移行中の破損検出、原本の未知項目の保持を確認します。
PCへの有効化と本番データの転送は通常のテストでは行いません。
[Windows履歴復旧テスト](internal/transport/README.md#windows-history-rollback)は開発者向けの専用試験です。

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
