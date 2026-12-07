package database

import (
	"reflect"
	"testing"
)

func strPtr(value string) *string { return &value }

func TestEnsureMetadataSchemaMigratesLegacyTables(t *testing.T) {
	setupEmptyTestDB(t)

	if _, err := DBThinkRoot.Exec(`
		CREATE TABLE github_repositories (id INTEGER PRIMARY KEY AUTOINCREMENT, url TEXT NOT NULL UNIQUE, text TEXT NOT NULL);
		CREATE TABLE archived_repositories (id INTEGER PRIMARY KEY AUTOINCREMENT, url TEXT NOT NULL, text TEXT NOT NULL);
	`); err != nil {
		t.Fatalf("failed to create legacy tables: %v", err)
	}

	for i := 0; i < 2; i++ {
		if err := ensureMetadataSchema(); err != nil {
			t.Fatalf("run %d: %v", i+1, err)
		}
	}

	for _, table := range metadataTables {
		for _, column := range []string{"topics", "language"} {
			ok, err := hasColumn(table, column)
			if err != nil || !ok {
				t.Errorf("%s.%s missing (err %v)", table, column, err)
			}
		}
	}
}

func TestRepositoryMetadataRoundTrip(t *testing.T) {
	setupArchiveTestDB(t)

	if err := AddRepositoryToDB("https://github.com/a/unfetched", "text", nil); err != nil {
		t.Fatal(err)
	}
	if err := AddRepositoryToDB("https://github.com/a/empty", "text", &RepoMetadata{Topics: []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := AddRepositoryToDB("https://github.com/a/tagged", "text", &RepoMetadata{Topics: []string{"cli", "rust"}, Language: strPtr("Rust")}); err != nil {
		t.Fatal(err)
	}

	unfetched, err := GetRepositoryByIDOrURL("https://github.com/a/unfetched", false)
	if err != nil {
		t.Fatal(err)
	}
	if unfetched.Topics != nil || unfetched.Language != nil {
		t.Errorf("unfetched repository has metadata: %#v %v", unfetched.Topics, unfetched.Language)
	}

	empty, err := GetRepositoryByIDOrURL("https://github.com/a/empty", false)
	if err != nil {
		t.Fatal(err)
	}
	if empty.Topics == nil || len(empty.Topics) != 0 {
		t.Errorf("empty topics = %#v, want an empty non-nil slice", empty.Topics)
	}

	repos, _, err := GetRepository(0, 0, nil, "id", "ASC")
	if err != nil {
		t.Fatal(err)
	}
	tagged := repos[2]
	if !reflect.DeepEqual(tagged.Topics, []string{"cli", "rust"}) || tagged.Language == nil || *tagged.Language != "Rust" {
		t.Errorf("tagged repository = %#v %v", tagged.Topics, tagged.Language)
	}
}

func TestMetadataBackfillQueries(t *testing.T) {
	setupArchiveTestDB(t)

	shared := "https://github.com/a/shared"
	if err := AddRepositoryToDB(shared, "text", nil); err != nil {
		t.Fatal(err)
	}
	if err := AddRepositoryToDB("https://github.com/a/done", "text", &RepoMetadata{Topics: []string{"go"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := DBThinkRoot.Exec(
		"INSERT INTO archived_repositories (url, text, date_archived) VALUES (?, 'old', CURRENT_TIMESTAMP), (?, 'old', CURRENT_TIMESTAMP)",
		shared, "https://github.com/a/archived-only",
	); err != nil {
		t.Fatal(err)
	}

	urls, err := ListURLsWithoutMetadata(10, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(urls, []string{"https://github.com/a/archived-only", shared}) {
		t.Errorf("urls with archive = %v", urls)
	}

	urls, err = ListURLsWithoutMetadata(10, false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(urls, []string{shared}) {
		t.Errorf("urls without archive = %v", urls)
	}

	if err := UpdateRepositoryMetadataByURL(shared, RepoMetadata{Topics: []string{"ai"}, Language: strPtr("Python")}); err != nil {
		t.Fatal(err)
	}

	count, err := CountURLsWithoutMetadata(true)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("remaining = %d, want 1", count)
	}

	var archivedTopics string
	if err := DBThinkRoot.QueryRow("SELECT topics FROM archived_repositories WHERE url = ?", shared).Scan(&archivedTopics); err != nil {
		t.Fatal(err)
	}
	if archivedTopics != `["ai"]` {
		t.Errorf("archived topics = %s", archivedTopics)
	}
}

func TestArchiveCarriesMetadata(t *testing.T) {
	setupArchiveTestDB(t)

	url := "https://github.com/a/published"
	if err := AddRepositoryToDB(url, "text", &RepoMetadata{Topics: []string{"cli"}, Language: strPtr("Go")}); err != nil {
		t.Fatal(err)
	}
	if _, err := DBThinkRoot.Exec("UPDATE github_repositories SET posted = 1, date_posted = '2020-01-01T00:00:00Z' WHERE url = ?", url); err != nil {
		t.Fatal(err)
	}

	archived, err := ArchiveRepositoriesOlderThan(30, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(archived) != 1 || !reflect.DeepEqual(archived[0].Topics, []string{"cli"}) {
		t.Fatalf("archived = %#v", archived)
	}

	stored, _, err := GetArchivedRepositories(ArchivedFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 1 || !reflect.DeepEqual(stored[0].Topics, []string{"cli"}) || stored[0].Language == nil || *stored[0].Language != "Go" {
		t.Errorf("stored archive = %#v", stored)
	}
}

func TestArchiveRepositoriesKeepsNullAndEmptyTopics(t *testing.T) {
	setupArchiveTestDB(t)

	if err := AddRepositoryToDB("https://github.com/a/unfetched", "text", nil); err != nil {
		t.Fatal(err)
	}
	if err := AddRepositoryToDB("https://github.com/a/empty", "text", &RepoMetadata{Topics: []string{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := DBThinkRoot.Exec("UPDATE github_repositories SET posted = 1"); err != nil {
		t.Fatal(err)
	}

	archived, failures, err := ArchiveRepositories([]string{"https://github.com/a/unfetched", "https://github.com/a/empty"}, false)
	if err != nil || len(failures) != 0 || len(archived) != 2 {
		t.Fatalf("archived = %#v, failures = %#v, err = %v", archived, failures, err)
	}
	if archived[0].Topics != nil {
		t.Errorf("unfetched topics = %#v, want nil", archived[0].Topics)
	}
	if archived[1].Topics == nil || len(archived[1].Topics) != 0 {
		t.Errorf("empty topics = %#v, want []", archived[1].Topics)
	}

	count, err := CountURLsWithoutMetadata(true)
	if err != nil || count != 1 {
		t.Errorf("remaining = %d (err %v), want only the unfetched one", count, err)
	}
}
