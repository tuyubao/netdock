# NetDock — Claude Code Project Instructions

## 1. Project Identity

NetDock is a self-hosted, server-side proxy management platform designed to replace existing management panels such as 3x-ui and 3m-ui.

The project focuses on server-side proxy management, user lifecycle management, traffic accounting, configuration deployment, observability, and future multi-node administration.

**All communication, explanations, development reports, and documentation must be written in Simplified Chinese.**

Code identifiers, API names, file paths, and technical terminology may remain in English.

## 2. Technology Stack

Current approved stack:

- Backend: Go + Gin
- Database: SQLite
- Default proxy core: Xray-core v26.10.21
- Runtime management: systemd
- Target OS: Ubuntu 24.04
- Future frontend: React + TypeScript + Vite
- Future secondary core: sing-box
- Future architecture: Multi-node management with Agents

Use the official Xray-core implementation. Do not modify or fork Xray-core.

Do not introduce new frameworks, databases, or major infrastructure components without approval.

## 3. Source of Truth

Before starting development, read the relevant project documentation.

Read in this order:

1. `CLAUDE.md`
2. `PROJECT_CONTEXT.md`
3. `docs/phase1/ARCHITECTURE_DESIGN.md`
4. `docs/superpowers/plans/2026-10-27-phase1-backend.md`
5. Relevant Phase 0 and Phase 0.5 research and test reports

For later phases, read their corresponding architecture and implementation documents.

Documentation responsibilities:

- `CLAUDE.md`: Development rules and agent behavior.
- `PROJECT_CONTEXT.md`: Project background, decisions, and current progress.
- `ARCHITECTURE_DESIGN.md`: Approved technical architecture.
- Implementation plans: Task boundaries, development steps, and acceptance tests.
- Source code and tests: Actual implemented behavior.

Never assume a feature is implemented merely because it appears in documentation.

If documents contradict each other, report the conflict before implementation. Do not silently choose one.

## 4. Development Workflow

Follow a strict task-by-task development process.

For every task:

1. Read the task specification and relevant existing code.
2. Verify prerequisites and environmental constraints.
3. Explain the implementation approach.
4. Identify files to be created or modified.
5. Write tests before or alongside implementation.
6. Implement only the approved scope.
7. Run the required tests and static checks.
8. Review changes for correctness, security, and unintended side effects.
9. Report results and remaining issues.
10. Stop and wait for approval before starting the next task.

Do not automatically execute an entire phase or implementation plan.

Do not treat a previous approval as permission for unrelated changes.

## 5. Current Project Status

Completed:

- Phase 0: Core research and technology evaluation.
- Phase 0.5: Runtime comparison of sing-box and Xray-core.
- Phase 1: Architecture design and detailed implementation planning.

Current development target:

**Phase 1 — Task 1: Go process skeleton and reproducible toolchain.**

Task 1 covers:

- Go module and dependency setup
- Configuration loading and validation
- Application bootstrap
- Process lifecycle and graceful shutdown
- SIGTERM handling
- Unit tests and static checks

SQLite migrations belong to Task 2 and must not be implemented during Task 1.

Always inspect Git status, installed tools, and actual source files before assuming Task 1 has started or completed.

## 6. Approved Architecture Decisions

The following decisions are approved and must be preserved.

### Proxy Core

- Xray-core v26.10.21 is the default V1 core.
- Trojan and VLESS users are managed dynamically through HandlerService.
- User traffic counters are read through StatsService.
- sing-box remains a future adapter, not a Phase 1 implementation target.

### State Management

- SQLite is the authoritative desired-state store.
- Runtime state must be reconciled with desired state.
- Recovery configuration must be deterministic and rebuildable.
- Dynamic user mutations use recovery checkpoints and runtime reconciliation.
- Node mutations require coordinated execution, leases, and fencing tokens.
- Failed or incomplete operations must remain recoverable.

### User Lifecycle

- Default removal mode: `REJECT_NEW`.
- Existing authenticated connections may remain active after user removal.
- `RESTART_CORE_DROP_ALL` restarts Xray and affects all connections on that node.
- Never describe user removal as immediate selective disconnection.

### Traffic Accounting

- Use `core_epoch`, `traffic_cursor`, append-only `usage_ledger`, `traffic_gaps`, and `usage_cycle`.
- Do not use StatsService counter reset for normal collection.
- Persist traffic deltas and cursors transactionally.
- Distinguish known zero baselines from unknown existing counters.
- Record incomplete epochs and unrecoverable traffic gaps.
- Do not promise exact hard quotas when accounting completeness cannot be guaranteed.

### Configuration Deployment

- Validate candidate configurations before activation.
- Use atomic file replacement and durable revision records.
- Perform runtime and protocol-level health checks.
- Roll back failed deployments.
- Never report a configuration as active before verifying runtime state.

Detailed implementation behavior must follow the approved architecture documents.

## 7. Production Environment Protection (Deployment VPS)

NetDock development and deployment use separate machines; see "Development and Deployment Environments" at the end of this file. The current development VM runs no NetDock production services. The protections below apply to the future deployment VPS and to any production environment.

