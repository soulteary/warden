// Package main is the entry point of the application.
// Provides HTTP server, cache management, scheduled task scheduling and other functionality.
package main

import (
	// Standard library
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	// Third-party libraries
	"github.com/pterm/pterm"
	"github.com/pterm/pterm/putils"
	"github.com/redis/go-redis/v9"
	loggerkit "github.com/soulteary/logger-kit/v3"
	rediskitclient "github.com/soulteary/redis-kit/client"
	rediskitlock "github.com/soulteary/redis-kit/lock"

	// Internal packages
	otlp "github.com/soulteary/tracing-kit/v2/otlp"
	version "github.com/soulteary/version-kit/v4"
	"github.com/soulteary/warden/internal/cache"
	"github.com/soulteary/warden/internal/cmd"
	"github.com/soulteary/warden/internal/config"
	"github.com/soulteary/warden/internal/define"
	"github.com/soulteary/warden/internal/i18n"
	"github.com/soulteary/warden/internal/identity"
	"github.com/soulteary/warden/internal/loader"
	"github.com/soulteary/warden/internal/logger"
	"github.com/soulteary/warden/internal/middleware"
	"github.com/soulteary/warden/internal/prommetrics"
	"github.com/soulteary/warden/internal/remote"
	"github.com/soulteary/warden/pkg/gocron"
)

// App application struct that encapsulates all application state.
//
//nolint:govet // fieldalignment: keep field order for readability; optional size win would reorder pointers/strings/bools
type App struct {
	userCache             *cache.SafeUserCache
	redisUserCache        *cache.RedisUserCache
	redisClient           *redis.Client
	redisSnapshots        *cache.RedisSnapshotStore
	snapshotLease         *cache.SnapshotLease
	redisSnapshotMode     string
	redisSnapshotRecovery string
	snapshotNow           func() time.Time
	redisRefreshLocker    gocron.Locker
	rateLimiter           *middleware.RateLimits
	rulesLoader           *loader.RulesLoader
	snapshots             *snapshotStore
	publishToRedis        func(users []define.AllowListUser) error
	loadFromRedis         func() ([]define.AllowListUser, error)
	redisCacheExists      func() (bool, error)
	log                   *loggerkit.Logger
	port                  string
	configURL             string
	authorizationHeader   string
	appMode               string
	environment           string
	emptyRulesetPolicy    config.EmptyRulesetPolicy
	apiKey                string
	dataFile              string
	dataDir               string
	responseFields        []string
	taskInterval          uint64
	snapshotMaxAge        time.Duration
	httpTimeout           time.Duration
	snapshotReadEnforce   bool
	redisEnabled          bool
	redisStartupFailed    bool
	hmacKeys              map[string]string
	hmacToleranceSec      int
	hmacAllowV1           bool
	hmacAudiences         []string
	hmacRequireAudience   bool
	tlsCertFile           string
	tlsKeyFile            string
	tlsCAFile             string
	tlsRequireClientCert  bool
	refreshMu             sync.Mutex
}

const redisRefreshLockKey = "warden:rules:refresh"

// redisRefreshLockTTL is the shortest lifetime of the Redis writer lock, and
// its lifetime with the default HTTP timeout.
const redisRefreshLockTTL = time.Minute

// redisPublishAllowance is the part of the writer lock's lifetime reserved for
// the write that follows a load: the check for an unchanged rule set and
// define.REDIS_RETRY_MAX_RETRIES attempts, each bounded by
// cache.REDIS_OPERATION_TIMEOUT, with the delays between them.
const redisPublishAllowance = 30 * time.Second

// refreshLockTTL is the lifetime of the Redis writer lock. The lock is taken
// before the sources are loaded and must still be held when the result is
// written, so it lasts for the longest load -- the first load, which has the
// larger deadline -- plus the write. A lock shorter than the load would expire
// under a slow writer and let a second replica write first.
func refreshLockTTL(httpTimeout time.Duration) time.Duration {
	longestLoad := max(define.DEFAULT_LOAD_DATA_TIMEOUT, refreshDeadline(httpTimeout))
	return max(redisRefreshLockTTL, longestLoad+redisPublishAllowance)
}

// taskIntervalU64 converts task interval to uint64, clamping negative values to 0 to avoid overflow.
func taskIntervalU64(sec int) uint64 {
	if sec <= 0 {
		return 0
	}
	return uint64(sec)
}

