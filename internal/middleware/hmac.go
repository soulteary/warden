// Package middleware provides HMAC signature verification for service-to-service auth.
package middleware

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/soulteary/warden/internal/define"
	"github.com/soulteary/warden/internal/logger"
	"github.com/soulteary/warden/internal/serviceauth"
)

const (
	headerSignature = "X-Signature"
	headerTimestamp = "X-Timestamp"
	headerKeyID     = "X-Key-Id"
	headerNonce     = "X-Nonce"
	headerVersion   = "X-Signature-Version"

	// signatureV1 is the legacy canonical form: METHOD + PATH(+QUERY) + TS + BODY_HASH.
	signatureV1 = "v1"
	// signatureV2 is the current canonical form:
	//   METHOD\nPATH_AND_QUERY\nKEY_ID\nTIMESTAMP\nNONCE\nSHA256_HEX(body)
	signatureV2 = "v2"
	// signatureV3 is the v2 form bound to the instance that is meant to
	// receive the request:
	//   "v3"\nAUDIENCE\nMETHOD\nPATH_AND_QUERY\nKEY_ID\nTIMESTAMP\nNONCE\nSHA256_HEX(body)
	// AUDIENCE is a name the operator gives this instance. It is never taken
	// from the request: a Host header is chosen by whoever sends the request,
	// and a reverse proxy may rewrite it.
	signatureV3 = "v3"

	// defaultMaxTimestampToleranceSec is the hard upper bound on the configurable
	// timestamp tolerance. It bounds the replay window even if an operator sets an
	// unreasonably large tolerance.
	defaultMaxTimestampToleranceSec = 300
)

// ReplayObserver is called when a v2 request is rejected as a replay. It lets the
// caller record a metric without this package importing prommetrics (avoids an
// import cycle and keeps the middleware dependency-light).
type ReplayObserver func()

// HMACConfig holds HMAC verification settings.
//
//nolint:govet // fieldalignment: readability over a few bytes for a config struct
type HMACConfig struct {
	// ServicePolicies optionally requires HMAC v2 and authorizes each operation.
	ServicePolicies map[string]serviceauth.Policy
	// Keys maps key_id -> secret for verification.
	Keys map[string]string
	// TimestampToleranceSec is the allowed clock skew in seconds (default 60). It is
	// clamped to MaxTimestampToleranceSec.
	TimestampToleranceSec int
	// MaxTimestampToleranceSec is the hard upper bound on the tolerance (default 300).
	MaxTimestampToleranceSec int
	// AllowV1 keeps the legacy v1 canonical form acceptable during migration. Nil
	// defaults to false; callers must explicitly opt in to the deprecated protocol.
	AllowV1 *bool
	// Audiences are the names of this instance that a v3 signature may be
	// bound to. A v3 request is accepted when its signature verifies with one
	// of them. Empty means v3 requests are rejected.
	Audiences []string
	// RequireAudience rejects the v1 and v2 forms, which are not bound to an
	// instance: a request signed for another instance that shares the key is
	// then refused even inside the timestamp window.
	RequireAudience bool
	// ReplayGuard rejects reused v2 nonces within the timestamp window. When nil a
	// process-local in-memory guard is used. See ReplayGuard docs for the multi-replica
	// limitation.
	ReplayGuard ReplayGuard
	// OnReplayRejected, when set, is called each time a v2 request is rejected as a replay.
	OnReplayRejected ReplayObserver
	// OnV1Used, when set, is called when a request is accepted via the legacy v1 form
	// (used to emit a deprecation metric).
	OnV1Used ReplayObserver
}

// normalized returns a copy of cfg with defaults and bounds applied.
//
//nolint:gocritic // hugeParam: the configuration is taken by value, so the caller cannot change it afterwards
func (cfg HMACConfig) normalized() HMACConfig {
	if cfg.Keys == nil {
		cfg.Keys = make(map[string]string)
	}
	if cfg.AllowV1 == nil {
		allowV1 := false
		cfg.AllowV1 = &allowV1
	}
	if cfg.MaxTimestampToleranceSec <= 0 {
		cfg.MaxTimestampToleranceSec = defaultMaxTimestampToleranceSec
	}
	if cfg.TimestampToleranceSec <= 0 {
		cfg.TimestampToleranceSec = 60
	}
	if cfg.TimestampToleranceSec > cfg.MaxTimestampToleranceSec {
		cfg.TimestampToleranceSec = cfg.MaxTimestampToleranceSec
	}
	if cfg.ReplayGuard == nil {
		cfg.ReplayGuard = defaultReplayGuard
	}
	return cfg
}

