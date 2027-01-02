# Flow v2 preview · documents and decisions

This source-tree preview is independent of the v0.2.0 read and collection APIs.
It checks a graph, calls trusted read adapters and builds one plain-text reply.
The application owns authorization, data sources and delivery. A plan cannot install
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

## Executing a plan

Run `go test -v ./flow/v2 -run 'ExampleEngine|TestReadPaths|TestGeneration'`
for the [parcel document](../flow/v2/testdata/parcel.yaml),
[host bindings](../flow/v2/execute_test.go) and [fake gateway](../flow/v2/response_test.go).
The example reads an order, reads shipping only when a tracking number exists,
and returns one answer. A delivery outage can still produce “Order paid”.
Denial, malformed data and cancellation produce no reply.

Use `plan.Prepare(config)` for execution. The low-level `Bind` API rejects
documents requiring input mappings, outage edges or prompts to prevent
silently ignoring those bindings. Prepare checks even branches that a
particular request will skip. Each successful turn ends at one response.

| Optional step field | Applicable kind | Meaning |
| --- | --- | --- |
| `inputs` | read, response | Map 1–32 parameter names to previously available `variable.field` references |
| `on_unavailable` | read | A distinct step reached only after an authorized optional read reports an outage |
| `prompt` | response | Key for an optional model introduction, paired with a mandatory local template |

Register trusted read-only callbacks. Use `Input{Action, Field, Type}` for
each allowed parameter of an operation or template. Mappings must match
the entire declared set and the source on every path. The failed read's
variable is unavailable on its outage edge. Keep identity in authenticated
application context. Authorize the exact projected arguments on each read.
The host must prevent writes inside its own callbacks.

Each read has one attempt, including authorization. The host sets
`MaxReads` (0–64), `Timeout` and `AttemptTimeout`. Callbacks must respect
cancellation. Only a read registered with `Optional: true` may use an outage
edge, and only for a single cause wrapping `capability.ErrUnavailable`.
Authorization errors never follow it. Deadlines, access errors, joined
errors and invalid results stop execution. Absent required arguments return
`ErrMissing`. An empty success is not an outage. Use an existence condition
to handle optional fields.

## Local and assisted answers

Provide an immutable `Assets` bundle per locale and positive version. Pin
the bundle, gateway and bindings alongside the plan, since its digest
covers the document only. Templates are plain text with named slots such
as `Order {status}`. Slot values are inserted once, with no executable
expressions. Escape the result for the destination if it interprets HTML
or Markdown. Do not treat generated text as an action, link or permission.
Keep authoritative facts in the local template. The final limit is 16 KiB.

Pass `budget.Attempt{}` to `engine.Execute(ctx, ...)` for local-only output.
To enable the optional introduction, supply a separate generation ledger
created with `budget.New` and a configured `model.Gateway`. Classification is
outside this ledger. A response without a prompt always uses zero model
calls. With a prompt, at most one call is attempted. The reservation uses
the system and JSON input byte lengths and the host's token estimate.
The text gateway provides no usage telemetry, so estimates are retained.

The trusted prompt binds one template, system instruction, allowlist of
input names, token estimate and approval callback. Only those fields enter
the JSON request. The gateway inherits deadlines and cancellation without
application context values. Approve only safe wording, for example an
allowlist of greetings. Missing prompt-only data, no gateway, budget
exhaustion, model timeout, rejection or invalid output keep the local
answer. A canceled or expired overall turn must never be delivered.

Deliver only on a nil error. Log step transitions and counts separately
from content. Never log the full result, callback errors containing
sensitive data, template arguments, model input or model output.
The host owns durable delivery and replay across calls.

## Catalogs and versioned routing

[The sample manifest](../flow/v2/testdata/catalog.yaml) publishes the
parcel button. Run `go test -race ./flow/v2 -run TestCatalog` to exercise
routing, conflicting updates, restoration and concurrent execution.
Use one catalog per application, permission boundary and locale.

```go
// manifest and parcel are trusted document bytes. cfg is the parcel Config.
snapshot, err := v2.BuildCatalog(manifest, map[string]v2.Binding{
    "parcel": {Document: parcel, Config: cfg, Revision: "host.v1"},
})
if err != nil { return err }
var catalog v2.Catalog
if err := catalog.Publish(v2.Release{}, snapshot); err != nil { return err }
selected, err := catalog.Current().Select(v2.Event{
    Kind: "button", Key: "order.details",
})
if err != nil { return err }
// Persist selected.Pin() with the accepted request before execution.
// selected.Execute(ctx, generation) uses this exact engine after updates.
```

The catalog accepts a single strict YAML or JSON object using the same
size and scalar limits as a plan. The required keys are `format: catalog.v2`,
a positive integer `release`, and `routes` with 0–64 items. Each item must
have all five keys shown in the example. One slot per unique code. The
document code and version must match. The trigger comes from the document.
Provide a trusted binding for every referenced slot, including inactive ones.
Use a non-secret revision key following the same syntax as an intent.
Change it whenever trusted callbacks, gateway configuration or authorization
implementations change. Functions cannot be fingerprinted from their code.

### Choosing a scenario

Supply one verified primary intent or authenticated button event. Mark
`Mixed` when the request contains other intents. For a greeting plus a
course search, submit the search intent with Mixed set. The host can add
a greeting to its reply without starting a second scenario. Select never
contacts a model, sends the catalog or invokes a read.

1. Match the exact trigger kind and key. Ignore drafts and skip standalone
   rules for mixed events. No match returns `ErrNoRoute`.
2. Take the highest priority (0–1000000). Two non-draft entries with
   the same trigger and priority conflict at build time.
3. A published winner yields one selection. Disabled or archived winners
   return `ErrDisabled`. Stop there, even when a legacy route exists.
   Only an absent route permits the host to consider a legacy handler.

`List` returns a copy in priority order, then by code. A draft can be
previewed as part of a candidate snapshot without replacing the live
catalog. Keep edits to an existing code in a separate candidate until
ready to publish. A published slot cannot silently disappear, change its
trigger or return to draft. Disable or archive it explicitly. An archive
retains a stop rule and its binding. Restore to disabled before enabling.
Changing priorities cannot expose another handler while disabling a winner.

### Publication and replay

Build the whole candidate before publication. Publish with the expected
current release (number and digest) and a strictly larger release number.
A stale publication returns `ErrConflict`. Only one concurrent writer wins.
Failed builds and failed swaps leave the active snapshot unchanged.
To roll back, publish known historical content with a new release number.
An adjacent edit to a plan requires changing its business version. The
host must enforce immutable version history across nonadjacent releases.

The release digest covers sorted route metadata, plan identities, effective
schemas, limits, templates, prompts and host revision keys. Save the exact
manifest, documents and bindings in application storage. For retries use
`catalog.Resolve(ctx, pin, history)` with a host implementation of
`History.Load`. Missing or mismatched history returns `ErrHistory` without
running the latest version. Protect pins and verify original request
ownership on every retry. A pin grants no rights and does not deduplicate
delivery. The SDK swaps in-process snapshots. Persistence, synchronization
between instances and delivery receipts remain application responsibilities.