// NewApp creates a new application instance
func NewApp(cfg *cmd.Config) *App {
	recoveryPolicy, recoveryErr := cmd.ParseRedisSnapshotRecovery(cfg.RedisSnapshotRecovery)
	if recoveryErr != nil {
		recoveryPolicy = "bootstrap"
	}
	readPolicy, readPolicyErr := cmd.ParseSnapshotReadPolicy(cfg.SnapshotReadPolicy, cfg.Environment)
	hmacAllowV1, hmacAllowV1Err := cmd.ParseHMACAllowV1(os.Getenv("WARDEN_HMAC_ALLOW_V1"))
	snapshotMaxAge, snapshotMaxAgeErr := cmd.ParseSnapshotMaxAge(os.Getenv("SNAPSHOT_MAX_AGE"), cfg.TaskInterval)
	app := &App{
		port:                  cfg.Port,
		configURL:             cfg.RemoteConfig,
		authorizationHeader:   cfg.RemoteKey,
		appMode:               cfg.Mode,
		environment:           cfg.Environment,
		dataFile:              cfg.DataFile,
		dataDir:               cfg.DataDir,
		responseFields:        cfg.ResponseFields,
		taskInterval:          taskIntervalU64(cfg.TaskInterval),
		httpTimeout:           time.Duration(cfg.HTTPTimeout) * time.Second,
		snapshotMaxAge:        snapshotMaxAge,
		snapshotReadEnforce:   readPolicy == "enforce",
		redisSnapshotRecovery: recoveryPolicy,
		apiKey:                cfg.APIKey,
		redisEnabled:          cfg.RedisEnabled,
		log:                   logger.GetLoggerKit(),
		hmacToleranceSec:      cfg.HMACToleranceSec,
		hmacAllowV1:           hmacAllowV1,
		tlsCertFile:           cfg.TLSCertFile,
		tlsKeyFile:            cfg.TLSKeyFile,
		tlsCAFile:             cfg.TLSCAFile,
		tlsRequireClientCert:  cfg.TLSRequireClientCert,
	}
	app.snapshots = newSnapshotStore()
	// Indirection so tests can observe the exact rule set a refresh publishes to the shared
	// cache; production selects the explicitly configured migration path.
	app.publishToRedis = app.publishRedisSnapshots
	app.loadFromRedis = app.readRedisUserCache
	app.redisCacheExists = app.readRedisUserCacheExists
	app.configureEmptyRulesetPolicy(cfg.EmptyRulesetPolicy)
	if recoveryErr != nil {
		app.log.Warn().Err(recoveryErr).Msg("invalid REDIS_SNAPSHOT_RECOVERY; using bootstrap")
	}
	if readPolicyErr != nil {
		// Normal startup rejects invalid values. Direct callers fail closed.
		app.snapshotReadEnforce = true
		app.log.Warn().Err(readPolicyErr).Msg("invalid SNAPSHOT_READ_POLICY; enforcing source freshness")
	}
	if snapshotMaxAgeErr != nil {
		// ValidateConfig rejects this during normal startup. Direct NewApp callers
		// retain the derived default rather than silently disabling stale detection.
		app.snapshotMaxAge = cmd.DefaultSnapshotMaxAge(cfg.TaskInterval)
		app.log.Warn().Err(snapshotMaxAgeErr).Msg("invalid SNAPSHOT_MAX_AGE; using derived default")
	}
	if hmacAllowV1Err != nil {
		// ValidateConfig rejects this during normal startup. Keep the fallback secure
		// for direct NewApp callers as a defense-in-depth measure.
		app.log.Warn().Err(hmacAllowV1Err).Msg("invalid WARDEN_HMAC_ALLOW_V1; keeping secure default")
	}
	app.initHMACAudience()
	// Surface use of the deprecated legacy encryption format as a metric (deduped).
	remote.LegacyEncryptionObserver = func() {
		prommetrics.RecordDeprecation("encryption_legacy")
	}
	app.initHMACKeys(cfg)
	for _, warning := range cmd.MissingCredentialWarnings(cfg) {
		app.log.Warn().Msg(warning)
	}
	for _, warning := range cmd.ResponseFieldWarnings(cfg) {
		app.log.Warn().Msg(warning)
	}

	if cfg.HTTPInsecureTLS {
		app.log.Warn().Msg(i18n.TWithLang(i18n.LangZH, "log.http_tls_disabled"))
		// In production environment, force TLS verification. Production is determined by the
		// dedicated ENVIRONMENT (with legacy MODE=production migration), never the merge mode.
		if env, _ := config.ParseEnvironment(cfg.Environment); env.IsProduction() {
			app.log.Fatal().Msg(i18n.TWithLang(i18n.LangZH, "log.prod_tls_required"))
		}
	}

	// Emit a one-time deprecation warning when a legacy MODE=production/prod was used to
	// derive the environment, so operators migrate to ENVIRONMENT.
	if cfg.LegacyModeUsedForEnv {
		app.log.Warn().Msg(i18n.TWithLang(i18n.LangZH, "log.legacy_mode_env_deprecated"))
		prommetrics.RecordDeprecation("mode_legacy_env")
	}

	// Initialize cache (create memory cache first)
	app.userCache = cache.NewSafeUserCache()
	app.snapshots.Store(&Snapshot{Source: loader.SourceNone, view: app.userCache.ReadView()})

	app.initRedisClient(cfg)

	// Rules loader (parser-kit, replaces internal parser)
	rulesLoader, err := loader.NewRulesLoader(cfg, app.appMode)
	if err != nil {
		app.log.Warn().Err(err).Msg(i18n.TWithLang(i18n.LangZH, "log.load_initial_data_failed"))
	} else {
		app.rulesLoader = rulesLoader
	}

	app.log.Debug().Str("mode", app.appMode).Msg(i18n.TWithLang(i18n.LangZH, "log.current_mode"))

	app.configureIdentity(cfg)

	app.initRedisSnapshots(cfg)

	// Load initial data (multi-level fallback)
	if app.rulesLoader != nil {
		if err := app.loadInitialData(cfg.DataFile, cfg.DataDir); err != nil {
			app.log.Warn().Err(err).Msg(i18n.TWithLang(i18n.LangZH, "log.load_initial_data_failed"))
		}
	}

	// Startup is complete before routes are registered. Subsequent commands use
	// the same backend and go-redis reconnects on demand.
	app.redisStartupFailed = false

	// Read-only identity diagnostic: report (masked) conflict / missing-id counts and the
	// active user_id strategy so operators can assess migration risk without failing startup.
	app.reportIdentityDiagnostics()

	// Initialize cache size metrics
	prommetrics.CacheSize.Set(float64(app.userCache.Len()))

	// Ensure task interval is not less than default value
	if app.taskInterval < define.DEFAULT_TASK_INTERVAL {
		app.taskInterval = uint64(define.DEFAULT_TASK_INTERVAL)
	}

	// Initialize the rate limiters: per client IP for requests that do not
	// authenticate, per credential for those that do. Unset values resolve to
	// the defaults.
	app.rateLimiter = middleware.NewRateLimits(cfg.RateLimit, cfg.RateLimitAuthenticated, cfg.RateLimitWindow)

	return app
}

func (app *App) configureEmptyRulesetPolicy(value string) {
	// ValidateConfig rejects an unrecognized policy during normal startup; direct NewApp
	// callers fall back to the documented default rather than to an undefined value.
	policy, policyOK := config.ParseEmptyRulesetPolicy(value)
	if !policyOK {
		app.log.Warn().
			Str("value", value).
			Msg("Unknown EMPTY_RULESET_POLICY; falling back to consistency-first")
	}
	app.emptyRulesetPolicy = policy
	if policy.KeepsLastKnownGood() {
		// A deliberate, security-relevant opt-out: confirm it took effect and name the
		// trade-off once at startup, so it is never an invisible setting.
		app.log.Info().
			Str("empty_ruleset_policy", policy.String()).
			Msg(i18n.TWithLang(i18n.LangZH, "log.empty_ruleset_policy_availability_first"))
	}
}

// reportIdentityDiagnostics runs a read-only (report-only) identity validation over the
// currently-loaded rule set and logs masked conflict / missing-id counts plus the active
// user_id derivation strategy. It never mutates the cache and never fails startup; it only
// surfaces migration risk (e.g. sets that would be rejected once REQUIRE_EXPLICIT_USER_ID
// or a stricter strategy is enabled).
func (app *App) reportIdentityDiagnostics() {
	users := app.userCache.Get()
	if len(users) == 0 {
		return
	}
	res, err := identity.ValidateAndIndexUsers(users, identity.Options{
		RequireExplicitUserID: define.RequireExplicitUserID(),
		ReportOnly:            true,
	})
	if err != nil {
		// ReportOnly should not return an error; log defensively without leaking data.
		app.log.Warn().Msg(i18n.TWithLang(i18n.LangZH, "log.identity_diagnostic_failed"))
		return
	}
	ev := app.log.Info().
		Str("user_id_strategy", string(define.GetUserIDStrategy())).
		Bool("require_explicit_user_id", define.RequireExplicitUserID()).
		Str("empty_ruleset_policy", app.emptyRulesetPolicy.String()).
		Int("conflicts", res.ConflictCount).
		Int("missing_user_id", res.MissingIDCount)
	if res.CrossFieldCount > 0 {
		// Such sets pass per-field uniqueness, but /v1/lookup tries phone or
		// mail before user_id, so the shared value never resolves by user_id.
		app.log.Warn().Int("records", res.CrossFieldCount).
			Msg("Some user_id values equal the phone or mail of a different user: /v1/lookup resolves such a value to the phone or mail owner. Make identifiers unique across fields.")
	}
	if res.ConflictCount > 0 || res.MissingIDCount > 0 {
		ev.Msg(i18n.TWithLang(i18n.LangZH, "log.identity_diagnostic_risk"))
		return
	}
	ev.Msg(i18n.TWithLang(i18n.LangZH, "log.identity_diagnostic_ok"))
}

// applyUsers validates a rule set through centralized identity validation and, only on
// success, swaps it into the shared cache. On a uniqueness/missing-id conflict it keeps
// the current cache contents (last-known-good) and returns the typed error so callers can
// decide whether to fall back. This is the single choke point ensuring no partial/
// last-write-wins set ever enters the shared cache.
func (app *App) applyUsers(users []define.AllowListUser) error {
	prepared, err := app.prepareUsers(users)
	if err != nil {
		return err
	}
	app.userCache.ApplyPrepared(prepared)
	return nil
}

