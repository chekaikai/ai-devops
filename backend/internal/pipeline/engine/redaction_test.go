package engine

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRedactPipelineOutput(t *testing.T) {
	secrets := []string{"x7", "he said \"secret\"", "nested-value"}
	output := SanitizeOutput(map[string]any{
		"direct": "x7", "quoted": "he said \"secret\"",
		"array": []any{map[string]any{"nested-value": "prefix nested-value"}},
	}, secrets)
	data, err := json.Marshal(output)
	if err != nil {
		t.Fatal(err)
	}
	if output["direct"] != "***" || output["quoted"] != "***" {
		t.Fatalf("unexpected mask: %s", data)
	}
	if strings.Contains(string(data), "x7") || strings.Contains(string(data), "nested-value") || strings.Contains(string(data), "secret") {
		t.Fatalf("output contained a secret: %s", data)
	}
}
