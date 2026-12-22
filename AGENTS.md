# OpenGMP-Next repository guide

This guide applies across the repository. Read the relevant code and tests before editing. Keep changes focused on the requested behavior and preserve existing interfaces unless the task changes their contract.

## Repository layout

- `go.mod` defines the Go toolchain and dependencies for this single-module monorepo.
- `cmd/platform` is the Platform Service entry point. Its Go and Gin implementation lives in `internal/platform/`. Authentication, local user management, and private project management are implemented there.
- `cmd/task` and `cmd/compute` are service skeletons. Trusted callers use `internal/compute/access` for delivery and `internal/compute/runtime` for local execution and recovery. Keep project metadata in the Platform Service.
- `migrations/` contains PostgreSQL migrations and the fresh schema baseline. Use [scripts/migrate](scripts/migrate) for the verified source version. `compose.yaml` provides PostgreSQL and Redis for local development.
- `test/unit/` contains unit tests by module. `test/integration/platform/` contains Platform HTTP integration tests and the Mock OIDC fixture.
- `api/openapi/` contains the HTTP API contract. Update the OpenAPI description and the interface document when an endpoint or response changes. [Interface documentation](接口文档.md)

## Go style and engineering practices

- Use idiomatic Go and run `gofmt` on changed Go files. Prefer clear names, simple control flow, and existing helpers that preserve the behavior callers rely on. [Go Style Guide](docs/standards/guide.md)
- Consult the detailed decisions for naming, imports, error handling, commentary, and tests. Use the best practices when choosing among valid implementations. [Go Style Decisions](docs/standards/decisions.md) · [Go Style Best Practices](docs/standards/best-practices.md)
- Keep each change small enough to review as a unit. Review behavior, failure paths, tests, comments, and affected documentation. Describe what changed, why, and how it was verified. [Engineering practices](docs/standards/eng-practices/README.md) · [Code review guide](docs/standards/eng-practices/review/index.md)

## Code comments

- Write code comments in clear Simplified Chinese. Keep Go identifiers, protocol names, and technical terms in their established form. The repository's comment language applies when a referenced guide uses a different default.
- Give each Go package one package comment immediately above its `package` declaration. Start library package comments with `Package <name>`. Describe the command in a `main` package.
- Document exported declarations in full Chinese sentences beginning with the declared name. Put the comment immediately above the declaration so it appears in Go documentation and editors.
- For public functions and types, describe the contract callers rely on. Include non-obvious defaults, error conditions, side effects, concurrency guarantees, or context behavior when they affect use.
- Put implementation comments next to the decision they explain. State the reason or invariant for a transaction boundary, authorization check, concurrency safeguard, or compatibility constraint. Let names and straightforward code convey routine control flow.
- Use Chinese punctuation in sentences and wrap long comments for readability. Review adjacent comments when changing the code they describe and remove stale comments.

```go
// CurrentUser 返回当前请求中已通过认证的本地用户。
// 第二个返回值表示请求上下文是否包含该用户。
```

```go
// 总数和当前页使用同一数据库快照，避免并发写入导致两次查询的结果不一致。
```

[Go commentary conventions](docs/standards/decisions.md#commentary) · [Go documentation conventions](docs/standards/best-practices.md#documentation-conventions) · [Reviewing comments](docs/standards/eng-practices/review/reviewer/looking-for.md#comments)

## Platform invariants

- Keep request parsing and response handling in HTTP handlers, business rules in the owning module, and SQL in storage code. Reuse the shared pgx connection pool and existing error responses.
- Use the existing OIDC, Redis session, and authentication middleware for protected routes. Use the authenticated local user UUID for ownership. Route authenticated writes through the existing Origin and CSRF checks.
- Use parameterized SQL. Include ownership and active-record predicates in private project reads and mutations. Keep PATCH updates atomic and preserve the soft-delete behavior.
- Apply schema changes through scripts/migrate with fresh, 6 or 7 as appropriate. Follow the local setup instructions for running migrations and configuring dependencies. Keep credentials, cookies, session IDs, and CSRF tokens out of code and logs. [Local development](README.md)

## Tests and verification

- Place new Go test files under `test/`. Use `test/unit/<module>/` for independent tests and `test/integration/<service>/` for service integration tests. Prefer the normal HTTP or package entry points.
- Start with the tests for the affected behavior. Run broader tests and `go vet` for Go code changes. Include race detection when changing concurrent code or shared state.

```sh
go test ./test/unit/...
go test ./...
go vet ./...
go test -race ./...
```

- Set `TEST_DATABASE_URL` and `TEST_REDIS_ADDR` to run the integration suite. Set `TEST_REDIS_PASSWORD` if required. Use isolated instances and a PostgreSQL account that can create test schemas. The suite applies migrations and uses Mock OIDC. When both connection variables are unset, database-backed tests skip. See [test modes](README.md#测试) for scripts/test unit, platform, compute and full, and the separate scripts/test-delivery-restore drill.

```sh
go test -count=1 -v ./test/integration/...
```

- Report which checks ran, which passed, and which were skipped or blocked. For documentation-only changes, check the referenced paths, commands, and Markdown diff.

## 项目知识检索与维护

- 涉及需求、架构或实现边界时，先读[知识索引](docs/knowledge/README.md)，按需查相关条目并注明来源。可用 [project-knowledge](.agents/skills/project-knowledge/SKILL.md) 辅助检索。
- grill-me 和 grill-with-docs 提问前先检索已有结论。每轮只问一个影响当前任务的关键问题。已确定、可按现有约束或合理工程默认值处理的事项无需再问。跳过无关模块和未来阶段，具备设计与实现条件时主动结束追问。
- 将用户确认的重要知识和决策按索引规则写回对应文档。只读任务仅列出更新建议。区分事实、实现、规划和推测，冲突保留双方依据。
