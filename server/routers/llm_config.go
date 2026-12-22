package routers

import (
	"content-alchemist/server"
	"fmt"
	"log"
	"maps"
)

// withMultilingualPrompt returns a copy of the LLM config whose system message
// carries the multilingual output instructions, adding the message when there is
// none. The given config is left alone: it is reused for every repository of a
// request, so changing it would repeat the instructions once per repository.
func withMultilingualPrompt(baseConfig map[string]any, languageCodes []string) map[string]any {
	prompt := server.BuildMultilingualPrompt(languageCodes)

	llmConfig := make(map[string]any, len(baseConfig)+1)
	maps.Copy(llmConfig, baseConfig)

	var messages []map[string]any
	switch given := baseConfig["messages"].(type) {
	case nil:
	case []map[string]any:
		for _, message := range given {
			messages = append(messages, maps.Clone(message))
		}
	case []any: // what JSON decodes to
		for _, item := range given {
			if message, ok := item.(map[string]any); ok {
				messages = append(messages, maps.Clone(message))
			}
		}
	default:
		log.Printf("Warning: messages field has unexpected type: %T", given)
		return llmConfig
	}

	for _, message := range messages {
		if message["role"] != "system" {
			continue
		}
		if content, exists := message["content"]; exists {
			message["content"] = fmt.Sprintf("%s\n\n%s", content, prompt)
		} else {
			message["content"] = prompt
		}
		llmConfig["messages"] = messages
		return llmConfig
	}

	systemMessage := map[string]any{"role": "system", "content": prompt}
	llmConfig["messages"] = append([]map[string]any{systemMessage}, messages...)
	return llmConfig
}
