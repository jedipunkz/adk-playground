# durable-agent-loop

同じ agent loop（モデル → ツール → モデル）を Temporal / Restate / DBOS の 3 つの durable execution エンジンで動かし、
worker を `kill -9` したときにどこから再開するかを比べるサンプル。

## 構成

```
agent/      エンジン非依存の部分。agent loop、モデル（ADK の model.LLM）、ツール、ledger
temporal/   Temporal workflow として動かす worker と CLI
restate/    Restate workflow として動かす worker と CLI
dbos/       DBOS workflow として動かす worker と CLI
ledger/     ledger（実際に実行されたものの記録）を run ごとに表示する
compose.yaml  Temporal dev server / Restate Server / PostgreSQL
```

`agent.Run` が loop 本体で、3 エンジンとも同じコードを使う。各エンジンが実装するのは `agent.Runtime` の 3 メソッドだけ。

| Runtime のメソッド | Temporal | Restate | DBOS |
|---|---|---|---|
| `CallModel` / `CallTool` | activity（`workflow.ExecuteActivity`） | `restate.Run` | `dbos.RunAsStep` |
| `WaitApproval` | signal + timer（`workflow.NewSelector`） | durable promise + `restate.After`（`restate.WaitFirst`） | `dbos.Recv`（timeout 付き） |
| 再開の仕組み | event history から workflow を replay | journal から handler を replay | 起動時に PENDING の workflow を先頭から再実行し、完了済み step は checkpoint を返す |
| 状態の置き場所 | Temporal Server | Restate Server | PostgreSQL（または SQLite） |
| worker の形 | Temporal Server を poll する | Restate Server から HTTP で呼ばれる | ライブラリとして同じプロセスで動く |

モデルは `GOOGLE_API_KEY` があれば Gemini、なければ台本どおりに動くスタブ（metrics → logs → deploys → restart → まとめ の 5 ターン）。

### ledger

エンジンの履歴とは別に、モデル呼び出し・ツール実行・restart を `state/ledger.jsonl` に追記する。
エンジンの外から見て「何が何回実行されたか」を数えるための記録で、step が再実行されると同じ行が 2 回現れる。

```bash
go run ./ledger -run temporal-1
```

### restart_service と idempotency key

`restart_service` だけが副作用を持つ。実行前に人間の承認を待ち、key `<run ID>/<tool call ID>` で重複を排除する。
run ID は workflow ID、tool call ID は永続化されたモデル応答の一部なので、step が再実行されても key は変わらない。
`IDEMPOTENCY=off` で重複排除を外せる。

## 環境変数

| 変数 | 既定値 | 内容 |
|---|---|---|
| `STATE_DIR` | `./state` | ledger とクラッシュ用マーカーの置き場所 |
| `MODEL_DELAY` / `TOOL_DELAY` | `2s` / `1s` | モデル・ツールの擬似レイテンシ。kill する隙間を作る |
| `CRASH_AT` | なし | 指定した地点で自分に SIGKILL を送る。`model-<turn>` / `tool-<name>` / `after-restart`。run ごとに 1 回だけ |
| `IDEMPOTENCY` | on | `off` で restart の重複排除を外す |
| `APPROVAL_TIMEOUT` | `24h` | 承認待ちの上限。`start` 時に workflow の入力に入る |
| `GOOGLE_API_KEY` | なし | 設定すると Gemini を使う |

`CRASH_AT` の各地点は「外部の処理は終わったが、エンジンがまだ結果を記録していない」瞬間。

- `model-<turn>`: モデルは応答した（課金済み）が、結果は未記録
- `after-restart`: Pod は再起動したが、step の結果は未記録

## 起動

Go 1.27.4 以上。各エンジンの CLI は同じサブコマンドを持つ。

| サブコマンド | 内容 |
|---|---|
| `worker` | loop を実行する worker。kill するのはこれ |
| `start -id ID` | run を開始する |
| `approve -id ID [-reject] [-by NAME]` | 承認待ちに答える |
| `result -id ID` | run の完了を待って結果を表示する |

### Temporal

```bash
docker compose up -d temporal
go run ./temporal worker                 # 端末 1
go run ./temporal start -id temporal-1   # 端末 2
go run ./temporal approve -id temporal-1
go run ./temporal result -id temporal-1
```

UI: http://127.0.0.1:8233

### Restate

`compose.yaml` は Restate を host network で動かす（worker を 127.0.0.1 だけで listen させるため）。Linux 前提。

```bash
docker compose up -d restate
go run ./restate worker                  # 端末 1
go run ./restate register                # 初回とコード変更後
go run ./restate start -id restate-1     # 端末 2
go run ./restate approve -id restate-1
go run ./restate result -id restate-1
```

UI: http://127.0.0.1:9070

