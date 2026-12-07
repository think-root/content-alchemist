package routers

import (
	"content-alchemist/database"
	"content-alchemist/server"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type getRepositoryRequestBody struct {
	Limit        int     `json:"limit"`
	Posted       *bool   `json:"posted"`
	SortBy       string  `json:"sort_by"`
	SortOrder    string  `json:"sort_order"`
	Page         int     `json:"page"`
	PageSize     int     `json:"page_size"`
	TextLanguage string  `json:"text_language"`
	ID           *int64  `json:"id"`
	URL          *string `json:"url"`
}

type getRepositoryItem struct {
	ID              int64      `json:"id"`
	Posted          bool       `json:"posted"`
	URL             string     `json:"url"`
	Text            string     `json:"text"`
	DateAdded       *time.Time `json:"date_added"`
	DatePosted      *time.Time `json:"date_posted"`
	PublishPriority *int64     `json:"publish_priority"`
	Topics          []string   `json:"topics"`
	Language        *string    `json:"language"`
}

type getRepositoryResponse struct {
	All        int                 `json:"all"`
	Posted     int                 `json:"posted"`
	Unposted   int                 `json:"unposted"`
	Items      []getRepositoryItem `json:"items"`
	Page       int                 `json:"page"`
	PageSize   int                 `json:"page_size"`
	TotalPages int                 `json:"total_pages"`
	TotalItems int                 `json:"total_items"`
}

var trueVal = true
var falseVal = false

func countRepositories() (all, posted, unposted int, err error) {
	if all, err = database.CountRepositories(nil); err != nil {
		return
	}
	if posted, err = database.CountRepositories(&trueVal); err != nil {
		return
	}
	unposted, err = database.CountRepositories(&falseVal)
	return
}

// ParseMultilingualText parses multilingual text and extracts content for the specified language
func ParseMultilingualText(text, languageCode string) (string, error) {
	if text == "" {
		return "", nil
	}

	// Check if text is in old format (plain text without language markers)
	if !strings.Contains(text, "(") || !strings.Contains(text, ")") {
		return text, nil
	}

	// Check if text is in single language format: (code)text
	// (?s) is required: stored descriptions can span lines, and without it a
	// multi-line segment does not match and its text is silently lost.
	singleLangPattern := `(?s)^\(([a-z]{2})\)(.*)$`
	if matched, _ := regexp.MatchString(singleLangPattern, text); matched {
		re := regexp.MustCompile(singleLangPattern)
		matches := re.FindStringSubmatch(text)
		if len(matches) == 3 {
			textLang := matches[1]
			textContent := matches[2]

			if languageCode == "" {
				return textContent, nil // Return content if no specific language requested
			}
			if textLang == languageCode {
				return textContent, nil
			}
			return textContent, nil
		}
	}

	// Check if text is in multilingual format: ===(code1)text1===(code2)text2===
	if strings.HasPrefix(text, "===") && strings.HasSuffix(text, "===") {
		// Remove leading and trailing ===
		content := strings.TrimPrefix(text, "===")
		content = strings.TrimSuffix(content, "===")

		// Split by === to get language sections
		sections := strings.Split(content, "===")

		languageTexts := make(map[string]string)
		orderedTexts := make([]string, 0, len(sections))
		for _, section := range sections {
			if section == "" {
				continue
			}

			// Parse each section: (code)text
			langPattern := `(?s)^\(([a-z]{2})\)(.*)$`
			re := regexp.MustCompile(langPattern)
			matches := re.FindStringSubmatch(section)
			if len(matches) == 3 {
				lang := matches[1]
				content := matches[2]
				languageTexts[lang] = content
				orderedTexts = append(orderedTexts, content)
			}
		}

		if languageCode != "" {
			if content, exists := languageTexts[languageCode]; exists {
				return content, nil
			}
		}

		if ukText, exists := languageTexts["uk"]; exists {
			return ukText, nil
		}
		if len(orderedTexts) > 0 {
			return orderedTexts[0], nil
		}
		return text, nil
	}

	return text, nil
}

// processTextForLanguage processes repository text based on the requested language
func processTextForLanguage(text, languageCode string) (string, error) {
	return ParseMultilingualText(text, languageCode)
}

// getSingleRepository answers a get-repository request that addresses one
// repository by id or url instead of querying the queue.
func getSingleRepository(w http.ResponseWriter, reqBody *getRepositoryRequestBody) {
	if reqBody.ID != nil && reqBody.URL != nil {
		server.RespondJSON(w, http.StatusBadRequest, "error", "Provide either id or url, not both", nil)
		return
	}

	var identifier string
	var isID bool

	if reqBody.ID != nil {
		if *reqBody.ID <= 0 {
			server.RespondJSON(w, http.StatusBadRequest, "error", "ID must be a positive integer", nil)
			return
		}
		identifier = strconv.FormatInt(*reqBody.ID, 10)
		isID = true
	} else {
		if strings.TrimSpace(*reqBody.URL) == "" {
			server.RespondJSON(w, http.StatusBadRequest, "error", "URL cannot be empty", nil)
			return
		}
		identifier = strings.TrimSpace(*reqBody.URL)
		isID = false
	}

	all, posted, unposted, err := countRepositories()
	if err != nil {
		log.Printf("Error counting repositories: %v", err)
		server.RespondJSON(w, http.StatusInternalServerError, "error", "Failed to count repositories", nil)
		return
	}

	repo, err := database.GetRepositoryByIDOrURL(identifier, isID)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			server.RespondJSON(w, http.StatusNotFound, "error", err.Error(), nil)
			return
		}
		log.Printf("Error fetching repository %s: %v", identifier, err)
		server.RespondJSON(w, http.StatusInternalServerError, "error", "Failed to fetch repository", nil)
		return
	}

	processedText := repo.Text
	if reqBody.TextLanguage != "" {
		processedText, err = processTextForLanguage(repo.Text, reqBody.TextLanguage)
		if err != nil {
			log.Printf("Error processing text for repository %d: %v", repo.ID, err)
			server.RespondJSON(w, http.StatusBadRequest, "error", err.Error(), nil)
			return
		}
	}

	payload := &getRepositoryResponse{
		All:      all,
		Posted:   posted,
		Unposted: unposted,
		Items: []getRepositoryItem{{
			ID:              repo.ID,
			Posted:          repo.Posted == 1,
			URL:             repo.URL,
			Text:            processedText,
			DateAdded:       repo.DateAdded,
			DatePosted:      repo.DatePosted,
			PublishPriority: repo.PublishPriority,
			Topics:          repo.Topics,
			Language:        repo.Language,
		}},
		Page:       1,
		PageSize:   1,
		TotalPages: 1,
		TotalItems: 1,
	}
	server.RespondJSON(w, http.StatusOK, "ok", "Repository fetched successfully", payload)
}

