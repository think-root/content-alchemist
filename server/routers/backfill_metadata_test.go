package routers

import (
	"content-alchemist/database"
	"content-alchemist/parser"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeMetadataResult struct {
	metadata  database.RepoMetadata
	remaining int
	reset     time.Time
	err       error
}

func stubRepoMetadata(t *testing.T, results map[string]fakeMetadataResult) *[]string {
	t.Helper()
	calls := []string{}
	original := getRepoMetadata
	getRepoMetadata = func(url string) (database.RepoMetadata, parser.RateLimitStatus, error) {
		calls = append(calls, url)
		result, ok := results[url]
		if !ok {
			return database.RepoMetadata{}, parser.RateLimitStatus{Remaining: -1}, errors.New("unexpected url " + url)
		}
		return result.metadata, parser.RateLimitStatus{Remaining: result.remaining, Reset: result.reset}, result.err
	}
	t.Cleanup(func() { getRepoMetadata = original })
	return &calls
}

func postBackfill(t *testing.T, body string) (int, backfillMetadataResponse) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/think-root/api/backfill-metadata/", strings.NewReader(body))
	rec := httptest.NewRecorder()
	BackfillMetadata(rec, req)

	var envelope struct {
		Data backfillMetadataResponse `json:"data"`
	}
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("failed to decode %q: %v", rec.Body.String(), err)
		}
	}
	return rec.Code, envelope.Data
}

