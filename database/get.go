package database

import (
	"database/sql"
	"fmt"
)

func GetRepository(limit int, offset int, posted *bool, sortBy string, sortOrder string) ([]GithubRepositories, int, error) {
	var repositories []GithubRepositories
	var totalCount int64

	// Build WHERE clause
	var whereClause string
	var args []interface{}

	if posted != nil {
		var postedValue int
		if *posted {
			postedValue = 1
		} else {
			postedValue = 0
		}
		whereClause = "WHERE posted = ?"
		args = append(args, postedValue)
	}

	// Build ORDER BY clause
	orderBy := "id DESC"
	switch sortBy {
	case "date_posted":
		switch sortOrder {
		case "ASC":
			orderBy = "date_posted IS NULL DESC, date_posted ASC"
		case "DESC":
			orderBy = "date_posted IS NULL ASC, date_posted DESC"
		}
	case "date_added":
		switch sortOrder {
		case "ASC":
			orderBy = "date_added ASC"
		case "DESC":
			orderBy = "date_added DESC"
		}
	case "publication_queue":
		orderBy = "publish_priority IS NULL ASC, publish_priority DESC, date_added ASC, id ASC"
	case "id":
		switch sortOrder {
		case "ASC":
			orderBy = "id ASC"
		case "DESC":
			orderBy = "id DESC"
		}
	}

	// Count total records
	countQuery := fmt.Sprintf("SELECT COUNT(*) FROM github_repositories %s", whereClause)
	err := DBThinkRoot.QueryRow(countQuery, args...).Scan(&totalCount)
	if err != nil {
		return nil, 0, fmt.Errorf("error counting total repositories: %v", err)
	}

	// Build data query
	dataQuery := fmt.Sprintf("SELECT %s FROM github_repositories %s ORDER BY %s", repositoryColumns, whereClause, orderBy)

	// Add LIMIT and OFFSET
	if limit > 0 {
		dataQuery += " LIMIT ?"
		args = append(args, limit)
	}

	if offset > 0 {
		dataQuery += " OFFSET ?"
		args = append(args, offset)
	}

	// Execute data query
	rows, err := DBThinkRoot.Query(dataQuery, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("error fetching repositories from DB: %v", err)
	}
	defer rows.Close()

	// Scan results
	for rows.Next() {
		repo, err := scanRepository(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("error scanning repository: %v", err)
		}
		repositories = append(repositories, repo)
	}

	if err = rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("error iterating over rows: %v", err)
	}

	return repositories, int(totalCount), nil
}

// GetRepositoryByIDOrURL retrieves a single repository by ID or URL
func GetRepositoryByIDOrURL(identifier string, isID bool) (*GithubRepositories, error) {
	query := "SELECT " + repositoryColumns + " FROM github_repositories WHERE url = ?"
	if isID {
		query = "SELECT " + repositoryColumns + " FROM github_repositories WHERE id = ?"
	}

	repo, err := scanRepository(DBThinkRoot.QueryRow(query, identifier))

	if err != nil {
		if err == sql.ErrNoRows {
			if isID {
				return nil, fmt.Errorf("repository with ID %s not found", identifier)
			} else {
				return nil, fmt.Errorf("repository with URL %s not found", identifier)
			}
		}
		return nil, fmt.Errorf("error fetching repository: %v", err)
	}

	return &repo, nil
}
