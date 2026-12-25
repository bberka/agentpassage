package backend

import "testing"

func TestParseResetDurationSeconds(t *testing.T) {
	cases := []struct {
		name string
		msg  string
		want int
	}{
		{
			name: "compact compound with preceding window mention",
			msg:  "You have hit your 5h usage limit. Resets in 48m24s.",
			want: 48*60 + 24,
		},
		{
			name: "compact hms compound",
			msg:  "Rate limit resets in 2h15m30s",
			want: 2*3600 + 15*60 + 30,
		},
		{
			name: "hours and minutes spaced",
			msg:  "Rate limit exceeded. Please try again in 2h 15m.",
			want: 2*3600 + 15*60,
		},
		{
			name: "retry after seconds",
			msg:  "HTTP 429 Too Many Requests: retry after 90s",
			want: 90,
		},
		{
			name: "retry-after bare integer seconds",
			msg:  "rate limit hit (retry-after: 120)",
			want: 120,
		},
		{
			name: "english words with and",
			msg:  "Quota exhausted, try again in 1 hour and 30 minutes",
			want: 5400,
		},
		{
			name: "capped at 6 hours",
			msg:  "Monthly quota reached. Resets in 12d 4h",
			want: 6 * 3600,
		},
		{
			name: "window mention without reset cue returns zero",
			msg:  "Rate limit exceeded on 5h window",
			want: 0,
		},
		{
			name: "empty",
			msg:  "",
			want: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParseResetDurationSeconds(tc.msg); got != tc.want {
				t.Fatalf("ParseResetDurationSeconds(%q) = %d, want %d", tc.msg, got, tc.want)
			}
		})
	}
}

func TestClassifyHTTPStatusVercelTokenPass(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   ErrorKind
	}{
		{
			name:   "token pass allowance exhausted",
			status: 403,
			body:   `{"error":{"message":"Your Vercel Token Pass credits are used up until your next billing cycle.","type":"no_providers_available"}}`,
			want:   ErrKindRateLimit,
		},
		{
			name:   "token pass non-featured model",
			status: 403,
			body:   `{"error":{"message":"This API key is scoped to Vercel Token Pass and can only be used with Token Pass models.","type":"no_providers_available"}}`,
			want:   ErrKindClient,
		},
		{
			name:   "generic 403 remains auth",
			status: 403,
			body:   `{"error":{"message":"Forbidden.","type":"access_denied"}}`,
			want:   ErrKindAuth,
		},
		{
			name:   "suspended account remains restricted",
			status: 403,
			body:   `{"error":{"message":"Account suspended for terms of service violation"}}`,
			want:   ErrKindRestricted,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyHTTPStatus(tc.status, tc.body); got != tc.want {
				t.Errorf("ClassifyHTTPStatus(%d, %q) = %q, want %q", tc.status, tc.body, got, tc.want)
			}
		})
	}
}
