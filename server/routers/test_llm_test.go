package routers

import (
	"content-alchemist/config"
	"content-alchemist/parser"
	"content-alchemist/server"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const goodDescription = "===(en)A command-line task manager that keeps tasks in one plain text file.===(uk)Консольний менеджер завдань, що зберігає їх в одному текстовому файлі.==="

type providerCall struct {
	ctx      context.Context
	text     string
	provider string
	config   map[string]any
}

func stubProvider(t *testing.T, answer string, err error) *[]providerCall {
	t.Helper()
	calls := []providerCall{}
	original := processWithProvider
	processWithProvider = func(ctx context.Context, text, provider string, config map[string]any) (string, error) {
		calls = append(calls, providerCall{ctx, text, provider, config})
		return answer, err
	}
	t.Cleanup(func() { processWithProvider = original })
	return &calls
}

func postTestLLM(t *testing.T, body string) (int, testLLMResponse) {
	t.Helper()
	rec := httptest.NewRecorder()
	TestLLM(rec, httptest.NewRequest(http.MethodPost, "/think-root/api/test-llm/", strings.NewReader(body)))
	var response testLLMResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatalf("response is not JSON: %v", err)
		}
	}
	return rec.Code, response
}

const testLLMBody = `{"llm_provider":"openrouter","llm_output_language":"en,uk",
	"llm_config":{"model":"some/model","reasoning_effort":"low","messages":[{"role":"system","content":"my prompt"}]}}`

func TestTestLLMSuccess(t *testing.T) {
	// Spaces around the markers must be cleaned the way a real generation does.
	calls := stubProvider(t, strings.ReplaceAll(goodDescription, "===(", "=== ("), nil)

	code, response := postTestLLM(t, testLLMBody)
	if code != http.StatusOK || response.Status != "ok" || response.Step != "" || response.Error != "" {
		t.Fatalf("unexpected response: %d %+v", code, response)
	}
	if response.Text != goodDescription {
		t.Errorf("text = %q", response.Text)
	}

	call := (*calls)[0]
	if call.provider != "openrouter" || call.text != testLLMReadme {
		t.Errorf("unexpected call: provider %q, text %q", call.provider, call.text)
	}
	if call.config["model"] != "some/model" || call.config["reasoning_effort"] != "low" {
		t.Errorf("config was not passed through: %v", call.config)
	}
	system := call.config["messages"].([]map[string]any)[0]["content"].(string)
	if want := "my prompt\n\n" + server.BuildMultilingualPrompt([]string{"en", "uk"}); system != want {
		t.Errorf("system prompt = %q, want %q", system, want)
	}
	if deadline, ok := call.ctx.Deadline(); !ok || time.Until(deadline) > testLLMTimeout {
		t.Error("the provider call has no time limit")
	}
}

func TestTestLLMDirectURL(t *testing.T) {
	calls := stubProvider(t, goodDescription, nil)
	if _, response := postTestLLM(t, `{"use_direct_url":true,"llm_config":{"model":"m"}}`); response.Status != "ok" {
		t.Errorf("unexpected response: %+v", response)
	}
	if got := (*calls)[0].text; got != testLLMRepoURL {
		t.Errorf("text = %q", got)
	}
}

func TestTestLLMFailures(t *testing.T) {
	stubProvider(t, "", errors.New(`OpenRouter API returned non-200 status code: 400, body: {"error":{"message":"invalid effort"}}`))
	_, response := postTestLLM(t, testLLMBody)
	if response.Status != "error" || response.Step != testStepProvider || !strings.Contains(response.Error, "invalid effort") {
		t.Errorf("provider failure: %+v", response)
	}

	stubProvider(t, "Too short.", nil)
	_, response = postTestLLM(t, testLLMBody)
	if response.Status != "error" || response.Step != testStepValidation || response.Error == "" || response.Text != "Too short." {
		t.Errorf("validation failure: %+v", response)
	}
}

func TestTestLLMRejectsBadRequests(t *testing.T) {
	calls := stubProvider(t, goodDescription, nil)
	for _, body := range []string{
		`{`,
		`{}`,
		`{"llm_config":{"model":" "}}`,
		`{"llm_config":{"model":"m"},"llm_output_language":"zz"}`,
	} {
		if code, _ := postTestLLM(t, body); code != http.StatusBadRequest {
			t.Errorf("%s: status %d", body, code)
		}
	}

	rec := httptest.NewRecorder()
	TestLLM(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: status %d", rec.Code)
	}
	if len(*calls) != 0 {
		t.Errorf("a rejected request reached the provider %d times", len(*calls))
	}
}

// The sample must be one that a real generation would not skip.
func TestTestLLMReadmeIsAccepted(t *testing.T) {
	if length := parser.MeaningfulContentLength(testLLMReadme); length < config.README_MIN_CONTENT_LENGTH {
		t.Errorf("sample README has only %d meaningful characters", length)
	}
	if ok, _ := parser.IsEnglishReadme(testLLMReadme); !ok {
		t.Error("sample README is not detected as English")
	}
}

func TestProviderErrorMessage(t *testing.T) {
	original := config.OPENROUTER_TOKEN
	config.OPENROUTER_TOKEN = "configured-token"
	t.Cleanup(func() { config.OPENROUTER_TOKEN = original })

	tests := map[string]string{
		"bad key configured-token,\n   sk-proj-abcdef12": "bad key [redacted], [redacted]",
		"cpk_abc.def123 and Bearer abcdefgh.ijklmnop":    "[redacted] and [redacted]",
		`{"api_key": "plain", "code": 401}`:              `{[redacted], "code": 401}`,
		"Invalid bearer token":                           "Invalid bearer token",
	}
	for message, want := range tests {
		if got := providerErrorMessage(errors.New(message)); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}

	long := providerErrorMessage(errors.New(strings.Repeat("ї", 5000)))
	if !utf8.ValidString(long) || utf8.RuneCountInString(long) != testLLMMaxErrorLength+1 {
		t.Errorf("long error was cut to %d runes", utf8.RuneCountInString(long))
	}

	timeout := providerErrorMessage(fmt.Errorf("failed to send HTTP request: %w", context.DeadlineExceeded))
	if timeout != "The provider did not answer in time" {
		t.Errorf("timeout message = %q", timeout)
	}
}
