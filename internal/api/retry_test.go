package api

import (
	"net/http"
	"testing"
	"time"
)

func TestRetryDelay(t *testing.T) {
	for _, tc := range []struct {
		message          string
		attempt, seconds int
	}{
		{"HTTP 503", 0, 2}, {"EAI_AGAIN", 1, 4}, {"curl: (28) operation timed out", 2, 8},
		{"HTTP/2 429\nRetry-After: 9", 0, 9}, {"Too many requests\nretry-after: 90", 0, 90},
		{"HTTP 429\nRetry-After: 0", 0, 1},
		{"HTTP 503\nRetry-After: " + time.Now().UTC().Add(-time.Hour).Format(http.TimeFormat), 0, 1},
		{"HTTP 429\nRetry-After: 300", 0, 0}, {"HTTP 429\nRetry-After: invalid", 0, 0},
		{"HTTP 429\nRetry-After: " + time.Now().UTC().Add(time.Hour).Format(http.TimeFormat), 0, 0},
		{"authentication failed: timed out", 0, 0}, {"permission denied: EAI_AGAIN", 1, 0}, {"certificate verify failed: HTTP 503", 1, 0},
		{"Could not get lock: temporary failure", 0, 0}, {"HTTP 503", 3, 0}, {"HTTP 503", -1, 0}, {"HTTP 501", 0, 0}, {"nothing to do", 0, 0},
	} {
		delay, ok := RetryDelay(tc.message, tc.attempt)
		if ok != (tc.seconds > 0) || ok && delay != time.Duration(tc.seconds)*time.Second {
			t.Errorf("RetryDelay(%q,%d) = %s, %v", tc.message, tc.attempt, delay, ok)
		}
	}
}
