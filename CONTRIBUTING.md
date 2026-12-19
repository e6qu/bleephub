# Contributing

Bleephub reimplements GitHub's server-side REST + GraphQL surface. Most changes
move a parity finding in `BUGS.md` from `open` to `fixed`, or add coverage for a
surface CI already gates. This document describes their workflow.

## Building

The server embeds the built web UI, so a full binary needs both halves:

```bash
cd web && bun install --frozen-lockfile && bun run build
cd ..  && make build
```

The first command writes the built UI to `web/dist/`; `make build` then produces `./bleephub-server` with that `dist/` embedded.

`make build` compiles with `CGO_ENABLED=0 GOWORK=off`. To type-check the whole
Go tree without producing the binary — the fastest inner loop — use:

```bash
GOWORK=off go build ./...
```

`GOWORK=off` is deliberate: the repository holds several nested modules
(`sdk-tests`, `terraform/wake`, `test/terraform-sockerless`), and an active
workspace pulls them in unintentionally.

For UI work, `cd web && bun run dev` serves Vite with HMR on `:5173`; rerun
`make build` to refresh the server's embedded copy.

## Running the tests

```bash
make test
```

`make test` runs `GOWORK=off go test -tags noui -count=1 ./...` over the root module.

The nested modules are separate `go test` targets and do not run from the root
module. CI builds and vets each, and runs the `sdk-tests` go-github conformance
suite and the `terraform/wake` controller tests.

## CI gates a pull request must satisfy

CI (`.github/workflows/ci.yml`) must be green before merge. The gates:

- **Formatting** — `gofmt -l .` must report nothing (the `web/` tree is exempt).
- **Vet** — `go vet ./...` and `go vet -tags noui ./...` (both build tags).
- **Static analysis** — `staticcheck` and `gosec` in every Go module, plus
  `govulncheck` for reachable vulnerabilities.
- **Dead code and clones** — `scripts/deadcode.sh` (unreachable functions) and
  `scripts/dupl.sh` (copy-pasted Go); `scripts/jscpd.sh` for TypeScript.
- **Full race suite** — `go test -race -tags noui ./...` with a coverage floor
  enforced by `scripts/check-go-coverage.sh`, plus a fuzz burst over every
  discovered target (`scripts/fuzz.sh`).
- **Git storage models and proofs** — TLC checks bounded safety models and
  expected counterexamples. Lean audits proof dependencies and checks a recovery
  trace emitted by the Go Gitstore suite.
- **Findings ledger** — `scripts/check-bugs-ledger.sh` validates `BUGS.md`, and
  `scripts/parity_inventory.py --check` regenerates the parity inventory and
  fails on any drift between the ledger, the routes, and the recorded counts.
- **Drift checks** — the vendored GitHub OpenAPI description and GraphQL schema
  must match upstream (`scripts/check-github-openapi-drift.sh`,
  `scripts/check-github-graphql-schema-drift.sh`), and tests must not introduce
  new wall-clock dependencies (`scripts/check-test-clock-dependencies.py`).
- **Web** — `bun run typecheck`, `bun run test:coverage`, `bun run build`,
  `scripts/knip.sh` (dead TypeScript exports), and `bun audit`.
- **Workflows, shell, and supply chain** — `actionlint`, `shellcheck`,
  `zizmor`, `semgrep`, and `trivy`; a dependency-age quarantine window across
  every ecosystem.
- **Compatibility suites** — `make gh-test` (the official `gh` CLI against a
  live instance), the browser end-to-end suite, the Shauth SSO contract, the
  release images, and the Terraform module.

Documentation-only changes (files under `docs/`, and `README.md`, `RELEASING.md`,
`SECURITY.md`, `THIRD-PARTY-NOTICES.md`, `LICENSE`) skip the pipeline by design.
Any change to code, config, specs, workflows, or `BUGS.md` runs everything.

## Formal verification

