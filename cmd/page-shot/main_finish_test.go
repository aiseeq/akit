package main

import (
	"context"
	"reflect"
	"testing"
)

func TestFinishThemeInspectionsOrder(t *testing.T) {
	var calls []string
	titlesCheck := func(context.Context) (*titleTips, error) {
		calls = append(calls, "titles")
		return &titleTips{}, nil
	}
	screenshot := func(context.Context) ([]byte, error) {
		calls = append(calls, "screenshot")
		return []byte("frame"), nil
	}

	titles, frame, err := finishThemeInspections(context.Background(), "light", titlesCheck, screenshot)
	if err != nil {
		t.Fatal(err)
	}
	if titles == nil || string(frame) != "frame" {
		t.Fatalf("unexpected inspection results: titles=%v frame=%q", titles, frame)
	}
	if want := []string{"titles", "screenshot"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("inspection order %v, want %v", calls, want)
	}
}