func GetRepository(w http.ResponseWriter, r *http.Request) {
	var reqBody getRepositoryRequestBody
	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		server.RespondJSON(w, http.StatusBadRequest, "error", "Invalid request body", nil)
		return
	}

	// Validate text_language parameter if provided
	if reqBody.TextLanguage != "" {
		// Check if multiple language codes are provided (comma-separated)
		if strings.Contains(reqBody.TextLanguage, ",") {
			server.RespondJSON(w, http.StatusBadRequest, "error", "text_language parameter must contain only one language code", nil)
			return
		}

		// Validate the language code
		if err := server.ValidateLanguageCodes([]string{reqBody.TextLanguage}); err != nil {
			server.RespondJSON(w, http.StatusBadRequest, "error", fmt.Sprintf("Invalid language code: %v", err), nil)
			return
		}
	}

	// A single repository can be addressed directly by id or url. This bypasses
	// sorting and pagination: callers that already know which item they want
	// (e.g. a manual retry of a failed publication) must not depend on the item
	// still sitting at the head of the publication queue.
	if reqBody.ID != nil || reqBody.URL != nil {
		getSingleRepository(w, &reqBody)
		return
	}

	paginationRequested := reqBody.Page > 0 || reqBody.PageSize > 0

	if paginationRequested || reqBody.Limit > 0 {
		if reqBody.Page < 1 {
			reqBody.Page = 1
		}
		if reqBody.PageSize < 1 {
			reqBody.PageSize = 10
		}
	}

	all, posted, unposted, err := countRepositories()
	if err != nil {
		log.Printf("Error counting repositories: %v", err)
		server.RespondJSON(w, http.StatusInternalServerError, "error", "Failed to count repositories", nil)
		return
	}

	sortBy := reqBody.SortBy
	if sortBy == "" {
		if reqBody.Posted != nil && *reqBody.Posted {
			sortBy = "date_posted"
		} else {
			sortBy = "date_added"
		}
	}

	var offset int
	limit := reqBody.Limit
	pageSize := reqBody.PageSize

	if paginationRequested || limit > 0 {
		if limit == 0 {
			limit = reqBody.PageSize
		}
		// A page holds as many rows as the effective limit, so the offset and
		// total_pages must both be derived from it. Deriving the offset from
		// page_size while returning `limit` rows makes consecutive pages
		// overlap whenever the two differ.
		pageSize = limit
		offset = (reqBody.Page - 1) * limit
	}

	repositories, totalItems, err := database.GetRepository(limit, offset, reqBody.Posted, sortBy, reqBody.SortOrder)
	if err != nil {
		log.Printf("Error fetching repositories: %v", err)
		server.RespondJSON(w, http.StatusInternalServerError, "error", "Failed to fetch repositories", nil)
		return
	}

	items := make([]getRepositoryItem, len(repositories))
	for i, repo := range repositories {
		var processedText string
		if reqBody.TextLanguage == "" {
			processedText = repo.Text
		} else {
			var err error
			processedText, err = processTextForLanguage(repo.Text, reqBody.TextLanguage)
			if err != nil {
				log.Printf("Error processing text for repository %d: %v", repo.ID, err)
				server.RespondJSON(w, http.StatusBadRequest, "error", err.Error(), nil)
				return
			}
		}

		items[i] = getRepositoryItem{
			ID:              repo.ID,
			Posted:          repo.Posted == 1,
			URL:             repo.URL,
			Text:            processedText,
			DateAdded:       repo.DateAdded,
			DatePosted:      repo.DatePosted,
			PublishPriority: repo.PublishPriority,
			Topics:          repo.Topics,
			Language:        repo.Language,
		}
	}

	totalPages := 1
	if pageSize > 0 {
		totalPages = (totalItems + pageSize - 1) / pageSize
	}

	payload := &getRepositoryResponse{
		All:        all,
		Posted:     posted,
		Unposted:   unposted,
		Items:      items,
		Page:       reqBody.Page,
		PageSize:   pageSize,
		TotalPages: totalPages,
		TotalItems: totalItems,
	}
	server.RespondJSON(w, http.StatusOK, "ok", "Repositories fetched successfully", payload)
}