func (app *App) prepareUsers(users []define.AllowListUser) (*cache.PreparedRules, error) {
	opts := identity.Options{RequireExplicitUserID: define.RequireExplicitUserID()}
	prepared, err := cache.PrepareRules(users, opts)
	if err != nil {
		app.log.Warn().Err(err).Msg(i18n.TWithLang(i18n.LangZH, "log.identity_validation_failed"))
	}
	return prepared, err
}

// shouldKeepPrepared applies only the all-records-rejected policy. Identity
// integrity has already been checked, without changing live readers.
func (app *App) shouldKeepPrepared(prepared *cache.PreparedRules) bool {
	return app.emptyRulesetPolicy.KeepsLastKnownGood() && prepared.InputCount() > 0 && prepared.ReadView().Len() == 0
}

// bootstrapFromRedis tries to adopt a valid rule set from the shared cache and records
// usable snapshot provenance for it. Redis Get returns an empty slice both for a missing
// key and a deliberately stored [], so Exists disambiguates those cases: only the latter
// is a known-good empty snapshot. A non-empty Redis payload that current format validation
// reduces to zero follows the configured empty-ruleset policy: availability-first rejects
// it as a bootstrap baseline, while consistency-first adopts the effective empty set.
func (app *App) bootstrapFromRedis() bool {
	if app.redisStartupFailed {
		return false
	}
	if app.redisSnapshotMode == "v2" {
		return app.bootstrapVersionedSnapshot()
	}
	if app.loadFromRedis == nil {
		return false
	}
	cachedUsers, err := app.loadFromRedis()
	if err != nil {
		prommetrics.CacheMisses.Inc()
		return false
	}
	if len(cachedUsers) == 0 {
		resolved, ok := app.resolveEmptyRedisRead()
		if !ok {
			prommetrics.CacheMisses.Inc()
			return false
		}
		cachedUsers = resolved
	}
	prepared, err := app.prepareUsers(cachedUsers)
	if err != nil || app.shouldKeepPrepared(prepared) {
		prommetrics.CacheMisses.Inc()
		return false
	}
	app.userCache.ApplyPrepared(prepared)

	applied := app.userCache.Get()

	restored := snapshotFromRedis(applied, prepared.ReadView())
	restored.versioned = app.redisSnapshotMode == "shadow"
	app.snapshots.StorePreservingFailures(restored)
	app.updateSnapshotMetrics()
	prommetrics.CacheHits.Inc()
	app.log.Info().
		Int("count", len(applied)).
		Msg(i18n.TWithLang(i18n.LangZH, "log.loaded_from_redis"))
	return true
}

// resolveEmptyRedisRead decides what an empty Get actually stands for, and returns the value
// bootstrap should adopt. The bool is false when there is nothing stored to adopt.
//
// Get returns the same empty slice for a missing key and for a deliberately stored [], so
// Exists is needed to separate them. But Get and Exists are two round-trips, and this runs
// before acquireRedisRefreshWriter, so nothing serializes them against a peer: if the key is
// absent during Get and a peer publishes a non-empty set before Exists, we would be holding
// the pre-write empty slice while Exists truthfully reports "something is stored". Adopting
// that combination hands out an empty allow list — denying everyone until the next refresh —
// on the strength of an existence that belongs to data we never read.
//
// So the value is re-read after Exists: whatever we adopt was observed no earlier than the
// existence we trusted. A non-empty re-read rejoins the normal non-empty path in the caller.
//
// This converges rather than being atomic — the key could still be deleted between Exists
// and the re-read, leaving us adopting an empty set for a key that just vanished. That
// residual is the far milder direction (it lands on the stored-empty-set semantics we
// already implement, instead of discarding a freshly published rule set), and closing it
// properly needs a combined presence-and-contents operation that the shared cache does not
// expose today.
func (app *App) resolveEmptyRedisRead() ([]define.AllowListUser, bool) {
	if app.redisCacheExists == nil || app.loadFromRedis == nil {
		return nil, false
	}
	exists, err := app.redisCacheExists()
	if err != nil || !exists {
		return nil, false
	}
	reread, err := app.loadFromRedis()
	if err != nil {
		return nil, false
	}
	return reread, true
}

// keepSharedRuleSetAfterAllRejected handles an all-rejected load at startup under
// availability-first: it publishes nothing, so the shared cache keeps the last known good
// rule set, and it boots this replica from that set where the set is reachable.
//
// Publishing the empty result instead would erase the only surviving copy of the good data
// — the shared cache is what a restarting replica reads first — turning a transient bad
// input into an outage that outlives the input being fixed.
//
// The rejected input is never stored as a snapshot. If Redis can be restored, its verified
// effective set receives redis bootstrap provenance; otherwise the snapshot remains unknown
// and a later background refresh is forbidden from publishing this replica's empty cache.
func (app *App) keepSharedRuleSetAfterAllRejected(loadedCount int) {
	app.bootstrapFromRedis()
	app.log.Warn().
		Int("loaded_count", loadedCount).
		Int("kept_count", app.userCache.Len()).
		Str("policy", app.emptyRulesetPolicy.String()).
		Msg(i18n.TWithLang(i18n.LangZH, "log.all_records_rejected_kept"))
}

