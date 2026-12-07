package routers

import (
	"content-alchemist/database"
	"content-alchemist/parser"
	"content-alchemist/server"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sync"
	"time"
)

const (
	defaultBackfillLimit = 50
	maxBackfillLimit     = 200
	// Stop a little before the GitHub limit runs out, so adding new
	// repositories keeps working while a backfill runs.
	backfillRateLimitReserve = 10
)

// getRepoMetadata is a variable so tests can stand in for GitHub.
var getRepoMetadata = parser.GetRepoMetadata

var backfillMutex sync.Mutex

// fetchMetadataForNewRepository asks GitHub for a repository's topics and
// language. A failure never blocks adding the repository: it is stored without
// metadata and the backfill fills it in later.
func fetchMetadataForNewRepository(url string) *database.RepoMetadata {
	metadata, _, err := getRepoMetadata(url)
	if err != nil {
		log.Printf("Warning: could not fetch GitHub metadata for %s, leaving it for the backfill: %v", url, err)
		return nil
	}
	return &metadata
}

type backfillMetadataRequest struct {
	Limit           *int  `json:"limit"`
	IncludeArchived *bool `json:"include_archived"`
	DryRun          bool  `json:"dry_run"`
}

type backfillMetadataResponse struct {
	Status         string     `json:"status"`
	DryRun         bool       `json:"dry_run"`
	Pending        []string   `json:"pending"`
	Updated        int        `json:"updated"`
	NotFound       int        `json:"not_found"`
	Failed         []string   `json:"failed"`
	Remaining      int        `json:"remaining"`
	RateLimitReset *time.Time `json:"rate_limit_reset,omitempty"`
}

// BackfillMetadata fetches GitHub topics and language for up to limit
// repositories that have none yet, in the main table and, unless
// include_archived is false, in the archive. Call it again until remaining is 0.
// It stops early, with status "partial", when the GitHub rate limit is close.
func BackfillMetadata(w http.ResponseWriter, r *http.Request) {
	reqBody := backfillMetadataRequest{}
	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil && !errors.Is(err, io.EOF) {
		server.RespondJSON(w, http.StatusBadRequest, "error", "Invalid request body", nil)
		return
	}

	limit := defaultBackfillLimit
	if reqBody.Limit != nil {
		limit = *reqBody.Limit
	}
	if limit < 1 || limit > maxBackfillLimit {
		server.RespondJSON(w, http.StatusBadRequest, "error", fmt.Sprintf("limit must be between 1 and %d", maxBackfillLimit), nil)
		return
	}
	includeArchived := reqBody.IncludeArchived == nil || *reqBody.IncludeArchived

	if !backfillMutex.TryLock() {
		server.RespondJSON(w, http.StatusConflict, "error", "A metadata backfill is already running", nil)
		return
	}
	defer backfillMutex.Unlock()

	urls, err := database.ListURLsWithoutMetadata(limit, includeArchived)
	if err != nil {
		log.Printf("Error listing repositories without metadata: %v", err)
		server.RespondJSON(w, http.StatusInternalServerError, "error", "Failed to list repositories without metadata", nil)
		return
	}

	response := backfillMetadataResponse{Status: "ok", DryRun: reqBody.DryRun, Pending: []string{}, Failed: []string{}}

	if reqBody.DryRun {
		response.Pending = urls
	} else {
		for _, url := range urls {
			metadata, rate, err := getRepoMetadata(url)

			var gone *parser.RepoGoneError
			var rateLimited *parser.RateLimitError
			switch {
			case errors.As(err, &rateLimited):
				response.Status = "partial"
				if !rateLimited.Reset.IsZero() {
					reset := rateLimited.Reset.UTC()
					response.RateLimitReset = &reset
				}
			case errors.As(err, &gone):
				// Record "no topics" so a deleted repository is not asked about forever.
				if err := database.UpdateRepositoryMetadataByURL(url, database.RepoMetadata{Topics: []string{}}); err != nil {
					log.Printf("Error storing metadata for %s: %v", url, err)
					response.Failed = append(response.Failed, url)
				} else {
					response.NotFound++
				}
			case err != nil:
				log.Printf("Error fetching metadata for %s: %v", url, err)
				response.Failed = append(response.Failed, url)
			default:
				if err := database.UpdateRepositoryMetadataByURL(url, metadata); err != nil {
					log.Printf("Error storing metadata for %s: %v", url, err)
					response.Failed = append(response.Failed, url)
				} else {
					response.Updated++
				}
			}

			if response.Status == "partial" {
				break
			}
			if rate.Remaining >= 0 && rate.Remaining < backfillRateLimitReserve {
				response.Status = "partial"
				if !rate.Reset.IsZero() {
					reset := rate.Reset.UTC()
					response.RateLimitReset = &reset
				}
				break
			}
		}
	}

	response.Remaining, err = database.CountURLsWithoutMetadata(includeArchived)
	if err != nil {
		log.Printf("Error counting repositories without metadata: %v", err)
		server.RespondJSON(w, http.StatusInternalServerError, "error", "Failed to count repositories without metadata", nil)
		return
	}

	message := fmt.Sprintf("Fetched metadata for %d repositories, %d remaining", response.Updated+response.NotFound, response.Remaining)
	if reqBody.DryRun {
		message = fmt.Sprintf("%d repositories are missing metadata", response.Remaining)
	}
	server.RespondJSON(w, http.StatusOK, "ok", message, response)
}
