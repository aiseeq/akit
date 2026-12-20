package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/aiseeq/akit/v2/secretmask"
)

// maskKeyLen — длина ключа меток, который tl создаёт сам.
const maskKeyLen = 32

// hide маскирует весь вывод tl. Без ключа — secretmask.Mask; start ставит маску с метками
// (длина и метка скрытого значения по ключу), когда ключ есть или создан.
var hide = secretmask.Mask

var errInvalidRawJSON = errors.New("raw line is not valid JSON")

// maskJSONLine keeps the original JSON bytes except where hide replaces a JSON number with a text marker.
func maskJSONLine(line string) (string, error) {
	if !json.Valid([]byte(line)) {
		return "", errInvalidRawJSON
	}
	masked, _ := hide(line)
	if masked == line {
		return line, nil
	}
	if json.Valid([]byte(masked)) {
		return masked, nil
	}
	markers := newHiddenMarkers(masked, line)
	var numberMarkers []hiddenMarker
	for _, marker := range markers {
		if !insideJSONString(masked, marker.start) {
			numberMarkers = append(numberMarkers, marker)
		}
	}
	if len(numberMarkers) == 0 {
		return maskJSONScalars(line, masked)
	}
	var out strings.Builder
	last := 0
	for _, marker := range numberMarkers {
		quoted, err := json.Marshal(marker.text)
		if err != nil {
			return "", fmt.Errorf("mask raw JSON number: %w", err)
		}
		out.WriteString(masked[last:marker.start])
		out.Write(quoted)
		last = marker.end
	}
	out.WriteString(masked[last:])
	repaired := out.String()
	if !json.Valid([]byte(repaired)) {
		return maskJSONScalars(line, masked)
	}
	return repaired, nil
}

func maskJSONScalars(line, masked string) (string, error) {
	values, keys, err := parseJSONScalars(line)
	if err != nil {
		return "", err
	}
	type replacement struct {
		start, end int
		text       string
	}
	var replacements []replacement
	for _, key := range keys {
		maskedKey, _ := hide(line[key.start:key.end])
		if found := newHiddenMarkers(maskedKey, line[key.start:key.end]); len(found) != 0 {
			replacements = append(replacements, replacement{key.start, key.end, found[0].text})
		}
	}
	for _, value := range values {
		probe := line[value.start:value.end]
		if value.keyStart >= 0 {
			probe = line[value.keyStart:value.keyEnd] + ":" + probe
		}
		maskedProbe, _ := hide(probe)
		if found := newHiddenMarkers(maskedProbe, probe); len(found) != 0 {
			replacements = append(replacements, replacement{value.start, value.end, found[0].text})
		}
	}
	if len(replacements) == 0 {
		fallback, err := json.Marshal(masked)
		if err != nil {
			return "", fmt.Errorf("mask raw JSON line: %w", err)
		}
		return string(fallback), nil
	}
	var out strings.Builder
	last := 0
	for _, replacement := range replacements {
		quoted, err := json.Marshal(replacement.text)
		if err != nil {
			return "", fmt.Errorf("mask raw JSON scalar: %w", err)
		}
		out.WriteString(line[last:replacement.start])
		out.Write(quoted)
		last = replacement.end
	}
	out.WriteString(line[last:])
	if !json.Valid([]byte(out.String())) {
		fallback, err := json.Marshal(masked)
		if err != nil {
			return "", fmt.Errorf("mask raw JSON line: %w", err)
		}
		return string(fallback), nil
	}
	return out.String(), nil
}

type jsonScalarSpan struct {
	start, end       int
	keyStart, keyEnd int
}

type jsonScalarParser struct {
	s      string
	i      int
	values []jsonScalarSpan
	keys   []jsonScalarSpan
}

func parseJSONScalars(line string) ([]jsonScalarSpan, []jsonScalarSpan, error) {
	p := jsonScalarParser{s: line}
	if err := p.value(-1, -1); err != nil {
		return nil, nil, err
	}
	return p.values, p.keys, nil
}

func (p *jsonScalarParser) space() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\n' || p.s[p.i] == '\r' || p.s[p.i] == '\t') {
		p.i++
	}
}

func (p *jsonScalarParser) stringToken() (int, int, error) {
	start := p.i
	p.i++
	escaped := false
	for p.i < len(p.s) {
		c := p.s[p.i]
		p.i++
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' {
			escaped = true
			continue
		}
		if c == '"' {
			return start, p.i, nil
		}
	}
	return 0, 0, errors.New("unterminated JSON string")
}

func (p *jsonScalarParser) value(keyStart, keyEnd int) error {
	p.space()
	start := p.i
	if p.i >= len(p.s) {
		return errors.New("missing JSON value")
	}
	switch p.s[p.i] {
	case '{':
		return p.object()
	case '[':
		return p.array()
	case '"':
		_, end, err := p.stringToken()
		if err != nil {
			return err
		}
		p.values = append(p.values, jsonScalarSpan{start: start, end: end, keyStart: keyStart, keyEnd: keyEnd})
		return nil
	default:
		for p.i < len(p.s) && !strings.ContainsRune(",]} \t\r\n", rune(p.s[p.i])) {
			p.i++
		}
		if p.i == start {
			return errors.New("invalid JSON value")
		}
		p.values = append(p.values, jsonScalarSpan{start: start, end: p.i, keyStart: keyStart, keyEnd: keyEnd})
		return nil
	}
}

