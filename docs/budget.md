# Per-attempt budgets

Create an attempt for one logical unit of work. Share it across concurrent
calls in that attempt. The host chooses how to estimate tokens, authorize
data and classify receipts. Installing this package does not change agent
execution automatically.

```go
attempt, err := budget.New(budget.Limits{Calls: 4, Bytes: 2 << 20, Tokens: 32000})
if err != nil {
    return err
}
ticket, err := attempt.Reserve(1600, 800)
if err != nil {
    return err // Do not dispatch.
}
// Example values from a fresh response.
return attempt.Report(ticket, &budget.Usage{Input: 500, CachedInput: 100, Output: 90})
```

Reserve once before sending a POST. Use a positive serialized byte count and
a positive token estimate including expected output. Requests consume calls
and bytes even on cache hits. Choose exactly one settlement for each ticket.

| Evidence | Operation | Accounting |
| --- | --- | --- |
| Fresh usage | Report(ticket, usage) | Replace the estimate with input plus output. Cached input is already included in input. |
| Verified full response cache hit | CacheHit(ticket) | Release the reservation with no fresh tokens. |
| Usage missing or outcome uncertain | Report(ticket, nil) | Retain the estimate and increment Unknown. |
| Read an existing receipt | Replay() | Only increment the lookup counter. |

Invalid telemetry leaves the ticket pending. Correct it or explicitly report
unknown. Duplicate and foreign settlements return errors without side effects.
Snapshot.Reserved includes pending and unknown estimates. While actual usage plus
outstanding estimates fills the token cap, further reservations fail.
A cache hit or a smaller final charge can free capacity. Only actual usage
above the cap or a counter overflow permanently sets Exceeded. Counts saturate at the signed 64-bit maximum.
Estimates cannot cap a provider's actual generation. Enforce output limits
at the gateway too.

State is local to this process. Persist authoritative billing and idempotency
records separately. Never use a fresh attempt to bypass a durable retry limit.
