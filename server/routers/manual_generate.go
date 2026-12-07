package routers

import (
	"content-alchemist/config"
	"content-alchemist/database"
	"content-alchemist/llm"
	"content-alchemist/parser"
	"content-alchemist/server"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
)

const (
	ErrorTypeAlreadyExists       = "already_exists"
	ErrorTypeInvalidURL          = "invalid_url"
	ErrorTypeNoReadme            = "no_readme"
	ErrorTypeInsufficientContent = "insufficient_content"
	ErrorTypeNonEnglishReadme    = "non_english_readme"
	ErrorTypeLowQuality          = "low_quality"
	ErrorTypeProcessingError     = "processing_error"
)

type manualGenerateRequest struct {
	URL               string         `json:"url"`
	LLMProvider       string         `json:"llm_provider,omitempty"`
	LLMConfig         map[string]any `json:"llm_config,omitempty"`
	UseDirectURL      bool           `json:"use_direct_url,omitempty"`
	LLMOutputLanguage string         `json:"llm_output_language,omitempty"`
}

type ErrorDetail struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type manualGenerateResponse struct {
	Status       string                 `json:"status"`
	Added        []string               `json:"added"`
	DontAdded    []string               `json:"dont_added"`
	ErrorMessage string                 `json:"error_message,omitempty"`
	ErrorDetails map[string]ErrorDetail `json:"error_details,omitempty"`
}