Use formal checks for decisions whose failure could lose durable data or
prevent recovery. Start with a required property, such as a cold reader
finding every object named by the current manifest after an interrupted
write or cleanup. State it separately from the conditions that allow a write,
retirement, or deletion to proceed. A model that checks the property only
because its transition relation already requires it gives little coverage of
the implementation. [Lamport’s guide to writing TLA+ specifications](https://lamport.org/tla/high-level-view.html)

### Run the checks

```bash
bash gitstore/formal/check.sh /path/to/tla2tools.jar
```

This command uses Java with [TLC 1.7.4](https://github.com/tlaplus/tlaplus/releases/tag/v1.7.4),
the Go version from [go.mod](go.mod), and Lean through
[Elan](https://github.com/leanprover/elan/releases/tag/v4.5.0). The
[toolchain file](gitstore/formal/lean-toolchain) selects Lean 4.28.0.
The [Git storage models and proofs job](.github/workflows/ci.yml) verifies
the installer and TLC digests, then runs this same command. Its test fixture
is small and uses a fake bucket. Keep the large-repository tests on GitHub
runners. Temporary traces, model states, and Lean build files go in a
temporary directory.

The full check runs TLC against the supported models and expects the named
invariant failures from the historical variants. It then runs
`TestStorageRecoveryTrace` against the real Go repository code. The test
captures successful object writes, manifest writes, and deletions at the
bucket interface. It also checks cold reads after an accepted write loses its
response and after reclamation stops between two deletes. Lean replays the
observed operations, checks that all published pack files, sidecars, and
reference snapshots exist at each step, and audits the proof dependencies.
[Go fault-injection test](gitstore/recovery_test.go) · [Lean replay and proofs](gitstore/formal/StorageSafety.lean) · [Axiom audit](gitstore/formal/Audit.lean)

For a focused edit, run just the TLC models or the Go recovery test:

```bash
bash gitstore/formal/check-tlc.sh /path/to/tla2tools.jar
GOWORK=off go -C gitstore test -run '^TestStorageRecoveryTrace$' -count=1 .
```

Set `BLEEPHUB_STORAGE_TRACE` to an absolute output path to retain the Go trace
for inspection. With the pinned Lean toolchain installed, replay it from
`gitstore/formal`:

```bash
lean -DwarningAsError=true --run StorageSafety.lean /path/to/recovery-trace.json
```

### Write or change a model, proof, and implementation together

1. **Write the externally observable property first.** Name the durable data,
   the reader or recovery operation, the point at which the guarantee starts,
   and what the system may lose before that point. Identify which failure
   should break the property. A useful negative case can be a previously
   observed failure or an intentional mutation that drops a necessary guard.
2. **List assumptions beside the claim.** Record the store and concurrency
   contract, any uniqueness or arithmetic assumptions, and the behavior under
   errors, crashes, retries, and shutdown. List TLC constants, state bounds,
   and any fairness, deadlock, or state constraints. For a liveness claim,
   state which workers, requests, or retries must eventually run and why.
   Explain any weakening of an assumption or removal of a transition in the PR.
   [Gitstore assumptions and source mapping](gitstore/formal/README.md)
3. **Map the TLA+ actions to real observation points.** Add or update the
   corresponding Go function and deterministic test in the mapping. A storage
   acknowledgement and the durable effect it reports can occur separately.
   Model them separately when retries depend on the distinction. Let TLC
   explore legal reorderings, partial work, and restart. Keep an invalid
   variant that fails the named property so a syntax error or a smaller state
   space cannot stand in for the expected counterexample. Register new model
   and configuration pairs in [check-tlc.sh](gitstore/formal/check-tlc.sh).
4. **Review the Lean statement and its definitions before the proof.** Check
   that the hypotheses can hold in reachable cases and that they supply
   environmental facts. Check that the conclusion follows from the modeled
   operations. `#print axioms StorageSafety.verifySound` reports transitive
   proof dependencies. The CI audit imports the completed module, requires
   the named theorems, applies them to independently written expected
   statements, rejects project axioms, and permits only the explicitly
   documented foundational dependencies. `sorryAx`, custom axioms, and
   native-evaluation axioms fail. Review any change to the audit, dependencies,
   theorem types, or executable checker as a change to the guarantee.
   [Lean’s proof validation guide](https://lean-lang.org/doc/reference/latest/ValidatingProofs/) · [Lean community guide to proof assumptions](https://leanprover-community.github.io/did_you_prove_it.html)
5. **Exercise the actual implementation at the boundary.** Extend the Go
   recovery test when a change affects publication, reclamation, or retry.
   Keep the trace recorder at the bucket boundary and assert observable
   recovery through a newly opened handle. Test that the checker rejects a bad
   prefix even if later operations repair it. Review which successful
   operations are visible and how they map to model actions. Run the full
   formal check and the ordinary Go integration and race suites.

### Research and AI-assisted changes

Use AI to draft schedules, suggest invariants, explain counterexamples, and
propose proof steps. Keep the required behavior in a reviewed statement and
require a reproducible failure on the implementation for any reported bug.
A green proof of a weaker property can survive even when Go loses data. Look
for missing failure transitions, conclusions copied into hypotheses, weaker
definitions of a live artifact, and tests that call a second copy of the
production predicate. Hacker News discussions of the GenAI TLA+ challenge and
of reverse-engineering specifications both raise the question of whether an
AI-produced abstraction captures the intended system. Treat the discussions
as practitioner perspectives. [GenAI TLA+ challenge discussion](https://news.ycombinator.com/item?id=43907850) · [Discussion on modeling real systems](https://news.ycombinator.com/item?id=48065254)

- Research on generating TLA+ from natural language distinguishes semantic
  evaluation from getting a model through the tooling. Specular uses
  AI-generated models and turns reported violations into tests on real code.
  Use these as reasons to review the intended behavior independently and to
  replay failures at the Go boundary. [TLA+ generation evaluation](https://arxiv.org/abs/2606.05792) · [Specular](https://arxiv.org/abs/2607.25333)
- The vericoding benchmark studies generation from formal specifications
  with independently checkable proof obligations. It is evidence about
  well-defined tasks, with no direct measurement of Bleephub’s correctness.
  Lock down the theorem statement, failure cases, and trusted dependencies
  while iterating on a proof. [Vericoding benchmark](https://arxiv.org/abs/2509.22908) · [Lean proof validation](https://lean-lang.org/doc/reference/latest/ValidatingProofs/)
- Published TLA+ trace validation checks real execution traces against a
  model by constraining TLC's search. ShardStore combines reference models
  with crash and concurrency tests. Bleephub uses a small Go recovery trace,
  a Lean checker for its publication invariant, and separate TLC schedule
  exploration. Its recorded runs provide implementation evidence. Claims
  of refinement of arbitrary Go executions would require a model of Go and
  the drivers or a verified translation and simulation argument. Aeneas is
  an example of a language-specific translation approach for Rust.
  [TLA+ trace validation](https://arxiv.org/abs/2404.16075) · [ShardStore at SOSP](https://www.amazon.science/publications/using-lightweight-formal-methods-to-validate-a-key-value-storage-node-in-amazon-s3) · [Aeneas](https://arxiv.org/abs/2206.07185)

## The `BUGS.md` findings ledger

`BUGS.md` is the human-editable defect ledger and the source of truth for parity
findings. Each row carries an ID, a severity (`B` blocker, `M` major, `m`
minor), a location, a one-sentence claim, and a status (`open`, `partial`,
`fixed`, `deferred`, or `false-positive`). The same parser that regenerates the parity inventory
checks its totals and status vocabulary, so a row that loses a column or reuses
an ID fails CI.

By convention, ledger IDs never appear in source or comments — a fix's reasoning
belongs in its commit message, not next to the code.

## Pull requests

- Carry the *why* in the commit message: history recovers a change's reasoning,
  not a separate changelog.
- When a change closes a `BUGS.md` finding, update its row to `fixed` in the
  same pull request.
- Do not grow a parity allowlist (for example the OpenAPI violation allowlist)
  without saying why — a wider allowlist is a parity regression.

## Documentation and terminology

Prose in `docs/`, `README.md`, and this file favours plain language but uses
common technical acronyms as-is. Spelling them out is noise, not clarity —
write "GitHub's REST API", never "GitHub's Representational State Transfer
Application Programming Interface".

The following are established terms and **allowed acronyms**: never expand them,
and a docs review should not flag them.

> API, REST, GraphQL, gRPC, CLI, UI, SPA, SDK, CI, CD, SSO, OIDC, OAuth, JWT,
> JWKS, PKCE, SAML, SCIM, PAT, RBAC, ACL, CSRF, XSS, SSRF, TLS, mTLS, HTTP,
> HTTPS, URL, URI, DNS, IP, TCP, UDP, CIDR, NAT, VPC, SG, S3, KMS, ECS, EFS,
> ECR, IAM, AWS, GCP, OTEL, SHA, HMAC, KDF, ID, UUID, JSON, YAML, HCL, HTML,
> CSS, TS, DOM, CRUD, TTL, TOCTOU, FD, GC, DTO, ORM, DB, SQL, gofmt, gh.

Expand a bleephub-specific or genuinely uncommon abbreviation on first use;
everything above is common enough that expansion only hurts.

## Security

Do not open a public issue for anything that discloses or bypasses a credential.
See [`SECURITY.md`](SECURITY.md) for private reporting.