func (p *jsonScalarParser) object() error {
	p.i++
	p.space()
	if p.i < len(p.s) && p.s[p.i] == '}' {
		p.i++
		return nil
	}
	for {
		p.space()
		ks, ke, err := p.stringToken()
		if err != nil {
			return err
		}
		p.keys = append(p.keys, jsonScalarSpan{start: ks, end: ke})
		p.space()
		if p.i >= len(p.s) || p.s[p.i] != ':' {
			return errors.New("invalid JSON object")
		}
		p.i++
		if err := p.value(ks, ke); err != nil {
			return err
		}
		p.space()
		if p.i >= len(p.s) {
			return errors.New("unterminated JSON object")
		}
		if p.s[p.i] == '}' {
			p.i++
			return nil
		}
		if p.s[p.i] != ',' {
			return errors.New("invalid JSON object")
		}
		p.i++
	}
}

func (p *jsonScalarParser) array() error {
	p.i++
	p.space()
	if p.i < len(p.s) && p.s[p.i] == ']' {
		p.i++
		return nil
	}
	for {
		if err := p.value(-1, -1); err != nil {
			return err
		}
		p.space()
		if p.i >= len(p.s) {
			return errors.New("unterminated JSON array")
		}
		if p.s[p.i] == ']' {
			p.i++
			return nil
		}
		if p.s[p.i] != ',' {
			return errors.New("invalid JSON array")
		}
		p.i++
	}
}

func insideJSONString(line string, at int) bool {
	inString, escaped := false, false
	for i := 0; i < at; i++ {
		if inString {
			if escaped {
				escaped = false
			} else if line[i] == '\\' {
				escaped = true
			} else if line[i] == '"' {
				inString = false
			}
		} else if line[i] == '"' {
			inString = true
		}
	}
	return inString
}

type hiddenMarker struct {
	start, end int
	text       string
}

func newHiddenMarkers(masked, original string) []hiddenMarker {
	var markers []hiddenMarker
	seen := make(map[string]int)
	for start := 0; ; {
		i := strings.Index(original[start:], "[скрыто:")
		if i < 0 {
			break
		}
		i += start
		end := strings.IndexByte(original[i:], ']')
		if end < 0 {
			break
		}
		end += i + 1
		seen[original[i:end]]++
		start = end
	}
	for start := 0; ; {
		i := strings.Index(masked[start:], "[скрыто:")
		if i < 0 {
			break
		}
		i += start
		end := strings.IndexByte(masked[i:], ']')
		if end < 0 {
			break
		}
		end += i + 1
		markerText := masked[i:end]
		if seen[markerText] > 0 {
			seen[markerText]--
		} else {
			markers = append(markers, hiddenMarker{start: i, end: end, text: markerText})
		}
		start = end
	}
	return markers
}

// maskKeyPath — $XDG_STATE_HOME/akit/mask-key, без XDG_STATE_HOME — ~/.local/state/akit/mask-key.
// Ключ постоянный: метки одного значения совпадают между вызовами tl.
func maskKeyPath(home string) string {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "akit", "mask-key")
}

// loadMaskKey читает ключ из path, а нет файла — создаёт его (0600) из crypto/rand. Короткий ключ
// в файле — ошибка, не замена: иначе метки молча разошлись бы с прежними.
func loadMaskKey(path string) ([]byte, error) {
	key, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if key, err = createMaskKey(path); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, fmt.Errorf("read mask key: %w", err)
	}
	if len(key) < secretmask.MinTagKeyLen {
		return nil, fmt.Errorf("mask key %s: %d bytes, need at least %d", path, len(key), secretmask.MinTagKeyLen)
	}
	return key, nil
}

// createMaskKey пишет ключ во временный файл рядом и ставит его на место жёсткой ссылкой: другой tl видит
// ключ целиком или не видит вовсе. Место уже занято — ключ того, кто успел первым.
func createMaskKey(path string) ([]byte, error) {
	key := make([]byte, maskKeyLen)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("make mask key: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("make mask key directory: %w", err)
	}
	f, err := os.CreateTemp(dir, ".mask-key-*")
	if err != nil {
		return nil, fmt.Errorf("create mask key: %w", err)
	}
	defer os.Remove(f.Name())
	_, werr := f.Write(key)
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		return nil, fmt.Errorf("write mask key: %w", err)
	}
	err = os.Link(f.Name(), path)
	if errors.Is(err, fs.ErrExist) {
		if key, err = os.ReadFile(path); err != nil {
			return nil, fmt.Errorf("read mask key: %w", err)
		}
		return key, nil
	}
	if err != nil {
		return nil, fmt.Errorf("place mask key: %w", err)
	}
	return key, nil
}

// useMaskKey ставит маску с метками по ключу из path. Ключа не получить — вывод маскируется
// без длины и метки, и tl говорит об этом в stderr.
func useMaskKey(path string) error {
	key, err := loadMaskKey(path)
	if err == nil {
		var tagger *secretmask.Tagger
		if tagger, err = secretmask.NewTagger(key); err == nil {
			hide = tagger.Mask
			return nil
		}
	}
	hide = secretmask.Mask
	return fmt.Errorf("hidden values are shown without length and tag: %w", err)
}
