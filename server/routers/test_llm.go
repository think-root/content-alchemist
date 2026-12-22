package routers

import (
	"content-alchemist/config"
	"content-alchemist/llm"
	"content-alchemist/server"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const (
	testStepProvider   = "provider"
	testStepValidation = "validation"

	// Below the ~100 seconds after which Cloudflare gives up on a request.
	testLLMTimeout = 75 * time.Second

	testLLMMaxErrorLength = 1000
	testLLMMaxTextLength  = 4000

	testLLMRepoURL = "https://github.com/cli/cli"

	testLLMReadme = `# taskline

taskline is a small command-line task manager for people who live in the terminal.

## Features

- Add, tag and complete tasks with short commands
- Store everything in one plain text file that works well with git
- Filter tasks by tag, due date or priority
- Export the current list to JSON for use in scripts

## Installation

Download a binary for Linux, macOS or Windows from the releases page, or build it with Go 1.24 or newer.

## Usage

Run "taskline add" followed by the task text to create a task, and "taskline list" to see what is due today.
`
)

type testLLMRequest struct {
	LLMProvider       string         `json:"llm_provider,omitempty"`
	LLMConfig         map[string]any `json:"llm_config,omitempty"`
	UseDirectURL      bool           `json:"use_direct_url,omitempty"`
	LLMOutputLanguage string         `json:"llm_output_language,omitempty"`
}

type testLLMResponse struct {
	Status string `json:"status"`
	// Step says what failed: the provider call or the check of its answer.
	Step       string `json:"step,omitempty"`
	Error      string `json:"error,omitempty"`
	Text       string `json:"text,omitempty"`
	DurationMs int64  `json:"duration_ms"`
}

// processWithProvider is a variable so tests can run without a provider.
var processWithProvider = llm.ProcessWithProvider

// TestLLM runs the given LLM settings the way a real generation does, on a
// built-in sample, and reports the result. Nothing is stored.
func TestLLM(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Only POST method is allowed", http.StatusMethodNotAllowed)
		return
	}

	var reqBody testLLMRequest
	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if model, _ := reqBody.LLMConfig["model"].(string); strings.TrimSpace(model) == "" {
		http.Error(w, "llm_config.model is required", http.StatusBadRequest)
		return
	}

	languageCodes := server.ParseLanguageCodes(reqBody.LLMOutputLanguage)
	if err := server.ValidateLanguageCodes(languageCodes); err != nil {
		http.Error(w, fmt.Sprintf("Invalid language codes: %v", err), http.StatusBadRequest)
		return
	}

	input := testLLMReadme
	if reqBody.UseDirectURL {
		input = testLLMRepoURL
	}

	ctx, cancel := context.WithTimeout(r.Context(), testLLMTimeout)
	defer cancel()

	startedAt := time.Now()
	text, err := processWithProvider(ctx, input, reqBody.LLMProvider, withMultilingualPrompt(reqBody.LLMConfig, languageCodes))
	response := testLLMResponse{Status: "ok", DurationMs: time.Since(startedAt).Milliseconds()}

	if err != nil {
		response.Status = "error"
		response.Step = testStepProvider
		response.Error = providerErrorMessage(err)
		log.Printf("LLM settings test failed: %s", response.Error)
	} else {
		text = server.CleanMultilingualText(text)
		response.Text = truncate(text, testLLMMaxTextLength)
		if err := server.ValidateGeneratedDescription(text); err != nil {
			response.Status = "error"
			response.Step = testStepValidation
			response.Error = err.Error()
		}
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(response); err != nil {
		log.Printf("Error encoding response: %v", err)
	}
}

var secretPattern = regexp.MustCompile(`(?i)bearer\s+[\w.~+/=-]{16,}|\bsk-[\w*-]{6,}|\bcpk_[\w.*-]{6,}|"api_?key"\s*:\s*"[^"]+"`)

// providerErrorMessage keeps the provider's own words, which say what to fix,
// but not the credentials it may repeat.
func providerErrorMessage(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "The provider did not answer in time"
	}

	message := err.Error()
	for _, secret := range []string{
		config.OPENROUTER_TOKEN, config.OPENAI_TOKEN, config.MISTRAL_TOKEN, config.CHUTES_API_TOKEN, config.BEARER_TOKEN,
	} {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[redacted]")
		}
	}
	message = secretPattern.ReplaceAllString(message, "[redacted]")

	return truncate(strings.Join(strings.Fields(message), " "), testLLMMaxErrorLength)
}

func truncate(text string, maxRunes int) string {
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	return string(runes[:maxRunes]) + "…"
}
