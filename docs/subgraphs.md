# Collection and typed calls

The [order example](../examples/order/main.go) runs entirely in process. Select the next question from a verified set of missing fields. Use a typed child call to compute a result from the complete order.

## Choosing the next question

Compile a [collection document](../examples/order/details.json) with the field names declared in application code. The document can choose the order of questions. The host decides which data is missing.

- A guard tests whether its named field is missing and follows the corresponding true or false edge.
- A collect step returns one field name. An end step returns the empty string.
- The compiler checks every subset of one to ten declared fields. Any path that asks for an already answered field or finishes too early rejects the definition. Cycles, unreachable steps, unknown fields and duplicate identifiers are invalid.
- Call Next again with current state after each answer. No raw answers enter the graph. Completion grants no permission to submit, charge or publish.

For a multi-turn form, [conversation.Session](conversation.md) binds the collection and current draft to a task. It can ask for clarification, apply a validated correction and resume from a checkpoint. `Collection.Fields()` returns a fresh, sorted list of declared names. Use `Next` to choose which field to ask about.

## Calling a child

Use a distinct step name for each logical operation. The host supplies the authenticated parent execution, tenant, actor, subject, scope and release. A contract pairs a code and version with a typed Go handler.

1. Call runs immediately. Pass the handler context and Invocation.AsParent() to descendants. Replacing the live parent, recursion and nesting beyond four child levels are rejected.
2. Prepare computes a pin without executing the handler. Store it in trusted host state. The logical ID stays stable for the same parent and step. Scope and input digests, the ancestor path, contract version and release protect the expected binding against accidental drift.
3. Before Resume, reload the trusted pin, check current authorization and rebuild the parent and input. A mismatch returns ErrConflict before the handler runs. A pin cannot authorize an operation. Never trust a client-supplied pin.

Use deterministic JSON inputs with exported fields. Omitted values and custom encoders affect identity. Do not retain raw inputs in logs. Treat pins as sensitive metadata.

Resume does not consume a pin or guarantee single execution. For external effects the host must serialize admission, persist receipts and reconcile ambiguous results. Existing applications retain their original operation IDs for already admitted work. The SDK does not translate or replace existing checkpoint formats.