// loadInitialData loads data with multi-level fallback (Redis → parser-kit Load).
//
// Startup normally consults the shared Redis cache before loading upstream/local data.
// That ordering handles the common availability-first restart case, but a cache read can
// fail transiently even while Redis still holds the last-known-good set. If the fallback
// source then returns a non-empty, all-rejected set, availability-first must neither apply
// nor publish the resulting empty set. It retries the shared read after writer election;
// if Redis is still unreadable this replica remains empty, but the shared data is preserved.
//
// ONLY_LOCAL follows the same guard explicitly because it intentionally skips the normal
// Redis-first bootstrap path.
func (app *App) loadInitialData(rulesFile, dataDir string) error {
	// The first load gets at least the historical 30 seconds, and more when the
	// configured HTTP timeout needs it.
	ctx, cancel := context.WithTimeout(context.Background(), max(define.DEFAULT_LOAD_DATA_TIMEOUT, refreshDeadline(app.httpTimeout)))
	defer cancel()

	app.log.Debug().Str("appMode", app.appMode).Msg(i18n.TWithLang(i18n.LangZH, "log.check_mode"))
	if strings.ToUpper(strings.TrimSpace(app.appMode)) == "ONLY_LOCAL" {
		return app.loadInitialLocalData(ctx, rulesFile, dataDir)
	}

	// 1. Try to load from Redis cache (if Redis is available)
	if app.redisUserCache != nil && app.bootstrapFromRedis() {
		return nil
	}

	// 2. Try to load from parser-kit (remote + local by mode)
	writeRedis, releaseRedisWriter := app.acquireRedisRefreshWriter()
	defer releaseRedisWriter()

	res := app.rulesLoader.LoadWithResult(ctx, rulesFile, dataDir, app.configURL, app.authorizationHeader)
	app.recordSourceAttempts(&res)
	users := res.Users
	if res.Err == nil {
		app.log.Info().
			Int("count", len(users)).
			Str("source", string(res.Source)).
			Bool("degraded", res.Degraded).
			Msg(i18n.TWithLang(i18n.LangZH, "log.loaded_from_sources"))
		prepared, identityErr := app.prepareUsers(users)
		if identityErr != nil {
			// Identity failures take precedence over the all-rejected policy. The helper
			// already emitted the specific validation diagnostic; retain the existing
			// startup summary and leave both local and shared caches untouched.
			app.log.Warn().Err(identityErr).Msg(i18n.TWithLang(i18n.LangZH, "log.all_sources_failed"))
			app.recoverVersionedBaseline()
			return nil
		}
		if app.shouldKeepPrepared(prepared) {
			// The initial Redis read may have failed transiently. Retry after writer
			// election so a recovered shared cache can still bootstrap this replica;
			// never publish the empty fallback result if the retry also fails.
			app.keepSharedRuleSetAfterAllRejected(len(users))
			return nil
		}
		app.userCache.ApplyPrepared(prepared)
		app.snapshots.Store(app.sourceSnapshot(&res, prepared.ReadView()))
		app.updateSnapshotMetrics()
		if res.Degraded {
			prommetrics.RemoteFallbackTotal.WithLabelValues(strings.ToUpper(strings.TrimSpace(app.appMode)), res.DegradedReason).Inc()
		}
		// Seed Redis with the effective cache contents, including a legitimate empty
		// set. This uses the same retrying/testable writer as background refreshes.
		app.seedRedisIfWriter(writeRedis, app.userCache.Get())
		return nil
	}

	if app.recoverVersionedBaseline() {
		return nil
	}

	// 3. All failed: notify user
	_, localFileErr := os.Stat(rulesFile)
	hasRemoteConfig := app.configURL != ""
	if errors.Is(localFileErr, os.ErrNotExist) && !hasRemoteConfig {
		// Local file does not exist and no remote address configured, provide friendly prompt
		app.log.Warn().
			Str("data_file", rulesFile).
			Str("example_file", "data.example.json").
			Msg(i18n.TWithLang(i18n.LangZH, "log.data_file_not_found_no_remote"))
		app.log.Info().
			Msg(i18n.TWithLang(i18n.LangZH, "log.tip_actions"))
		app.log.Info().
			Msgf(i18n.TWithLang(i18n.LangZH, "log.create_data_file_or_config"), rulesFile, "data.example.json")
		app.log.Info().
			Msg(i18n.TWithLang(i18n.LangZH, "log.config_remote_param"))
		app.log.Info().
			Msg(i18n.TWithLang(i18n.LangZH, "log.config_remote_env"))
		app.log.Warn().Msg(i18n.TWithLang(i18n.LangZH, "log.using_empty_data"))
	} else {
		app.log.Warn().Msg(i18n.TWithLang(i18n.LangZH, "log.all_sources_failed"))
	}
	return nil
}

// checkDataChanged reports whether a freshly loaded rule set differs from the one behind
// the current snapshot.
//
// It takes the version the loader already computed (loader.LoadResult.Version) rather than
// re-hashing, and compares it against the snapshot's version — loaded-input hash against
// loaded-input hash. The previous implementation compared the loaded input against
// SafeUserCache's length and hash, which describe the *effective* set after invalid records
// and duplicates have been dropped. A rule set holding even one malformed record therefore
// never compared equal, so change detection reported "changed" on every cycle and the
// shared Redis cache was never refreshed again.
//
// Parameters:
//   - loadedVersion: content hash of the freshly loaded rule set
//
// Returns:
//   - bool: true means data has changed, false means data unchanged
func (app *App) checkDataChanged(loadedVersion string) bool {
	if app.snapshots == nil || loadedVersion == "" {
		return true
	}
	snap := app.snapshots.Load()
	if snap == nil || snap.Version == "" {
		// No known-good baseline yet (fresh start, or data seeded from the Redis cache
		// before any snapshot was recorded): treat the load as a change.
		return true
	}
	return snap.Version != loadedVersion
}

// readRedisUserCache reads the rule set held in the shared cache, mirroring
// updateRedisCacheWithRetry on the write side. Callers reach it through the
// loadFromRedis seam so tests can exercise the bootstrap paths without a live Redis.
func (app *App) readRedisUserCache() ([]define.AllowListUser, error) {
	if app.redisUserCache == nil {
		return nil, fmt.Errorf("redis cache unavailable")
	}
	return app.redisUserCache.Get()
}

// readRedisUserCacheExists distinguishes a deliberately stored empty rule set from a
// cache miss. RedisUserCache.Get intentionally returns [] with nil error for both cases.
func (app *App) readRedisUserCacheExists() (bool, error) {
	if app.redisUserCache == nil {
		return false, fmt.Errorf("redis cache unavailable")
	}
	return app.redisUserCache.Exists()
}

// updateRedisCacheWithRetry updates Redis cache with retry mechanism
//
// This function implements Redis cache update logic with retry, up to define.REDIS_RETRY_MAX_RETRIES times.
// Delay time increases with each retry.
//
// Parameters:
//   - users: user list to update
//
// Returns:
//   - error: returns error on update failure, nil on success
func (app *App) updateRedisCacheWithRetry(users []define.AllowListUser) error {
	// If Redis cache is unavailable, return error directly
	if app.redisUserCache == nil {
		return fmt.Errorf("redis cache unavailable")
	}

	sourceTime, retained := app.publicationEvidence()
	var lastErr error
	for attempt := 0; attempt < define.REDIS_RETRY_MAX_RETRIES; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * define.REDIS_RETRY_DELAY)
			app.log.Debug().
				Int("attempt", attempt+1).
				Msg(i18n.TWithLang(i18n.LangZH, "log.retry_redis_cache"))
		}

		outcome, err := app.redisUserCache.Publish(users, sourceTime, retained)
		if err != nil {
			lastErr = err
			continue
		}
		switch outcome {
		case cache.RuleSetKept:
			app.log.Info().Msg("Redis holds a rule set from a source load at least as recent as the retained one; the retained set was not written")
		case cache.RuleSetWritten:
			if cacheVersion, versionErr := app.redisUserCache.GetVersion(); versionErr == nil {
				app.log.Debug().
					Int64("version", cacheVersion).
					Msg(i18n.TWithLang(i18n.LangZH, "log.redis_cache_updated"))
			}
		}
		return nil
	}

	return fmt.Errorf("failed to update Redis cache (retried %d times): %w", define.REDIS_RETRY_MAX_RETRIES, lastErr)
}

// publicationEvidence returns when the current rule set was loaded from the
// sources and whether it is a set this replica kept after a rejected refresh.
// A snapshot stored by a successful refresh has no recorded failure. A set
// restored from the shared cache has no source time of its own.
func (app *App) publicationEvidence() (sourceTime time.Time, retained bool) {
	if app.snapshots == nil {
		return time.Time{}, false
	}
	state := app.snapshots.capture()
	return state.snapshot.SourceSucceededAt, state.failures > 0
}

// acquireRedisRefreshWriter elects at most one replica to update the shared
// Redis cache for a refresh cycle. The lock is acquired before loading sources
// and lasts longer than a load may run (refreshLockTTL), so an older slow load
// cannot write after a newer load from another replica.
// Every replica still loads and applies the result to its process-local state.
func (app *App) acquireRedisRefreshWriter() (writer bool, release func()) {
	if app.redisStartupFailed {
		return false, func() {}
	}
	if app.redisSnapshotMode == "v2" {
		return app.acquireSnapshotLease()
	}
	legacyWriter, legacyRelease := app.acquireLegacyRedisWriter()
	if legacyWriter && app.redisSnapshotMode == "shadow" {
		_, releaseSnapshot := app.acquireSnapshotLease()
		return true, func() { releaseSnapshot(); legacyRelease() }
	}
	return legacyWriter, legacyRelease
}

