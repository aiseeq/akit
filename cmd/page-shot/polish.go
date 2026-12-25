package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// polishSettings reads the journal of polish results and how many clean results of a page in a row let its next
// delivery go without polishing.
func polishSettings() (journal string, skipAfter int, err error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", 0, fmt.Errorf("папка настроек: %w", err)
	}
	path := filepath.Join(dir, "akit", "polish")
	data, err := os.ReadFile(path)
	if err != nil {
		return "", 0, fmt.Errorf("%w: нужны строки journal=ПУТЬ и skip-after=ЧИСЛО: %w", errUsage, err)
	}
	for line := range strings.Lines(string(data)) {
		switch key, value, _ := strings.Cut(strings.TrimSpace(line), "="); key {
		case "journal":
			journal = value
		case "skip-after":
			if skipAfter, err = strconv.Atoi(value); err != nil {
				return "", 0, fmt.Errorf("%w: %s: skip-after: %w", errUsage, path, err)
			}
		}
	}
	if rest, ok := strings.CutPrefix(journal, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", 0, fmt.Errorf("домашняя папка: %w", err)
		}
		journal = filepath.Join(home, rest)
	}
	if !filepath.IsAbs(journal) {
		return "", 0, fmt.Errorf("%w: %s: journal: нужен путь от / или ~/", errUsage, path)
	}
	if skipAfter < 1 {
		return "", 0, fmt.Errorf("%w: %s: skip-after: нужно целое число от 1", errUsage, path)
	}
	return journal, skipAfter, nil
}

// recordPolish adds a polish result to the journal and says whether the next delivery of the page needs polishing.
func recordPolish(page, faults, by string) error {
	if count, err := strconv.ParseUint(faults, 10, 32); err != nil {
		return fmt.Errorf("%w: --polished: нужно целое число от 0", errUsage)
	} else if faults = strconv.FormatUint(count, 10); by == "" {
		return fmt.Errorf("%w: нужен --by ИМЯ", errUsage)
	}
	if !strings.Contains(page, "://") {
		abs, err := filepath.Abs(page)
		if err != nil {
			return fmt.Errorf("путь страницы: %w", err)
		}
		page = abs
	}
	if strings.ContainsAny(page+by, "\t\r\n") {
		return fmt.Errorf("%w: табуляция или перевод строки в странице или --by", errUsage)
	}
	journal, skipAfter, err := polishSettings()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(journal)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	row := strings.Join([]string{time.Now().In(time.Local).Format(time.DateOnly), page, faults, by}, "\t") + "\n"
	if len(data) > 0 && data[len(data)-1] != '\n' {
		row = "\n" + row
	}
	file, err := os.OpenFile(journal, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("журнал полировки: %w", err)
	}
	_, err = file.WriteString(row)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if cleanPolishes(string(data)+row, page) >= skipAfter {
		fmt.Fprintf(&stdout, "%d выдач подряд без косяков: следующую выдачу этой страницы можно дать без полировки\n", skipAfter)
	} else {
		fmt.Fprintln(&stdout, "полировать и следующую выдачу")
	}
	return nil
}

// cleanPolishes counts the last results of a page in a row that found nothing. An older row may lack the last field
// or go on with a text after the number and a colon.
func cleanPolishes(journal, page string) int {
	clean := 0
	for line := range strings.Lines(journal) {
		fields := strings.Split(strings.TrimRight(line, "\r\n"), "\t")
		if len(fields) < 3 || fields[1] != page {
			continue
		}
		if faults, _, _ := strings.Cut(fields[2], ":"); faults == "0" {
			clean++
		} else {
			clean = 0
		}
	}
	return clean
}
