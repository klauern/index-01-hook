# Health snapshot reader refactor

## Scope and dependency

PR #71 targets `main`. PR #70 merged into `main` at `45e027e7`.
PR #71 no longer requires the former parent branch.
The slice extracts ordered worker/provider, intake, and queue queries from `OperationalStatus`.
It preserves SQL, scan mappings, one clock snapshot, public signatures, error order, and zero output on failure.
The boundary inventory assigns the extracted reader to persistence. No architecture check is disabled.

## Code Health

The existing CodeScene MCP 1.5.20 configuration measured project-owned files with default rules.
`health.go` improved from 8.32 to 8.81. The new reader and regression files each score 10.
The [measurement record](code-health/2026-11-14-health-readers.json) contains source hashes and remaining findings.
Complex health reasons, duplicated worker writes, and the existing provider method signature remain separate work.
The regression tests cover query error order and invalid queue timestamps.
They also check for zero output on error, one clock read, and correct TypeSafe latency mapping.

## Validation

On December 6, 2026, `task validate-offline` passed in an isolated checkout of `0cae4baec8740191f1c182fcab387564f66cdc59`.
It ran these commands with live providers disabled and no private corpus:

- `go test -count=1 ./...`
- `go test -race -count=1 ./...`
- `go vet ./...`
- `task test`
- `task eval`
- `go build -o "$artifact_dir/index-01-hook" .`

The earlier local rerun did not record its revision or full command list. It is not evidence for these results.
The independent review found no change in SQL, scan mappings, error order, or clock use.
[Hosted CI run 47586312845](https://github.com/klauern/index-01-hook/actions/runs/47586312845) separately passed on the same PR head.
The local command did not contact live providers or run the container runtime test.

## Native stack verification (November 14, 2026)

On November 14, official github/gh-stack 0.2.1 created native stack #72 with PR-number-only linking.
At registration, the verified merge order was PR #70 followed by PR #71.
PR #70 targeted main at head 3e945fce766155f1bdace880adc65a40c2154456.
PR #71 initially targeted refactor/code-health-10-20261112. Its initial source head was 8ef178358b939673fd3dce73e3743e5dfa1a2b64.
GitHub stack metadata and both immediate-parent PR bases matched after registration.
No force push, rebase, merge, or unrelated stack change ran.
This section records the original stack setup, not the current merge requirements.