func ManualGenerate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Only POST method is allowed", http.StatusMethodNotAllowed)
		return
	}

	var reqBody manualGenerateRequest
	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if reqBody.URL == "" {
		http.Error(w, "URL is required", http.StatusBadRequest)
		return
	}

	response := manualGenerateResponse{
		Status:       "ok",
		Added:        []string{},
		DontAdded:    []string{},
		ErrorDetails: make(map[string]ErrorDetail),
	}

	// Normalize every input into the canonical https://github.com/owner/repo
	// form. This accepts URLs carrying tracking parameters, a ".git" suffix or a
	// deep path, and makes the duplicate check independent of such differences.
	var urls []string
	seen := make(map[string]bool)
	for _, raw := range strings.Fields(reqBody.URL) {
		normalized, err := parser.NormalizeRepoURL(raw)
		if err != nil {
			log.Printf("Rejected repository URL %s (error type: %s): %v", raw, ErrorTypeInvalidURL, err)
			response.DontAdded = append(response.DontAdded, raw)
			response.ErrorDetails[raw] = ErrorDetail{
				Type:    ErrorTypeInvalidURL,
				Message: "Not a GitHub repository URL. Expected format: https://github.com/username/repository",
			}
			continue
		}

		if seen[normalized] {
			continue
		}
		seen[normalized] = true
		urls = append(urls, normalized)
	}

	if len(urls) == 0 {
		writeManualGenerateResponse(w, &response)
		return
	}

	filteredURLs, err := parser.FilterExistingURLs(urls)
	if err != nil {
		log.Printf("Error filtering existing URLs: %v", err)
		http.Error(w, "Failed to filter existing repositories", http.StatusInternalServerError)
		return
	}

	for _, url := range urls {
		if !slices.Contains(filteredURLs, url) {
			log.Printf("Repository already exists in DB: %s (error type: %s)", url, ErrorTypeAlreadyExists)
			response.DontAdded = append(response.DontAdded, url)
			response.ErrorDetails[url] = ErrorDetail{
				Type:    ErrorTypeAlreadyExists,
				Message: "Repository already exists in database",
			}
		}
	}

	// Parse and validate language codes
	languageCodes := server.ParseLanguageCodes(reqBody.LLMOutputLanguage)
	if err := server.ValidateLanguageCodes(languageCodes); err != nil {
		log.Printf("Invalid language codes: %v", err)
		http.Error(w, fmt.Sprintf("Invalid language codes: %v", err), http.StatusBadRequest)
		return
	}

	for _, url := range filteredURLs {
		log.Printf("Processing repository: %s", url)

		repoReadme, err := parser.GetRepoReadme(url)
		if err != nil {
			// In direct-URL mode the README is not used as LLM input, so a failed
			// fetch must not block the repository.
			if !reqBody.UseDirectURL {
				log.Printf("Error fetching repo readme for URL %s (error type: %s): %v", url, ErrorTypeNoReadme, err)
				response.DontAdded = append(response.DontAdded, url)
				response.ErrorDetails[url] = ErrorDetail{
					Type:    ErrorTypeNoReadme,
					Message: "README file not found in repository",
				}
				continue
			}

			log.Printf("Could not fetch README for URL %s, continuing in direct-URL mode: %v", url, err)
			repoReadme = ""
		}

		// Skip repositories whose README has too little meaningful content
		// (e.g. just a video link or a set of badges) to avoid generating and
		// storing garbage/refusal descriptions. Not applicable in direct-URL mode.
		if !reqBody.UseDirectURL {
			if contentLen := parser.MeaningfulContentLength(repoReadme); contentLen < config.README_MIN_CONTENT_LENGTH {
				log.Printf("Skipping repository with insufficient README content for URL %s (error type: %s): %d chars", url, ErrorTypeInsufficientContent, contentLen)
				response.DontAdded = append(response.DontAdded, url)
				response.ErrorDetails[url] = ErrorDetail{
					Type: ErrorTypeInsufficientContent,
					Message: fmt.Sprintf("README has insufficient meaningful content (%d < %d chars)",
						contentLen, config.README_MIN_CONTENT_LENGTH),
				}
				continue
			}
		}

		// Only English-language repositories are published.
		if repoReadme != "" {
			if isEnglish, ratio := parser.IsEnglishReadme(repoReadme); !isEnglish {
				log.Printf("Skipping repository with non-English README for URL %s (error type: %s): %.0f%% non-Latin letters", url, ErrorTypeNonEnglishReadme, ratio*100)
				response.DontAdded = append(response.DontAdded, url)
				response.ErrorDetails[url] = ErrorDetail{
					Type: ErrorTypeNonEnglishReadme,
					Message: fmt.Sprintf("README is not predominantly English (%.0f%% non-Latin letters)",
						ratio*100),
				}
				continue
			}
		}

		var textToProcess string
		if reqBody.UseDirectURL {
			textToProcess = url
		} else {
			textToProcess = repoReadme
		}

		// Prepare LLM config with multilingual instructions
		llmConfig := reqBody.LLMConfig
		if llmConfig == nil {
			llmConfig = make(map[string]any)
		}

		// Add multilingual prompt instructions to the system message or create one
		multilingualPrompt := server.BuildMultilingualPrompt(languageCodes)

		// Handle messages in config
		if messages, exists := llmConfig["messages"]; exists {
			// Try different possible types for messages
			switch msgSlice := messages.(type) {
			case []map[string]any:
				// Look for existing system message
				systemMessageFound := false
				for i, msg := range msgSlice {
					if role, exists := msg["role"]; exists && role == "system" {
						if content, exists := msg["content"]; exists {
							msgSlice[i]["content"] = fmt.Sprintf("%s\n\n%s", content, multilingualPrompt)
						} else {
							msgSlice[i]["content"] = multilingualPrompt
						}
						systemMessageFound = true
						break
					}
				}

				// If no system message found, add one at the beginning
				if !systemMessageFound {
					systemMsg := map[string]any{
						"role":    "system",
						"content": multilingualPrompt,
					}
					msgSlice = append([]map[string]any{systemMsg}, msgSlice...)
					llmConfig["messages"] = msgSlice
				}
			case []any:
				// Handle []any type (common in JSON unmarshaling)
				var convertedMessages []map[string]any
				for _, msg := range msgSlice {
					if msgMap, ok := msg.(map[string]any); ok {
						convertedMessages = append(convertedMessages, msgMap)
					}
				}

				// Look for existing system message
				systemMessageFound := false
				for i, msg := range convertedMessages {
					if role, exists := msg["role"]; exists && role == "system" {
						if content, exists := msg["content"]; exists {
							convertedMessages[i]["content"] = fmt.Sprintf("%s\n\n%s", content, multilingualPrompt)
						} else {
							convertedMessages[i]["content"] = multilingualPrompt
						}
						systemMessageFound = true
						break
					}
				}

				// If no system message found, add one at the beginning
				if !systemMessageFound {
					systemMsg := map[string]any{
						"role":    "system",
						"content": multilingualPrompt,
					}
					convertedMessages = append([]map[string]any{systemMsg}, convertedMessages...)
				}
				llmConfig["messages"] = convertedMessages
			default:
				log.Printf("Warning: messages field has unexpected type: %T", messages)
			}
		} else {
			// No messages exist, create system message
			llmConfig["messages"] = []map[string]any{
				{
					"role":    "system",
					"content": multilingualPrompt,
				},
			}
		}

		processedText, err := llm.ProcessWithProvider(textToProcess, reqBody.LLMProvider, llmConfig)
		if err != nil {
			log.Printf("Error processing text with LLM for URL %s (error type: %s): %v", url, ErrorTypeProcessingError, err)
			response.DontAdded = append(response.DontAdded, url)
			response.ErrorDetails[url] = ErrorDetail{
				Type:    ErrorTypeProcessingError,
				Message: "LLM processing failed",
			}
			continue
		}

		cleanedText := server.CleanMultilingualText(processedText)
		if err := server.ValidateGeneratedDescription(cleanedText); err != nil {
			log.Printf("Rejected LLM output for URL %s (error type: %s): %v", url, ErrorTypeLowQuality, err)
			response.DontAdded = append(response.DontAdded, url)
			response.ErrorDetails[url] = ErrorDetail{
				Type:    ErrorTypeLowQuality,
				Message: fmt.Sprintf("LLM description rejected: %v", err),
			}
			continue
		}

		if err := database.AddRepositoryToDB(url, cleanedText, fetchMetadataForNewRepository(url)); err != nil {
			log.Printf("Error adding repository to database for URL %s (error type: %s): %v", url, ErrorTypeProcessingError, err)
			response.DontAdded = append(response.DontAdded, url)
			response.ErrorDetails[url] = ErrorDetail{
				Type:    ErrorTypeProcessingError,
				Message: "Database insertion failed",
			}
			continue
		}

		response.Added = append(response.Added, url)
	}

	writeManualGenerateResponse(w, &response)
}

// writeManualGenerateResponse fills in the aggregate status and writes the
// response as JSON.
func writeManualGenerateResponse(w http.ResponseWriter, response *manualGenerateResponse) {
	if len(response.Added) > 0 && len(response.DontAdded) > 0 {
		response.Status = "partial"
		response.ErrorMessage = fmt.Sprintf("%d repositories failed to process", len(response.DontAdded))
	} else if len(response.DontAdded) > 0 && len(response.Added) == 0 {
		response.Status = "error"
		response.ErrorMessage = "All repositories failed to process"
	} else {
		response.Status = "ok"
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(response); err != nil {
		log.Printf("Error encoding response: %v", err)
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
	}
}
