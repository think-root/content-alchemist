package parser

import (
	"content-alchemist/config"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func withGitHubAPI(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	original := githubAPIBaseURL
	githubAPIBaseURL = srv.URL
	t.Cleanup(func() {
		githubAPIBaseURL = original
		srv.Close()
	})
}

func TestGetRepoMetadataReturnsTopicsAndLanguage(t *testing.T) {
	withGitHubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/owner/repo" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
			t.Errorf("unexpected Accept header %q", got)
		}
		w.Header().Set("X-RateLimit-Remaining", "4321")
		_, _ = w.Write([]byte(`{"topics":["CLI"," rust ","cli",""],"language":"Rust"}`))
	})

	metadata, rate, err := GetRepoMetadata("https://github.com/owner/repo?tab=readme")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !reflect.DeepEqual(metadata.Topics, []string{"cli", "rust"}) {
		t.Errorf("topics = %v", metadata.Topics)
	}
	if metadata.Language == nil || *metadata.Language != "Rust" {
		t.Errorf("language = %v", metadata.Language)
	}
	if rate.Remaining != 4321 {
		t.Errorf("remaining = %d", rate.Remaining)
	}
}

func TestGetRepoMetadataRecordsNoTopicsAsEmpty(t *testing.T) {
	withGitHubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"topics":[],"language":null}`))
	})

	metadata, rate, err := GetRepoMetadata("https://github.com/owner/repo")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if metadata.Topics == nil || len(metadata.Topics) != 0 {
		t.Errorf("topics = %#v, want an empty non-nil slice", metadata.Topics)
	}
	if metadata.Language != nil {
		t.Errorf("language = %v, want nil", *metadata.Language)
	}
	if rate.Remaining != -1 || !rate.Reset.IsZero() {
		t.Errorf("rate = %+v, want unknown without headers", rate)
	}
}

func TestGetRepoMetadataErrors(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		headers   map[string]string
		wantGone  bool
		wantLimit bool
	}{
		{name: "not found", status: http.StatusNotFound, wantGone: true},
		{name: "blocked", status: http.StatusUnavailableForLegalReasons, wantGone: true},
		{name: "gone", status: http.StatusGone, wantGone: true},
		{name: "forbidden with retry-after", status: http.StatusForbidden, headers: map[string]string{"Retry-After": "30"}, wantLimit: true},
		{name: "rate limit", status: http.StatusForbidden, headers: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1700000000"}, wantLimit: true},
		{name: "secondary rate limit", status: http.StatusTooManyRequests, headers: map[string]string{"Retry-After": "60"}, wantLimit: true},
		{name: "forbidden", status: http.StatusForbidden, headers: map[string]string{"X-RateLimit-Remaining": "100"}},
		{name: "server error", status: http.StatusBadGateway},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			withGitHubAPI(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				for key, value := range tc.headers {
					w.Header().Set(key, value)
				}
				w.WriteHeader(tc.status)
			})

			_, _, err := GetRepoMetadata("https://github.com/owner/repo")
			if err == nil {
				t.Fatal("expected an error")
			}
			var gone *RepoGoneError
			var limited *RateLimitError
			if errors.As(err, &gone) != tc.wantGone {
				t.Errorf("RepoGoneError = %v, want %v (%v)", !tc.wantGone, tc.wantGone, err)
			}
			if errors.As(err, &limited) != tc.wantLimit {
				t.Errorf("RateLimitError = %v, want %v (%v)", !tc.wantLimit, tc.wantLimit, err)
			}
			if tc.wantLimit && limited.Reset.IsZero() {
				t.Error("expected a reset time")
			}
			if calls != 1 {
				t.Errorf("made %d requests, want exactly 1", calls)
			}
		})
	}
}

func TestDoRequestWithRetryKeepsHeaders(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if got := r.Header.Get("Authorization"); got != "token secret" {
			t.Errorf("attempt %d: Authorization = %q", calls, got)
		}
		if calls == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	req.Header.Set("Authorization", "token secret")

	res, err := doRequestWithRetry(req, 2)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	res.Body.Close()
	if calls != 2 {
		t.Errorf("calls = %d, want 2", calls)
	}
}

func TestGetRepoMetadataSendsTokenAndAPIVersion(t *testing.T) {
	original := config.GITHUB_TOKEN
	config.GITHUB_TOKEN = "secret"
	t.Cleanup(func() { config.GITHUB_TOKEN = original })

	withGitHubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "token secret" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("X-GitHub-Api-Version"); got != "2022-11-28" {
			t.Errorf("X-GitHub-Api-Version = %q", got)
		}
		w.Header().Set("X-RateLimit-Reset", "1700000000")
		_, _ = w.Write([]byte(`{"topics":[]}`))
	})

	_, rate, err := GetRepoMetadata("https://github.com/owner/repo")
	if err != nil {
		t.Fatal(err)
	}
	if rate.Reset.Unix() != 1700000000 {
		t.Errorf("reset = %v", rate.Reset)
	}
}
