# Octopus — SchemaBio Core Go Framework

**Octopus** is the open-source, compile-time Go backend framework/SDK shared across SchemaBio bioinformatics product backends (such as [YiJian](https://github.com/SchemaBio/YiJian) for germline analysis and upcoming ZhiJi for somatic analysis).

> **Design Principle — Decoupled Code, Single Runtime Binary**
> Octopus is a **Go Module library**, not a standalone microservice. Each product imports `github.com/SchemaBio/Octopus/pkg/...` at compile time, registers its domain `app.Plugin`, and ships a single static Go binary (`CGO_ENABLED=0`) with full local PostgreSQL transactional consistency.

## Package Architecture

| Package | Responsibility |
|---|---|
| `pkg/app` | Unified application kernel (`App`), `Plugin` contract, explicit `CoreDeps`, CLI registry, and graceful HTTP server lifecycle |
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
| `pkg/llm` | SSRF-hardened OpenAI-compatible chat & streaming client |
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
