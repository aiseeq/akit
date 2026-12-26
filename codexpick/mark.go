package codexpick

import "time"

// Mark is the time and limit state recorded when an account was marked.
type Mark struct {
	At        time.Time
	ResetsAt  int64
	Used      float64 // Usage in percent.
	UsedKnown bool
}

// Limit is a raw account limit snapshot.
type Limit struct {
	Known    bool
	ToAt     time.Time
	ResetsAt int64
	Used     float64 // Usage in percent.
}

// MarkWindowGone reports whether a later snapshot proves the marked window
// has reset or the account has recovered usage.
func MarkWindowGone(mark Mark, limit Limit) bool {
	if mark.At.IsZero() || !limit.Known || !limit.ToAt.After(mark.At) {
		return false
	}
	if mark.ResetsAt > 0 && limit.ResetsAt > 0 {
		d := time.Duration(limit.ResetsAt-mark.ResetsAt) * time.Second
		if d > time.Minute || d < -time.Minute {
			return true
		}
	}
	return mark.UsedKnown && limit.Used < mark.Used
}
