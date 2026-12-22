package routers

import (
	"content-alchemist/server"
	"reflect"
	"testing"
)

func TestWithMultilingualPrompt(t *testing.T) {
	languages := []string{"en", "uk"}
	prompt := server.BuildMultilingualPrompt(languages)
	user := map[string]any{"role": "user", "content": "hi"}

	tests := []struct {
		name     string
		messages any
		want     any
	}{
		{"no messages", nil, []map[string]any{{"role": "system", "content": prompt}}},
		{"decoded JSON", []any{map[string]any{"role": "system", "content": "mine"}, user},
			[]map[string]any{{"role": "system", "content": "mine\n\n" + prompt}, user}},
		{"typed", []map[string]any{{"role": "system", "content": "mine"}},
			[]map[string]any{{"role": "system", "content": "mine\n\n" + prompt}}},
		{"system without content", []any{map[string]any{"role": "system"}},
			[]map[string]any{{"role": "system", "content": prompt}}},
		{"no system message", []any{user},
			[]map[string]any{{"role": "system", "content": prompt}, user}},
		{"unexpected type", "text", "text"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := map[string]any{"model": "m"}
			if tt.messages != nil {
				base["messages"] = tt.messages
			}

			got := withMultilingualPrompt(base, languages)
			if got["model"] != "m" || !reflect.DeepEqual(got["messages"], tt.want) {
				t.Errorf("got %v", got)
			}

			// The config is reused for the next repository, which must get the
			// instructions once, not once more per repository.
			if again := withMultilingualPrompt(base, languages); !reflect.DeepEqual(again, got) {
				t.Errorf("second call differs: %v", again)
			}
		})
	}
}
