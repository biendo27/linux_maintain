package api

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	transient  = regexp.MustCompile(`(?i)temporary failure|temporary error|timeout was reached|timed out|connection (reset|refused)|could not resolve|network is unreachable|name resolution|network request failed|ECONNRESET|ETIMEDOUT|EAI_AGAIN|TLS handshake timeout|curl: \((5|6|7|18|28|52|55|56)\)|(HTTP(/\S+)?|error|status|code|returned error)\s*[:=]?\s*(408|429|50[0234])\b|too many requests|rate limit exceeded`)
	permanent  = regexp.MustCompile(`(?i)unauthorized|authentication failed|invalid (credential|config)|forbidden|permission denied|certificate verify failed|payment required|signature (failed|invalid)|hash mismatch|login required|no space left|could not get lock|requires login`)
	retryAfter = regexp.MustCompile(`(?im)^\s*retry-after:\s*([^\r\n]+)`)
)

// RetryDelay honors bounded server delays. Never retry a permanent failure
// just because the same log also mentions a transient transport error.
func RetryDelay(output string, attempt int) (time.Duration, bool) {
	if attempt < 0 || attempt >= 3 || permanent.MatchString(output) || !transient.MatchString(output) {
		return 0, false
	}
	header := retryAfter.FindStringSubmatch(output)
	if header == nil {
		return time.Second << (attempt + 1), true
	}
	value := strings.TrimSpace(header[1])
	n, err := strconv.ParseUint(value, 10, 32)
	if err != nil {
		at, err := http.ParseTime(value)
		if err != nil {
			return 0, false
		}
		n = uint64(max(1, int(time.Until(at).Seconds())+1))
	}
	return max(1, time.Duration(n)) * time.Second, n <= 90
}
