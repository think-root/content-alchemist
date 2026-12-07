package database

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// RepoMetadata is what GitHub reports about a repository: its topics and primary
// language. Topics == nil means the metadata was never fetched; an empty,
// non-nil slice means it was fetched and the repository has no topics.
type RepoMetadata struct {
	Topics   []string
	Language *string
}

// The two columns live on both tables: archiving moves a row, and the metadata
// has to move with it.
var metadataTables = []string{"github_repositories", "archived_repositories"}

func ensureMetadataSchema() error {
	for _, table := range metadataTables {
		for _, column := range []string{"topics", "language"} {
			exists, err := hasColumn(table, column)
			if err != nil {
				return err
			}
			if exists {
				continue
			}
			if _, err := DBThinkRoot.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s TEXT", table, column)); err != nil {
				return fmt.Errorf("failed to add %s column to %s: %v", column, table, err)
			}
		}
	}
	return nil
}

// encodeTopics stores topics as a JSON array, or NULL when they were never fetched.
func encodeTopics(topics []string) (any, error) {
	if topics == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(topics)
	if err != nil {
		return nil, fmt.Errorf("error encoding topics: %v", err)
	}
	return string(encoded), nil
}

func decodeTopics(raw sql.NullString) ([]string, error) {
	if !raw.Valid {
		return nil, nil
	}
	topics := []string{}
	if err := json.Unmarshal([]byte(raw.String), &topics); err != nil {
		return nil, fmt.Errorf("error decoding topics %q: %v", raw.String, err)
	}
	if topics == nil {
		topics = []string{}
	}
	return topics, nil
}

func nullableString(raw sql.NullString) *string {
	if !raw.Valid {
		return nil
	}
	value := raw.String
	return &value
}

// UpdateRepositoryMetadataByURL stores the metadata on every row with this url,
// in the main table and in the archive alike.
func UpdateRepositoryMetadataByURL(url string, metadata RepoMetadata) error {
	topics := metadata.Topics
	if topics == nil {
		topics = []string{}
	}
	encodedTopics, err := encodeTopics(topics)
	if err != nil {
		return err
	}

	tx, err := DBThinkRoot.Begin()
	if err != nil {
		return fmt.Errorf("error starting metadata transaction: %v", err)
	}
	defer tx.Rollback()

	for _, table := range metadataTables {
		query := fmt.Sprintf("UPDATE %s SET topics = ?, language = ? WHERE url = ?", table)
		if _, err := tx.Exec(query, encodedTopics, metadata.Language, url); err != nil {
			return fmt.Errorf("error updating metadata in %s for %s: %v", table, url, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("error committing metadata for %s: %v", url, err)
	}
	return nil
}

func urlsWithoutMetadataQuery(includeArchived bool) string {
	parts := []string{"SELECT url FROM github_repositories WHERE topics IS NULL"}
	if includeArchived {
		parts = append(parts, "SELECT url FROM archived_repositories WHERE topics IS NULL")
	}
	return strings.Join(parts, " UNION ")
}

// ListURLsWithoutMetadata returns up to limit distinct urls whose metadata was
// never fetched. A url that sits in both tables is listed once.
func ListURLsWithoutMetadata(limit int, includeArchived bool) ([]string, error) {
	query := urlsWithoutMetadataQuery(includeArchived) + " ORDER BY url LIMIT ?"
	rows, err := DBThinkRoot.Query(query, limit)
	if err != nil {
		return nil, fmt.Errorf("error listing repositories without metadata: %v", err)
	}
	defer rows.Close()

	urls := make([]string, 0, limit)
	for rows.Next() {
		var url string
		if err := rows.Scan(&url); err != nil {
			return nil, fmt.Errorf("error scanning repository url: %v", err)
		}
		urls = append(urls, url)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating repositories without metadata: %v", err)
	}
	return urls, nil
}

// CountURLsWithoutMetadata counts the distinct urls ListURLsWithoutMetadata would return.
func CountURLsWithoutMetadata(includeArchived bool) (int, error) {
	var count int
	query := fmt.Sprintf("SELECT COUNT(*) FROM (%s)", urlsWithoutMetadataQuery(includeArchived))
	if err := DBThinkRoot.QueryRow(query).Scan(&count); err != nil {
		return 0, fmt.Errorf("error counting repositories without metadata: %v", err)
	}
	return count, nil
}