// defaultReplayGuard is a shared single-node guard used when a config does not
// supply one. It bounds memory to a generous cap.
var defaultReplayGuard = NewMemoryReplayGuard(1 << 20)

// HMACAuth verifies complete signature, timestamp and key-ID headers. Missing
// any required header passes to the next handler, which must enforce any other
// authentication policy. A complete but invalid signature returns 401, including
// an unknown or unconfigured key. V2 binds a nonce and rejects replays; v3 also
// binds the name of the receiving instance; legacy v1 is accepted only when
// AllowV1 is enabled. Server routes use ServiceAuthChain
// for their combined credential and service-policy selection.
//
//nolint:gocritic // hugeParam: the configuration is taken by value, so the caller cannot change it afterwards
func HMACAuth(cfg HMACConfig) func(http.Handler) http.Handler {
	c := cfg.normalized()
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sig := r.Header.Get(headerSignature)
			tsStr := r.Header.Get(headerTimestamp)
			keyID := r.Header.Get(headerKeyID)
			if sig == "" || tsStr == "" || keyID == "" {
				next.ServeHTTP(w, r)
				return
			}
			if verifyHMAC(c, r, sig, tsStr, keyID) {
				next.ServeHTTP(w, r)
				return
			}
			writeUnauthorized(w, r)
		})
	}
}

func writeUnauthorized(w http.ResponseWriter, _ *http.Request) {
	http.Error(w, "Unauthorized", http.StatusUnauthorized)
}

// Principal identifiers attached to authenticated requests. None of them is a
// secret: an HMAC key ID is sent in clear in X-Key-Id, a certificate is public,
// and the API key principal is a constant because only one key is configured.
// The rate limiter adds the client address to that constant.
const (
	principalAPIKey     = "api-key"
	principalHMACPrefix = "hmac:"
	principalMTLSPrefix = "mtls:"
)

// mtlsPrincipal identifies a client certificate by the SHA-256 of its DER
// encoding. The subject is not used: two certificates may share it.
func mtlsPrincipal(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return principalMTLSPrefix + hex.EncodeToString(sum[:])
}

// ServiceAuthChain selects authentication per request. Without ServicePolicies,
// a TLS peer certificate accepted by the configured server TLS policy bypasses
// header authentication. Otherwise complete HMAC headers with configured keys
// are verified; invalid signatures return 401 without API-key fallback. Requests
// outside that complete HMAC branch reach apiKeyMiddleware. Legacy v1 requires
// AllowV1. With ServicePolicies enabled, only authenticated HMAC v2 key IDs and
// their allowed actions are accepted; API keys and mTLS do not bypass policy.
//
// An accepted request reaches next carrying its principal (PrincipalFromContext):
// the HMAC key ID, the client certificate fingerprint, or a constant for the
// API key.
//
//nolint:gocritic // hugeParam: the configuration is taken by value, so the caller cannot change it afterwards
func ServiceAuthChain(hmacCfg HMACConfig, apiKeyMiddleware func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	c := hmacCfg.normalized()
	return func(next http.Handler) http.Handler {
		apiKeyNext := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, WithPrincipal(r, principalAPIKey))
		})
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.ServicePolicies != nil {
				servePolicyAuthenticated(&c, next, w, r)
				return
			}
			if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
				next.ServeHTTP(w, WithPrincipal(r, mtlsPrincipal(r.TLS.PeerCertificates[0])))
				return
			}
			sig := r.Header.Get(headerSignature)
			tsStr := r.Header.Get(headerTimestamp)
			keyID := r.Header.Get(headerKeyID)
			if sig != "" && tsStr != "" && keyID != "" && len(c.Keys) > 0 {
				if verifyHMAC(c, r, sig, tsStr, keyID) {
					next.ServeHTTP(w, WithPrincipal(r, principalHMACPrefix+keyID))
					return
				}
				writeUnauthorized(w, r)
				return
			}
			apiKeyMiddleware(apiKeyNext).ServeHTTP(w, r)
		})
	}
}

