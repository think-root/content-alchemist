package parser

import (
	"content-alchemist/config"
	"content-alchemist/database"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// githubAPIBaseURL is a variable so tests can point it at a local server.
var githubAPIBaseURL = "https://api.github.com"

// RepoGoneError means GitHub no longer serves the repository: deleted, made
// private, or blocked (404, 410, 451). Retrying will not help.
type RepoGoneError struct {
	Repo       string
	StatusCode int
}

func (e *RepoGoneError) Error() string {
	return fmt.Sprintf("repository %s is not available on GitHub (status %d)", e.Repo, e.StatusCode)
}

// RateLimitError means GitHub refused the request for exceeding the API rate
// limit. Reset is when the limit resets, zero if GitHub did not say.
type RateLimitError struct {
	Reset time.Time
}

func (e *RateLimitError) Error() string {
	if e.Reset.IsZero() {
		return "GitHub API rate limit exceeded"
	}
	return fmt.Sprintf("GitHub API rate limit exceeded until %s", e.Reset.UTC().Format(time.RFC3339))
}

// RateLimitStatus is what GitHub reported about the API quota on a response.
// Remaining is -1 and Reset is zero when GitHub reported nothing.
type RateLimitStatus struct {
	Remaining int
	Reset     time.Time
}

// GetRepoMetadata asks the GitHub API for a repository's topics and primary
// language. It makes a single attempt: callers either treat metadata as
// optional or come back later, and retrying a rate-limited request only burns
// more of the limit.
func GetRepoMetadata(repoURL string) (metadata database.RepoMetadata, rate RateLimitStatus, err error) {
	rate.Remaining = -1

	normalized, err := NormalizeRepoURL(repoURL)
	if err != nil {
		return metadata, rate, err
	}
	repo := strings.TrimPrefix(normalized, "https://github.com/")

	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/repos/%s", githubAPIBaseURL, repo), nil)
	if err != nil {
		return metadata, rate, fmt.Errorf("error creating HTTP request: %w", err)
	}
	req.Header.Set("User-Agent", "content-alchemist")
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if config.GITHUB_TOKEN != "" {
		req.Header.Set("Authorization", "token "+config.GITHUB_TOKEN)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return metadata, rate, fmt.Errorf("error requesting metadata for %s: %w", repo, err)
	}
	defer resp.Body.Close()

	if value, parseErr := strconv.Atoi(resp.Header.Get("X-RateLimit-Remaining")); parseErr == nil {
		rate.Remaining = value
	}
	rate.Reset = rateLimitReset(resp.Header)

	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone || resp.StatusCode == http.StatusUnavailableForLegalReasons:
		return metadata, rate, &RepoGoneError{Repo: repo, StatusCode: resp.StatusCode}
	case resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode == http.StatusForbidden && (rate.Remaining == 0 || resp.Header.Get("Retry-After") != "")):
		return metadata, rate, &RateLimitError{Reset: rate.Reset}
	default:
		return metadata, rate, fmt.Errorf("unexpected status %d fetching metadata for %s", resp.StatusCode, repo)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return metadata, rate, fmt.Errorf("error reading metadata for %s: %w", repo, err)
	}

	var payload struct {
		Topics   []string `json:"topics"`
		Language *string  `json:"language"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return metadata, rate, fmt.Errorf("error decoding metadata for %s: %w", repo, err)
	}

	metadata.Topics = normalizeTopics(payload.Topics)
	if payload.Language != nil && strings.TrimSpace(*payload.Language) != "" {
		language := strings.TrimSpace(*payload.Language)
		metadata.Language = &language
	}
	return metadata, rate, nil
}

// normalizeTopics lowercases, trims and dedupes topics, and never returns nil:
// an empty slice records "fetched, no topics".
func normalizeTopics(raw []string) []string {
	topics := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, topic := range raw {
		topic = strings.ToLower(strings.TrimSpace(topic))
		if topic == "" || seen[topic] {
			continue
		}
		seen[topic] = true
		topics = append(topics, topic)
	}
	return topics
}

func rateLimitReset(header http.Header) time.Time {
	if seconds, err := strconv.Atoi(header.Get("Retry-After")); err == nil {
		return time.Now().Add(time.Duration(seconds) * time.Second)
	}
	if epoch, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		return time.Unix(epoch, 0)
	}
	return time.Time{}
}