- `approve` は `Approve` handler を同期呼び出しではなく send で呼ぶ。handler は worker 上で動くため、同期呼び出しだと worker が落ちている間は返らない。send なら Restate Server が保持し、worker が戻った時点で実行する
- worker が長く落ちていると、Restate Server の再試行間隔が延びる。worker を戻してから再開するまで数十秒かかることがある（`sys_invocation` の `next_retry_at` で確認できる）

### DBOS

```bash
export POSTGRES_PASSWORD=$(openssl rand -hex 16)
docker compose up -d postgres
export DBOS_SYSTEM_DATABASE_URL="postgres://dbos:${POSTGRES_PASSWORD}@127.0.0.1:5432/dbos?sslmode=disable"
go run ./dbos worker                     # 端末 1
go run ./dbos start -id dbos-1           # 端末 2
go run ./dbos approve -id dbos-1
go run ./dbos result -id dbos-1
```

PostgreSQL なしで試すなら `DBOS_SYSTEM_DATABASE_URL=sqlite:dbos.db` でも動く。

DBOS は `ApplicationVersion` を `v1` に固定している。既定ではバイナリのハッシュがバージョンになり、
worker は自分と同じバージョンの workflow しか回復しないため、コードを 1 行変えて再ビルドすると実行中の run が PENDING のまま残る。

## シナリオ

以下は DBOS の例。`dbos` を `temporal` / `restate` に置き換えれば他のエンジンでも同じ手順になる。
`go run` だと kill 対象が `go` コマンドになるため、worker は `go build` したバイナリで動かす。

```bash
go build -o bin/ ./dbos ./ledger
```

### 01: モデル呼び出しの直後に落ちる

```bash
CRASH_AT=model-2 ./bin/dbos worker       # turn 2 の応答直後に SIGKILL
./bin/dbos start -id dbos-1
./bin/dbos worker                        # 再起動
./bin/ledger -run dbos-1
```

期待: turn 1 と query_metrics は再実行されない。turn 2 だけ 2 回実行される（結果が記録される前に落ちたため）。

### 02: 承認待ちの間に落ちる

```bash
./bin/dbos worker
./bin/dbos start -id dbos-2
# "waiting for approval" が出たら worker を kill -9
./bin/dbos worker
./bin/dbos approve -id dbos-2 -by alice
```

期待: 再起動後にモデルもツールも再実行されず、承認を受けて restart から続く。

### 03: 副作用の直後に落ちる

```bash
CRASH_AT=after-restart ./bin/dbos worker
./bin/dbos start -id dbos-3
./bin/dbos approve -id dbos-3
./bin/dbos worker
./bin/ledger -run dbos-3                 # restart 1 回 + dedup 1 回

IDEMPOTENCY=off CRASH_AT=after-restart ./bin/dbos worker
./bin/dbos start -id dbos-4
./bin/dbos approve -id dbos-4
IDEMPOTENCY=off ./bin/dbos worker
./bin/ledger -run dbos-4                 # restart 2 回
```

どのエンジンも step は at-least-once で、結果を記録する前に落ちた step は再実行される。二重実行を防ぐのは idempotency key の側。

### 04: 承認のタイムアウト

```bash
APPROVAL_TIMEOUT=30s ./bin/dbos start -id dbos-5
```

期待: 30 秒後に「approval timed out」がツール結果としてモデルに返り、モデルは rollback を提案して終わる。

### 確認結果

スタブモデルで 01〜04 を 3 エンジンとも実行した結果（Temporal CLI 1.10.1 の dev server、Restate 1.7.14、DBOS は PostgreSQL 17.6 と SQLite）。

| シナリオ | Temporal | Restate | DBOS |
|---|---|---|---|
| 01 `model-2` で kill | turn 2 だけ再実行（モデル呼び出し 6 回、うち 1 回が重複） | 同左 | 同左 |
| 02 承認待ちで kill | 再実行なし | 再実行なし。worker 停止中に送った承認も届く | 再実行なし |
| 03 `after-restart` で kill | key あり: restart 1 回 + dedup 1 回。key なし: restart 2 回 | 同左 | 同左 |
| 04 承認タイムアウト | timed out で終わる | 同左 | 同左 |
| kill から再開までの時間 | activity の heartbeat timeout（5 秒）後 | Restate Server の再試行間隔次第 | worker 起動時に即時 |

Temporal と Restate は worker を再起動するとサーバ側の判断で再開する。DBOS は worker プロセス自身が起動時に PENDING の workflow を拾う。

## テスト

```bash
go test ./...
```

- `agent`: エンジンなしで loop を回す。承認・却下・idempotency key の有無
- `temporal`: Temporal の test environment で workflow を実行する。承認・却下・タイムアウト
- `dbos`: SQLite の system database で workflow を実行する
- `restate`: テストなし。compose の Restate Server で手動確認する

## 制限

- 1 run で restart は 1 回まで。2 回目はツール結果としてエラーを返す
- 承認は run ごとに 1 つ（signal / promise / topic 名は固定の `approval`）
- モデルの入出力を丸ごと step の入力・結果として記録するため、ターン数に比例して履歴が大きくなる