// verifyHMAC reads the body, verifies the signature (v2 preferred, v1 accepted when
// allowed) and returns true if valid. It restores r.Body for downstream handlers
// when the body is within maxSignedBodyBytes; a larger or unreadable body fails
// verification. Secrets are never logged.
//
//nolint:gocritic // hugeParam: the configuration is taken by value, so the caller cannot change it afterwards
func verifyHMAC(cfg HMACConfig, r *http.Request, sig, tsStr, keyID string) bool {
	cfg = cfg.normalized()
	secret, ok := cfg.Keys[keyID]
	if !ok || strings.TrimSpace(secret) == "" {
		logger.FromRequest(r).Debug().Str("key_id", keyID).Msg("hmac: unknown key_id")
		return false
	}
	ts, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		logger.FromRequest(r).Debug().Err(err).Msg("hmac: invalid timestamp")
		return false
	}
	now := time.Now().Unix()
	tol := int64(cfg.TimestampToleranceSec)
	if ts < now-tol || ts > now+tol {
		logger.FromRequest(r).Debug().Int64("ts", ts).Int64("now", now).Msg("hmac: timestamp out of range")
		return false
	}

	bodyHash, ok := readBodyHash(r)
	if !ok {
		return false
	}

	return cfg.verifySignatureVersion(r, keyID, secret, sig, tsStr, bodyHash, ts)
}

func (cfg *HMACConfig) verifySignatureVersion(r *http.Request, keyID, secret, sig, tsStr, bodyHash string, ts int64) bool {
	version := r.Header.Get(headerVersion)
	nonce := r.Header.Get(headerNonce)

	// Decide which canonical form(s) to try:
	//   - explicit "v2"      => v2 only
	//   - explicit "v1"      => v1 only (when AllowV1)
	//   - no version header  => try v2 when a nonce is present, then v1 (when AllowV1)
	// This maximizes migration compatibility without weakening either form.
	switch version {
	case signatureV3:
		return cfg.verifyV3(r, keyID, secret, sig, tsStr, nonce, bodyHash)
	case signatureV2:
		if cfg.RequireAudience {
			logger.FromRequest(r).Debug().Msg("hmac: v2 rejected; a signature bound to an audience (v3) is required")
			return false
		}
		return cfg.verifyV2(r, keyID, secret, sig, tsStr, nonce, bodyHash)
	case signatureV1, "":
		if cfg.RequireAudience {
			logger.FromRequest(r).Debug().Msg("hmac: unbound signature rejected; a signature bound to an audience (v3) is required")
			return false
		}
		if version == "" && nonce != "" {
			if cfg.verifyV2(r, keyID, secret, sig, tsStr, nonce, bodyHash) {
				return true
			}
			// Fall through to v1 (when allowed): a legacy signer might coincidentally
			// send a nonce header; do not silently reject during migration.
		}
		if *cfg.AllowV1 && verifyV1(r, secret, sig, ts, bodyHash) {
			if cfg.OnV1Used != nil {
				cfg.OnV1Used()
			}
			return true
		}
		return false
	default:
		logger.FromRequest(r).Debug().Str("version", version).Msg("hmac: unknown signature version")
		return false
	}
}

// verifyV2 checks the v2 canonical form and enforces nonce replay rejection.
func (cfg *HMACConfig) verifyV2(r *http.Request, keyID, secret, sig, tsStr, nonce, bodyHash string) bool {
	if nonce == "" {
		logger.FromRequest(r).Debug().Msg("hmac: v2 missing nonce")
		return false
	}
	canonical := r.Method + "\n" + escapedPathAndQuery(r) + "\n" + keyID + "\n" + tsStr + "\n" + nonce + "\n" + bodyHash
	if !equalHMAC(secret, canonical, sig) {
		logger.FromRequest(r).Debug().Msg("hmac: v2 signature mismatch")
		return false
	}
	return cfg.acceptNonce(r, keyID, nonce)
}

// verifyV3 checks the v3 canonical form against every configured audience and
// enforces nonce replay rejection. The audience is part of the signed text, so
// a request signed for an instance with another name does not verify here.
func (cfg *HMACConfig) verifyV3(r *http.Request, keyID, secret, sig, tsStr, nonce, bodyHash string) bool {
	if nonce == "" {
		logger.FromRequest(r).Debug().Msg("hmac: v3 missing nonce")
		return false
	}
	if len(cfg.Audiences) == 0 {
		logger.FromRequest(r).Debug().Msg("hmac: v3 rejected; no audience is configured (WARDEN_HMAC_AUDIENCES)")
		return false
	}
	request := r.Method + "\n" + escapedPathAndQuery(r) + "\n" + keyID + "\n" + tsStr + "\n" + nonce + "\n" + bodyHash
	matched := false
	for _, audience := range cfg.Audiences {
		// Every audience is checked: the time taken does not depend on which
		// one matched.
		if equalHMAC(secret, signatureV3+"\n"+audience+"\n"+request, sig) {
			matched = true
		}
	}
	if !matched {
		logger.FromRequest(r).Debug().Msg("hmac: v3 signature mismatch")
		return false
	}
	return cfg.acceptNonce(r, keyID, nonce)
}