func (app *App) acquireLegacyRedisWriter() (writer bool, release func()) {
	if app.redisUserCache == nil {
		return false, func() {}
	}
	if app.redisRefreshLocker == nil {
		if app.log != nil {
			app.log.Warn().Msg("Redis refresh lock unavailable; skipping shared cache update")
		}
		return false, func() {}
	}

	locked, err := app.redisRefreshLocker.Lock(redisRefreshLockKey)
	if err != nil || !locked {
		if err != nil && app.log != nil {
			app.log.Warn().Err(err).Msg("failed to acquire Redis refresh lock; skipping shared cache update")
		}
		return false, func() {}
	}

	return true, func() {
		if err := app.redisRefreshLocker.Unlock(redisRefreshLockKey); err != nil && app.log != nil {
			app.log.Warn().Err(err).Msg("failed to release Redis refresh lock")
		}
	}
}

func (app *App) updateRedisIfWriter(writer bool, users []define.AllowListUser) {
	if !writer {
		return
	}
	publish := app.publishToRedis
	if publish == nil {
		publish = app.publishRedisSnapshots
	}
	if err := publish(users); err != nil {
		app.log.Warn().
			Err(err).
			Msg(i18n.TWithLang(i18n.LangZH, "log.redis_cache_failed_continue"))
		prommetrics.BackgroundTaskErrors.Inc()
	}
}

// seedRedisIfWriter publishes an initial rule set through the same retrying/test seam as
// background updates while retaining startup-specific logging and metrics semantics.
func (app *App) seedRedisIfWriter(writer bool, users []define.AllowListUser) {
	if !writer {
		return
	}
	publish := app.publishToRedis
	if publish == nil {
		publish = app.publishRedisSnapshots
	}
	if err := publish(users); err != nil {
		app.log.Warn().
			Err(err).
			Msg(i18n.TWithLang(i18n.LangZH, "log.redis_cache_update_failed"))
	}
}

// backgroundTask is a background task that periodically updates cache data
//
// This function implements intelligent cache update strategy with the following features:
// - Data change detection: avoids unnecessary updates through hash comparison
// - Optimistic locking strategy: uses optimistic locking to ensure data consistency
// - Error recovery: includes panic recovery mechanism to prevent task crashes from affecting main program
// - Retry mechanism: automatically retries on Redis update failure
// - Metrics collection: records task execution time, error count and other metrics
//
// Parameters:
//   - rulesFile: local rules file path, as one of the data sources
//
// Side effects:
//   - Updates memory cache (app.userCache)
//   - Updates Redis cache (app.redisUserCache)
//   - Updates Prometheus metrics (prommetrics.BackgroundTaskTotal, prommetrics.BackgroundTaskDuration, etc.)
//   - Records logs (debug, info, warning levels)
//
// Error handling:
//   - If panic occurs, will catch and record error without affecting main program execution
//   - Redis update failure will retry, on final failure will log warning but continue using memory cache
//
// Performance optimizations:
//   - Performs data comparison outside lock to reduce lock holding time
//   - Uses hash values to quickly detect data changes
//   - Returns directly when data unchanged, skipping update operations
func (app *App) backgroundTask(rulesFile, dataDir string) {
	defer func() {
		if r := recover(); r != nil {
			prommetrics.BackgroundTaskErrors.Inc()
			app.log.Error().
				Interface("panic", r).
				Msg(i18n.TWithLang(i18n.LangZH, "log.background_task_panic"))
		}
	}()

	// The scheduler may start a new goroutine before a slow refresh finishes.
	// Skip overlapping work within this process so an older result cannot
	// overwrite a newer cache or snapshot. Each replica owns its own mutex.
	if !app.refreshMu.TryLock() {
		return
	}
	defer app.refreshMu.Unlock()

	writeRedis, releaseRedisWriter := app.acquireRedisRefreshWriter()
	defer releaseRedisWriter()

	start := time.Now()

	if app.rulesLoader == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), refreshDeadline(app.httpTimeout))
	defer cancel()
	var res loader.LoadResult
	if strings.ToUpper(strings.TrimSpace(app.appMode)) == "ONLY_LOCAL" {
		res = app.rulesLoader.LoadWithResult(ctx, rulesFile, dataDir, "", "")
	} else {
		res = app.rulesLoader.LoadWithResult(ctx, rulesFile, dataDir, app.configURL, app.authorizationHeader)
	}
	app.recordSourceAttempts(&res)
	if res.Err != nil {
		// Refresh failed: keep the last-known-good snapshot and cache untouched.
		reason := classifyRefreshReason(res.Err)
		failures := app.snapshots.RecordRefreshFailure(reason)
		app.recoverVersionedBaseline()
		app.updateSnapshotMetrics()
		prommetrics.RefreshFailuresTotal.WithLabelValues(reason).Inc()
		app.log.Warn().
			Err(res.Err).
			Str("reason", reason).
			Int64("consecutive_failures", failures).
			Msg(i18n.TWithLang(i18n.LangZH, "log.background_load_failed"))
		return
	}

	newUsers := res.Users
	if res.Degraded {
		prommetrics.RemoteFallbackTotal.WithLabelValues(strings.ToUpper(strings.TrimSpace(app.appMode)), res.DegradedReason).Inc()
	}

	// Check if data has changed
	if !app.checkDataChanged(res.Version) {
		// Even when unchanged, refresh snapshot metadata (age/source/degraded) so a
		// successful refresh clears the failure counter and updates degraded state.
		app.snapshots.Store(app.sourceSnapshot(&res, app.userCache.ReadView()))
		app.updateRedisIfWriter(writeRedis, app.userCache.Get())
		app.updateSnapshotMetrics()
		app.log.Debug().Msg(i18n.TWithLang(i18n.LangZH, "log.data_unchanged"))
		return
	}

	// Decide the all-rejected case BEFORE touching the cache.
	//
	// A load can succeed, return records, and still leave the effective rule set empty:
	// identity validation runs over the whole set, but per-record format validation lives
	// in the cache and drops the records it rejects. An upstream that changes its phone
	// formatting invalidates every record at once while still reporting success.
	//
	// That state is ambiguous — "the upstream revoked everyone" and "the upstream changed
	// format" look identical from here — so which reading to assume is an operator choice.
	// Under availability-first the refresh is treated as failed and the last known good set
	// survives in memory and in Redis. Under consistency-first (the default) the empty set
	// is applied and published, exactly as before this policy existed.
	//
	// Preparation must run before publication because ApplyPrepared is the single atomic swap
	// point: probing by applying and then undoing would expose an empty rule set to every
	// concurrent reader for the length of that window. The prepared candidate answers the same
	// question without writing anything.
	//
	// A load that genuinely returns zero records is NOT ambiguous and always propagates, or
	// revoking every user would become impossible.
	prepared, identityErr := app.prepareUsers(newUsers)
	if identityErr != nil {
		failures := app.snapshots.RecordRefreshFailure(reasonIdentityConflict)
		app.recoverVersionedBaseline()
		app.updateSnapshotMetrics()
		prommetrics.RefreshFailuresTotal.WithLabelValues(reasonIdentityConflict).Inc()
		app.log.Warn().
			Err(identityErr).
			Str("reason", reasonIdentityConflict).
			Int64("consecutive_failures", failures).
			Msg(i18n.TWithLang(i18n.LangZH, "log.background_load_failed"))
		return
	}
	if app.shouldKeepPrepared(prepared) {
		app.keepRejectedRefresh(writeRedis, len(newUsers))
		return
	}

	// Update memory cache and swap in the new immutable snapshot atomically. Validation
	// has already completed during preparation; a conflict keeps the last-known-good snapshot and
	// record a refresh failure instead of overwriting good data with a bad set.
	app.userCache.ApplyPrepared(prepared)
	app.snapshots.Store(app.sourceSnapshot(&res, prepared.ReadView()))

	// Mirror the EFFECTIVE cache contents into the shared Redis cache.
	//
	// ApplyPrepared is the atomic cache swap point, and refreshMu plus the Redis refresh
	// lock already serialize writers, so no extra hash gate is needed. Publishing what the
	// cache actually holds — rather than the raw loaded input — keeps Redis byte-identical
	// to what this replica serves and stops records rejected by format validation or dedup
	// from being re-seeded to other replicas. The previous code compared the cache hash
	// against the raw input hash and skipped the Redis write whenever they differed, which
	// is exactly what happens when any record is dropped: the shared cache then stopped
	// being refreshed for the lifetime of the process.
	applied := app.userCache.Get()
	if len(newUsers) > 0 && len(applied) == 0 {
		// Every loaded record failed format validation, and the active policy is
		// consistency-first (availability-first returned above). The empty set is still
		// published so the shared cache keeps matching what this replica serves —
		// publishing the rejected records instead would re-seed bad data to peers — but
		// this is never a normal steady state, so it must be visible above Debug.
		app.log.Warn().
			Int("loaded_count", len(newUsers)).
			Str("policy", app.emptyRulesetPolicy.String()).
			Msg(i18n.TWithLang(i18n.LangZH, "log.all_records_rejected"))
	}
	app.updateRedisIfWriter(writeRedis, applied)

	// Update metrics
	duration := time.Since(start).Seconds()
	prommetrics.BackgroundTaskTotal.Inc()
	prommetrics.BackgroundTaskDuration.Observe(duration)
	prommetrics.CacheSize.Set(float64(app.userCache.Len()))
	app.updateSnapshotMetrics()

	// count is the loaded record count and applied_count what survived validation and
	// dedup. The two legitimately differ, and that difference is the operator-visible
	// signal that some records are being rejected.
	app.log.Info().
		Int("count", len(newUsers)).
		Int("applied_count", len(applied)).
		Float64("duration", duration).
		Msg(i18n.TWithLang(i18n.LangZH, "log.background_update"))
}

