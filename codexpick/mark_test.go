package codexpick

import (
	"testing"
	"time"
)

func TestMarkWindowGone(t *testing.T) {
	at := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	mark := Mark{At: at, ResetsAt: 1000, Used: 90, UsedKnown: true}
	cases := []struct {
		name  string
		limit Limit
		want  bool
	}{
		{"same window", Limit{Known: true, ToAt: at.Add(time.Minute), ResetsAt: 1000, Used: 90}, false},
		{"shifted reset", Limit{Known: true, ToAt: at.Add(time.Minute), ResetsAt: 1061, Used: 90}, true},
		{"lower used", Limit{Known: true, ToAt: at.Add(time.Minute), ResetsAt: 1000, Used: 89}, true},
		{"old snapshot", Limit{Known: true, ToAt: at, ResetsAt: 1061, Used: 90}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MarkWindowGone(mark, tc.limit); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMarkWindowGoneMissingFieldsAndMinuteBoundary(t *testing.T) {
	at := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	mark := Mark{At: at, ResetsAt: 1000, Used: 90, UsedKnown: true}
	cases := []struct {
		name  string
		mark  Mark
		limit Limit
		want  bool
	}{
		{"missing mark time", Mark{ResetsAt: 1000, Used: 90, UsedKnown: true}, Limit{Known: true, ToAt: at.Add(time.Minute), ResetsAt: 1061, Used: 90}, false},
		{"no reset or known usage", Mark{At: at}, Limit{Known: true, ToAt: at.Add(time.Minute)}, false},
		{"reset shift exactly one minute", mark, Limit{Known: true, ToAt: at.Add(time.Minute), ResetsAt: 1060, Used: 90}, false},
		{"reset shift more than one minute", mark, Limit{Known: true, ToAt: at.Add(time.Minute), ResetsAt: 1061, Used: 90}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MarkWindowGone(tc.mark, tc.limit); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