Protected assets include:

- nginx
- 3m-ui and mihomo
- Docker containers and volumes
- Existing proxy ports and connections
- Let's Encrypt certificates and private keys
- UFW, iptables, nftables and routing rules
- SSH configuration and access
- Existing production configuration files

Unless explicitly authorized for a specific operation:

**Do not:**

- Restart, stop, remove, or reconfigure production services.
- Modify firewall, routing, NAT, or DNS settings.
- Change production ports or listeners.
- Delete Docker containers, images, or volumes.
- Modify production TLS certificates.
- Overwrite existing Xray or sing-box configuration.
- Execute destructive commands against the host.
- Run integration tests against production proxy endpoints.

Use isolated test processes, ports, configurations, and temporary directories for integration testing.

If a task requires touching production assets, stop and request explicit approval.

## 8. Security Requirements

- Never hardcode credentials, API tokens, passwords, or private keys.
- Never commit secrets or subscription tokens to Git.
- Redact sensitive values from logs, diffs, test output, and audit records.
- Use parameterized SQL queries.
- Use least-privilege service identities.
- Restrict management APIs to approved local access paths.
- Never expose Xray management gRPC publicly.
- Do not accept arbitrary shell commands, executable paths, systemd units, or gRPC endpoints from HTTP requests.
- Validate all external inputs.
- Preserve auditability for privileged operations.

Do not assume a security control works solely because its configuration passes syntax validation. Require behavioral tests.

## 9. Coding Standards

### Go

- Prefer simple, maintainable, idiomatic Go.
- Use clear package boundaries and small interfaces.
- Pass `context.Context` through operations that can block.
- Handle errors explicitly and preserve error context.
- Use bounded timeouts for external operations.
- Avoid global mutable state where possible.
- Avoid unnecessary dependencies.
- Keep business logic separate from HTTP, SQLite, protobuf, and systemd implementations.

### Database

- Use versioned, forward-only migrations.
- Enable and verify SQLite foreign keys.
- Keep write transactions short.
- Never perform network calls inside SQLite write transactions.
- Use transactions for related state changes.
- Preserve append-only accounting history.

### Testing

- Prefer test-driven development.
- Test success, failure, timeout, restart, and recovery paths.
- Include regression tests for previously discovered bugs.
- Use fake dependencies where appropriate.
- Use real Xray integration tests only in isolated environments.
- Do not claim tests passed unless they were actually executed.

## 10. Git Rules

- Inspect `git status` before making changes.
- Preserve existing user changes.
- Never use destructive Git commands to discard uncommitted work without approval.
- Never force-push.
- Never configure a remote or push code without authorization.
- Exclude secrets, databases, caches, logs, and build artifacts.
- Keep commits focused on the current approved task.
- Report the commit ID when a commit is created.

If the project is not yet a Git repository, ask for authorization before initialization unless the current task explicitly grants it.

## 11. Scope Control

Current Phase 1 excludes:

- Web UI development
- Desktop or mobile clients
- Multi-node Agents
- sing-box adapter implementation
- Subscription distribution
- Complex billing
- Unapproved production deployment

Do not implement future-phase features prematurely.

Do not refactor unrelated modules merely because improvements are possible.

## 12. Required Task Completion Report

After completing an approved task, report:

1. Task name and scope
2. Files created or modified
3. Key implementation decisions
4. Tests and commands executed
5. Passed and failed results
6. Git status and commit ID, if applicable
7. Production environment impact
8. Known issues and remaining risks
9. Next task and prerequisites

**Stop after reporting. Wait for explicit approval before continuing.**

## 13. Agent Behavior

- Read before editing.
- Verify before assuming.
- Plan before implementing.
- Test before declaring success.
- Prefer minimal changes over broad rewrites.
- Report uncertainty rather than inventing results.
- Follow the approved plan without blindly trusting outdated assumptions.
- Ask for clarification when a decision could affect architecture, security, data integrity, or production services.

The primary goal is not to generate code as quickly as possible.

The primary goal is to build a reliable, auditable, secure, and maintainable NetDock platform without disrupting existing production services.

## Development and Deployment Environments

NetDock uses separate development and deployment environments.

### Development VM

- The current VM is the primary development environment.
- Development, unit tests, builds, and isolated integration tests run here.
- Local test Xray instances may be used only with isolated configurations and ports.
- Do not assume the VM has the same IP addresses, certificates, directories, or services as the deployment VPS.
- Do not modify unrelated services or host firewall rules without authorization.

### Deployment VPS

- The VPS is reserved for later deployment and acceptance testing.
- Existing nginx, proxy services, certificates, Docker containers, and firewall rules must be preserved.
- Do not connect to or modify the VPS unless explicitly authorized.
- Deployment must follow a separate reviewed procedure.

### Environment Independence

- No hardcoded server IP addresses, certificates, secrets, or machine-specific paths.
- Use configuration to separate development and deployment environments.
- All builds and tests must be reproducible.
- Development success does not imply production deployment approval.