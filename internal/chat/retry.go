package chat

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

type RetryPolicy struct {
	MaxRetries int
	BaseDelay  time.Duration
	MaxDelay   time.Duration
}

func DefaultRetryPolicy() *RetryPolicy {
	return &RetryPolicy{MaxRetries: 3, BaseDelay: 2 * time.Second, MaxDelay: time.Minute}
}

func (p RetryPolicy) delay(attempt int) time.Duration {
	delay := min(p.BaseDelay, p.MaxDelay)
	for i := 1; i < attempt && delay > 0 && delay < p.MaxDelay; i++ {
		delay += min(delay, p.MaxDelay-delay)
	}
	return delay
}

var (
	accountLimit = regexp.MustCompile("(?i)GoUsageLimitError|FreeUsageLimitError|monthly usage limit reached|available balance|insufficient_quota|out of budget|quota exceeded|billing|subscription_sharing_.*usage_limit_exceeded|\\b1308\\b")
	nonOverflow  = regexp.MustCompile("(?i)^(throttling error|service unavailable):|rate limit|too many requests")
	contextLimit = regexp.MustCompile("(?i)prompt (is )?too long|prompt exceeds max length|context limit was exceeded" +
		"|context (window|length|size).*exceed|exceed.*context (window|length|size)|context_(length|window)_exceeded" +
		"|\\brequest_too_large\\b|decoded body exceeds [0-9]+ bytes|input is too long for requested model" +
		"|input token count.*exceeds the maximum|maximum prompt length is [0-9]+|reduce the length of the messages" +
		"|maximum context length is [0-9]+ tokens|exceeds (the )?maximum allowed input length|greater than the context length" +
		"|input \\([0-9]+ tokens\\) is longer than the model|exceeds the limit of [0-9]+|exceeded model token limit" +
		"|too large for model with [0-9]+ maximum context length|prompt has [0-9,]+ tokens?, but the configured context size" +
		"|range of input length should be|too many tokens|token limit exceeded|rejected the request size|^(HTTP )?413(\\s|:|$)")
	transient = regexp.MustCompile("(?i)overloaded|server_busy|servers are currently busy|high demand|model is at capacity|admission ceiling|rate.?limit|too many requests|^throttling error:|rate increased too quickly|\\b(429|500|502|503|504|520|524|525)\\b|service.?(is.?)?(temporarily.?)?unavailable|provider.?(is.?)?temporarily.?unavailable|server.?error|internal.?error|provider.?returned.?(an.?)?error|api_error|upstream.?request.?failed|upstream_stream_read_error|stream was interrupted|stream ended before|ended without|network.?error|connection.?(error|refused|lost|closed|reset)|fetch failed|other side closed|socket hang up|timed? out|timeout|\\b(ECONNRESET|ECONNABORTED|ECONNREFUSED|ETIMEDOUT|EPIPE|ENOTFOUND|EAI_AGAIN)\\b")
)

type httpRequestError struct {
	provider        string
	status          int
	quotaLimit      bool
	contextOverflow bool
}

func (e *httpRequestError) Error() string {
	return fmt.Sprintf("%s request failed (HTTP %d)", e.provider, e.status)
}

func providerHTTPError(provider string, status int, rejection openAIRejection) error {
	detail := rejection.Code + " " + rejection.Type + " " + rejection.Message
	return &httpRequestError{provider: provider, status: status, quotaLimit: accountLimit.MatchString(detail), contextOverflow: !nonOverflow.MatchString(strings.TrimSpace(detail)) && (rejection.contextLimited() || contextLimit.MatchString(detail))}
}

// IsContextOverflow reports provider errors that are eligible for compaction.
func IsContextOverflow(result Result) bool {
	if result.Err == nil || result.StopReason == "interrupted" {
		return false
	}
	var httpErr *httpRequestError
	if errors.As(result.Err, &httpErr) {
		return httpErr.contextOverflow || httpErr.status == 413
	}
	message := result.Err.Error()
	return !nonOverflow.MatchString(message) && contextLimit.MatchString(message)
}

func isRetryable(result Result) bool {
	err := result.Err
	if err == nil || result.StopReason == "interrupted" || errors.Is(err, context.Canceled) {
		return false
	}
	var httpErr *httpRequestError
	if errors.As(err, &httpErr) && httpErr.quotaLimit {
		return false
	}
	message := err.Error()
	if accountLimit.MatchString(message) || IsContextOverflow(result) {
		return false
	}
	return errors.Is(err, errOANetwork) || errors.Is(err, errOAIncomplete) || transient.MatchString(message)
}
