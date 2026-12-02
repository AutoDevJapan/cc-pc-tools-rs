# 回答の取得と元ToDoへの配送だけを一度行う

引数なしの `unattended-runner.exe conversation-receiver-tick` は、既存の本番設定と
`runner.lock` を使って1回で終了する。既存Windowsタスクが毎分の起動を担当し、
このコマンド自身はループや別タスクを作らない。

既に投稿・記録された質問のうち、待機中または回答確認中のものを、既存の
正規Discord API・本人ID・元質問・本文・編集版の照合で確認する。
原受領と回答全文を私的に保存し、既存のguard、元ToDo、質問待ち、世代と担当を
照合した通常のToDo配送を使う。停止中・完了済みの元仕事は起動しない。
未配送の原受領は保存したまま、取得とToDo配送をhealth上でも区別する。

引数なしでは一般の新規依頼受付、ToDo登録、質問の送信や再試行、一般scheduler、
技術待ち解除、製品・担当結果の報告、Civ6キュー、スレッドの閉鎖は呼ばない。
actor付きposted質問の`question-wait`記録も作らず、元の待機・依存を保持する。
既存の引数なしtick、通常ask/replies/closeの動作は変更しない。

`conversation-receiver-health.json` に実行開始・終了・対象件数・取得確認・配送の
結果を保存する。従来の全体healthやschedulerの健康記録を上書きしない。
受信専用JSONは全件0でも同じキーを出し、一般の`api_verified`・`scheduler_ok`等は出さない。
`questions`は対象質問数、`attempted`は取得を試した数、`succeeded`は照合成功数、
`deferred`は未試行または取得失敗数。`processed`は新たにcanonical配送した本文の数、
`audited`は配送済み版の再確認数、`recovered`は既存回答のstateだけを復旧した数である。
`known_hold`と`holds`の返信ID・理由は正常保持、`already_answered`は手動既回答観測、
`source_unknown`は原受領未確認、`media_deferred`は添付情報の未完件数を表す。
`errors`は取得・照合・保存・配送の技術失敗で、0件でも空配列を出す。
終了コード0はこの有限工程で既知エラーがない場合、1は取得/配送/保存が未完の場合、
2は引数不正または既存runnerとの排他待ちを表す。
一部の質問が失敗しても、他の質問の確認と保存は有限の期限内で続ける。
現在の原受領を確認できた完了・明示停止・既存の待機は、
`known_hold` の保持件数へ記録し、技術失敗には数えない。
取得・原受領・scope・復旧状態が未確認の場合はエラーを残す。

## 既存タスクで担当結果を配送する

既存タスクで担当結果の配送も行う場合は、`unattended-runner/deployment/discord-ask-tick-hidden.vbs` の
`--drain-agent-results` を使う。回答受信を終えたあと、同じ `runner.lock` の下で、
`record` で受領済みの結果と、`watch` で登録済みの担当だけを最大8秒処理する。
受領後の再試行や送信の照合は `agent-result drain` と同じ処理を使う。

このオプションを指定した場合は、回答受信と担当結果を合わせて56秒の期限を使う。
担当結果には最大8秒を確保し、回答受信には全体の期限までの残りを割り当てる。引数なしの回答受信は従来どおり最大50秒。
配送を始める時点で残りが5秒未満なら、試行回数を増やさず次の巡回に回す。

このオプションを指定すると、結果処理の開始・終了とエラーを `agent-result-drain-health.json` に保存する。
回答受信用のhealthと標準出力の書式はそのまま使い、どちらかで技術エラーが起きた場合は終了コード1を返す。

配備には、対応する Go Runner を先に置き、既存タスクで使うVBSを後から置く。
インストーラーは既存タスクの起動先とランナーの `--help` を照合し、定義を保ったままVBSを置き換える。
置換時に旧VBSを同じフォルダーへ退避し、その場所を `previous_launcher` として返す。
切替後は次の通常起動で、回答受信と結果配送の両方のhealthを確認する。
戻すときはVBSを先に戻す。未受領の終了や個別保留が残る場合は、その監視レコードを扱えるランナーを使い続ける。

同じ返信の配送済み版は再配送しない。通常CLIで既に回答を受け入れた場合も、
現在の正規原受領とcanonical回答receiptの本人・元質問・本文/受領SHAが一致すれば
`already_answered` として観測する。この観測は原受領のphaseやToDoを
書き換えず、appliedや閉鎖の証拠を作らない。異なる版には古い受領を流用しない。

元ToDoに保存した原文と次回指示は、実行中desktopセッションへのprompt配送とは
別の段階である。正規の実行所有者が既存の連絡役/relayで当該1セッションへ渡し、
実受領を確認するまで、モデルが読んだ、再開した、実反映したとは報告しない。
一般schedulerの再稼働や、古い仕事の一括再開をこのコマンドの前提にしない。

運用変更では既存タスク・action・VBS・実行物の版と退避を先に確認し、同時writerを
一つにする。管理者処理・配布・taskの有効化は既存の正規経路で行い、個別の
受信許可を全自動化の再開へ広げない。

`TestConversationReceiverActualCanonicalAnswerRoundTrip` は
`CC_CONVERSATION_TODO_BINARY`が未指定ならskipする任意のローカル結合テストであり、
通常CIの成功をこの結合の成功とは扱わない。ローカル確認では
`D:/CC/Tools/todo/todo.exe`（SHA256
`e080b9c9b92534c8505420e4fae27e20ac5606f50795c80a860174fe9cc6b5ed`）を指定し、
隔離したHOME/JOBS/通知設定で実行した。使用版と実行ログを対応させて保存する。