// minimumRefreshDeadline is the deadline every refresh had before it was
// derived from the HTTP timeout. A refresh never gets less.
const minimumRefreshDeadline = 2 * define.DEFAULT_TIMEOUT * time.Second

// refreshDeadline bounds one load of all sources. It is the configured HTTP
// timeout, which bounds the remote request together with its retries, plus the
// longest the retry policy can spend waiting between attempts, which leaves
// room for the local sources and for a retry that starts late. A fixed
// deadline shorter than HTTP_TIMEOUT cancelled every refresh of a remote that
// is slow but within the configured timeout.
func refreshDeadline(httpTimeout time.Duration) time.Duration {
	if httpTimeout <= 0 {
		httpTimeout = define.DEFAULT_TIMEOUT * time.Second
	}
	backoff, delay := time.Duration(0), define.HTTP_RETRY_DELAY
	for retry := 0; retry < define.HTTP_RETRY_MAX_RETRIES; retry++ {
		backoff += delay
		delay *= 2
	}
	return max(minimumRefreshDeadline, httpTimeout+backoff)
}

// startServer builds the HTTP server. When tlsCertFile and tlsKeyFile are set, TLS (and
// optional mTLS) is enabled; the caller must use ListenAndServeTLS(certFile, keyFile)
// instead of ListenAndServe().
//
// handler is installed explicitly so the server never falls back to http.DefaultServeMux.
func startServer(port string, handler http.Handler, tlsCertFile, tlsKeyFile, tlsCAFile string, tlsRequireClientCert bool) *http.Server {
	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           handler,
		ReadHeaderTimeout: define.DEFAULT_TIMEOUT * time.Second,
		ReadTimeout:       define.DEFAULT_TIMEOUT * time.Second,
		WriteTimeout:      define.DEFAULT_TIMEOUT * time.Second,
		IdleTimeout:       define.IDLE_TIMEOUT,
		MaxHeaderBytes:    define.MAX_HEADER_BYTES,
	}
	if tlsCertFile != "" && tlsKeyFile != "" {
		tlsCfg, err := buildTLSConfig(tlsCertFile, tlsKeyFile, tlsCAFile, tlsRequireClientCert)
		if err != nil {
			logger.GetLoggerKit().Fatal().Err(err).Msg("Failed to build TLS config for mTLS")
		}
		srv.TLSConfig = tlsCfg
	}
	return srv
}

// buildTLSConfig builds tls.Config for server and optional client cert verification (mTLS).
func buildTLSConfig(certFile, keyFile, caFile string, requireClientCert bool) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load TLS cert/key: %w", err)
	}
	cfg := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}
	if caFile != "" {
		// #nosec G304 -- caFile is from trusted config (env WARDEN_TLS_CA), not user input
		caPEM, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("read client CA: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caPEM) {
			return nil, fmt.Errorf("parse client CA failed")
		}
		cfg.ClientCAs = pool
		if requireClientCert {
			cfg.ClientAuth = tls.RequireAndVerifyClientCert
		} else {
			cfg.ClientAuth = tls.VerifyClientCertIfGiven
		}
	}
	return cfg, nil
}

// shutdownServer gracefully shuts down the server
func shutdownServer(srv *http.Server, rateLimiter *middleware.RateLimits, log *loggerkit.Logger) {
	// Stop the rate limiter cleanup goroutines (Stop accepts nil).
	rateLimiter.Stop()

	// Gracefully shutdown HTTP server
	shutdownCtx, cancel := context.WithTimeout(context.Background(), define.SHUTDOWN_TIMEOUT)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Info().Err(fmt.Errorf("程序强制关闭: %w", err)).Msg(i18n.TWithLang(i18n.LangZH, "log.forced_shutdown"))
	}
}

// showBanner displays the startup banner with version
func showBanner() {
	pterm.DefaultBox.Println(
		putils.CenterText(
			"Warden\n" +
				"Allowlist & Authorization Service\n" +
				"Version: " + version.Version,
		),
	)
	time.Sleep(time.Millisecond) // Don't ask why, but this fixes the docker-compose log
}

