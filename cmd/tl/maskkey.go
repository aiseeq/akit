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
	"unicode/utf8"

	"github.com/aiseeq/akit/v2/secretmask"
)

// maskKeyLen — длина ключа меток, который tl создаёт сам.
const maskKeyLen = 32

// hide маскирует весь вывод tl. Без ключа — secretmask.Mask; start ставит маску с метками
// (длина и метка скрытого значения по ключу), когда ключ есть или создан.
var hide = secretmask.Mask

var errInvalidRawJSON = errors.New("raw line is not valid JSON")

// maskJSONLine changes only scalar tokens whose decoded content is masked.
func maskJSONLine(line string) (string, error) {
	if !json.Valid([]byte(line)) {
		return "", errInvalidRawJSON
	}
	values, err := parseJSONScalars(line)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	last := 0
	for _, value := range values {
		masked, changed, err := maskJSONValue(line, value)
		if err != nil {
			return "", err
		}
		if !changed {
			continue
		}
		encoded, err := json.Marshal(masked)
		if err != nil {
			return "", fmt.Errorf("encode masked JSON value: %w", err)
		}
		out.WriteString(line[last:value.start])
		out.Write(encoded)
		last = value.end
	}
	if last == 0 {
		return line, nil
	}
	out.WriteString(line[last:])
	return out.String(), nil
}

func decodeJSONString(token string) (string, error) {
	content := token[1 : len(token)-1]
	if !strings.Contains(content, `\`) && utf8.ValidString(content) {
		return content, nil
	}
	var decoded string
	if err := json.Unmarshal([]byte(token), &decoded); err != nil {
		return "", fmt.Errorf("decode JSON string: %w", err)
	}
	return decoded, nil
}

func maskJSONValue(line string, value jsonScalarSpan) (string, bool, error) {
	token := line[value.start:value.end]
	isString := token[0] == '"'
	if !isString && (token == "true" || token == "false" || token == "null") {
		return "", false, nil
	}
	decoded := token
	if isString {
		var err error
		decoded, err = decodeJSONString(token)
		if err != nil {
			return "", false, err
		}
	}
	masked := decoded
	if isString {
		masked, _ = hide(decoded)
	}
	if value.keyStart >= 0 {
		key, err := decodeJSONString(line[value.keyStart:value.keyEnd])
		if err != nil {
			return "", false, err
		}
		masked, err = maskJSONContext(key, masked, isString)
		if err != nil {
			return "", false, err
		}
	}
	return masked, masked != decoded, nil
}

// maskJSONContext masks a value by its key the way the ordinary output sees a JSON pair: the key and the value
// both JSON-encoded, so a quote or backslash inside the value cannot end the masked span early. When the mask
// changed the pair in a way that does not map back onto the value, the whole value is hidden.
func maskJSONContext(key, value string, isString bool) (string, error) {
	keyJSON, err := json.Marshal(key)
	if err != nil {
		return "", fmt.Errorf("encode JSON key: %w", err)
	}
	encoded := value
	if isString {
		valueJSON, err := json.Marshal(value)
		if err != nil {
			return "", fmt.Errorf("encode JSON value: %w", err)
		}
		encoded = string(valueJSON)
	}
	prefix := string(keyJSON) + ":"
	probe := prefix + encoded
	masked, _ := hide(probe)
	if masked == probe {
		return value, nil
	}
	rest, ok := strings.CutPrefix(masked, prefix)
	if !ok {
		return hiddenJSONValue, nil
	}
	if !isString {
		return rest, nil
	}
	var out string
	if json.Unmarshal([]byte(rest), &out) != nil {
		return hiddenJSONValue, nil
	}
	return out, nil
}

// hiddenJSONValue replaces a value whose masked form cannot be mapped back onto it.
const hiddenJSONValue = "[скрыто]"

type jsonScalarSpan struct {
	start, end       int
	keyStart, keyEnd int
}

type jsonScalarParser struct {
	s      string
	i      int
	values []jsonScalarSpan
}

func parseJSONScalars(line string) ([]jsonScalarSpan, error) {
	p := jsonScalarParser{s: line}
	if err := p.value(-1, -1); err != nil {
		return nil, err
	}
	return p.values, nil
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
		return p.object(keyStart, keyEnd)
	case '[':
		return p.array(keyStart, keyEnd)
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

func (p *jsonScalarParser) object(parentStart, parentEnd int) error {
	p.i++
	p.space()
	if p.i < len(p.s) && p.s[p.i] == '}' {
		p.i++
		return nil
	}
	nameStart, nameEnd := -1, -1
	for {
		p.space()
		ks, ke, err := p.stringToken()
		if err != nil {
			return err
		}
		p.space()
		if p.i >= len(p.s) || p.s[p.i] != ':' {
			return errors.New("invalid JSON object")
		}
		p.i++
		key, err := decodeJSONString(p.s[ks:ke])
		if err != nil {
			return err
		}
		contextStart, contextEnd := ks, ke
		if key == "value" {
			if nameStart >= 0 {
				contextStart, contextEnd = nameStart, nameEnd
			} else if parentStart >= 0 {
				contextStart, contextEnd = parentStart, parentEnd
			}
		}
		p.space()
		memberStart := p.i
		before := len(p.values)
		if err := p.value(contextStart, contextEnd); err != nil {
			return err
		}
		if (key == "name" || key == "key") && len(p.values) == before+1 {
			v := p.values[before]
			if v.start == memberStart && p.s[v.start] == '"' {
				nameStart, nameEnd = v.start, v.end
			}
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

func (p *jsonScalarParser) array(keyStart, keyEnd int) error {
	p.i++
	p.space()
	if p.i < len(p.s) && p.s[p.i] == ']' {
		p.i++
		return nil
	}
	for {
		if err := p.value(keyStart, keyEnd); err != nil {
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
