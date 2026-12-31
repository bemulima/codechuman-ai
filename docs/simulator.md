# Failure simulator

Run a complete scenario without a live provider or database. The command uses `agent.Run`, `capability.Protect` and `ProcessWithRecovery`. Source callbacks, the gateway and the reply owner are local stand-ins. Each invocation starts a new session and a process-local checkpoint store.

```sh
go run github.com/bemulima/codechuman-ai/cmd/cai-sim@v0.2.0
```

From a checkout, use `go run ./cmd/cai-sim`. The default run prints the following report.

```text
profile=down catalogue=up loyalty=down ack=both

Read           Outcome       Profile  Catalogue  Loyalty  Handler
progress.read  unavailable   2        0          0        0
course.search  ok            0        1          0        1
progress.read  circuit_open  0        0          0        0
menu.read      basic_menu    0        0          2        1

Order status: accepted, replay: completed
Model calls: 1, reply submissions: 1, receipt checks: 2
```

## Change an upstream

Use `-profile`, `-catalogue` and `-loyalty` independently. Progress requires the profile. Course search requires the catalogue. The menu can omit loyalty benefits on an outage. The numbers count actual callbacks for each request. The last column counts executions of the business handler.

| Mode | What happens |
| --- | --- |
| `up` | First check succeeds. |
| `down` | Each check returns an outage. Two consecutive failures open the circuit for this source. |
| `slow` | The callback waits for its 40 ms attempt deadline. The caller stays active. |
| `flaky` | The first check fails. The next check succeeds. |
| `denied` | The source rejects access. Even an optional source stops the operation on denial. |

The second progress request reuses the same guard. An open circuit rejects it without a third upstream call. The one-minute cooldown and two-attempt budget are simulation settings. The command does not wait a minute or contact any real service.

```sh
go run ./cmd/cai-sim -profile=up -catalogue=down -loyalty=up
go run ./cmd/cai-sim -profile=slow -catalogue=flaky -loyalty=denied -ack=late -json
```

## Lose an acknowledgement

The final operation asks for an order status and then replays the **same event**. The owners record their effects before losing the response. The callback counters below cover both attempts together.

| `-ack` | First result | Replay | Receipt checks |
| --- | --- | --- | --- |
| `none` | accepted | completed | 0 |
| `model` | accepted | completed | 1 |
| `reply` | accepted | completed | 1 |
| `both` | accepted | completed | 2 |
| `late` | uncertain | accepted | 2 |
| `unknown` | uncertain | uncertain | 2 |

In `late`, the reply receipt becomes visible on the second lookup. In `unknown`, the owner cannot establish the outcome on either lookup. Both runs keep the original operation key and make only one model call and one reply submission. Production applications need durable evidence from each owner. See [receipt requirements](resilience.md).

## Use the report in a test

`-json` emits one object with `settings`, `reads` and `delivery`. For example, check that `reads[1].profile_checks` is zero and `delivery.reply_submissions` is one. An expected outage or unresolved receipt is a valid simulation outcome. Inspect the fields when asserting business behavior.

A built executable returns 0 for a completed simulation, 1 for an execution or output error and 2 for invalid arguments. Use `go test ./cmd/cai-sim` to run the [scenario checks](../cmd/cai-sim/main_test.go). For worker crashes, use the [PostgreSQL restart suite](checkpoints.md#test-a-real-restart).