func main() {
	if handled, err := handleVersionCommand(os.Args[1:], os.Stdout); handled {
		if err != nil {
			_, _ = fmt.Fprintln(os.Stderr, "warden: version command failed")
			os.Exit(1)
		}
		return
	}

	// Display startup banner
	showBanner()

	log := logger.GetLoggerKit()

	// Parse configuration
	cfg, err := cmd.GetArgsWithError()
	if err != nil {
		log.Fatal().
			Err(err).
			Msg(i18n.TWithLang(i18n.LangZH, "log.config_validation_failed_exit"))
	}

	// Validate configuration
	if err := cmd.ValidateConfig(cfg); err != nil {
		log.Fatal().
			Err(err).
			Msg(i18n.TWithLang(i18n.LangZH, "log.config_validation_failed_exit"))
	}

	for _, warning := range cmd.APIKeyWarnings(cfg) {
		log.Warn().Msg(warning)
	}
	for _, warning := range cmd.UnappliedSettingWarnings(cfg) {
		log.Warn().Msg(warning)
	}

	tracerProvider := initializeTracing(cfg, log)

	// Initialize application
	app := NewApp(cfg)

	// Register routes on a dedicated mux (never http.DefaultServeMux)
	mux := registerRoutes(app)

	// Set up signal handling
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer func() {
		stop()
		// Shutdown tracer if initialized
		if tracerProvider != nil {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := tracerProvider.Shutdown(shutdownCtx); err != nil {
				log.Warn().Err(err).Msg("Failed to shutdown tracer")
			}
		}
	}()

	app.log.Info().Msgf(i18n.TWithLang(i18n.LangZH, "log.app_version"), version.Version, version.BuildDate, version.Commit)

	// Start scheduled task scheduler
	// Select lock implementation based on Redis availability
	gocron.SetLocker(&cache.Locker{Cache: app.redisClient})
	scheduler := gocron.NewScheduler()
	schedulerStopped := scheduler.Start()
	defer func() {
		close(schedulerStopped)
		scheduler.Clear()
		app.log.Info().Msg(i18n.TWithLang(i18n.LangZH, "log.scheduler_closed"))
	}()
	// Every instance must refresh its process-local snapshot and memory cache.
	// A distributed lock here would let only the lock winner advance LoadedAt,
	// eventually making healthy replicas fail the snapshot freshness check.
	if err := scheduler.Every(app.taskInterval).Seconds().Do(app.backgroundTask, app.dataFile, app.dataDir); err != nil {
		// Clean up resources before exiting (defer executes on function return, but log.Fatal exits immediately)
		// So need to manually clean up
		close(schedulerStopped)
		scheduler.Clear()
		stop()
		//nolint:gocritic // exitAfterDefer: need to exit immediately on error, resources manually cleaned up
		log.Fatal().
			Err(err).
			Msg(i18n.TWithLang(i18n.LangZH, "log.scheduler_init_failed"))
	}

	// Start server (TLS/mTLS when cert and key are set)
	srv := startServer(app.port, mux, app.tlsCertFile, app.tlsKeyFile, app.tlsCAFile, app.tlsRequireClientCert)
	app.log.Info().Msgf(i18n.TWithLang(i18n.LangZH, "log.service_listening"), app.port)
	go func() {
		var err error
		if app.tlsCertFile != "" && app.tlsKeyFile != "" {
			err = srv.ListenAndServeTLS(app.tlsCertFile, app.tlsKeyFile)
		} else {
			err = srv.ListenAndServe()
		}
		if err != nil && err != http.ErrServerClosed {
			app.log.Fatal().
				Err(err).
				Msgf(i18n.TWithLang(i18n.LangZH, "log.startup_error"), err)
		}
	}()

	app.log.Info().Msg(i18n.TWithLang(i18n.LangZH, "log.app_started"))
	<-ctx.Done()

	stop()
	app.log.Info().Msg(i18n.TWithLang(i18n.LangZH, "log.shutting_down"))

	// Graceful shutdown
	shutdownServer(srv, app.rateLimiter, app.log)

	app.log.Info().Msg(i18n.TWithLang(i18n.LangZH, "log.goodbye"))
}

// redisClientConfig maps the Redis address, credentials and optional TLS
// settings onto the redis-kit client configuration.
func redisClientConfig(cfg *cmd.Config) (rediskitclient.Config, error) {
	redisCfg := rediskitclient.DefaultConfig().WithAddr(cfg.Redis)
	if cfg.RedisUsername != "" {
		redisCfg = redisCfg.WithUsername(cfg.RedisUsername)
	}
	if cfg.RedisPassword != "" {
		redisCfg = redisCfg.WithPassword(cfg.RedisPassword)
	}
	tlsCfg, err := cmd.RedisTLSConfig(cfg)
	if err != nil {
		return rediskitclient.Config{}, err
	}
	if tlsCfg != nil {
		redisCfg = redisCfg.WithTLSConfig(tlsCfg)
	}
	return redisCfg, nil
}

func (app *App) initRedisClient(cfg *cmd.Config) {
	// Handle Redis initialization (optional)
	if cfg.RedisEnabled {
		// Initialize Redis client using redis-kit
		redisCfg, err := redisClientConfig(cfg)
		if err != nil {
			// ValidateConfig rejects this during normal startup. Never fall back
			// to a plaintext connection when TLS was requested.
			app.log.Fatal().Err(err).Msg("Failed to build Redis TLS config")
		}
		if cfg.RedisPassword != "" {
			// Security check: if password is passed via command line argument, log warning
			// Note: cannot directly determine password source here, but can infer from environment variable check
			if os.Getenv("REDIS_PASSWORD") == "" && os.Getenv("REDIS_PASSWORD_FILE") == "" {
				app.log.Warn().Msg(i18n.TWithLang(i18n.LangZH, "log.redis_password_warning"))
			}
		}

		app.redisClient, err = newRecoverableRedisClient(&redisCfg)
		if err != nil {
			// Keep a lazy backend so already-registered routes and stores can recover.
			// Skip additional Redis work during this startup, as before.
			app.log.Warn().
				Err(err).
				Str("redis", cfg.Redis).
				Msg(i18n.TWithLang(i18n.LangZH, "log.redis_connection_failed_fallback"))
			app.redisStartupFailed = true
		} else {
			app.log.Info().Str("redis", cfg.Redis).Msg(i18n.TWithLang(i18n.LangZH, "log.redis_connected"))
			app.warnIfRedisIsShared()
		}
		for _, warning := range cmd.RedisTrustWarnings(cfg) {
			app.log.Warn().Msg(warning)
		}
		if app.redisClient != nil {
			// Initialize Redis cache
			app.redisUserCache = cache.NewRedisUserCache(app.redisClient)
			// Shared-cache writes must fail closed when Redis is unavailable; the
			// hybrid locker is intentionally not used because its local fallback
			// cannot coordinate writers across replicas.
			app.redisRefreshLocker = rediskitlock.NewRedisLockerWithLockTime(app.redisClient, refreshLockTTL(app.httpTimeout))
		}
	} else {
		// Redis is explicitly disabled
		app.log.Info().Msg(i18n.TWithLang(i18n.LangZH, "log.redis_disabled"))
		app.redisClient = nil
		app.redisUserCache = nil
	}
}

