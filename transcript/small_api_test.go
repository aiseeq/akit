package transcript

import "testing"

func TestWithoutImages(t *testing.T) {
	for _, tt := range []struct {
		shown  string
		images int
		want   string
	}{
		{"words\n[image]", 1, "words"},
		{"words\n[image] [image] [image]", 3, "words"},
		{"words [image] in text\n[image]", 1, "words [image] in text"},
		{"words", 0, "words"},
	} {
		if got := WithoutImages(tt.shown, tt.images); got != tt.want {
			t.Errorf("WithoutImages(%q, %d) = %q, want %q", tt.shown, tt.images, got, tt.want)
		}
	}
}
