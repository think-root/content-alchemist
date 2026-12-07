package database

import (
	"fmt"
	"time"
)

// AddRepositoryToDB stores a new repository. metadata may be nil when GitHub
// could not be asked; the backfill fills it in later.
func AddRepositoryToDB(url, text string, metadata *RepoMetadata) error {
	now := time.Now()
	query := `
		INSERT INTO github_repositories (url, text, date_added, topics, language)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (url) DO NOTHING
	`

	var topics any
	var language *string
	if metadata != nil {
		encoded, err := encodeTopics(metadata.Topics)
		if err != nil {
			return err
		}
		topics = encoded
		language = metadata.Language
	}

	_, err := DBThinkRoot.Exec(query, url, text, now, topics, language)
	if err != nil {
		return fmt.Errorf("error adding post to DB: %v", err)
	}
	return nil
}