func initializeTracing(cfg *cmd.Config, log *loggerkit.Logger) interface{ Shutdown(context.Context) error } {
	// Load config from file if config file is specified (for tracing config)
	var tracingCfg *config.Config
	if cfgFile := cfg.ConfigFile; cfgFile != "" {
		if loadedCfg, err := config.ParseFromFile(cfgFile); err == nil {
			tracingCfg = loadedCfg
		}
	}

	// Initialize OpenTelemetry tracing if enabled
	var tracerProvider interface{ Shutdown(context.Context) error }
	if tracingCfg != nil && tracingCfg.Tracing.Enabled && tracingCfg.Tracing.Endpoint != "" {
		tp, err := otlp.InitTracer(
			"warden",
			version.Version,
			tracingCfg.Tracing.Endpoint,
		)
		if err != nil {
			log.Warn().Err(err).Msg("Failed to initialize OpenTelemetry tracing")
		} else {
			tracerProvider = tp
			log.Info().Msg("OpenTelemetry tracing initialized")
		}
	} else if define.EnvBool("OTLP_ENABLED", false) {
		otlpEndpoint := os.Getenv("OTLP_ENDPOINT")
		if otlpEndpoint != "" {
			tp, err := otlp.InitTracer(
				"warden",
				version.Version,
				otlpEndpoint,
			)
			if err != nil {
				log.Warn().Err(err).Msg("Failed to initialize OpenTelemetry tracing")
			} else {
				tracerProvider = tp
				log.Info().Msg("OpenTelemetry tracing initialized")
			}
		}
	}

	return tracerProvider
}

func (app *App) loadInitialLocalData(ctx context.Context, rulesFile, dataDir string) error {
	writeRedis, releaseRedisWriter := app.acquireRedisRefreshWriter()
	defer releaseRedisWriter()

	app.log.Debug().Msg(i18n.TWithLang(i18n.LangZH, "log.only_local_detected"))
	localRes := app.rulesLoader.LoadWithResult(ctx, rulesFile, dataDir, "", "")
	app.recordSourceAttempts(&localRes)
	localUsers := localRes.Users
	if localRes.Err == nil {
		app.log.Info().
			Int("count", len(localUsers)).
			Msg(i18n.TWithLang(i18n.LangZH, "log.loaded_from_local_file"))
		// Decide the all-rejected case BEFORE applyUsers, for the same reason
		// backgroundTask does: applyUsers is the single atomic swap point, so probing
		// by applying and undoing would expose an empty rule set to concurrent readers.
		//
		// A local file that genuinely holds zero records is not ambiguous:
		// shouldKeepPrepared returns false for it, so the empty set continues
		// through the normal apply/snapshot/publish path under both policies.
		prepared, identityErr := app.prepareUsers(localUsers)
		if identityErr != nil {
			return identityErr
		}
		if app.shouldKeepPrepared(prepared) {
			app.keepSharedRuleSetAfterAllRejected(len(localUsers))
			return nil
		}
		app.userCache.ApplyPrepared(prepared)
		app.snapshots.Store(app.sourceSnapshot(&localRes, prepared.ReadView()))
		app.updateSnapshotMetrics()
		// Seed Redis with the effective cache contents, including a legitimate empty
		// set. This uses the same retrying/testable writer as background refreshes.
		app.seedRedisIfWriter(writeRedis, app.userCache.Get())
		return nil
	}
	if dataDir == "" {
		_, statErr := os.Stat(rulesFile)
		if errors.Is(statErr, os.ErrNotExist) {
			app.log.Warn().
				Str("data_file", rulesFile).
				Str("example_file", "data.example.json").
				Msg(i18n.TWithLang(i18n.LangZH, "log.data_file_not_found"))
			app.log.Info().Msg(i18n.TWithLang(i18n.LangZH, "log.only_local_requires_file"))
			app.log.Info().Msgf(i18n.TWithLang(i18n.LangZH, "log.create_data_file"), rulesFile, "data.example.json")
		}
	}
	app.log.Warn().Msg(i18n.TWithLang(i18n.LangZH, "log.only_local_load_failed"))
	return nil
}

func (app *App) keepRejectedRefresh(writeRedis bool, loadedCount int) {
	// A startup may have reached this first refresh without ever obtaining valid
	// process-local data (for example, both Redis bootstrap reads failed). Retry the
	// shared cache before deciding whether renewal is safe. Publishing userCache.Get
	// while snapshot provenance is still unknown could overwrite a recovered shared
	// last-known-good set with this replica's never-initialized empty cache.
	if !app.hasKnownGoodSnapshot() {
		app.bootstrapFromRedis()
	}
	hasKnownGood := app.hasKnownGoodSnapshot()
	failures := app.snapshots.RecordRefreshFailure(reasonAllRecordsRejected)
	recovered := false
	if hasKnownGood && app.redisSnapshotRecovery == "stale" {
		recovered = app.recoverVersionedBaseline()
	}
	app.updateSnapshotMetrics()
	prommetrics.RefreshFailuresTotal.WithLabelValues(reasonAllRecordsRejected).Inc()
	// Republish only a rule set this process knows is valid. Entries in the shared
	// cache carry define.REDIS_CACHE_TTL, so a known-good set is renewed while the
	// upstream stays broken. With no provenance, skipping the write is essential:
	// Redis may have recovered with valid data after startup, while this process still
	// holds only its zero-value empty cache. The snapshot version is deliberately not
	// advanced to the rejected load, so the next cycle retries and age keeps growing.
	if hasKnownGood && !recovered {
		app.updateRedisIfWriter(writeRedis, app.userCache.Get())
	}
	app.log.Warn().
		Int("loaded_count", loadedCount).
		Int("kept_count", app.userCache.Len()).
		Bool("has_known_good", hasKnownGood).
		Str("reason", reasonAllRecordsRejected).
		Int64("consecutive_failures", failures).
		Msg(i18n.TWithLang(i18n.LangZH, "log.all_records_rejected_kept"))
}

func (app *App) initHMACKeys(cfg *cmd.Config) {
	if cfg.HMACKeys != "" {
		keys, err := cmd.ParseHMACKeys(cfg.HMACKeys)
		if err != nil {
			app.log.Warn().Err(err).Msg("WARDEN_HMAC_KEYS invalid, HMAC auth disabled")
		} else {
			app.hmacKeys = keys
		}
	}
}

// initHMACAudience reads the names a v3 signature may be bound to and whether
// unbound signatures are refused. ValidateConfig rejects invalid values during
// normal startup; a direct NewApp caller gets the stricter reading of each.
func (app *App) initHMACAudience() {
	audiences, err := cmd.ParseHMACAudiences(os.Getenv("WARDEN_HMAC_AUDIENCES"))
	if err != nil {
		app.log.Warn().Err(err).Msg("invalid WARDEN_HMAC_AUDIENCES; v3 signatures are rejected")
	}
	app.hmacAudiences = audiences
	required, err := cmd.ParseHMACRequireAudience(os.Getenv("WARDEN_HMAC_REQUIRE_AUDIENCE"))
	if err != nil {
		required = true
		app.log.Warn().Err(err).Msg("invalid WARDEN_HMAC_REQUIRE_AUDIENCE; requiring a signature bound to an audience")
	}
	app.hmacRequireAudience = required
}

func (app *App) configureIdentity(cfg *cmd.Config) {
	// Apply identity configuration (user_id derivation strategy + explicit-id requirement)
	// BEFORE any data is loaded so Normalize/validation observe a consistent policy.
	if strategy, ok := define.ParseUserIDStrategy(cfg.UserIDStrategy); ok {
		define.SetUserIDStrategy(strategy)
	} else {
		app.log.Warn().
			Str("value", cfg.UserIDStrategy).
			Msg("Unknown USER_ID_STRATEGY; falling back to legacy")
		define.SetUserIDStrategy(define.UserIDStrategyLegacy)
	}
	define.SetRequireExplicitUserID(cfg.RequireExplicitUserID)
}
