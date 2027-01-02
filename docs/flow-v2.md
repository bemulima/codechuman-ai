# Flow v2 preview · documents and decisions

This source-tree preview is independent of the v0.2.0 read and collection APIs.
It checks a graph and chooses transitions. The application still performs
authorization, reads, template lookup and delivery. A plan cannot install
handlers, choose endpoints, grant access or execute code.

## Try it locally

Run `go test ./flow/v2`. Compare [order.yaml](../flow/v2/testdata/order.yaml)
with [order.json](../flow/v2/testdata/order.json). They have the same identity.
[branch.yaml](../flow/v2/testdata/branch.yaml) adds an ordered decision.

```go
// import v2 "github.com/bemulima/codechuman-ai/flow/v2"
plan, err := v2.Compile(raw) // branch.yaml
if err != nil { return err }
bound, err := plan.Bind(map[string]v2.Fields{
    "order.status": {"items": v2.Int, "ready": v2.Bool},
})
if err != nil { return err }
run := bound.Start()
// Synthetic successful read for this example only.
_, err = run.Supply(v2.Values{"items": int64(10), "ready": true})
if err != nil { return err }
edge, err := run.Decide()
if err != nil { return err }
// edge.Branch == 1, run.Current().Template == "order.bulk"
```

Change the threshold from 10 to 11 and repeat with the same input.
The second branch wins and selects `order.summary`. Increase the business
version before publishing a changed document. The application owns publication.

## Wire contract

One UTF-8 document up to 64 KiB. A leading opening brace selects strict JSON.
Use a block mapping at the root for YAML. No duplicate keys, unknown fields,
aliases, anchors, explicit tags, nulls or floats. Max container traversal depth
32. Use lowercase booleans and canonical decimal signed 64-bit integers.
Quote strings that YAML would treat as numbers, dates or booleans.
The reference digest is SHA-256 of the validated tree encoded with Go
`encoding/json.Marshal`. Mapping order and whitespace are irrelevant.
Branch order matters. Application bindings are outside this digest.

| Required root key | Meaning |
| --- | --- |
| format | Literal `flow.v2` |
| code, version | Local name and positive business version up to 2147483647 |
| trigger | Exactly one key, `intent` or `button`, with a registered-style name |
| entry | First step ID |
| max_steps | 1–64, includes the terminal response |
| steps | Map of 1–64 reachable named steps. No cycles or missing targets |

Local names (code, step, variable, field) match `[a-z][a-z0-9_-]{0,63}`.
Trigger, action and template names follow v1 `flow.ValidIntent`.
The compiler checks shape. The application checks that a trigger and
template are allowed. Step indexes in diagnostics use sorted IDs, starting at 0.

| kind | Other required keys | Effect |
| --- | --- | --- |
| read | action, save_as, next | Bind a unique variable after a successful read |
| condition | branches, else | First true branch wins, otherwise follow else |
| response | template | Terminal selection of a template key |

Each of 1–16 branches has exactly `if` (expression) and `then` (step ID).
Expressions are data, never source text. Nest up to eight levels below the root.

- `{field: order.items, op: ge, value: 10}` uses lt, le, gt or ge for integers.
- eq and ne compare values of the same type (string, bool or int64).
- `{field: order.items, op: exists}` checks presence, including zero, false and empty strings.
- all and any take 1–16 expressions. not takes one. Missing values make comparisons
  unknown, including ne and negated comparisons. False dominates all, true dominates
  any. Otherwise uncertainty propagates. Only true selects a branch.

## Host contract

Bind a trusted schema for each read. A variable must be available on every
path to its use, including joins. Unknown fields and mismatched types fail
binding. A successful read may omit fields. Stop on errors or denied access,
never supply an empty success for a failed read. Project results to the declared
fields before calling Supply. Unrecognized or ill-typed values leave the step
unchanged. Plan and Bound are shareable. Start a fresh Run per turn and keep
it private to one caller. Transition exposes only step IDs and branch position
(1-based, 0 for reads and else). Avoid logging raw inputs or results.

Automatic dispatch, response rendering, model calls and live version switching
are outside this preview. Existing v1 programs keep their own compiler and digest.
