package timearg

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// shownTime — граница окна в тексте ошибки.
const shownTime = "2006-01-02 15:04:05 MST"

// ErrOrder — границы окна перепутаны.
var ErrOrder = errors.New("--since must be before --until")

// Window — границы окна в прошлом, как их дали в --since и --until. Год у даты без года зависит от текущего момента
// и от другой границы, поэтому Times разбирает обе сразу, в каком бы порядке их ни дали.
type Window struct{ since, until *string }

// SetSince запоминает значение --since.
func (w *Window) SetSince(value string) { w.since = &value }

// SetUntil запоминает значение --until.
func (w *Window) SetUntil(value string) { w.until = &value }

// Times разбирает границы в формах Parse; граница, которую не дали, — нулевое время. Начало в будущем и конец
// раньше начала — ошибка: пустое окно выглядело бы как «событий не было». Равные границы — окно в один момент.
func (w *Window) Times(now time.Time) (since, until time.Time, err error) {
	if w.since != nil {
		if since, err = lastTime(*w.since, now); err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid --since: %w", err)
		}
		if since.After(now) {
			return time.Time{}, time.Time{}, fmt.Errorf("--since %q is %s, in the future: now is %s", *w.since, since.In(now.Location()).Format(shownTime), now.Format(shownTime))
		}
	}
	if w.until != nil {
		if until, err = windowEnd(*w.until, since, now); err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid --until: %w", err)
		}
	}
	if w.until != nil && until.Before(since) {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: %s and %s", ErrOrder, since.In(now.Location()).Format(shownTime), until.In(now.Location()).Format(shownTime))
	}
	return since, until, nil
}

// leapGap — через сколько лет 29.02 есть наверняка: между високосными годами бывает и восемь лет.
const leapGap = 8

// lastTime — Parse, но дата без года — последняя такая не позже now.
func lastTime(s string, now time.Time) (time.Time, error) {
	for year := now.Year(); year >= now.Year()-leapGap; year-- {
		if t, ok := yearless(s, year, now.Location()); ok && !t.After(now) {
			return t, nil
		}
	}
	return Parse(s, now)
}

// windowEnd — Parse, но дата без года — первая не раньше since, а без since — последняя не позже завтрашнего дня:
// завтрашним днём без часов включают сегодняшний, а более поздний конец ничего не ограничил бы.
func windowEnd(s string, since, now time.Time) (time.Time, error) {
	at := func(year int) (time.Time, bool) { return yearless(s, year, now.Location()) }
	if since.IsZero() {
		limit := time.Date(now.Year(), now.Month(), now.Day()+2, 0, 0, 0, 0, now.Location())
		for year := now.Year() + 1; year >= now.Year()-leapGap; year-- {
			if t, ok := at(year); ok && t.Before(limit) {
				return t, nil
			}
		}
		return Parse(s, now)
	}
	first := since.In(now.Location()).Year()
	for year := first; year <= first+leapGap; year++ {
		t, ok := at(year)
		if !ok || t.Before(since) {
			continue
		}
		if !t.After(now) {
			return t, nil
		}
		// Конец впереди, а прошлая такая дата ближе к now или до этой больше года (29.02): границы перепутаны, и окно
		// вперёд это скрыло бы.
		for last := year - 1; last >= year-leapGap; last-- {
			if before, ok := at(last); ok && (now.Sub(before).Abs() < t.Sub(now) || t.After(now.AddDate(1, 0, 0))) {
				return before, nil
			} else if ok {
				break
			}
		}
		return t, nil
	}
	return Parse(s, now)
}

// yearless разбирает день без года («25.10», «25.10 12:05») как день года year; false — другая форма или такого дня
// в этом году нет.
func yearless(s string, year int, loc *time.Location) (time.Time, bool) {
	value := fmt.Sprintf("%s %d", strings.TrimSpace(s), year)
	for _, layout := range []string{"02.01 2006", "02.01 15:04 2006", "02.01 15:04:05 2006"} {
		if t, err := time.ParseInLocation(layout, value, loc); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