// acceptNonce enforces single use of a nonce within the timestamp window. It
// is called only after the signature verified.
func (cfg *HMACConfig) acceptNonce(r *http.Request, keyID, nonce string) bool {
	// The replay key binds the key_id + nonce so different keys cannot collide.
	replayKey := keyID + ":" + nonce
	ttl := time.Duration(cfg.TimestampToleranceSec)*time.Second*2 + time.Second
	seenBefore, err := cfg.ReplayGuard.SeenBefore(replayKey, ttl)
	if err != nil {
		logger.FromRequest(r).Debug().Err(err).Msg("hmac: replay guard unavailable; request rejected")
		return false
	}
	if seenBefore {
		logger.FromRequest(r).Debug().Msg("hmac: nonce replay rejected")
		if cfg.OnReplayRejected != nil {
			cfg.OnReplayRejected()
		}
		return false
	}
	return true
}

// verifyV1 checks the legacy canonical form: METHOD + PATH(+QUERY) + TS + BODY_HASH.
func verifyV1(r *http.Request, secret, sig string, ts int64, bodyHash string) bool {
	message := r.Method + pathAndQuery(r) + strconv.FormatInt(ts, 10) + bodyHash
	return equalHMAC(secret, message, sig)
}

// equalHMAC computes HMAC-SHA256(secret, message) and constant-time compares it to
// the hex-encoded expected signature.
func equalHMAC(secret, message, sig string) bool {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(message))
	expected := hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(sig), []byte(expected))
}

// maxSignedBodyBytes bounds how much request body is buffered to compute the
// signed body hash. The read happens before the signature is known to be valid,
// so it must not depend on an outer body-limit middleware being present.
const maxSignedBodyBytes = define.MAX_REQUEST_BODY_SIZE

// readBodyHash reads and restores r.Body, returning the hex SHA-256 of the body.
// For an empty body it returns the hash of the empty string, matching the SDK.
// It reads at most maxSignedBodyBytes; ok is false when the body is larger or
// cannot be read, in which case the request must be rejected.
func readBodyHash(r *http.Request) (bodyHash string, ok bool) {
	if r.Body == nil || r.Body == http.NoBody {
		h := sha256.Sum256(nil)
		return hex.EncodeToString(h[:]), true
	}
	if r.ContentLength > maxSignedBodyBytes {
		logger.FromRequest(r).Warn().Int64("content_length", r.ContentLength).Msg("hmac: request body exceeds limit")
		return "", false
	}
	// Read one byte past the limit so an oversized body is detected without
	// buffering it.
	data, err := io.ReadAll(io.LimitReader(r.Body, maxSignedBodyBytes+1))
	if err != nil {
		logger.FromRequest(r).Warn().Err(err).Msg("hmac: failed to read body")
		return "", false
	}
	if len(data) > maxSignedBodyBytes {
		logger.FromRequest(r).Warn().Msg("hmac: request body exceeds limit")
		return "", false
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:]), true
}

// pathAndQuery returns the request path (r.URL.Path) plus raw query when present.
// The legacy v1 canonical form uses this exact form for byte-identical compatibility
// with existing signers and the historical middleware.
func pathAndQuery(r *http.Request) string {
	path := r.URL.Path
	if r.URL.RawQuery != "" {
		path += "?" + r.URL.RawQuery
	}
	return path
}

// escapedPathAndQuery returns EscapedPath (defaulting to "/") plus raw query. This
// matches the SDK's v2 signer, which uses url.EscapedPath so reserved characters are
// canonicalized identically on both sides.
func escapedPathAndQuery(r *http.Request) string {
	p := r.URL.EscapedPath()
	if p == "" {
		p = "/"
	}
	if r.URL.RawQuery != "" {
		return p + "?" + r.URL.RawQuery
	}
	return p
}