func addUnfetched(t *testing.T, urls ...string) {
	t.Helper()
	for _, url := range urls {
		if err := database.AddRepositoryToDB(url, "text", nil); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBackfillMetadataFillsAndMarksGone(t *testing.T) {
	setupRepositoryTestDB(t)
	addUnfetched(t, "https://github.com/a/one", "https://github.com/a/gone", "https://github.com/a/flaky")

	language := "Go"
	stubRepoMetadata(t, map[string]fakeMetadataResult{
		"https://github.com/a/one":   {metadata: database.RepoMetadata{Topics: []string{"cli"}, Language: &language}, remaining: 100},
		"https://github.com/a/gone":  {err: &parser.RepoGoneError{Repo: "a/gone", StatusCode: 404}, remaining: 99},
		"https://github.com/a/flaky": {err: errors.New("timeout"), remaining: 98},
	})

	code, resp := postBackfill(t, `{}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if resp.Status != "ok" || resp.Updated != 1 || resp.NotFound != 1 || len(resp.Failed) != 1 || resp.Remaining != 1 {
		t.Errorf("response = %+v", resp)
	}

	gone, err := database.GetRepositoryByIDOrURL("https://github.com/a/gone", false)
	if err != nil {
		t.Fatal(err)
	}
	if gone.Topics == nil || len(gone.Topics) != 0 {
		t.Errorf("gone repository topics = %#v, want empty", gone.Topics)
	}
}

func TestBackfillMetadataStopsAtRateLimit(t *testing.T) {
	setupRepositoryTestDB(t)
	addUnfetched(t, "https://github.com/a/1", "https://github.com/a/2", "https://github.com/a/3")

	reset := time.Unix(1700000000, 0)
	calls := stubRepoMetadata(t, map[string]fakeMetadataResult{
		"https://github.com/a/1": {metadata: database.RepoMetadata{Topics: []string{}}, remaining: 50},
		"https://github.com/a/2": {err: &parser.RateLimitError{Reset: reset}, remaining: 0},
	})

	_, resp := postBackfill(t, `{"limit": 3}`)
	if resp.Status != "partial" || resp.Updated != 1 || resp.Remaining != 2 {
		t.Errorf("response = %+v", resp)
	}
	if resp.RateLimitReset == nil || !resp.RateLimitReset.Equal(reset) {
		t.Errorf("rate_limit_reset = %v", resp.RateLimitReset)
	}
	if len(*calls) != 2 {
		t.Errorf("calls = %v, want to stop after the rate limit", *calls)
	}
}

func TestBackfillMetadataStopsNearRateLimit(t *testing.T) {
	setupRepositoryTestDB(t)
	addUnfetched(t, "https://github.com/a/1", "https://github.com/a/2")

	calls := stubRepoMetadata(t, map[string]fakeMetadataResult{
		"https://github.com/a/1": {metadata: database.RepoMetadata{Topics: []string{}}, remaining: backfillRateLimitReserve - 1, reset: time.Unix(1700000000, 0)},
	})

	_, resp := postBackfill(t, ``)
	if resp.Status != "partial" || resp.Updated != 1 || resp.Remaining != 1 || len(*calls) != 1 {
		t.Errorf("response = %+v, calls = %v", resp, *calls)
	}
	if resp.RateLimitReset == nil || resp.RateLimitReset.Unix() != 1700000000 {
		t.Errorf("rate_limit_reset = %v", resp.RateLimitReset)
	}
}

func TestBackfillMetadataDryRunAndValidation(t *testing.T) {
	setupRepositoryTestDB(t)
	addUnfetched(t, "https://github.com/a/1")
	calls := stubRepoMetadata(t, nil)

	code, resp := postBackfill(t, `{"dry_run": true}`)
	if code != http.StatusOK || len(resp.Pending) != 1 || resp.Remaining != 1 || len(*calls) != 0 {
		t.Errorf("dry run = %d %+v, calls %v", code, resp, *calls)
	}

	for _, body := range []string{`{"limit": 0}`, `{"limit": -1}`, `{"limit": 201}`, `not json`} {
		if code, _ := postBackfill(t, body); code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", body, code)
		}
	}
}

func TestBackfillMetadataRejectsConcurrentRun(t *testing.T) {
	setupRepositoryTestDB(t)
	backfillMutex.Lock()
	defer backfillMutex.Unlock()

	if code, _ := postBackfill(t, `{}`); code != http.StatusConflict {
		t.Errorf("status = %d, want 409", code)
	}
}

func TestGetRepositoryReturnsMetadata(t *testing.T) {
	setupRepositoryTestDB(t)
	language := "Rust"
	if err := database.AddRepositoryToDB("https://github.com/a/tagged", "text", &database.RepoMetadata{Topics: []string{"cli"}, Language: &language}); err != nil {
		t.Fatal(err)
	}
	addUnfetched(t, "https://github.com/a/unfetched")

	req := httptest.NewRequest(http.MethodPost, "/think-root/api/get-repository/", strings.NewReader(`{"sort_by":"id","sort_order":"ASC"}`))
	rec := httptest.NewRecorder()
	GetRepository(rec, req)

	body := rec.Body.String()
	if !strings.Contains(body, `"topics":["cli"],"language":"Rust"`) {
		t.Errorf("tagged repository metadata missing from %s", body)
	}
	if !strings.Contains(body, `"topics":null,"language":null`) {
		t.Errorf("unfetched repository should report null metadata: %s", body)
	}
}

func TestBackfillMetadataBatchesAndScopes(t *testing.T) {
	setupRepositoryTestDB(t)
	addUnfetched(t, "https://github.com/a/1", "https://github.com/a/2")
	if _, err := database.DBThinkRoot.Exec(
		"INSERT INTO archived_repositories (url, text, date_archived) VALUES (?, 'old', CURRENT_TIMESTAMP), (?, 'old', CURRENT_TIMESTAMP)",
		"https://github.com/a/1", "https://github.com/a/archived",
	); err != nil {
		t.Fatal(err)
	}

	calls := stubRepoMetadata(t, map[string]fakeMetadataResult{
		"https://github.com/a/1": {metadata: database.RepoMetadata{Topics: []string{"go"}}, remaining: 100},
		"https://github.com/a/2": {metadata: database.RepoMetadata{Topics: []string{}}, remaining: 100},
	})

	_, resp := postBackfill(t, `{"limit": 1, "include_archived": false}`)
	if resp.Updated != 1 || resp.Remaining != 1 || len(*calls) != 1 {
		t.Fatalf("first batch = %+v, calls %v", resp, *calls)
	}

	_, resp = postBackfill(t, `{"include_archived": false}`)
	if resp.Updated != 1 || resp.Remaining != 0 {
		t.Fatalf("second batch = %+v", resp)
	}

	var archivedTopics string
	if err := database.DBThinkRoot.QueryRow("SELECT topics FROM archived_repositories WHERE url = ?", "https://github.com/a/1").Scan(&archivedTopics); err != nil {
		t.Fatal(err)
	}
	if archivedTopics != `["go"]` {
		t.Errorf("archived copy of a/1 = %s, want the same metadata as the main row", archivedTopics)
	}

	_, resp = postBackfill(t, `{"dry_run": true}`)
	if resp.Remaining != 1 || len(resp.Pending) != 1 || resp.Pending[0] != "https://github.com/a/archived" {
		t.Errorf("archive scope = %+v", resp)
	}
}

func TestFetchMetadataForNewRepositoryNeverBlocks(t *testing.T) {
	setupRepositoryTestDB(t)
	stubRepoMetadata(t, map[string]fakeMetadataResult{
		"https://github.com/a/down": {err: errors.New("GitHub is down")},
	})

	metadata := fetchMetadataForNewRepository("https://github.com/a/down")
	if metadata != nil {
		t.Fatalf("metadata = %+v, want nil on failure", metadata)
	}
	if err := database.AddRepositoryToDB("https://github.com/a/down", "text", metadata); err != nil {
		t.Fatal(err)
	}
	repo, err := database.GetRepositoryByIDOrURL("https://github.com/a/down", false)
	if err != nil {
		t.Fatal(err)
	}
	if repo.Topics != nil || repo.Language != nil {
		t.Errorf("repo = %+v, want no metadata", repo)
	}
}

func TestSingleRepositoryReturnsFetchedEmptyTopics(t *testing.T) {
	setupRepositoryTestDB(t)
	if err := database.AddRepositoryToDB("https://github.com/a/plain", "text", &database.RepoMetadata{Topics: []string{}}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/think-root/api/get-repository/", strings.NewReader(`{"url":"https://github.com/a/plain"}`))
	rec := httptest.NewRecorder()
	GetRepository(rec, req)

	if !strings.Contains(rec.Body.String(), `"topics":[],"language":null`) {
		t.Errorf("response = %s", rec.Body.String())
	}
}
