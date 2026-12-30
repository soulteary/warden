# Changelog

本项目变更记录遵循 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)，
版本号遵循 [语义化版本](https://semver.org/lang/zh-CN/)。

## 维护流程

- 每次改动在 `Unreleased` 段落记录，按 `Added` / `Changed` / `Fixed` / `Security` / `Removed` 分类。
- 发布时（打 `vX.Y.Z` tag，触发 `.github/workflows/release.yml`）：
  1. 将 `Unreleased` 内容移动到新版本段落并标注日期；
  2. 重新建立空的 `Unreleased` 段落；
  3. 提交后再打 tag。
- Release 说明会引用本文件；请保持条目简洁、面向使用者。

## [Unreleased]

## [1.9.6] - 2026-12-30

Warden updates the shared Go modules used for caching, parsing, request handling and telemetry. The snapshot and replica integration jobs now run against Redis 8.12.2. [Dependency changes](docs/releases/v1.9.6.md)

## [1.9.3] - 2026-12-05

Warden now builds with the latest patch releases of its request handling, caching, audit, and telemetry modules. [Dependency changes](docs/releases/v1.9.3.md)

## [1.9.2] - 2026-11-26

### Dependencies

- `github.com/soulteary/health-kit/v4`: `v4.0.9` → `v4.0.10`.
- `github.com/soulteary/metrics-kit/v3`: `v3.0.7` → `v3.0.8`.
- `github.com/soulteary/middleware-kit/v3`: `v3.0.7` → `v3.0.8`.
- `github.com/soulteary/i18n-kit/v4`: `v4.0.7` → `v4.0.8`.
- `github.com/soulteary/logger-kit/v3`: `v3.0.7` → `v3.0.8`.
- `github.com/soulteary/version-kit/v4`: `v4.0.6` → `v4.0.7`.

The service API, configuration keys and persisted record formats are unchanged by this dependency refresh. Go remains 1.27.4. middleware-kit v3.0.8 includes the Fiber rate-limit key ownership fix; request-buffer reuse no longer changes retained limiter keys. This does not change the net/http adapter API.

See [upgrade and rollback notes](docs/releases/v1.9.2.md).

## [1.9.1] - 2026-11-16

### Fixed

- SDK: a rate-limited response (HTTP 429) is logged by `CheckUserInList` with
  `code=RATE_LIMITED` instead of `code=UNKNOWN`. Only the text passed to the
  optional `Logger` changes; error codes and return values are the same.

See [release notes](docs/releases/v1.9.1.md) for upgrade and rollback.

## [1.9.0] - 2026-11-16

### Added

- SDK: `warden.Error` has a `StatusCode` field with the HTTP status of the
  Warden response that the error reports (0 when there was none). Error codes
  are unchanged; a 403 keeps `REQUEST_FAILED` and can be recognized with
  `StatusCode == 403`.

See [release notes](docs/releases/v1.9.0.md) for upgrade and rollback.

## [1.8.0] - 2026-11-15

### Added

- SDK: `Options.RequireHTTPS` (`WithRequireHTTPS`). When set, `NewClient`
  refuses a plain-HTTP `BaseURL` to a host other than the local machine if an
  API key would be sent to it. It is off by default.
- `TRUSTED_PROXY_IPS=none` (case-insensitive, the only entry): no peer is
  trusted, `X-Forwarded-For` and `X-Real-IP` are ignored and the client address
  is always the TCP peer. `none` combined with other entries stops startup.
- `RATE_LIMIT_AUTHENTICATED` and `rate_limit.authenticated_rate` (default 600):
  requests per `RATE_LIMIT_WINDOW` for one credential. The environment variable
  overrides the configuration file; a value below 1 or a non-integer stops
  startup.
- `Retry-After` on every 429 response: the seconds, rounded up, until the
  limiter accepts another request.
- SDK: `CheckUserInListWithError`, `Lookup`, and the error code `RATE_LIMITED`
  with `Error.RetryAfter`. `NewClient` no longer modifies the caller's
  transport.
- Startup warning outside production when no service credential is configured.
- Startup warnings for a refresh interval below five seconds and for
  configuration-file keys that are parsed but not applied.

### Changed

- Rate limiting is split by authentication result. Authenticated requests are
  counted per credential (an HMAC key ID, an mTLS client certificate, or the
  API key together with the client address) against
  `RATE_LIMIT_AUTHENTICATED` and no longer consume the per-IP budget. Requests that fail authentication, anonymous `/metrics`
  requests and unknown paths are still counted per client IP against
  `RATE_LIMIT`, and an address without budget still receives 429 before its
  credential is evaluated, valid or not.
  Upgrade effect: a gateway behind one address is now limited to 600 requests
  per minute per credential, not 60 per address. Callers of the shared
  `API_KEY` get 600 per minute per client address, where each address had 60.
  An HMAC key ID or a client certificate has one budget across all the
  addresses that use it.
- The `warden_rate_limit_hits_total` metric reports the new limit under
  `scope="credential"`; `scope="ip"` keeps its meaning.
- Warn at startup in every environment when `TRUSTED_PROXY_IPS` is empty. The
  warning states that forwarded addresses are trusted from any private or
  loopback peer. It replaces the warning that was logged only when
  `IP_WHITELIST` was set. The behaviour with an empty value is unchanged in
  this release; a later release will stop trusting forwarded headers when the
  variable is empty. Set it to the proxy addresses or to `none` now.
- `CONFIG` no longer defaults to `http://localhost:8080/data.json`.
  `ONLY_REMOTE` and `REMOTE_FIRST` refuse to start without a remote. An
  explicit `CONFIG=http://localhost:8080/data.json` is validated like any other
  remote address and stops startup; validation used to skip it.
- All boolean environment variables accept the same spellings; any other
  non-empty value stops startup and names the variable. A value that was
  silently read as false before, such as `yes` or `on`, is now read as true.
- In production the "details hidden" log line is written at `info` for 4xx
  responses and stays at `error` for 5xx.
- The production startup warning for an empty `TRUSTED_PROXY_IPS` states that
  credential guessing from private-network peers is not throttled.
- A refresh that finds Redis already holding the current rule set renews its
  TTL instead of rewriting the list.
- The root Compose file no longer mounts `/etc/timezone`, which is absent on
  macOS and several Linux distributions, and its healthcheck follows `PORT`.
- `PORT`, `INTERVAL`, `HTTP_TIMEOUT`, `HTTP_MAX_IDLE_CONNS` and
  `WARDEN_HMAC_TIMESTAMP_TOLERANCE` stop startup when they do not hold a usable
  number; they used to select the default silently. `HTTP_TIMEOUT` must be
  between 1 second and 1 hour. `PORT=0`, `INTERVAL=0`, `HTTP_TIMEOUT=0` and
  `WARDEN_HMAC_TIMESTAMP_TOLERANCE=0`, which selected the default, are refused.
- The first load logs a message that names no source; the `source` field
  carries it. It read "loaded from remote API" for a local file. The quick
  start sets `REDIS_ENABLED=false` and explains the default.
- Renewing a v2 Redis snapshot reads only the beginning of the stored value
  (`GETRANGE`) instead of copying and decoding the whole envelope inside Redis.
  With 100,000 users (about 14 MB) the median time Redis spent on a renewal
  fell from about 60 ms to about 0.03 ms in a measurement on Redis 8.4.7. The
  stored format and the result codes are unchanged. Where the Redis ACL does
  not permit `GETRANGE`, the script falls back to reading the whole value at
  the earlier speed, and each renewal adds a denied-command record to `ACL
  LOG`; grant `+getrange` to avoid that.

### Fixed

- Log the build version in the `version` field of every log line. The logger
  was created with the fixed value `0.7.0`, so releases up to v1.7.0 logged
  `"version":"0.7.0"` while `warden --version` printed the real version.
- Send production error responses with `Content-Type: application/json`. The
  production error handler replaces every error body with a JSON object, but
  responses written with `http.Error` (401, 413, 429 and others) kept the
  `text/plain` content type. Other environments are unchanged.
- Refuse to start when `RESPONSE_FIELDS` or `app.response_fields` contains a
  name that selects no field, such as `email` or `Mail`. Names are matched
  exactly, so such an entry removed the intended field from every response
  without notice. The accepted names are `phone`, `mail`, `user_id`, `status`,
  `scope`, `role`, `name` and `dingtalk_userid`.
- Write audit records to the application log. User queries and every
  `POST`/`PUT` to `/log/level` produce a JSON line with `"audit": true`; the
  records were previously discarded. The line is written whatever the log level
  is, so a deployment at `LOG_LEVEL=warn` or higher gets one `info` line per
  query.
- Give a background refresh the configured `HTTP_TIMEOUT` plus retry backoff
  instead of a fixed 10 seconds.
- Reuse one HTTP client for the remote source and apply `HTTP_MAX_IDLE_CONNS`
  to it; the effective default is 20.
- Return an empty list as `[]`, not `null`, when `RESPONSE_FIELDS` is set.
- SDK: `CheckUserInListWithError` returns an `INVALID_RESPONSE` error when the
  user response has no `status` field, and the server warns at startup when
  `RESPONSE_FIELDS` omits `status`. Such a server made the SDK report every
  user as denied.
- Keep the Redis writer lock longer than a refresh may run. With `HTTP_TIMEOUT`
  of 54 seconds or more the lock could expire during a load, and an older
  result could be written to Redis after a newer one.
- SDK: a client with `WithTLSConfig` or `WithTLSClientCert` and no transport
  keeps the default transport settings. It used a zero-value transport, which
  ignored the proxy environment variables and had no connection timeouts.
- A remote source whose hostname resolves to an address the connection policy
  refuses fails at once with that reason, instead of being retried until the
  request timeout and logged as a timeout. `warden_refresh_failures_total`
  reports it with the new reason `address_policy`.
- In the v2 and shadow snapshot modes, a replica that keeps its last known good
  rule set after an all-rejected refresh no longer replaces a Redis snapshot
  published from a later source load. A user removed in the newer snapshot
  could be served again by a replica that started from the older one.
- Enforced reads accept a v2 snapshot whose source time is up to five seconds
  ahead of the local clock, the same allowance the snapshot store applies. A
  reader whose clock ran behind the writer's answered 503 until its clock
  caught up.
- A v2 Redis snapshot key that expired, was evicted or was flushed, or whose
  value is not a publication of this dataset and policy (over the size limit,
  not JSON, not an envelope, or an envelope of another dataset or policy), is
  published again by the lease holder on its next cycle. It stayed absent or
  unusable while the source kept rejecting the load, so a restarting replica
  had nothing to restore. A publication with a different revision, and a value
  that states a later schema version, are still left untouched. Replicas with
  different policies that share one namespace now replace each other's snapshot
  on every cycle; give them separate namespaces, as the migration guide
  requires.
- In the legacy and shadow Redis modes, a replica that keeps its last known
  good rule set after an all-rejected refresh no longer writes it over a rule
  set from a later source load. The source-load time of the stored set is
  recorded under the new key `warden:users:cache:source`; a Redis ACL that
  lists Warden's keys one by one must add it. A replica of an earlier release
  still overwrites as before, and a set it wrote is replaced as before.

### Security

- SDK: reject a `BaseURL` without a scheme. Such a value was given `http://`,
  which selected cleartext without the caller asking for it. `BaseURL` must
  now start with `http://` or `https://`; a client configured with a bare
  `host:port` fails in `NewClient` until the scheme is added.
- SDK: log a warning when the API key would be sent over plain HTTP to a host
  other than the local machine. The configuration is still accepted unless
  `RequireHTTPS` is set. The warning goes to the configured `Logger`, which
  discards it by default.
- With `ENVIRONMENT=production`, refuse to start when `IP_WHITELIST` is set
  and `TRUSTED_PROXY_IPS` is empty. A peer with a private or loopback address
  could present an allowlisted address in `X-Forwarded-For`. Upgrade effect:
  such deployments must set `TRUSTED_PROXY_IPS` to the reverse proxy addresses,
  or to `none`. `HEALTH_CHECK_IP_WHITELIST` is not part of this rule: it is
  compared with the TCP peer and never used forwarded headers.
- Log a warning when a `user_id` equals the phone or mail of a different user.
  Uniqueness is enforced per field, so such data loads, but `/v1/lookup` tries
  phone or mail before `user_id` and resolves the shared value to the other
  user. The data is still accepted.
- Concurrent health requests share one Redis probe. A healthy result is reused
  for 3 seconds and a failed one for 1 second, so repeated requests no longer
  each reach Redis and do not queue while Redis is down. Recovery can take up
  to 1 second to show.
- Mask `user_id` in the application log and in trace attributes.
- Document that the Redis instance is a trust root that must not be shared, and
  warn at startup when it holds foreign keys or, in production, has no
  password.
- Add HMAC signature version v3, which binds a signature to a named Warden
  instance, so a request signed for one instance is not valid at another that
  shares the key. The names an instance accepts are set in
  `WARDEN_HMAC_AUDIENCES`; the SDK signs v3 with `WithHMACAudience`. v2 stays
  accepted by default; `WARDEN_HMAC_REQUIRE_AUDIENCE=true` rejects v1, v2 and
  unversioned signatures.

### Documentation

- Correct the v1.7.0 notes. An oversized request with HMAC headers receives
  413 when its `Content-Length` exceeds the limit on a method the body-limit
  middleware covers, and 401 otherwise; the notes said 401 in every case.
  `RESPONSE_FIELDS` also governs `name` and `dingtalk_userid` on `/v1/lookup`;
  the upgrade checks named only `mail` and `phone`.
- Describe the 401, 413 and 429 responses as they are sent: plain text outside
  production, and a JSON object under a `text/plain` content type in
  production. The API reference showed a JSON body with a `message` field.
- `openapi.yaml`: add the 401, 413 and 429 responses, the `dingtalk_userid`
  lookup field and the effect of `RESPONSE_FIELDS` on `/v1/lookup`.

See [release notes](docs/releases/v1.8.0.md) for upgrade checks and rollback.

## [1.7.0] - 2026-11-13

### Fixed

- Apply `rate_limit.rate` and `rate_limit.window` from the configuration file.
  They were parsed but the limiter always ran at 60 requests per minute.
- Stop startup when Redis is enabled and `REDIS_PASSWORD_FILE` or
  `redis.password_file` is configured but unreadable or empty. The error was
  ignored and Warden connected to Redis without a password.
- Update `middleware-kit/v3` from v3.0.4 to v3.0.6. List, user and lookup
  responses of 1 KB or more were sent gzip-compressed without
  `Content-Encoding: gzip` to clients that accept gzip, which standard HTTP
  clients could not decode. The rate limiter also evicts entries again when its
  client table is full; it previously re-sorted the full table for every new
  client address without freeing an entry.
- The release workflow accepts the response format the GitHub CLI prints when
  the Release is created. The v1.6.3 run stopped at that step after pushing
  the image; its Release was completed by a separate recovery workflow.

### Added

- Add `RATE_LIMIT` and `RATE_LIMIT_WINDOW` environment variables, which override
  the configuration file. Invalid values stop startup. Defaults are unchanged.
- Add `REDIS_USERNAME` for a Redis ACL user, and `REDIS_TLS_ENABLED`,
  `REDIS_TLS_CA_FILE` and `REDIS_TLS_SERVER_NAME` for a verified TLS connection
  to Redis. TLS is off by default and existing configurations are unchanged.

### Documentation

- Recommend environment variables or `REDIS_PASSWORD_FILE` for secrets in the
  README and English documentation, and note that `--api-key`, `--key` and
  `--redis-password` expose the value in the process list. The flags are
  unchanged.

### Security

- Cap the request body read during HMAC verification at the 10 KB request body
  limit. The body was buffered in full before the signature was checked, on
  routes and methods the body-limit middleware does not cover (`GET`, `HEAD`
  and `OPTIONS` requests with a body, and requests without a `Content-Length`).
  Those requests now return 401. Other oversized requests still receive 413
  from the body-limit middleware before authentication.
- Record the `http.url` trace attribute without the query string. Request
  spans previously exported `phone`, `mail` and `identifier` query values to
  the trace backend.
- Apply `RESPONSE_FIELDS` to `/v1/lookup`. The lookup response always included
  the email, phone, name and DingTalk user ID, even when the allowlist excluded
  them. `user_id`, `status`, `channel_hint` and the `destination` object are
  still always returned. With an empty allowlist the response is unchanged.
  Deployments that set `RESPONSE_FIELDS` and use `/v1/lookup` for code delivery
  must include `mail` and/or `phone`, and `dingtalk_userid` when codes are
  delivered through DingTalk. Field names are case-sensitive and unknown names
  are not reported.
- Stop startup when a `TRUSTED_PROXY_IPS` entry is not an IP address or CIDR
  range. Such entries were dropped, which could leave the list empty and trust
  forwarded addresses from every private peer.
- Log a startup warning when `IP_WHITELIST` is set and `TRUSTED_PROXY_IPS` is
  empty. The default is unchanged: forwarded addresses are then trusted from
  any private or loopback peer. The default and the recommendation are now
  documented.
- In production, refuse to start when `API_KEY` is one of the placeholder
  values from the documentation and examples, and log a warning when it is
  shorter than 16 characters. Other environments are unchanged.
- The `example/basic` and `example/advanced` Compose files now require
  `API_KEY` instead of defaulting to a public placeholder, and publish their
  ports on `127.0.0.1` only.
- Apply the rate limit and the 10 KB request body limit to `/metrics` and
  `/log/level`. They share the per-client budget of the data endpoints
  (default 60 requests per minute); a scraper polling faster than the
  configured limit now receives 429.
- Update Go to 1.27.4, which fixes GO-2026-6859 in `net/http`. The build image is
  now `golang:1.27.4-alpine3.24`.
- The release workflow now refuses a tag whose commit is not an ancestor of
  `main`.

### Changed

- Update `audit-kit/v2` from v2.1.4 to v2.1.6. New audit log files are created
  with mode 0600 and new log directories with mode 0700. Existing files and
  directories keep their mode; a process that reads the audit log under
  another account needs access granted explicitly.
- Update the other shared kits to their current releases: `cache-kit/v2`
  v2.1.2, `cli-kit` v1.9.4, `health-kit/v4` v4.0.7, `http-kit/v2` v2.1.1,
  `i18n-kit/v4` v4.0.6, `logger-kit/v3` v3.0.6, `metrics-kit/v3` v3.0.6,
  `parser-kit/v3` v3.0.4, `redis-kit` v1.8.2, `secure-kit/v2` v2.1.5,
  `tracing-kit/v2` v2.0.4 and `version-kit/v4` v4.0.5. These releases require
  Go 1.27.4 and keep their module paths and public APIs.
- The health, i18n, logger, metrics, middleware and version kits now select
  Fiber v3.7.0 (previously v3.6.1) for their Fiber adapters. Warden serves HTTP
  with `net/http` and does not compile Fiber packages; only the version in the
  module graph changes.
- Refresh indirect dependencies, including `prometheus/common` v0.74.0,
  `spf13/pflag` v1.1.0 and `golang.org/x/sys` v0.50.0.
- The Go module now declares `go 1.27.4`. SDK consumers need Go 1.27.4 or
  later to build against this release.

See [release notes](docs/releases/v1.7.0.md) for upgrade checks and rollback.

## [1.6.3] - 2026-11-09

This entry was added with v1.7.0. v1.6.3 was tagged without a changelog entry.

### Added

- Add `warden --version`, which prints one JSON record with the linker version,
  commit and build date and exits before normal startup. See
  [version command](docs/VERSION_COMMAND.md).

### Changed

- The release workflow refuses to publish a version whose GitHub Release or
  exact-version container image already exists, and creates the Release with a
  create-only request. Binaries and images of a release use the full source
  revision and one build timestamp. See
  [fresh version publication](docs/RELEASE_VERSION_GUARD.md).

## [1.6.2] - 2026-11-08

### Changed

- Update `secure-kit/v2` and `audit-kit/v2` to v2.1.4. Their relevant masking
  helpers preserve Unicode code-point boundaries; identity hashes, authentication,
  SDK return contracts and Redis formats remain unchanged.

### Documentation and examples

- Align current authentication, SDK logging/retry and snapshot/OpenAPI contracts
  with existing behavior.
- Correct example credentials, local/private-source setup, shell arguments,
  host/container ports and Redis password configuration/diagnostics.

See [release notes](docs/releases/v1.6.2.md) for upgrade and rollback.


## [1.6.1] - 2026-11-07

### Fixed

- Keep raw transport errors, retry URLs and response bodies out of SDK internal
  diagnostics when a custom logger is enabled. Logs retain allowlisted SDK error
  categories and HTTP status codes; returned error chains remain compatible.
- Align current English and Chinese data contracts, configuration and Redis
  rollout/rollback guidance with the production `enforce` default introduced in
  v1.6.0. Explain unknown-age legacy recovery and explicit observe-mode staging.

See [v1.6.1 release notes](docs/releases/v1.6.1.md) for SDK rollout, log-parser
compatibility and rollback requirements.

## [1.6.0] - 2026-11-07

### Security

- Restrict plain and encrypted remote source connections: validate DNS addresses
  at dial time, preserve TLS hostname verification, reject redirects and bypass
  environment proxies. Exact private-origin exceptions retain local-address bans.
- Require verified HTTPS for production sources, including encrypted envelopes.
  Default production snapshot reads to `enforce`; development/test retain `observe`.
- Add optional HMAC key action permissions with distinct-secret validation and
  no API-key or client-certificate fallback when policies are enabled.
- Reject SDK redirects with `ErrRedirect` without forwarding credentials or
  retrying. HMAC-signed SDK requests omit reusable API-key headers; API-key-only
  requests and independent mTLS configuration remain supported.
- Require Redis authentication and isolate the data network in the Compose example.

### Changed

- Refresh the project banner and add an architecture animation.
- Keep public SDK method signatures, data JSON and Go 1.27.3 requirements compatible.
  Network and production defaults require explicit upgrade checks; see
  [v1.6.0 migration and release notes](docs/releases/v1.6.0.md), including old-key
  retirement, restored snapshot freshness and existing Redis deployments.

## [1.5.0] - 2026-11-02

### Added

- Opt-in Redis V2 snapshots preserve source-success and publication times across recovery; explicit migration, diagnostics and stale-replica follow recovery are available.
- Optional server strict reads, aligned readiness, negotiated snapshot metadata and SDK source-freshness constraints.
- Stable source identities, observed manifests and source-attempt evidence bound to accepted in-memory snapshots. Coverage enforcement remains unimplemented.
- Exact 95% coverage gate, legacy ordering/hash differential tests, Scope ownership and residency contracts, and refresh/Redis stage benchmarks.

### Fixed

- SDK cached Scope aliases, in-flight responses crossing invalidation, and older responses replacing newer committed lists.
- Configured Redis HMAC replay protection must be available at startup; data-cache Redis recovery remains a separate boundary.
- Atomic prepared read views keep data, health and provenance on one generation. Snapshot ages advance at metric collection rather than only on refresh.

### Changed

- Reduce pagination, full-read, iteration, identity-ordering and rule-hash allocations without changing list order or InputVersion/EffectiveVersion.
- Update released dependencies and Linux CI, and correct configuration, SDK, language-catalog and release documentation.
- Document diagnostic compatibility and historical-log handling in the [release notes](docs/releases/v1.5.0.md). Defaults remain legacy Redis, bootstrap recovery and observe reads; SDK source freshness is opt-in.

## [1.4.4] - 2026-11-01

### Changed

- 基于已发布的 `v1.4.3` 维护分支发布 SDK 补丁，同步 13 个已正式发布的 kit
  补丁依赖，包括 `cache-kit/v2 v2.1.1`、`parser-kit/v3 v3.0.3` 和
  `redis-kit v1.8.1`；`http-kit/v2` 保持 `v2.1.0`。
- 更新上述依赖要求的兼容传递模块及校验和；Go 最低版本保持 `1.27.3`。
- 为维护分支启用现有完整 CI，并使用发布 tag 自带的报告工作流验证该 tag。

### Compatibility

- SDK 和服务源码保持 `v1.4.3` 原样，不改变公开 API、默认行为或缓存契约。
- 本补丁不包含 `main` 尚未发布的 source-freshness SDK API、版本化 Redis
  快照、严格读取、来源证据或其他新功能；这些功能继续保留在 `main`。
- 根 Go 模块的 SDK 与服务共用版本标签；正常发布流程同时生成服务二进制、
  容器镜像、签名及 SBOM。


## [1.4.3] - 2026-10-31

### Changed

- 将 health-kit/v4 从 4.0.2 升级到 4.0.4、middleware-kit/v3 从 3.0.2 升级到 3.0.3，并更新兼容的共享依赖约束；保持 Go 1.27.3 和现有认证、限流及健康检查 API。

- 升级 cache-kit/v2 2.0.3 → 2.1.0、http-kit/v2 2.0.2 → 2.1.0、redis-kit 1.7.3 → 1.8.0，并更新模块校验和。
- 更新 GitHub Actions 的产物上传、下载及容器注册表登录依赖。
- 本次为依赖维护版本，不新增 Warden 配置或 API；Go 最低版本仍为 1.27.3。

## [1.4.2] - 2026-10-22

### Changed

- Require Go 1.27.3 and align build images and CI toolchains.
- Update compatible Go dependencies and published Kit versions; refresh module checksums.
- Preserve the project toolchain after quality report generation.


## [1.4.0] - 2026-09-21

### Changed
- 依赖升级：把项目使用的 kit 全部升级到最新版本。
  - `audit-kit` v1.9.0 → v2.1.0、`cache-kit` v1.7.0 → v2.0.0、`health-kit` v2.3.0 → v4.0.0、
    `http-kit` v1.5.0 → v2.0.0、`i18n-kit` v2.2.0 → v4.0.1、`logger-kit` v2.3.0 → v3.0.0、
    `metrics-kit` v2.2.0 → v3.0.0、`middleware-kit` v2.2.0 → v3.0.0、`parser-kit` v1.8.0 → v3.0.0、
    `secure-kit` v1.6.0 → v2.1.0、`tracing-kit` v1.5.0 → v2.0.0、`version-kit` v2.2.0 → v4.0.0、
    `redis-kit` v1.6.0 → v1.7.0（模块路径不变）。`cli-kit` v1.9.0 已是最新，未改动。
  - 这些 kit 普遍把需要第三方依赖的部分拆到了子包，根包只留标准库，因此若干符号换了位置：
    Redis 健康探针移到 `health-kit/v4/redisprobe`，net/http 的 i18n 入口移到 `i18n-kit/v4/httpadapter`，
    OTLP 初始化与测试用 tracer 移到 `tracing-kit/v2/otlp` 和 `tracing-kit/v2/tracingtest`，
    Redis 缓存移到 `cache-kit/v2/rediscache`，远程数据源移到 `parser-kit/v3/remotesource`。
    `cache-kit` v2 的所有 Redis 操作改为接收 `context.Context`。
  - `parser-kit` v3 把数据源抽象成 `Fetcher`，超时、重试与 TLS 从 `LoadOptions` 移到了具体数据源上。
  - 同步更新 Makefile、发布工作流与两个 Dockerfile 中注入版本号的 `-X` 路径至 `version-kit/v4`。
- 对外行为保持不变：各 `MERGE_MODE` 下的来源顺序、合并与回退、降级标记与原因，Redis 缓存的键
  （`warden:users:cache` / `warden:users:cache:version`）、TTL 与版本后缀，健康检查与指标，i18n 语言检测，
  日志字段，以及 SDK 的公开 API。升级前后用 `example/advanced/mock-api` 与本地规则文件逐一比对了
  `ONLY_LOCAL`、`ONLY_REMOTE`、`LOCAL_FIRST`、`REMOTE_FIRST`、`REMOTE_FIRST_ALLOW_REMOTE_FAILED`
  和 `LOCAL_FIRST_ALLOW_REMOTE_FAILED` 六种模式，加载到的用户数、来源与降级标记完全一致。
- 其中四处 `parser-kit` v3 的默认行为变化编译器发现不了，已逐条恢复为 v1 语义并补了回归测试
  （`internal/loader/migration_test.go`）：
  - 远程拉取仍会注入全局 OpenTelemetry 的 trace 头（v3 默认不再注入，现显式传入
    `remotesource.WithPropagator(otelprop.Global())`）；未启用 tracing 时不注入任何头。
  - 零字节的文件或响应体仍视为该数据源失败并回退到下一个来源（v3 会把它解码成空列表，叠加
    `AllowEmptyData` 后可能导致规则被清空）；显式的 `[]` 仍是合法空列表。
  - 远程 URL 非法时只让该数据源失败，其他来源照常加载（v3 在构造数据源时就会校验 URL）。
  - `ONLY_LOCAL` 模式下规则文件不存在时仍返回空列表且不报错（原 `AllowEmptyFile`，现为
    文件源上的 `AllowMissing()`）。
- GitHub Actions 升级：`docker/setup-buildx-action` 4.3.0 → 4.4.0、
  `docker/build-push-action` 7.3.0 → 7.4.0、`soulteary/goreportcard-action` 1.1.0 → 1.1.2。
  仅影响 CI 与发布流水线，不涉及服务代码。

## [1.3.0] - 2026-09-14

### Added
- 新增环境变量 `EMPTY_RULESET_POLICY`，把「加载成功、返回了记录、但这些记录全部未通过逐条格式校验」
  这一歧义状态拆成两种可选策略：
  - `consistency-first`（默认，保持历史行为）：应用并发布空集，使各副本与共享缓存严格一致；合法的
    全员撤权立刻传播，上游格式变更也会立刻暴露为「全部拒绝」而不被陈旧数据掩盖。
  - `availability-first`：视为一次刷新失败，保留上一次有效的规则集，并按同一份数据续期共享 Redis
    缓存（否则它会随 `REDIS_CACHE_TTL` 过期，而重启的副本正是该策略要覆盖的场景）；失败计数递增、
    快照年龄继续增长、健康检查转为 degraded，`warden_refresh_failures_total` 记 `all_records_rejected`。
  数据源真的返回 0 条记录时不属于歧义场景，两种策略下都会照常生效，「撤销所有人」始终可用。
  启动阶段通常先从共享 Redis 引导；若首次读取临时失败、后续数据又全部未通过格式校验，可用性优先会在
  取得写入者锁后重试读取，恢复后从共享集合启动，仍不可读时也绝不写入空集，以免覆盖可能仍存在的最后
  有效数据。`MERGE_MODE=ONLY_LOCAL` 跳过常规 Redis 优先读取，因此直接执行同一保护流程。若数据同时存在
  身份冲突和格式错误，身份完整性错误优先报告，不会被误记为 `all_records_rejected`。
  从 Redis 成功引导时会建立 `source=redis` 的 degraded 快照，使严格模式从引导时开始计算快照新鲜度；
  若启动始终没有取得已知有效集合，首次后台刷新会再次读取 Redis，仍失败时跳过共享缓存写入，绝不续期
  进程的零值空缓存。启动时成功加载到真正的空集会立即应用、记录快照并发布到 Redis，不等待后台周期。
  Redis 返回空切片时进一步通过 `Exists` 区分合法存储的空集与键不存在：合法空集作为已知有效快照直接
  生效并保持健康，不会回退到可能陈旧的数据源；只有缓存未命中才继续加载其他来源。
  对 Redis 中非空但被当前格式校验全部过滤的旧数据同样遵循所选策略：一致性优先采纳生效空集并记录
  Redis 来源，可用性优先则拒绝其作为引导基线并继续尝试配置的数据源。
  非法取值在 `cmd.ValidateConfig` 阶段直接导致启动失败，避免运维以为选了可用性优先、实际仍是一致性优先。
- 修复 Redis 引导中 `Get` 与 `Exists` 之间的竞态。两者是两次往返，且发生在写入者选举之前：若键在
  `Get` 时不存在、而同伴副本随后发布了规则集，`Exists` 会如实返回「已存在」，本副本便会把写入前读到的
  空切片与写入后的存在性凑在一起，采纳空集并结束启动，对外提供空的允许列表直到下一个刷新周期。现改为
  确认存在后重新读取一次，使采纳的值不早于所依据的存在性；重读失败按未命中处理。
- 新增 `cache.AcceptableCount`：在不写入缓存的前提下预测一份规则集的生效条数。判定必须发生在换入
  之前——缓存的 `Set` 是唯一的原子换入点，先写再回滚会让并发读者在这段窗口内看到空的允许列表。

### Fixed
- 修正后台刷新的变更检测：此前将加载到的原始记录数/哈希与缓存中「经校验去重后」的记录数/哈希比较，
  只要规则集中存在任意一条被格式校验或去重丢弃的记录，两者就永远不相等，导致每个周期都被判定为
  「数据已变化」并重复整体换入，且共享 Redis 缓存在启动后不再被刷新。现改为用 loader 已计算的
  `LoadResult.Version` 与快照版本比较（同为「加载到的原始集合」的哈希）。
- 后台刷新与启动加载写入共享 Redis 缓存时，改为写入缓存实际持有的生效集合，而不是原始加载结果；
  被格式校验拒绝的记录不会再被投递到其他副本。
- 成功刷新日志新增 `applied_count` 字段，与 `count`（加载条数）并列，使记录被丢弃的情况可观测；
  当加载到的记录全部未通过格式校验时额外输出 Warn 级别日志（此前该状态只在 Debug 级别可见）。
- 修正 `pkg/gocron` 中 `TestScheduler_WeekdaysTodayAfter` 的时间依赖缺陷：它用 `now.Minute()-1`
  构造「今天已过去的时刻」，在 00:00 这一分钟内该运算会回退到前一天 23:59，从而改变星期并使前提
  失效（23:59 今天尚未到来），导致每天有一分钟窗口必然失败。现改为在时刻上做减法，并按调度器契约
  （今天这个星期几、该时刻的第一个严格晚于当前时间的 occurrence）推导期望值，而不是硬编码「+7 天」。

### Security
- 根路径 `/` 改为精确匹配（`/{$}`），未注册路径由独立的兜底处理器返回本地化 JSON `404`。
  此前 `/` 为子树通配，任意未匹配路径（如 `/foo`、`/user/`）都会返回完整允许列表。
- Prometheus `endpoint` 与 `method` 标签改为按白名单归一化，未知取值统一计入 `other`。指标中间件位于
  认证之前，此前未认证调用方即可通过请求任意路径、或发送任意 HTTP 方法令牌（net/http 会原样透传给
  处理器），持续创建新的时间序列（标签基数无上界）。
- 路由注册改用独立的 `*http.ServeMux` 并显式设置为 `http.Server.Handler`，不再使用
  `http.DefaultServeMux`；注册过程恢复幂等，其他被链接进二进制的包（如 `net/http/pprof`）也无法
  再向服务对外的 mux 挂载路由。

### Changed
- 依赖升级：`audit-kit` v1.9.0、`cache-kit` v1.7.0、`health-kit` v2.3.0、`logger-kit` v2.3.0、
  `parser-kit` v1.8.0；间接依赖 `go-runewidth` v0.0.30、`terminfo` v1.2.0。不依赖
  `herald-smtp` / `herald-dingtalk` / `herald-totp`。
- 工具链版本声明统一到 Go 1.27：`.golangci.yml` 的 `run.go` 由 `1.26` 提升为 `1.27`，与 `go.mod` 的
  `go 1.27.0` 一致，避免 linter 按更旧的语言版本分析代码；Issue 模板与贡献指南中的 Go 版本示例
  同步更新。（`go.mod`、Dockerfile、README 徽章与各语言部署文档此前已为 1.27。）
- 主模块与 `example/advanced/mock-api` 新增 `toolchain go1.27.1` 指令，与构建镜像
  `golang:1.27.1-alpine3.24` 对齐。`go` 指令仍为 `1.27.0`（最低语言版本），`toolchain` 作为建议下限：
  本地 Go 更旧时会自动获取 1.27.1，更新时则直接使用本地工具链。使用 `GOTOOLCHAIN=local` 且本地
  低于 1.27.1 的环境需要自行升级 Go。
- `/metrics` 文档补充认证矩阵；OpenAPI 契约改为同时声明匿名与各认证方案两种形态（此前固定为
  `security: []`，等于告诉生成的客户端与网关「该端点永不接受凭据」，与生产默认矛盾），并补充 `401` 响应。
  同时修正该端点的响应示例：原示例中的 `http_requests_total{path=...}`、`cache_size` 与实际导出的
  `warden_http_requests_total{endpoint=...}`、`warden_user_cache_size` 不符。
- `/metrics` 认证策略改为按部署环境取默认值：`ENVIRONMENT=production` 默认要求认证，其他环境默认匿名；
  `WARDEN_METRICS_REQUIRE_AUTH` 在两个方向上均可覆盖默认值。此前文档称默认匿名，但匿名分支沿用了服务
  API Key，只要配置了 `API_KEY`，`/metrics` 实际返回 `401`，Prometheus 抓取会静默失败。
- 补齐 de/fr/it/ja/ko 五种语言缺失的 18 个翻译键，并翻译此前在所有语言（含中文）中都保持英文原文的
  6 个 `http.*` 面向用户的错误消息。
- 新增 `locales` 包的完整性测试：校验各语言键集合与 `en.json` 一致、printf 占位符序列一致、且不存在
  与英文完全相同的未翻译值。
- CI 覆盖率报告改用 `soulteary/go-test-report-action` 取代 Codecov：该 action 自行运行测试、
  统计覆盖率并执行 80% 阈值门禁，同时产出 Markdown 报告、SVG 徽章与 JSON。PR 分支只校验不回写；
  默认分支由新增的 `.github/workflows/go-test-report.yml` 回写 `.github/go-test-report.md` 与
  `.github/coverage.svg`，与仓库既有的 `go-reportcard.yml` 分工一致。各语言 README 的覆盖率徽章
  改为指向仓库内的 `.github/coverage.svg`，不再依赖外部服务与 `CODECOV_TOKEN`。

### Removed
- 移除已不再使用的翻译键 `log.data_modified_during_update`。

## [1.2.0] - 2026-08-31

### Added
- 健康检查新增 `snapshot` 与 `snapshot_freshness` 检查，暴露低基数的数据来源、版本、加载时间、连续刷新失败次数与稳定原因码。
- 新增 `SNAPSHOT_MAX_AGE`，用于限制严格远程模式可接受的快照年龄；默认值为 `max(30s, 3 × task interval)`。

### Changed
- `REMOTE_FIRST` 与 `ONLY_REMOTE` 刷新失败时严格失败并保留最后一次成功快照；`REMOTE_FIRST_ALLOW_REMOTE_FAILED` 才会回退本地数据并将健康状态标记为 `degraded`。
- 多副本刷新改为每个实例独立刷新进程内缓存与快照，仅共享 Redis 写入使用分布式锁，避免非锁持有实例的快照过期。
- GitHub Actions 与发布依赖升级；release workflow 支持对已有 tag 手动重跑发布。

### Fixed
- 配置 Redis 且启用 HMAC v2 时，将 Redis replay guard 保持为关键依赖；Redis 不可用或刷新锁异常时不再静默降低防重放保证。
- 修正生产默认远程 URL 的启动校验、SDK 空白 HMAC 凭据处理、响应体大小与重试延迟溢出边界。
- 移除 URL 校验测试的外部 DNS 依赖，并修正调度器跨月测试边界。
- 修正 Release 正文中的容器镜像标签，使拉取命令与实际生成的无 `v` semver 标签一致。
- 修正加密远程源下 `DEFAULT` 的本地容错回退，以及显式 `--mode` 被 `MERGE_MODE` 环境变量覆盖的优先级错误。

### Security
- 生产环境要求每个 HMAC secret 至少包含 32 个原始字节。
- 严格远程模式的未知或过期快照返回不健康，防止 Redis 引导占位状态被误报为新鲜数据。

## [1.1.0] - 2026-08-26

### Changed
- Go 工具链与构建镜像升级至 Go 1.27.0。

## [1.0.0] - 2026-08-26

### Security
- HMAC v2：canonical request 绑定 `X-Key-Id`，并以 nonce 和共享 Redis replay guard 阻止窗口内重放；旧 HMAC v1 默认关闭，仅可通过 `WARDEN_HMAC_ALLOW_V1=true` 临时开启。
- TLS/mTLS：证书、私钥、客户端 CA 与强制客户端证书配置必须完整，部分配置会在启动前失败，不再静默回退到 HTTP。
- 配置：生产环境使用独立的 `ENVIRONMENT` 判定安全策略；无 API Key、HMAC 或 mTLS 时拒绝启动，非法或空 HMAC key set 整体拒绝。
- 远程配置：生产环境强制使用加密 envelope v2，并检查解密开关、私钥及格式组合，避免配置组合绕过加密策略。
- 身份状态：缺失 `status` 的记录不再自动激活，改为按 `inactive` 处理；允许访问必须显式设置 `active`。
- 错误与健康：生产错误脱敏不再依赖数据合并模式；严格刷新失败会降级健康状态。
- SDK：不完整 HMAC 配置会返回配置错误；响应体超限会明确报错；重试使用有首轮延迟的指数退避。
- 容器：运行阶段以非 root 用户（uid/gid 10001）运行；基础镜像固定到明确版本并说明可选 digest 固定；`-trimpath` 构建去除本地路径信息。
- 容器：UPX 压缩默认关闭，改为显式 build arg `ENABLE_UPX=1`。
- 构建上下文：收紧 `.dockerignore`，排除源码无关文件、密钥、证书、真实数据与已提交产物。
- CI：新增容器镜像漏洞扫描（Trivy，HIGH/CRITICAL 失败）、SBOM（SPDX）生成、非 root 运行校验。
- Release：容器镜像新增 keyless cosign 签名与镜像 SBOM，校验和覆盖全部发布产物。

### Changed
- HMAC v2 canonical request 定义为 `METHOD`、escaped path/query、Key ID、timestamp、nonce、body SHA-256，各字段以换行分隔。
- 配置变量拆分为 `ENVIRONMENT`（部署安全策略）与 `MERGE_MODE`（数据合并策略）；旧 `MODE` 仅作为迁移兼容入口。
- Go 工具链与 lint 配置统一到 Go 1.26；共享 kit 依赖升级到兼容 Fiber v3 的 v2 模块线。
- Compose 镜像、README 和 release 标签策略统一；稳定标签更新 `latest`，预发布标签不会更新。
- Docker/Compose 中 Redis 从已 EOL 的 `6.2.4` 升级至受支持的 `7.4-alpine`（Warden 仅使用基础命令，向后兼容）。

### Removed
- 从版本库移除误提交的编译二进制 `example/advanced/mock-api/mock-api`，改由 `make mock-api` 或 Docker 构建生成。

### Added
- OpenAPI 3.1 契约声明 API Key、Bearer、HMAC v2 与 mTLS 安全方案。
- HMAC v2、配置拆分和远程加密 v2 迁移指南。
- `Makefile`：提供 `build`、`mock-api`、`vet`、`test-race`、`govulncheck`、`sbom`、`docker` 等目标。
- `.github/dependabot.yml`：自动更新 Go 依赖、GitHub Actions 与 Docker 基础镜像。
- `docs/RELEASE_SECURITY.md`：发布与分支保护建议。
