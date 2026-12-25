package main

import (
	"fmt"
	"strings"

	"github.com/aiseeq/akit/v2/transcript"
)

// place — где в словах пользователя лежит кусок.
type place uint8

const (
	nowhere place = iota
	inPaste       // во вставке или на её границе: автор этих слов не установлен
	inTyped
)

// pastedNote — исход «кусок только во вставке», один во всех режимах: не found и не not found.
const pastedNote = "pasted: only in text the user pasted; its author is unknown"

// pasteTexts — набранное, где на месте каждой вставки «…», и весь текст без меток вставки; pastes — вставки есть.
func pasteTexts(text string) (typed, whole string, pastes bool) {
	parts := transcript.SplitPasted(text)
	var typedText, wholeText strings.Builder
	for _, part := range parts {
		wholeText.WriteString(part.Text)
		if part.Pasted {
			pastes = true
			typedText.WriteString("…")
		} else {
			typedText.WriteString(part.Text)
		}
	}
	return typedText.String(), wholeText.String(), pastes
}

// placeOf — где в text кусок, который находит has. Набранное важнее вставки.
func placeOf(text string, has func(string) bool) place {
	typed, whole, pastes := pasteTexts(text)
	switch {
	case has(typed):
		return inTyped
	case pastes && (has(whole) || has(text)): // text — кусок с самой меткой вставки
		return inPaste
	}
	return nowhere
}

func fragmentPlace(text, fragment string) place {
	return placeOf(text, func(s string) bool { return hasFragment(s, fragment) })
}

// quotePlace — как fragmentPlace, но для цитаты брифа: по словам, без знаков препинания.
func quotePlace(text, quote string) place {
	quote = briefQuoteFragment(quote)
	return placeOf(text, func(s string) bool { return hasWords(briefTextFragment(s), quote) })
}

// pastedQuotes — сообщение о цитатах брифа, которых нет среди набранных слов: в итоговой строке их не видно.
func pastedQuotes(pasted, total int) string {
	return fmt.Sprintf("%d of %d quotes only in text the user pasted, marked pasted: above", pasted, total)
}
