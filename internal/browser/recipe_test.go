package browser

import "testing"

func TestExtractString(t *testing.T) {
	tests := []struct {
		name  string
		value any
		want  string
		empty bool
	}{
		{"a string as it is", "  sold out ", "  sold out ", false},
		{"a number as JSON", float64(42), "42", false},
		{"an object as JSON", map[string]any{"available": false}, `{"available":false}`, false},
		{"null is empty", nil, "", true},
		{"blank is empty", " \n", " \n", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, empty := extractString(tt.value)
			if got != tt.want || empty != tt.empty {
				t.Errorf("extractString(%#v) = %q, %v; want %q, %v", tt.value, got, empty, tt.want, tt.empty)
			}
		})
	}
}
