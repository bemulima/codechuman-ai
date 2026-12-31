# Compatibility and migration

## Version policy

The first tagged Go module is `github.com/bemulima/codechuman-ai@v0.1.0`. It targets Go 1.23 or newer. Pin a specific [Go module version](https://go.dev/doc/modules/version-numbers). A published tag stays fixed. Corrections ship under a new version, following the [Go module publishing guidance](https://go.dev/doc/modules/publishing).

| Surface | Policy for v0 |
| --- | --- |
| Exported Go APIs | Patch releases aim to preserve source compatibility. Minor releases may introduce breaking changes. Check the changelog and run your own tests before upgrading. |
| Manifests and flows | Keep one immutable definition per code and version. Publish a new version for a different definition. Strict parsers can reject malformed input even in a patch release. |
| Application releases | Pin the host policy, handler set and gateway behavior separately from the SDK. Bump the application release for behavior changes. Keep earlier releases available for accepted work. |
| Stored state and events | Version persisted formats. Describe required migrations or drain steps with the release. Preserve the reader for a format while it still has active work. |
| Examples and simulator | These are learning and verification tools. Their output is outside the runtime API compatibility promise. Pin the tool version if you parse its JSON. |

Code in `internal` is private. The SDK cannot establish whether an external owner completed a request without the owner's evidence. Application credentials, database configuration, policies and receipt retention stay with the host.

## Upgrade from v0.1.0

The v0.2.0 candidate adds optional APIs. Existing manifests, flows, checkpoint
records, event formats and SQL schemas require no conversion. Go 1.23 is still
the declared minimum. The module dependencies are unchanged.

Before publication use a separate checkout and run `go test ./...` and
`go run ./examples/delivery`. After the v0.2.0 tag is public, run the following
in a disposable copy of the consuming application.

```sh
go get github.com/bemulima/codechuman-ai@v0.2.0
go list -m -json github.com/bemulima/codechuman-ai
go mod verify
go test ./...
```

Check for v0.2.0 and an absent Replace field. Start with the existing
NewDependency constructor to retain immediate rejection. To allow waiting,
choose [NewWaitingDependency](resilience.md#wait-for-capacity) for one
repeatable read. Remove any host queue for that same slot before enabling
the SDK wait. Keep the existing deadline and compare successful reads,
timeouts, denials, queue latency and owner calls under equal load.

For [attempt budgets](budget.md), first compare counters against existing
receipts without making extra calls. Supply positive estimates, keep the host
responsible for legacy calls without estimates and avoid charging the same
request twice. A reservation is process-local and cannot replace a durable
owner receipt.

To roll back, route new work to the previous application build with its
original module files. Code importing budget or NewWaitingDependency must
also be rolled back before building against v0.1.0. Preserve pinned releases
and finish in-flight work under the original policy.

## Upgrade from the CAI-10 snapshot

The baseline is [3562bf8](https://github.com/bemulima/codechuman-ai/commit/3562bf8741a52f361f638b052239d2c6bcf3aca8), published as `v0.0.0-20261229194544-3562bf8741a5`. Version 0.1.0 adds documentation, the simulator and compatibility checks. It changes no existing runtime packages, SQL migrations, event payloads or module requirements. No data rewrite or migration rerun is needed from this baseline.

In the consuming application, first record the current dependency and verify the baseline tests. Check whether a local workspace or module replacement affects resolution. Use the same workspace policy in the build that will be deployed.

```sh
go list -m -json github.com/bemulima/codechuman-ai
go test ./...
go get github.com/bemulima/codechuman-ai@v0.1.0
go mod tidy
go mod verify
go list -m -json github.com/bemulima/codechuman-ai
go test ./...
```

Review `go.mod` and `go.sum` together. Confirm the selected version and check the `Replace` field. A local replacement can hide the version you intended to test. Do not remove unrelated workspace settings.

The [migration test](../examples/receipts/migration_test.go) starts from a [synthetic CAI-10 checkpoint and owner receipt](../examples/receipts/testdata/cai10.json). The original reply had been accepted when receipt lookup became unavailable. The test rejects a different release, verifies the original key and operation, and finishes with one receipt lookup. A subsequent replay observes completion. No new generation, read or submission runs. This fixture covers one pending acceptance. Test the states and adapters used by your application too.

```sh
go test -count=1 -run '^TestResumeCAI10$' ./examples/receipts
```

## Adopt one route in an existing service

1. Inventory the current operation name, input type, ownership checks, required sources, timeout, response shape and trace. Start with a repeatable read. Keep domain decisions, prompts and credentials in the application.
2. Build an adapter behind the existing interface. Compile a versioned flow and compare code, version, normalized digest, reply, errors, ordered transitions and callback counts with saved synthetic fixtures. Cover success, no result, a missing dependency, denial and cancellation.
3. Replay fixtures offline. Route each live request to one implementation only. Avoid shadow calls that would pay for a second generation, create a second order or submit a second reply.
4. Send a limited set of **new** executions through the SDK. Monitor per-source calls, timeout counts, pending receipt age and independently successful requests. Keep the original route available.
5. Exercise a restart, a stale approval and a withdrawal during retrieval before enabling those features. Apply only the schemas required for [your chosen components](integration.md#add-persistence-when-needed).

## Preserve work and roll back

- Keep the original tenant, run ID, actor, thread, subject, boundary, release, request revision and program bindings. Keep the exact retry policy for a saved recovery state. Route pending work to the version that understands it.
- Recheck access before resuming. Keep prior receipts, child pins, draft revisions and consent records. On `checkpoint.ErrUncertain`, reconcile with the authoritative owner. A missing receipt is insufficient proof that nothing happened.
- On `checkpoint.ErrConflict`, check the original binding. Creating a new run to bypass the conflict risks a second effect. An older host with an incompatible checkpoint format should finish its existing work through the original handler.
- Roll back routing for new work first. Restore the previously tested application build and module lock files together. Keep compatible workers for pending work and outbox records. Preserve erasure markers, revocations and delivery receipts through any restore. Reconcile queued changes before returning a restored search index to service.

See [checkpoint storage](checkpoints.md), [receipt recovery](resilience.md), [approval lifecycle](interrupts.md) and [memory withdrawal](memory.md#read-and-withdraw) for the individual contracts.
