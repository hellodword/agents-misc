# Testing and Validation

Choose the lightest evidence that establishes the outcome. Add or extend a test when it can catch a concrete regression that existing checks would miss. The table suggests options for each boundary.

| Boundary                                       | Focused validation                       |
| ---------------------------------------------- | ---------------------------------------- |
| Pure logic or state machine                    | Unit test                                |
| Database, filesystem, HTTP, process, or FFI    | Integration test                         |
| API, config, CLI, protocol, or persisted state | Contract test                            |
| Generated artifact                             | Generator plus a consuming build or test |
| UI state or interaction                        | Component or widget test                 |
| Real-browser behavior or regression            | Project-owned browser E2E                |

## Choosing assertions

- Derive expectations independently of the implementation. Exercise state transitions, failures, and cross-layer invariants. Verify consumer-visible outcomes, following asynchronous operations from acceptance through completion. Distinguish recovery by a deadline from conditions that must hold throughout an interval. For operations with side effects, observe the outcome and leave retries to the product. Avoid assertions that echo the code, count their own loop, or infer expected files solely from the output.
- Allow ordinary additions to catalogs, documents, and registries. Check what consumers can find and use. Require counts, order, uniqueness, wording, or implementation details only when they carry meaning. Exact comparisons can protect a closed protocol, a fixed fixture, a resource budget, ownership, or a managed directory defined by an authoritative manifest.
- Separate a one-time deliverable from an enduring contract. For a new guide, opening its link can settle the task. Hardcoding today's page names or Markdown syntax would constrain future edits. If navigation has a maintained index, use that index to check reachability.
- Investigate failures against consumers, requirements, and configuration. Fix regressions. For an authorized contract change, update affected consumers and tests together. Where test edits are allowed, replace incidental assertions with checks of the behavior they protect. Remove redundant or ineffective assertions when no meaningful coverage is lost and briefly explain why at delivery.

## Running checks

- Use focused checks for feedback. Widen validation when shared contracts, build or CI wiring, dependency graphs, risk, or project requirements warrant it.
- Keep time deterministic and reproduce known races by controlling event order. Seed randomness, isolate temporary directories, and keep tests offline outside explicit integration scopes.
- For boundaries governed by payload size, framing, encoding density, pagination, MTU, or QR/barcode capacity, test with synthetic payloads at realistic upper-bound dimensions rather than toy strings.
- For Go code touching goroutines, channels, mutexes, atomics, shared maps/slices, concurrent handlers, timers, signals, or connection pools, run `go test -race` on the affected packages (reporting environment limits if the race detector is unavailable).
- For C/C++, unsafe Rust, FFI ABI boundaries, or untrusted binary/media parsers, run configured sanitizers (such as ASan/UBSan) and bounded fuzz or corpus checks when available.
- Verify layout geometry, theme contrast, and dense visual rendering in an available real viewport when UI presentation changes; run the `ai-visual-review` workflow only when explicitly requested by the user.
