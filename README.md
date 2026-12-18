# Octopus — SchemaBio AI Native Core Go Framework

**Octopus** is the open-source, compile-time **AI Native** Go backend framework/SDK shared across SchemaBio bioinformatics product backends (such as [YiJian](https://github.com/SchemaBio/YiJian) for germline analysis and upcoming ZhiJi for somatic analysis).

> **Design Principle — Decoupled Code, Single Runtime Binary**
> Octopus is a **Go Module library**, not a standalone microservice. Each product imports `github.com/SchemaBio/Octopus/pkg/...` at compile time, registers its domain `app.Plugin`, and ships a single static Go binary (`CGO_ENABLED=0`) with full local PostgreSQL transactional consistency.

## Package Architecture

| Package | Responsibility |
|---|---|
| `pkg/app` | Unified application kernel (`App`), `Plugin` & optional `AIPlugin` contracts, explicit `CoreDeps` (with embedded `AI` runtime), CLI registry, and graceful HTTP server lifecycle |
| `pkg/resultengine` | Domain-agnostic Parquet query, 2-pass column-projected filtering/sorting, CSV export, and automatic-assessment preparation powered by `github.com/parquet-go/parquet-go` with pluggable `DomainProfile` |
| `pkg/taskengine` | Bounded execution queue, local process registry, durable CVM/Overlay outbox delivery (product-scoped), Sepiida status reconciliation, and `DomainHooks` |
| `pkg/coremodel` | Shared GORM core entities (`User`, `Project`, `Task`, `UploadJob`, `UploadFile`, `DataAsset`, `ExecutionOutbox`, `CVMSubmission`, `CVMCancellation`, `RetentionJob`, `BAMRetentionJob`, `OrganizationReset`) preserving in-place PostgreSQL schema compatibility |
| `pkg/overlay` | HMAC-SHA256 signed Cuttlefish/Squid control-plane client & DTOs with multi-product (`X-Product` / `product`) support |
| `pkg/sepiida` | MiniWDL telemetry & archive metadata HTTP client and DTOs |
| `pkg/storage` | AWS SDK v2 S3/COS object storage client with pluggable `RetentionGuard` and tenant key layout helpers |
| `pkg/upload` | Filename validation, reference genome normalization, and tenant upload key layout |
| `pkg/retention` | In-process request drain `Tracker`, explicit-DB `GORMStorageGuard`, and `DomainEraser` hooks |
| `pkg/auth` | HS256 JWT sessions, external signed identity tokens, password strength policies, and pluggable `PermissionSet` |
| `pkg/middleware` | Gin CORS, CSRF, rate limiting, request timeouts, research policy, and dependency-injected `JWTAuth` / `OrgResetGuard` |
| `pkg/users` | Explicit-`*gorm.DB` local user store, default admin bootstrap, and `UserPrincipalLookup` |
| `pkg/database` | Explicit `Open()` and ordered pre/post `Migrator` (zero global DB state) |
| `pkg/config` | Product-defaulted environment/secret-file config loader and release-mode startup validator |
| `pkg/llm` | Unified SSRF-hardened multi-protocol LLM layer (`openai_responses`, `openai_chat`, `anthropic_messages`), JSON Schema validation, streaming, capability probing, plus legacy `Client` compatibility |
| `pkg/ai/runtime` | Embeddable AI Native runtime facade wiring engines, encrypted PG/SQLite store, async queue, provider profiles, retrieval, usage reporting, and optional `/v2/*` HTTP sidecar adapter |
| `pkg/ai/agent` | Domain-agnostic bounded tool-calling agent loop with `ToolRegistry`, strict JSON / JSON Schema enforcement, domain review repair, and sanitized failure diagnostics |
| `pkg/ai/engine` | Pluggable fail-closed `Registry`, three-layer output contract (`agent_proposal` / `rule_engine_result` / `reviewer_decision`), golden-case validation, and Ed25519 approval verification (`package_digest` or `binary_hash`) |
| `pkg/ai/evidence` | Structured evidence snapshots with canonical v1/v2 SHA-256 hashing, server-side `SourcePolicy` evaluation, prompt-injection `Sanitizer`, `AliasMap` de-identification, and source verification |
| `pkg/ai/retrieval` | Rate-limited `Budget`, `SearchCoordinator`, and SSRF-hardened official NCBI `PubMedRetriever` with pluggable query builders & matchers |
| `pkg/ai/store` | Dual-dialect AES-256-GCM encrypted persistence (`DialectPostgres` `ai_*` tables + `DialectSQLite` SepiLens v2 `SEP2` compatibility), key rotation, and `MigrateSQLiteToStore` helper |
| `pkg/ai/workflow` | Lease-backed encrypted asynchronous queue with idempotency, crash recovery, baseline checkpointing, partial-failure preservation, and retention expiration |
| `pkg/ai/secure` / `ssrf` / `strictjson` / `outputlocale` | AES-256-GCM AEAD cipher, DNS-pinned SSRF guard, duplicate-key-rejecting JSON decoder, and structured output locale instructions |
| `pkg/pathsafe` | Symlink-safe filesystem containment helpers |
| `pkg/response` | Standardized JSON & pagination HTTP response helpers |

## Quick Start (Plugin Example)

See [`examples/minimal-plugin/main.go`](examples/minimal-plugin/main.go) for a complete minimal product backend wired on `pkg/app`.

## Development & Verification

```bash
go vet ./...
go test -count=1 ./...
CGO_ENABLED=0 go build ./pkg/... ./examples/...
```
