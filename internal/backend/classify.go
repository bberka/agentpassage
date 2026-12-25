package backend

import (
	"context"
	"errors"
	"net"
	"regexp"
	"strings"
)

// These patterns decide whether apx disables an account or marks it signed
// out, so they match whole phrases, not words that merely appear in an error.
var (
	restrictedRe = regexp.MustCompile(`(?i)\b(account|organi[sz]ation|user)\b[\s:]+(\w+\s+){0,3}?(restricted|suspended|banned|disabled|deactivated|terminated)\b` +
		`|\b(restricted|suspended|banned|disabled|terminated)\b.{0,80}\bterms of service\b` +
		`|\bterms of service\b.{0,80}\b(restricted|suspended|banned|disabled|terminated)\b`)
	rateLimitRe = regexp.MustCompile(`(?i)\b429\b|rate.?limit|too many requests|quota|(usage|weekly|daily|hourly|5[- ]?hour) limit|resource.?exhausted|out of (quota|usage|credits)`)
	// Some flat-rate plans (e.g. Vercel Token Pass) return HTTP 403 rather than
	// 429/402 when a scoped key exhausts its allowance or requests an unsupported model.
	quotaExhausted403Re = regexp.MustCompile(`(?i)(token.?pass|allowance|credits?).{0,40}(used up|exhausted|depleted|exceeded|limit)|out of (quota|usage|credits)`)
	modelScope403Re     = regexp.MustCompile(`(?i)can only be used with token.?pass models|not (available|supported|allowed) (on|for|with) token.?pass`)
	signedOutRe         = regexp.MustCompile(`(?i)\b40[13]\b|unauthenticated|unauthori[sz]ed|not (logged|signed) in` +
		`|(log|sign)[ -]?in required|please (log|sign) ?in|authentication.?(required|failed|error|fails)` +
		`|invalid.{0,20}(api.?key|credentials|auth\w*|access token|refresh token)|(token|session|credentials?) (has |have |is )?(expired|revoked)` +
		`|auth_required`)
)

// ClassifyAgentError reads the error text of an ACP or CLI agent, which has no
// HTTP status to go by.
func ClassifyAgentError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := AsBackendError(err); ok {
		return err
	}
	msg := err.Error()
	switch {
	case restrictedRe.MatchString(msg):
		return &BackendError{Kind: ErrKindRestricted, StatusCode: 403, Message: msg, Cause: err}
	case rateLimitRe.MatchString(msg):
		return &BackendError{Kind: ErrKindRateLimit, StatusCode: 429, Message: msg, RetryAfter: ParseResetDurationSeconds(msg), Cause: err}
	case signedOutRe.MatchString(msg):
		return &BackendError{Kind: ErrKindAuth, StatusCode: 401, Message: msg, Cause: err}
	default:
		return &BackendError{Kind: ErrKindTransient, StatusCode: 502, Message: strings.TrimSpace(msg), Cause: err}
	}
}

// IsDialError reports whether err is a failure to connect, as when nothing is
// listening at the address. A caller that gave up is not one.
func IsDialError(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial" && !errors.Is(err, context.Canceled)
}
