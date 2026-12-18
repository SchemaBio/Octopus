# Octopus — SchemaBio AI Native 通用生信后端 Go 框架

**Octopus** 是 SchemaBio 开源生信产品后端共用的 **AI Native 编译期 Go 内核框架库**（被遗传病产品 `YiJian/server` 及后续体细胞产品 `ZhiJi/server` 编译期 `import` 引入）。

> **核心原则：代码解耦、运行合一**
> Octopus 是 Go Module 共享框架，**不作为独立微服务进程运行**。各产品线实现 `pkg/app.Plugin` 与领域扩展点，编译交付各自的单一静态二进制（`CGO_ENABLED=0`），保持本地 PostgreSQL 事务一致性与简洁部署。

## 核心包结构

| 包路径 | 核心职责 |
|---|---|
| `pkg/app` | 统一内核启动器（`App`）、`Plugin` 与可选 `AIPlugin` 插件接口、显式 `CoreDeps` 容器（含内嵌 `AI` 运行时）、CLI 子命令注册与优雅停机 HTTP Server |
| `pkg/resultengine` | 基于 `github.com/parquet-go/parquet-go` 的通用零反射 Parquet 查询/筛选/排序/CSV 导出引擎，支持 2-pass 列投影裁剪与可插拔 `DomainProfile` |
| `pkg/taskengine` | 通用任务执行队列、本地进程追踪、持久化 Outbox/CVM 投递（自动携带 `product`）、Sepiida 状态同步与 `DomainHooks` |
| `pkg/coremodel` | 跨产品复用的通用 GORM 模型（`User`、`Project`、`Task`、`Upload*`、`DataAsset`、`ExecutionOutbox`、`Retention*`、`OrganizationReset` 等），100% 兼容存量 PostgreSQL 表结构 |
| `pkg/overlay` | 带 HMAC-SHA256 签名与多产品维度（`product` / `X-Product`）的 Cuttlefish 控制面客户端 |
| `pkg/sepiida` | Sepiida MiniWDL 进度查询与归档元数据客户端 |
| `pkg/storage` | S3/COS 对象存储客户端、租户目录布局与可插拔 `RetentionGuard` 守卫 |
| `pkg/upload` | 上传文件名安全校验、参考基因组规范化与对象键生成 |
| `pkg/retention` | 进程内请求排空追踪器（`Tracker`）、显式 `*gorm.DB` 存储留存守卫与 `DomainEraser` 接口 |
| `pkg/auth` | JWT 会话签发、外部签名身份令牌校验、密码强度策略与可插拔权限集合（`PermissionSet`） |
| `pkg/middleware` | 零全局状态的 CORS、CSRF、限流、超时、ResearchPolicy、JWT/External Auth 与组织重置守卫中间件 |
| `pkg/users` | 显式 `*gorm.DB` 的社区版用户仓库与默认管理员引导服务 |
| `pkg/database` | 显式数据库连接初始化（`Open`）与前后置幂等迁移编排器（`Migrator`） |
| `pkg/config` | 支持产品默认值的环境变量/文件密钥加载与生产安全校验 |
| `pkg/llm` | 统一多协议 LLM 层（`openai_responses`、`openai_chat`、`anthropic_messages`）、JSON Schema 严格校验、流式输出、能力探测及既有 `Client` 兼容接口 |
| `pkg/ai/runtime` | 可内嵌 AI Native 运行时门面，整合引擎注册表、PG/SQLite 加密存储、异步队列、模型 Profile、定向检索、商业用量回调与可选 `/v2/*` HTTP Sidecar 适配层 |
| `pkg/ai/agent` | 领域无关的有界工具调用 Agent 执行框架（`ToolRegistry`、严格 JSON/Schema 校验、领域 Review 修复循环、脱敏失败诊断与 Token 统计） |
| `pkg/ai/engine` | 可插拔默认关闭（fail-closed）引擎注册表、三层输出契约（`agent_proposal` / `rule_engine_result` / `reviewer_decision`）、六类黄金案例校验与 Ed25519 审批验签（支持 `package_digest` / `binary_hash`） |
| `pkg/ai/evidence` | 结构化证据快照与 v1/v2 规范 SHA-256 完整性校验、服务端 `SourcePolicy` 鉴权、防提示词注入 `Sanitizer`、`AliasMap` 去标识化与来源核验 |
| `pkg/ai/retrieval` | 限速预算（`Budget`）、多源检索协调器（`SearchCoordinator`）与 SSRF 加固的官方 NCBI `PubMedRetriever` |
| `pkg/ai/store` | 双存储方言 AES-256-GCM 加密持久化（PostgreSQL `ai_*` 表 + 兼容 SepiLens v2 `SEP2` 格式的纯 Go SQLite）、主密钥原子轮换与 `MigrateSQLiteToStore` 幂等迁移工具 |
| `pkg/ai/workflow` | 带租约、幂等键、断点 Checkpoint、崩溃中断恢复、部分结果保底与留存过期清理的加密异步队列 |
| `pkg/ai/secure` / `ssrf` / `strictjson` / `outputlocale` | AES-256-GCM AEAD 加密、DNS 绑定 SSRF 守卫、防重复键严格 JSON 解码与结构化输出语言指令 |
| `pkg/pathsafe` | 抗符号链接逃逸的路径边界校验工具 |
| `pkg/response` | 统一 JSON 与分页响应辅助函数 |

## 最小插件示例

参考 [`examples/minimal-plugin/main.go`](examples/minimal-plugin/main.go)，展示如何在约 50 行代码内将新产品后端接入 Octopus 内核。

## 本地验证

```bash
go vet ./...
go test -count=1 ./...
CGO_ENABLED=0 go build ./pkg/... ./examples/...
```
