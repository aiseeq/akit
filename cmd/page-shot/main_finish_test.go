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

	fonts, titles, frame, err := finishThemeInspections(context.Background(), "light", titlesCheck, func(ctx context.Context) ([]byte, *fontResult, error) {
		frame, err := screenshot(ctx)
		if err != nil {
			return nil, nil, err
		}
		calls = append(calls, "fonts")
		return frame, &fontResult{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if fonts == nil || titles == nil || string(frame) != "frame" {
		t.Fatalf("unexpected inspection results: fonts=%v titles=%v frame=%q", fonts, titles, frame)
	}
	if want := []string{"titles", "screenshot", "fonts"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("inspection order %v, want %v", calls, want)
	}
}
