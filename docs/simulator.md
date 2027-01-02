# Failure simulator

Run a complete scenario without a live provider or database. The command uses `agent.Run`, `capability.Protect` and `ProcessWithRecovery`. Source callbacks, the gateway and the reply owner are local stand-ins. Each invocation starts a new session and a process-local checkpoint store.

```sh
go run github.com/bemulima/codechuman-ai/cmd/cai-sim@v0.3.0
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

## Flow v2

Build the simulator from this checkout. No external gateway, database or
containers are needed. Both fixtures are embedded in the binary.

```sh
go build -o ./cai-sim ./cmd/cai-sim
./cai-sim -scenario parcel -case down -json
./cai-sim -scenario consultation -case success
./cai-sim -scenario parcel -flow cmd/cai-sim/scenarios/parcel.yaml -case model-limit
```

Select [parcel](../cmd/cai-sim/scenarios/parcel.yaml) for order status and
shipping, or [consultation](../cmd/cai-sim/scenarios/consultation.yaml)
for appointment confirmation and a calendar lookup. Both only read data.
Use `-flow` with a local Flow v2 document (YAML or JSON, at most 64 KiB)
to test edited branches and templates. Keep the fixture code, trigger and
[registered operations, templates and prompt keys](../cmd/cai-sim/fixtures.go).
A fixture exposes no arbitrary network or write adapter. A custom document
can change which steps are reached. The legacy flags cannot be combined
with these scenarios.

### Expected results for both embedded documents

| Case | Outcome | Branches | Reads | Model calls | Reserved tokens | Exit |
| --- | --- | --- | ---: | ---: | ---: | ---: |
| success (default) | generated | 0 1 0 | 2 | 1 | 100 | 0 |
| empty | local | 0 0 | 1 | 0 | 0 | 0 |
| down | local | 0 1 0 | 2 | 0 | 0 | 0 |
| outage | unavailable | — | 1 | 0 | 0 | 1 |
| denied | denied | 0 1 | 1 | 0 | 0 | 1 |
| limit | limit | 0 1 | 1 | 0 | 0 | 1 |
| model-down | fallback | 0 1 0 | 2 | 1 | 100 | 0 |
| model-limit | fallback | 0 1 0 | 2 | 0 | 0 | 0 |
| invalid-release | release_rejected | — | 0 | 0 | 0 | 2 |

A zero transition denotes a read or the else edge. Positive numbers identify
the matching branch, starting at one. Empty means no tracking number or no
confirmed booking. Down affects the optional source, while outage affects
the required source. Authorization denial stops before the second read.
The invalid release case attempts to republish the same release and verifies
that the initial catalog stays active.

The report omits raw inputs, step names, prompts and replies. The gateway
is deterministic. One attempted generation reserves 100 estimated tokens
and counts 30 input bytes for parcel or 15 for consultation. These are
simulation counters, not provider usage. The binary exits with 1 on execution
failure and 2 for invalid input or publication. Use the compiled binary to
inspect exit status because `go run` wraps nonzero exits.
