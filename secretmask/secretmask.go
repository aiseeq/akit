// Package secretmask hides secret values in text before it goes further: to a
// log, a report or a model of another provider. It replaces each match with
// [скрыто:<kind>] and counts matches by kind; it never returns a value. A
// Tagger writes [скрыто:<kind> len=<characters> #<tag>] instead, the tag being
// a hash of the value under the caller's key.
//
// MaskCommand also recognizes bare secret names and values in process command lines.
// Kinds is the table of the kinds of keys for a caller that refuses a text
// instead of masking it: its patterns are stricter than the mask.
//
// Detection has deliberate limits:
//   - Short fragments after a bare letter or digit, and generic sk values
//     without digits, can leak.
//   - A random body holds no digit by chance: over 62 characters 1.47% at length
//     24, 0.21% at 35, 0.18% at 36; AIza bodies, over 64, 0.26% at 35. Such a key
//     of the sk_live, gh?_ or AIza kinds is hidden only where it stands on its
//     own; next to a letter, a digit, - or _ it leaks. Other kinds always need a
//     digit: their bodies can hold phrases, and the shortest forms accepted here
//     can leak without one (github_pat_ 0.56%, sk-proj- and sk-ant- 3.3%, xox?-
//     17.8% at the minimum length), real keys of these kinds being much longer.
//   - After a key of the sk_live kinds the token characters are dropped from the
//     output, so text glued to it with _ or - goes with it. The key itself is
//     recognized by the body before the first separator: with _ or - before the
//     16th body character, or no digit before it next to a joiner, rk_ and pk_
//     keys stay visible (sk_ ones fall to generic sk).
//   - Base64url under generic sk can split into short fragments: at length 32,
//     0.47% after a space and 28.34% after a letter.
//   - Escapes outside escapeRE grammar can leak, including byte 0x9b.
//   - rk_, pk_ and sk_ names with test/live can be corrupted when a fragment
//     is at least 16 characters and contains a digit (see
//     network_test_HandlesUtf8Input).
//   - A name of the sk_live, gh?_ or AIza form standing on its own is corrupted
//     when its body is long enough, with or without a digit: one long word
//     (pk_test_ConnectionTimeoutCase), also before a dot (…Case.Field), and for
//     AIza a phrase joined by - or _. A leaked key costs more than these names,
//     which ordinary text rarely has.
//   - At a left boundary, digit-bearing names can be corrupted, including
//     sk-learn-contrib-imbalanced-2024-01, sk_buff_data_end_offset_2_bytes,
//     --sk-color-primary-500-hover-dark and xoxo-hugs-and-kisses-2026.
//     A hyphen or underscore neighbor can expose the same false positive, as
//     in task-sk-learn-contrib-imbalanced-2024-01.
//   - Command context detection misses some tool-specific options, non-English
//     key names, and references such as $ecret. An unquoted value can end at a
//     quote and leave a tail visible (for example PASSWORD=a'b').
//   - Tools are known by name: sshpass -p, mysql/mariadb -p, redis-cli -a,
//     mongo -p, docker login -p, htpasswd -b, gh --with-token <<<, curl -u,
//     --oauth2-bearer, -b and a Cookie header in -H, and echo piped right into
//     sudo -S (printf and other writers are not). A Cookie header outside curl
//     and a bare Bearer value are not hidden.
//   - A URL user without a password is taken for a token only when it is at
//     least 8 letters, digits, _ or - with both a letter and a digit: git@ and
//     user@ stay, deploy2024@ is hidden.
//   - JSON rules read plain JSON, not JSON written inside a JSON string: an
//     option and its value as neighbouring array elements, an array under a
//     secret key, a "value" member of an object under a secret key or after a
//     "name"/"key" member naming a secret ({"value":…,"name":…} in this order
//     stays), and -u/--user after curl in an argv.
//   - Tokens recognized only by their shape are the kinds in patterns; JWT,
//     glpat- and npm_ values are hidden only after a secret name or option, and
//     so are the kinds of the table that patterns does not have: Telegram,
//     GOCSPX-, re_ and Slack xoxc-, xoxd-, xapp- and xwfp-.
//   - Context rules run only for texts holding their anchor words
//     (contextAnchors); a secret name counts where it is used as a name, before
//     : or =, or as an option.
//   - A secret name before a structure with a name inside ({password: x},
//     {note: x}, a quoted JSON object) or before the next secret name with its
//     own value (auth: password: x) takes no value: the names inside get their
//     own match, so auth: {note: x} leaves x visible. {a:b} and token:x are
//     values. A name exactly pwd with a path of plain words (/srv/app, ~/src)
//     is a directory and stays; MYSQL_PWD and other *pwd names are passwords.
//   - Under auth and credentials names a plain
//     word or path stays: same-origin, oauth2, basic, /etc/app/creds.json. A
//     token-like value (see isPlainWord: mixed case and digits, a lower to
//     upper turn as in base64, 12 hex characters, 16 letters) is hidden; a
//     short lower-case password such as hunter2 there is not.
//   - Context rules can hide prose that resembles an assignment or option,
//     including “--token is no longer needed” and “password: word”.
//   - Russian labels leave a bare all-Cyrillic word without internal uppercase
//     letters visible as prose; quoted values and mixed-case words are checked
//     normally.
//   - After `=`, common unquoted code expressions stay visible: typeof needs a
//     continuation, await/new need a call or field continuation, and field
//     paths use nonempty identifier segments without digits, and their first
//     segment is a lowercase word.
//     Quoted literals and dotted token-like values are still checked.
package secretmask

import (
	"github.com/aiseeq/akit/v2/internal/lazyregexp"
	"github.com/aiseeq/akit/v2/shellcmd"
	"mvdan.cc/sh/v3/syntax"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const contextRussianNamePattern = `(?:(?:\*\*|__|\x60|["'«])?)(?:[Пп][Аа][Рр][Оо][Лл][\p{L}]*|[Тт][Оо][Кк][Ее][Нн][\p{L}]*|[Кк][Лл][Юю][Чч][\p{L}]*)(?:["'»]|(?:\*\*|__|\x60))?(?:[ \t]+[\p{L}\p{N}]+){0,4}[ \t]*(?::=|=>|=|:|—|–| - )(?:(?:\*\*|__|\x60)[ \t]+)?`
const contextEnglishPasswordPattern = `(?i)\A(?:((?:\*\*\*|\*\*|\*|__|_|~~|\x60|\[|«|")?)(?:[a-z0-9'-]+(?:[ \t]+|[ \t]*\r?\n[ \t]*|_)){0,2}(password|passwd|pwd|passphrase)(?:\*\*\*|\*\*|\*|__|_|~~|\x60|\]|»|")?(?:(?:[ \t]+|[ \t]*\r?\n[ \t]*)(?:for|of)(?:[ \t]*=[ \t]*)?(?:(?:[ \t]+|[ \t]*\r?\n[ \t]*)(?:\([a-z0-9_]+(?:['-][a-z0-9_]+)*\)|[a-z0-9_]+(?:['-][a-z0-9_]+)*)){1,4})?(?:\*\*\*|\*\*|\*|__|_|~~|\x60|\]|»|")?[ \t]*(?:\r?\n[ \t]*)?(:=|=>|=|:)(?:\*\*\*|\*\*|\*|__|_|~~|\x60|\]|»|")?[ \t]*|(?:[a-z0-9'-]+(?:[ \t]+|_)){0,2}(password|passwd|pwd|passphrase)(?:[ \t]+-[ \t]+the[ \t]+account)(:)[ \t]*)`

var newLazyRegexp = lazyregexp.New

var (
	privateKeyRE               = newLazyRegexp(privateKey.needles[0] + `[A-Z ]*PRIVATE KEY(?: BLOCK)?-----[\s\S]*?(?:-----END [A-Z ]*PRIVATE KEY(?: BLOCK)?-----|\z)`)
	awsRE                      = newLazyRegexp(awsKeyID.pattern(awsKeyID.exact))
	escapeRE                   = newLazyRegexp(`(?:\\[A-Za-z]|\\[0-7]{1,3}|\\x[0-9A-Fa-f]{2}|\\u[0-9A-Fa-f]{4}|\\u\{[0-9A-Fa-f]+\}|\\U[0-9A-Fa-f]{8}|%(?:25)*[0-9A-Fa-f]{2}|=[0-9A-F]{2}|&#[0-9]+;?|&#x[0-9A-Fa-f]+;?|(?:\x1b|\\[eE]|\\033|\\33|\\x1[bB]|\\u001[bB]|\^\[|␛)\[[0-9;?]*[A-Za-z]|\x1b\(B|\[[0-9;]+m)$`)
	contextNameRE              = newLazyRegexp(`(?i)([a-z0-9_.-]+)(?:\\*["'])?([ \t]*)(:=|=>|=|:)`)
	contextRussianNameRE       = newLazyRegexp(contextRussianNamePattern)
	contextRussianNameAtRE     = newLazyRegexp(`\A` + contextRussianNamePattern)
	contextEnglishPasswordAtRE = newLazyRegexp(contextEnglishPasswordPattern)
	contextMarkdownLabelAtRE   = newLazyRegexp(`(?i)\A((?:\*\*\*|\*\*|\*|__|_|~~|\x60|\[|«|")?)([a-z0-9]+(?:[_.-][a-z0-9]+)*)((?:\*\*\*|\*\*|\*|__|_|~~|\x60|\]|»|")?)[ \t]*(?:\r?\n[ \t]*)?(:=|=>|=|:)(?:\*\*\*|\*\*|\*|__|_|~~|\x60|\]|»|")?[ \t]*`)

	headerRE = newLazyRegexp(`(?im)(?:proxy-)?authorization(?:\\*["'])?[ \t]*[:=][ \t]*((?:\\*["'])?(?:bearer|basic|token|digest|negotiate)(?:[ \t]+|\r?$))?`)
)

// Anchor groups say which context rules can find anything in a text. A text
// without anchors skips the context rules; one with anchors runs only the rules
// of the groups it has.
type anchorGroup uint32

const (
	anchorName   anchorGroup = 1 << iota // secret names: assignments, flags, JSON keys and arrays
	anchorHeader                         // Authorization headers
	anchorURL                            // credentials in a URL
	anchorCurl                           // curl options, also in a JSON argv
	anchorRuName                         // Russian password, token and key labels
	anchorRuCandidate
	anchorEnCandidate
	// Passwords in the options and pipelines of a tool: its rule reads the whole
	// text, so each tool has a group.
	anchorSshpass
	anchorMysql
	anchorMariadb
	anchorRedis
	anchorMongo
	anchorDocker
	anchorHtpasswd
	anchorGh
	anchorSudo

	anchorTool = anchorSshpass | anchorMysql | anchorMariadb | anchorRedis | anchorMongo | anchorDocker | anchorHtpasswd | anchorGh | anchorSudo
)

// anchorEdge is what must surround an anchor for it to count.
type anchorEdge uint8

const (
	// edgeNone: anywhere, also inside a longer word.
	edgeNone anchorEdge = iota
	// edgeNameUse: the anchor ends a name, digits aside, as secretName requires,
	// and the name is used the way the name rules take it: before : or = (or the
	// comma of a JSON name and value), or as an option. "tokens", "passed" and
	// "no credentials here" are no anchors; "db_password1=", "--db_password" are.
	edgeNameUse
	// edgeCommand: a command word, with the left edge of findCommandWord.
	edgeCommand
	// edgeCommandPrefix: a command word that can go on (mysqldump).
	edgeCommandPrefix
)

type contextAnchor struct {
	word  string
	group anchorGroup
	edge  anchorEdge
}

type englishAnchorStart struct {
	start     int
	end       int
	delimiter int
}

const englishPasswordAnchorCount = 4

var contextAnchors = [...]contextAnchor{
	{"password", anchorName, edgeNameUse}, {"passwd", anchorName, edgeNameUse},
	{"passphrase", anchorName, edgeNameUse}, {"pwd", anchorName, edgeNameUse},
	{"арол", anchorRuName, edgeNone},
	{"окен", anchorRuName, edgeNone},
	{"люч", anchorRuName, edgeNone},
	{"authorization", anchorHeader, edgeNone},
	{"pass", anchorName, edgeNameUse}, {"token", anchorName, edgeNameUse},
	{"api_key", anchorName, edgeNameUse}, {"api-key", anchorName, edgeNameUse},
	{"apikey", anchorName, edgeNameUse}, {"access_key", anchorName, edgeNameUse},
	{"private_key", anchorName, edgeNameUse}, {"auth", anchorName, edgeNameUse},
	{"credentials", anchorName, edgeNameUse},

	// secretName also takes a name holding secret and ending in key.
	{"secret", anchorName, edgeNone},
	{"://", anchorURL, edgeNone},
	{"curl", anchorCurl, edgeCommand},
	{"sshpass", anchorSshpass, edgeCommand}, {"mysql", anchorMysql, edgeCommandPrefix},
	{"mariadb", anchorMariadb, edgeCommandPrefix}, {"redis-cli", anchorRedis, edgeCommand},
	{"mongo", anchorMongo, edgeCommand}, {"docker", anchorDocker, edgeCommand},
	{"htpasswd", anchorHtpasswd, edgeCommand}, {"gh", anchorGh, edgeCommand},
	{"sudo", anchorSudo, edgeCommand},
}

// anchorAutomaton is the Aho-Corasick automaton over contextAnchors and the
// needles of patterns with the failure links folded in: next is defined for
// every byte after anchorFold. A target state where words end carries anchorHit
// in its number.
type anchorAutomaton struct {
	next    [][128]uint16
	anchors [][]uint8 // indices into contextAnchors ending in each state; those past its end are of tokens
	tokens  []tokenSet
}

// tokenSet is a set of indices into patterns.
type tokenSet uint16

const everyToken = ^tokenSet(0)

const anchorHit = 1 << 15

// anchorFold folds ASCII and Russian label bytes for the anchor automaton.
var anchorFold = func() (fold [256]byte) {
	for c := range 128 {
		fold[c] = byte(c)
		if c >= 'A' && c <= 'Z' {
			fold[c] = byte(c + 32)
		}
	}
	fold[0xD0], fold[0xD1] = 1, 1
	for i, pair := range [...][2]byte{
		{0x90, 0xB0}, // а
		{0xA0, 0x80}, // р
		{0x9E, 0xBE}, // о
		{0x9B, 0xBB}, // л
		{0x9A, 0xBA}, // к
		{0x95, 0xB5}, // е
		{0x9D, 0xBD}, // н
		{0xAE, 0x8E}, // ю
		{0xA7, 0x87}, // ч
	} {
		fold[pair[0]], fold[pair[1]] = byte(i+2), byte(i+2)
	}
	return fold
}()

var contextAnchorAutomaton = sync.OnceValue(buildAnchorAutomaton)

func buildAnchorAutomaton() anchorAutomaton {
	children := [][128]uint16{{}}
	anchors := [][]uint8{nil}
	add := func(word string, index int) {
		state := 0
		for i := 0; i < len(word); i++ {
			c := anchorFold[word[i]]
			if children[state][c] == 0 {
				children = append(children, [128]uint16{})
				anchors = append(anchors, nil)
				children[state][c] = uint16(len(children) - 1)
			}
			state = int(children[state][c])
		}
		anchors[state] = append(anchors[state], uint8(index))
	}
	for index, anchor := range contextAnchors {
		add(anchor.word, index)
	}
	var tokens []tokenSet
	for i, p := range patterns() {
		for _, needle := range p.needles() {
			add(needle, len(contextAnchors)+len(tokens))
			tokens = append(tokens, 1<<i)
		}
	}
	next := make([][128]uint16, len(children))
	fail := make([]int, len(children))
	queue := make([]int, 0, len(children))
	for c := range 128 {
		if child := children[0][c]; child != 0 {
			queue = append(queue, int(child))
		}
		next[0][c] = children[0][c]
	}
	for head := 0; head < len(queue); head++ {
		state := queue[head]
		anchors[state] = append(anchors[state], anchors[fail[state]]...)
		for c := range 128 {
			child := children[state][c]
			if child == 0 {
				next[state][c] = next[fail[state]][c]
				continue
			}
			next[state][c] = child
			fail[child] = int(next[fail[state]][c])
			queue = append(queue, int(child))
		}
	}
	for state := range next {
		for c := range 128 {
			if len(anchors[next[state][c]]) != 0 {
				next[state][c] |= anchorHit
			}
		}
	}
	return anchorAutomaton{next: next, anchors: anchors, tokens: tokens}
}

// contextAnchorGroups returns the groups of the anchors found in text, in one
// pass over it.
func contextAnchorGroups(text string) anchorGroup {
	return scanText(text).groups
}

// textScan is what one pass over a text finds: the kinds of tokens that can be
// in it, the groups of its context anchors and the labels among them.
type textScan struct {
	tokens        tokenSet
	groups        anchorGroup
	russianStarts []int
	englishStarts []englishAnchorStart
}

func scanText(text string) textScan {
	var tokens tokenSet
	var groups anchorGroup
	var russianStarts []int
	var englishCandidates []englishAnchorStart
	searchThrough, nextDelimiter := 0, -1
	automaton := contextAnchorAutomaton()
	state := uint16(0)
	for i := 0; i < len(text); i++ {
		folded := anchorFold[text[i]]
		state = automaton.next[state&^anchorHit][folded]
		if state&anchorHit == 0 {
			continue
		}
		for _, index := range automaton.anchors[state&^anchorHit] {
			if int(index) >= len(contextAnchors) {
				tokens |= automaton.tokens[int(index)-len(contextAnchors)]
				continue
			}
			anchor := contextAnchors[index]
			labelAt, end := i+1-len(anchor.word), i+1
			groups = contextAnchorGroupHit(text, anchor, index, labelAt, end, groups, &russianStarts, &englishCandidates, &searchThrough, &nextDelimiter)
		}
	}
	if len(russianStarts) != 0 {
		groups |= anchorRuCandidate
	}
	if len(englishCandidates) != 0 {
		groups |= anchorEnCandidate
	}
	return textScan{tokens, groups, russianStarts, englishCandidates}
}

func contextAnchorGroupHit(text string, anchor contextAnchor, index uint8, labelAt, end int, groups anchorGroup, russianStarts *[]int, englishCandidates *[]englishAnchorStart, searchThrough, nextDelimiter *int) anchorGroup {
	if anchor.group == anchorRuName {
		*russianStarts = append(*russianStarts, labelAt-2)
	}
	anchorUsed := anchorEdgeAt(text, labelAt, end, anchor.edge)
	nameUsed := anchor.group == anchorName && anchorUsed
	if index >= englishPasswordAnchorCount {
		return contextOtherAnchorGroupHit(text, anchor, labelAt, end, groups, anchorUsed, englishCandidates)
	}
	if nameUsed {
		if englishPasswordHasPrefixMarker(text, labelAt) && !englishPasswordIsJSONKey(text, labelAt) {
			if delimiterAt, ok := englishFastHeaderLead(text, labelAt, end); ok && englishPasswordHasPairedPrefixMarker(text, labelAt, end, delimiterAt) {
				groups = contextEnglishPasswordAnchorHit(text, labelAt, end, groups, englishCandidates, searchThrough, nextDelimiter)
			}
		}
		if groups&anchorName == 0 {
			groups |= anchorName
		}
		return groups
	}
	groups = contextEnglishPasswordAnchorHit(text, labelAt, end, groups, englishCandidates, searchThrough, nextDelimiter)
	return groups
}

func contextOtherAnchorGroupHit(text string, anchor contextAnchor, labelAt, end int, groups anchorGroup, anchorUsed bool, englishCandidates *[]englishAnchorStart) anchorGroup {
	if groups&anchor.group == 0 && anchorUsed {
		groups |= anchor.group
	}
	if anchor.group == anchorName && (end == len(text) || !isAlphaNum(text[end])) && hasEnglishOpeningMarkerByte(text, labelAt) && englishOpeningMarkerStart(text, labelAt) >= 0 {
		if delimiter, ok := englishFastHeaderLead(text, labelAt, end); ok && delimiter >= 0 {
			*englishCandidates = append(*englishCandidates, englishAnchorStart{labelAt, end, -1})
		}
	}
	return groups
}

func hasEnglishOpeningMarkerByte(text string, at int) bool {
	if at == 0 {
		return false
	}
	switch text[at-1] {
	case '*', '_', '~', '`', '[', '"':
		return true
	case 0xAB:
		return at >= 2 && text[at-2] == 0xC2
	default:
		return false
	}
}

func contextEnglishPasswordAnchorHit(text string, labelAt, end int, groups anchorGroup, candidates *[]englishAnchorStart, searchThrough, nextDelimiter *int) anchorGroup {
	if !englishPasswordAnchorBoundary(text, labelAt) {
		return groups
	}
	if *nextDelimiter < 0 && end <= *searchThrough {
		return groups
	}
	if *nextDelimiter < end {
		searchFrom := max(end, *searchThrough)
		if offset := strings.IndexAny(text[searchFrom:], ":="); offset >= 0 {
			*nextDelimiter = searchFrom + offset
			*searchThrough = *nextDelimiter + 1
		} else {
			*nextDelimiter = -1
			*searchThrough = len(text)
		}
	}
	if *nextDelimiter >= end && *nextDelimiter-end <= contextEnglishHeaderWindow {
		delimiter := *nextDelimiter
		if delimiter-end > 128 {
			if fastDelimiter, ok := englishFastHeaderLead(text, labelAt, end); ok {
				delimiter = fastDelimiter
			} else {
				return groups
			}
		}
		if text[delimiter] == '=' && englishPrepositionEqualsBefore(text, end, delimiter) {
			searchFrom := delimiter + 1
			if offset := strings.IndexAny(text[searchFrom:], ":="); offset >= 0 {
				delimiter = searchFrom + offset
			} else {
				return groups
			}
		}
		*candidates = append(*candidates, englishAnchorStart{labelAt, end, delimiter})
	}
	return groups
}

func englishPrepositionEqualsBefore(text string, end, delimiter int) bool {
	at := delimiter
	for at > end && (text[at-1] == ' ' || text[at-1] == '\t') {
		at--
	}
	return at >= end+3 && strings.EqualFold(text[at-3:at], "for") || at >= end+2 && strings.EqualFold(text[at-2:at], "of")
}

func englishPasswordAnchorBoundary(text string, at int) bool {
	return at == 0 || !isAlphaNum(text[at-1])
}

func isNameByte(c byte) bool {
	return isAlphaNum(c) || c == '_' || c == '.' || c == '-'
}

func nameUsedAt(text string, start, end int) bool {
	for end < len(text) && text[end] >= '0' && text[end] <= '9' {
		end++
	}
	if end < len(text) && isNameByte(text[end]) {
		return false
	}
	return nameIsOption(text, start) || nameBeforeDelimiter(text, end)
}

// nameIsOption: the name run holding the anchor starts with a dash. A very long
// run is taken as one.
func nameIsOption(text string, start int) bool {
	run := start
	for run > 0 && start-run < 64 && isNameByte(text[run-1]) {
		run--
	}
	return text[run] == '-' || run > 0 && isNameByte(text[run-1])
}

// nameBeforeDelimiter: what contextNameRE allows between a name and its
// delimiter, then : or =, or the comma of a JSON name and value.
func nameBeforeDelimiter(text string, at int) bool {
	for at < len(text) && text[at] == '\\' {
		at++
	}
	if at < len(text) && (text[at] == '"' || text[at] == '\'') {
		at++
	}
	for at < len(text) && (text[at] == ' ' || text[at] == '\t') {
		at++
	}
	return at < len(text) && (text[at] == ':' || text[at] == '=' || text[at] == ',')
}

// anchorCommandStart: a command word can start here in some segment of
// commandSegments, which also starts after ; | and &.
func anchorCommandStart(text string, start int) bool {
	return commandLeftBoundary(text, start) || strings.ContainsRune(";|&", rune(text[start-1]))
}

func anchorEdgeAt(text string, start, end int, edge anchorEdge) bool {
	switch edge {
	case edgeNameUse:
		return nameUsedAt(text, start, end)
	case edgeCommand:
		return anchorCommandStart(text, start) && (end == len(text) || !isAlphaNum(text[end]))
	case edgeCommandPrefix:
		return anchorCommandStart(text, start)
	default:
		return true
	}
}

type contextValue struct {
	start, end int
	quoted     bool
}
type contextMatch struct {
	start, end int
	kind       string
}
type contextSpan struct {
	start, end int
	kind       string
}

type bodyClass uint8

const (
	alphaNum bodyClass = iota
	alphaUnderscore
	alphaDash
	tokenChars
)

type acceptance uint8

const (
	acceptDigitAndRun acceptance = iota
	acceptGenericSk
	// acceptAlsoStandingAlone adds a body without a digit where the token stands
	// on its own: these prefixes rarely start anything but a key.
	acceptAlsoStandingAlone
)

const liveKeyKind = "sk_live"

type pattern struct {
	kind       string
	variants   []tokenVariant
	acceptance acceptance
	re         *regexp.Regexp
	needle     string // a text every match of re has
}

// needles are texts one of which stands in every token of the pattern.
func (p pattern) needles() []string {
	if p.re != nil {
		return []string{p.needle}
	}
	needles := make([]string, len(p.variants))
	for i, v := range p.variants {
		needles[i] = v.prefix
	}
	return needles
}

type tokenVariant struct {
	prefix    string
	body      bodyClass
	minLength int
}

// patterns are the kinds the mask looks for, in the order of its passes; their
// prefixes come from the table in kinds.go. Generic sk is last so it sees the
// text after more specific tokens have been replaced.
var patterns = sync.OnceValue(func() [10]pattern {
	return [...]pattern{
		{kind: "private-key", re: privateKeyRE.Get(), needle: privateKey.needles[0]},
		{kind: liveKeyKind, variants: maskVariants(stripeKey, stripePublishableKey), acceptance: acceptAlsoStandingAlone},
		{kind: "sk", variants: maskVariants(openAIKey, anthropicKey), acceptance: acceptDigitAndRun},
		{kind: "github", variants: maskVariants(githubFineGrainedToken), acceptance: acceptDigitAndRun},
		{kind: "github", variants: maskVariants(githubToken), acceptance: acceptAlsoStandingAlone},
		{kind: "slack", variants: maskVariants(slackToken), acceptance: acceptDigitAndRun},
		{kind: "aws", re: awsRE.Get(), needle: awsKeyID.needles[0]},
		{kind: "google", variants: maskVariants(googleKey), acceptance: acceptAlsoStandingAlone},
		{kind: "gitlab", variants: maskVariants(gitlabToken), acceptance: acceptDigitAndRun},
		{kind: "sk", variants: []tokenVariant{{"sk-", tokenChars, 23}, {"sk_", tokenChars, 23}}, acceptance: acceptGenericSk},
	}
})

// Mask replaces every secret in text with [скрыто:<kind>] and returns the text
// and the number of matches by kind (empty, not nil, when there are none).
func Mask(text string) (string, map[string]int) {
	m := masking{found: map[string]int{}}
	return m.mask(text), m.found
}

// masking is one Mask call: the counts by kind and, when tagging, the hidden
// values in the order their placeholders were written.
type masking struct {
	found  map[string]int
	tagger *Tagger
	ph     *placeholders
	values []string
	kept   []string
}

func (m *masking) mask(text string) string {
	seen := scanText(text)
	var scan *scanIndex
	replaced := false
	for i, p := range patterns() {
		if seen.tokens&(1<<i) == 0 {
			continue
		}
		var indices [][]int
		if p.re != nil {
			indices = p.re.FindAllStringIndex(text, -1)
		} else {
			var indexed *scanIndex
			indices, indexed = findTokenMatches(text, p, scan)
			if indexed != nil {
				scan = indexed
			}
		}
		if len(indices) != 0 {
			text = replaceMatches(text, indices, p.kind, m)
			// Replacements invalidate byte offsets, run metadata and what the scan has seen.
			scan, replaced = nil, true
			seen.tokens = everyToken
		}
	}
	if replaced {
		seen = scanText(text)
	}
	if seen.groups != 0 {
		var jsonChanged bool
		text, jsonChanged = maskJSONContext(text, m, seen.groups)
		if jsonChanged {
			seen = scanText(text)
		}
		text = maskContext(text, m, seen.groups, seen.russianStarts, seen.englishStarts)
	}
	if m.found[liveKeyKind] != 0 {
		text = m.dropLiveKeyTails(text)
	}
	if m.tagger != nil {
		text = m.render(text)
	}
	return text
}

// dropLiveKeyTails removes the token characters right after a sk_live marker: a
// key of these kinds can carry _ and - in its body, and recognition stops at the
// first of them. It runs last, so the context rules still see whatever is glued
// to the key and the output differs from theirs only by what is removed here.
// A tagged value takes its removed tail along.
func (m *masking) dropLiveKeyTails(text string) string {
	marker := maskMarker + liveKeyKind
	var out strings.Builder
	for {
		at := strings.Index(text, marker)
		if at < 0 {
			out.WriteString(text)
			return out.String()
		}
		end := at + len(marker)
		index, closed := m.placeholderEnd(text, &end)
		out.WriteString(text[:end])
		if !closed {
			text = text[end:]
			continue
		}
		tail := end
		for tail < len(text) && bodyContains(tokenChars, text[tail]) {
			tail++
		}
		if index >= 0 {
			m.extend(index, text[end:tail])
		}
		text = text[tail:]
	}
}

// placeholderEnd moves end past the close of a marker whose kind ends at end:
// "]" or a placeholder number and "]". It returns the placeholder number (-1
// for a plain marker) and false when no close follows, as after sk_live_x.
func (m *masking) placeholderEnd(text string, end *int) (int, bool) {
	rest := text[*end:]
	if strings.HasPrefix(rest, "]") {
		*end++
		return -1, true
	}
	if m.tagger == nil || !strings.HasPrefix(rest, m.ph.value) {
		return -1, false
	}
	digits, index := len(m.ph.value), 0
	for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
		index = index*10 + int(rest[digits]-'0')
		if index >= len(m.values) {
			return -1, false // also keeps the number from overflowing
		}
		digits++
	}
	if digits == len(m.ph.value) || digits == len(rest) || rest[digits] != ']' {
		return -1, false
	}
	*end += digits + 1
	return index, true
}

// extend adds the dropped tail of a sk_live key to the value it belongs to.
func (m *masking) extend(index int, tail string) {
	m.values[index] = m.values[index] + tail
}

// Context rules recognize values after familiar command and configuration names.
func maskContext(text string, m *masking, groups anchorGroup, russianStarts []int, englishStarts []englishAnchorStart) string {
	if groups == anchorEnCandidate && englishPasswordLabelsOnly(englishStarts) {
		return maskEnglishPasswordOnly(text, m, englishStarts)
	}
	matches := make([]contextMatch, 0)
	if groups&anchorHeader != 0 {
		matches = append(matches, headerMatches(text)...)
	}
	if groups&anchorName != 0 {
		matches = append(matches, nameMatches(text)...)
		matches = append(matches, flagMatches(text)...)
	}
	if groups&anchorRuCandidate != 0 {
		matches = append(matches, russianNameMatches(text, russianStarts)...)
	}
	if groups&anchorEnCandidate != 0 {
		matches = append(matches, englishPasswordMatches(text, englishStarts)...)
		matches = append(matches, markdownSecretLabelMatches(text, englishStarts)...)
	}
	if groups&anchorURL != 0 {
		matches = append(matches, urlMatches(text)...)
	}
	if groups&(anchorCurl|anchorTool) != 0 {
		segments := commandSegments(text)
		if groups&anchorCurl != 0 {
			matches = append(matches, curlMatches(text, segments)...)
			matches = append(matches, curlExtraMatches(text, segments)...)
		}
		if groups&anchorTool != 0 {
			matches = append(matches, toolPasswordMatches(text, segments, groups)...)
		}
	}
	for i := 1; i < len(matches); i++ {
		if matches[i].start < matches[i-1].start {
			sort.Slice(matches, func(i, j int) bool { return matches[i].start < matches[j].start })
			break
		}
	}
	return replaceContextMatches(text, matches, m)
}

func englishPasswordLabelsOnly(labels []englishAnchorStart) bool {
	if len(labels) == 0 {
		return false
	}
	for _, label := range labels {
		if label.delimiter < 0 {
			return false
		}
	}
	return true
}

func maskEnglishPasswordOnly(text string, m *masking, labels []englishAnchorStart) string {
	spans := make([]contextSpan, 0, len(labels))
	last := 0
	forEachEnglishPasswordMatch(text, labels, func(match contextMatch) {
		if match.start < last || match.end <= match.start {
			return
		}
		last = match.end
		spans = append(spans, contextSpan{match.start, match.end, match.kind})
	})
	return replaceSpans(text, spans, m)
}

func replaceContextMatches(text string, matches []contextMatch, m *masking) string {
	if len(matches) == 0 {
		return text
	}
	spans := make([]contextSpan, 0, len(matches))
	last := 0
	for _, match := range matches {
		if match.start < last || match.end <= match.start {
			continue
		}
		last = match.end
		spans = append(spans, contextSpan{match.start, match.end, match.kind})
	}
	return replaceSpans(text, spans, m)
}

// maskJSONContext hides values that JSON keeps apart from their name: an
// option and its value as neighbouring array elements, an array or an object
// under a secret key, and a {"name": ..., "value": ...} pair.
func maskJSONContext(text string, m *masking, groups anchorGroup) (string, bool) {
	if groups&(anchorName|anchorCurl|anchorRuCandidate) == 0 {
		return text, false
	}
	var spans []contextSpan
	for at := 0; ; {
		next := strings.IndexByte(text[at:], '[')
		if next < 0 {
			break
		}
		at += next
		elements := jsonStringElements(text, at)
		spans = append(spans, jsonArraySpans(text, at, elements, groups)...)
		// A bracket inside a string already read opens no array: skipping them
		// keeps the pass linear.
		at++
		if len(elements) != 0 {
			at = elements[len(elements)-1][1] + 1
		}
	}
	if groups&anchorName != 0 {
		spans = append(spans, jsonValueMemberSpans(text)...)
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	kept := spans[:0]
	last := 0
	for _, span := range spans {
		if span.start >= last {
			kept = append(kept, span)
			last = span.end
		}
	}
	if len(kept) == 0 {
		return text, false
	}
	return replaceSpans(text, kept, m), true
}

// jsonString returns the content of the JSON string opening at quote, or false.
func jsonString(text string, quote int) (int, int, bool) {
	if quote >= len(text) || text[quote] != '"' {
		return 0, 0, false
	}
	for i := quote + 1; i < len(text); i++ {
		switch text[i] {
		case '\\':
			i++
		case '"':
			return quote + 1, i, true
		}
	}
	return 0, 0, false
}

func skipJSONSpace(text string, at int) int {
	for at < len(text) && strings.ContainsRune(" \t\r\n", rune(text[at])) {
		at++
	}
	return at
}

func skipJSONSpaceBack(text string, at int) int {
	for at > 0 && strings.ContainsRune(" \t\r\n", rune(text[at-1])) {
		at--
	}
	return at
}

// jsonKeyBefore returns the key of the member whose value starts at at: "key": here.
func jsonKeyBefore(text string, at int) (string, bool) {
	at = skipJSONSpaceBack(text, at)
	if at == 0 || text[at-1] != ':' {
		return "", false
	}
	return jsonStringBefore(text, at-1)
}

// jsonStringBefore returns a short plain string ending right before at, spaces
// aside: a name has no escapes, and the bound keeps the look back short.
func jsonStringBefore(text string, at int) (string, bool) {
	at = skipJSONSpaceBack(text, at)
	if at == 0 || text[at-1] != '"' {
		return "", false
	}
	end := at - 1
	start := strings.LastIndexByte(text[max(end-128, 0):end], '"')
	if start < 0 {
		return "", false
	}
	start += max(end-128, 0) + 1
	name := text[start:end]
	if name == "" || strings.ContainsAny(name, "\\ \t\r\n") {
		return "", false
	}
	return name, true
}

// jsonArraySpans looks at the strings of the array opening at open: under a
// secret key all of them are values; a secret option hides the element after
// it; in a curl argv -u hides the password part of the next element.
func jsonArraySpans(text string, open int, elements [][2]int, groups anchorGroup) []contextSpan {
	if len(elements) == 0 {
		return nil
	}
	if groups&anchorName != 0 {
		if key, ok := jsonKeyBefore(text, open); ok {
			if kind, secret := secretName(key); secret {
				return jsonKeyedSpans(text, key, kind, elements)
			}
		}
	}
	return jsonArgumentSpans(text, elements, groups)
}

// jsonKeyedSpans hides the elements of an array under a secret key.
func jsonKeyedSpans(text, key, kind string, elements [][2]int) []contextSpan {
	var spans []contextSpan
	for _, element := range elements {
		if !plainValueFor(key, text[element[0]:element[1]]) {
			spans = appendJSONValue(spans, text, element, kind)
		}
	}
	return spans
}

// jsonStringElements lists the contents of the leading strings of the array
// opening at open, up to its end or its first other element.
func jsonStringElements(text string, open int) [][2]int {
	var elements [][2]int
	at := skipJSONSpace(text, open+1)
	for {
		start, end, ok := jsonString(text, at)
		if !ok {
			return elements
		}
		elements = append(elements, [2]int{start, end})
		at = skipJSONSpace(text, end+1)
		if at >= len(text) || text[at] != ',' {
			return elements
		}
		at = skipJSONSpace(text, at+1)
	}
}

func appendJSONValue(spans []contextSpan, text string, element [2]int, kind string) []contextSpan {
	if quotedIsValue(text[element[0]:element[1]]) {
		spans = append(spans, contextSpan{element[0], element[1], kind})
	}
	return spans
}

// jsonArgumentSpans reads the array as command arguments: a secret option hides
// the next element, and after curl -u or --user hides its password part.
func jsonArgumentSpans(text string, elements [][2]int, groups anchorGroup) []contextSpan {
	var spans []contextSpan
	curl := false
	for i := 0; i+1 < len(elements); i++ {
		word := text[elements[i][0]:elements[i][1]]
		next := elements[i+1]
		switch {
		case word == "curl" || strings.HasSuffix(word, "/curl"):
			curl = groups&anchorCurl != 0
		case curl && (word == "--user" || jsonCurlUserFlag(word)):
			if colon := strings.IndexByte(text[next[0]:next[1]], ':'); colon >= 0 {
				spans = appendJSONValue(spans, text, [2]int{next[0] + colon + 1, next[1]}, "password")
			}
			i++
		case groups&anchorName != 0 && strings.HasPrefix(word, "-") && !strings.Contains(word, "="):
			name := strings.TrimLeft(word, "-")
			if kind, ok := optionSecretName(name); ok && flagValueAllowed(text[next[0]:next[1]]) && !plainValueFor(name, text[next[0]:next[1]]) {
				spans = appendJSONValue(spans, text, next, kind)
				i++
			}
		}
	}
	return spans
}

// optionSecretName is secretName for an option name; options that turn a
// secret off or ask for it hold none.
func optionSecretName(name string) (string, bool) {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, "no-") || strings.HasPrefix(lower, "ask-") || strings.HasPrefix(lower, "prompt-") {
		return "", false
	}
	return secretName(name)
}

// jsonCurlUserFlag: -u, alone or closing a group of short options (-su).
func jsonCurlUserFlag(word string) bool {
	return len(word) >= 2 && word[0] == '-' && word[len(word)-1] == 'u' && onlyLetters(word[1:])
}

// jsonValueMemberSpans hides the string of a "value" member when its object
// sits under a secret key, {"token":{"value":"…"}}, or names a secret,
// {"name":"password","value":"…"}.
func jsonValueMemberSpans(text string) []contextSpan {
	const member = `"value"`
	var spans []contextSpan
	for at := 0; ; {
		next := strings.Index(text[at:], member)
		if next < 0 {
			return spans
		}
		at += next
		keyAt := at
		at += len(member)
		colon := skipJSONSpace(text, at)
		if colon >= len(text) || text[colon] != ':' {
			continue
		}
		start, end, ok := jsonString(text, skipJSONSpace(text, colon+1))
		if !ok || !quotedIsValue(text[start:end]) {
			continue
		}
		before := skipJSONSpaceBack(text, keyAt)
		if before == 0 {
			continue
		}
		var name string
		switch text[before-1] {
		case '{':
			name, ok = jsonKeyBefore(text, before-1)
		case ',':
			var label string
			name, ok = jsonStringBefore(text, before-1)
			if ok {
				label, ok = jsonKeyBefore(text, before-1-len(name)-2)
				ok = ok && (label == "name" || label == "key")
			}
		default:
			ok = false
		}
		if !ok {
			continue
		}
		if kind, secret := secretName(name); secret && !plainValueFor(name, text[start:end]) {
			spans = append(spans, contextSpan{start, end, kind})
			at = end
		}
	}
}

func headerMatches(text string) []contextMatch {
	var matches []contextMatch
	for _, ix := range headerRE.FindAllStringSubmatchIndex(text, -1) {
		value, ok := scanValue(text, ix[1], false)
		scheme := ix[2] >= 0
		if ok && (scheme || value.quoted || !headerProseWord(text[value.start:value.end])) && valueIsValue(text, value, "", "authorization", false) {
			matches = append(matches, contextMatch{value.start, value.end, "authorization"})
		}
	}
	return matches
}

// headerProseWord reports whether an unquoted Authorization value with no scheme is a
// word of prose ("Authorization: none", "без Authorization: админка ходит по cookie"):
// letters only once the brackets, Markdown marks and punctuation of the sentence around
// it are trimmed (an empty rest is markup, not a value),
// no turn from lower to upper case, and shorter than the 16 letters isPlainWord reads
// as a token. A value with a digit or any other character stays a credential.
func headerProseWord(value string) bool {
	word := strings.Trim(value, "«»“”()[],.;:`*_")
	if utf8.RuneCountInString(word) >= 16 {
		return false
	}
	lower := false
	for _, r := range word {
		if !unicode.IsLetter(r) || lower && unicode.IsUpper(r) {
			return false
		}
		lower = unicode.IsLower(r)
	}
	return true
}

func russianHeaderCandidateAt(text string, wordStart int) bool {
	end, ok := russianCandidateLabelEnd(text, wordStart)
	return ok && russianCandidateHasDelimiter(text, end)
}

func russianCandidateLabelEnd(text string, wordStart int) (int, bool) {
	if wordStart < 0 || wordStart >= len(text) {
		return 0, false
	}
	boundaryStart := russianCandidateBoundaryStart(text, wordStart)
	if !russianNameBoundaryAt(text, boundaryStart) {
		return 0, false
	}
	end := wordEnd(text, wordStart, false)
	if _, _, ok := russianSecretLabel(text[wordStart:end]); !ok {
		return 0, false
	}
	if strings.HasPrefix(text[end:], "**") || strings.HasPrefix(text[end:], "__") {
		end += 2
	} else if end < len(text) {
		r, size := utf8.DecodeRuneInString(text[end:])
		if strings.ContainsRune("`\"'»", r) {
			end += size
		}
	}
	return end, true
}

func russianCandidateBoundaryStart(text string, start int) int {
	if start >= 2 && (text[start-2:start] == "**" || text[start-2:start] == "__") {
		return start - 2
	}
	if start > 0 {
		r, size := utf8.DecodeLastRuneInString(text[:start])
		if strings.ContainsRune("`\"'«", r) {
			return start - size
		}
	}
	return start
}

func wordEnd(text string, start int, numbers bool) int {
	for end := start; end < len(text); {
		r, size := utf8.DecodeRuneInString(text[end:])
		if !unicode.IsLetter(r) && (!numbers || !unicode.IsNumber(r)) {
			return end
		}
		end += size
	}
	return len(text)
}

func russianCandidateHasDelimiter(text string, end int) bool {
	for words := 0; words <= 4; words++ {
		if russianDelimiterAtStart(text[end:]) != "" {
			return true
		}
		end = skipRussianSpace(text, end)
		if russianDelimiterAtStart(text[end:]) != "" {
			return true
		}
		if words == 4 {
			return false
		}
		next := wordEnd(text, end, true)
		if next == end {
			return false
		}
		end = next
	}
	return false
}

func skipRussianSpace(text string, at int) int {
	for at < len(text) && (text[at] == ' ' || text[at] == '	') {
		at++
	}
	return at
}

func russianDelimiterAtStart(text string) string {
	for _, delimiter := range [...]string{":=", "=>", "=", ":", "—", "–", " - "} {
		if strings.HasPrefix(text, delimiter) {
			return delimiter
		}
	}
	return ""
}

func russianNameMatches(text string, starts []int) []contextMatch {
	var matches []contextMatch
	for _, wordStart := range starts {
		if !russianHeaderCandidateAt(text, wordStart) {
			continue
		}
		start := russianCandidateBoundaryStart(text, wordStart)
		ix := contextRussianNameAtRE.FindStringIndex(text[start:])
		if ix == nil {
			continue
		}
		end := start + ix[1]
		if withinMaskMarker(text, start) || withinMaskMarker(text, end) {
			continue
		}
		name, kind, delimiter := russianNameFromHeader(text[start:end])
		if name == "" {
			continue
		}
		value, ok := russianContextValue(text, end, name, kind, delimiter)
		if ok {
			matches = append(matches, contextMatch{value.start, value.end, kind})
		}
	}
	return matches
}

const contextEnglishHeaderWindow = 1024

type englishValueCacheKey struct {
	name, value, delimiter string
	previous               byte
	filePath               bool
}

type cachedEnglishPasswordValue struct {
	key    englishValueCacheKey
	result bool
	valid  bool
}

type englishPasswordHeaderParse struct {
	indices                  []int
	labelPair, delimiterPair int
	valid                    bool
}

type englishPasswordPrefixCache struct {
	key         string
	lead        string
	delta       int
	atTextStart bool
	valid       bool
}

func englishPasswordMatches(text string, labelStarts []englishAnchorStart) []contextMatch {
	var matches []contextMatch
	forEachEnglishPasswordMatch(text, labelStarts, func(match contextMatch) {
		matches = append(matches, match)
	})
	return matches
}

func forEachEnglishPasswordMatch(text string, labelStarts []englishAnchorStart, visit func(contextMatch)) {
	var lastValue cachedEnglishPasswordValue
	var lastPrefix englishPasswordPrefixCache
	headerCache := make(map[string]englishPasswordHeaderParse, 32)
	for _, label := range labelStarts {
		if label.end <= label.start || label.delimiter == -1 {
			continue
		}
		if match, ok := englishPasswordLabelMatch(text, label, &lastValue, headerCache, &lastPrefix); ok {
			visit(match)
		}
	}
}

func englishPasswordLabelMatch(text string, label englishAnchorStart, valueCache *cachedEnglishPasswordValue, headerCache map[string]englishPasswordHeaderParse, prefixCache *englishPasswordPrefixCache) (contextMatch, bool) {
	startAt := label.start
	if hasEnglishOpeningMarkerByte(text, label.start) {
		if open := englishOpeningMarkerStart(text, label.start); open >= 0 {
			startAt = open
		}
	}
	if startAt == label.start {
		cachedStart := label.start + prefixCache.delta
		leadStart := max(0, cachedStart-len(prefixCache.lead))
		if prefixCache.valid && cachedStart >= len(prefixCache.lead) && cachedStart <= label.end && (prefixCache.atTextStart && cachedStart == 0 || !prefixCache.atTextStart && text[leadStart:cachedStart] == prefixCache.lead) && text[cachedStart:label.end] == prefixCache.key {
			startAt = cachedStart
		} else if prefix, ok := englishPrefixHeaderStart(text, label.start); ok {
			startAt = prefix
			prefixCache.key = text[prefix:label.end]
			prefixLeadStart := max(0, prefix-3)
			prefixCache.lead = text[prefixLeadStart:prefix]
			prefixCache.atTextStart = prefix == 0
			prefixCache.delta = prefix - label.start
			prefixCache.valid = true
		}
	}
	return englishPasswordMatchAt(text, label, startAt, valueCache, headerCache)
}

func englishPasswordMatchAt(text string, label englishAnchorStart, start int, valueCache *cachedEnglishPasswordValue, headerCache map[string]englishPasswordHeaderParse) (contextMatch, bool) {
	if !englishHeaderBoundaryAt(text, start) || start == label.start && hasEnglishOpeningMarkerByte(text, label.start) && englishOpeningMarkerStart(text, label.start) >= 0 {
		return contextMatch{}, false
	}
	limit := min(start+contextEnglishHeaderWindow, len(text))
	if label.delimiter >= start && label.delimiter < limit {
		headerEnd := label.delimiter + 1
		if strings.HasPrefix(text[label.delimiter:], ":=") || strings.HasPrefix(text[label.delimiter:], "=>") {
			headerEnd++
		}
		headerEnd = englishClosingMarkerEnd(text, headerEnd)
		limit = min(limit, headerEnd)
	}
	header := text[start:limit]
	parsed := englishPasswordHeaderSubmatch(text, start, header, label.delimiter >= 0, headerCache)
	if !parsed.valid {
		return contextMatch{}, false
	}
	ix := parsed.indices
	labelStart, labelEnd := start+ix[parsed.labelPair], start+ix[parsed.labelPair+1]
	name := text[labelStart:labelEnd]
	kind := "password"
	delimiter := text[start+ix[parsed.delimiterPair] : start+ix[parsed.delimiterPair+1]]
	value, ok := scanEnglishSameLineValue(text, start+ix[1], delimiter == ":" || delimiter == ":=")
	secret := false
	if ok {
		secret = englishPasswordValueCached(text, labelStart, name, kind, delimiter, value, valueCache)
	}
	if !ok || !secret {
		return contextMatch{}, false
	}
	return contextMatch{value.start, value.end, kind}, true
}

func englishPasswordHeaderSubmatch(text string, start int, header string, cacheable bool, cache map[string]englishPasswordHeaderParse) englishPasswordHeaderParse {
	if cacheable && cache != nil {
		if cached, ok := cache[header]; ok {
			return cached
		}
	}
	parsed := englishPasswordHeaderParse{indices: contextEnglishPasswordAtRE.FindStringSubmatchIndex(header)}
	if parsed.indices != nil {
		parsed.labelPair, parsed.delimiterPair = 4, 6
		hyphenForm := parsed.indices[8] >= 0
		openMarker := ""
		if hyphenForm {
			parsed.labelPair, parsed.delimiterPair = 8, 10
		} else if parsed.indices[2] >= 0 {
			openMarker = text[start+parsed.indices[2] : start+parsed.indices[3]]
		}
		parsed.valid = strings.Count(header[:parsed.indices[parsed.delimiterPair+1]], "\n") <= 1 && englishWrapperPairIsValid(header[:parsed.indices[1]], parsed.indices[parsed.labelPair+1], openMarker, hyphenForm)
	}
	if cacheable && cache != nil && len(cache) < 256 {
		cache[header] = parsed
	}
	return parsed
}

func englishPasswordValueCached(text string, nameAt int, name, kind, delimiter string, value contextValue, cache *cachedEnglishPasswordValue) bool {
	bare := text[value.start:value.end]
	if value.quoted || strings.ContainsAny(bare, "{[(") || strings.HasSuffix(bare, ":") || authName(strings.ToLower(name)) || strings.EqualFold(name, "pwd") {
		return englishPasswordValueIsSecret(text, nameAt, name, kind, delimiter, value)
	}
	var previous byte
	if nameAt > 0 {
		previous = text[nameAt-1]
	}
	key := englishValueCacheKey{name, bare, delimiter, previous, startsFilePath(text, nameAt)}
	if cache.valid && cache.key == key {
		return cache.result
	}
	result := englishPasswordValueIsSecret(text, nameAt, name, kind, delimiter, value)
	cache.key, cache.result, cache.valid = key, result, true
	return result
}

func markdownSecretLabelMatches(text string, labelStarts []englishAnchorStart) []contextMatch {
	var matches []contextMatch
	for _, label := range labelStarts {
		// Password anchors with a delimiter are handled by the English password
		// matcher. Re-parsing them as generic Markdown labels repeats the same
		// header work and can disagree about password value rules.
		if label.delimiter != -1 {
			continue
		}
		if !hasEnglishOpeningMarkerByte(text, label.start) {
			continue
		}
		open := englishOpeningMarkerStart(text, label.start)
		if open < 0 {
			continue
		}
		start := open
		end := min(start+contextEnglishHeaderWindow, len(text))
		ix := contextMarkdownLabelAtRE.FindStringSubmatchIndex(text[start:end])
		if ix == nil {
			continue
		}
		labelStart, labelEnd := start+ix[4], start+ix[5]
		if withinMaskMarker(text, start) || withinMaskMarker(text, start+ix[1]) {
			continue
		}
		name := text[labelStart:labelEnd]
		kind, ok := secretName(name)
		if !ok {
			continue
		}
		header := text[start : start+ix[1]]
		openMarker := text[start+ix[2] : start+ix[3]]
		if !englishWrapperPairIsValid(header, labelEnd-start, openMarker, false) {
			continue
		}
		delimiter := text[start+ix[8] : start+ix[9]]
		value, ok := scanEnglishSameLineValue(text, start+ix[1], delimiter == ":" || delimiter == ":=")
		if !ok || !englishMarkdownValueIsSecret(text, labelStart, name, kind, delimiter, value) {
			continue
		}
		matches = append(matches, contextMatch{value.start, value.end, kind})
	}
	return matches
}

func englishMarkdownValueIsSecret(text string, nameAt int, name, kind, delimiter string, value contextValue) bool {
	if kind == "password" {
		return englishPasswordValueIsSecret(text, nameAt, name, kind, delimiter, value)
	}
	return namedValueIsSecret(text, nameAt, name, kind, delimiter, value)
}

func scanEnglishSameLineValue(text string, at int, colon bool) (contextValue, bool) {
	for at < len(text) && (text[at] == ' ' || text[at] == '\t') {
		at++
	}
	if at >= len(text) {
		return contextValue{}, false
	}
	return scanValue(text, at, colon)
}

func englishWordEnd(text string, at int) bool {
	return at >= len(text) || !isEnglishPrefixByte(text[at])
}

func englishFastHeaderLead(text string, labelAt, end int) (int, bool) {
	if end >= len(text) || isAlphaNum(text[end]) {
		return -1, false
	}
	caseSpace := text[end] == ' ' || text[end] == '\t'
	if caseSpace {
		return englishFastHeaderAfterSpace(text, end)
	}
	if text[end] != '*' && text[end] != '_' && text[end] != '~' && text[end] != '`' && text[end] != ']' && text[end] != '"' && !strings.HasPrefix(text[end:], "»") {
		return englishFastHeaderAfterMarker(text, labelAt, end, 0, false)
	}
	markerEnd, wrapped := englishFastClosingMarker(text, end)
	if !wrapped {
		return -1, false
	}
	afterMarker, breaks := englishFastWhitespaceEnd(text, markerEnd)
	return englishFastHeaderAfterMarker(text, labelAt, afterMarker, breaks, true)
}

func englishFastHeaderAfterSpace(text string, at int) (int, bool) {
	end, breaks := englishFastWhitespaceEnd(text, at)
	if breaks > 1 || end >= len(text) {
		return -1, false
	}
	if englishDelimiterAt(text, end) {
		return end, true
	}
	return englishFastPhraseSuffix(text, end, breaks)
}

func englishFastClosingMarker(text string, end int) (int, bool) {
	if strings.HasPrefix(text[end:], "»") {
		return end + len("»"), true
	}
	markerEnd := englishClosingMarkerEnd(text, end)
	return markerEnd, markerEnd > end
}

func englishFastHeaderAfterMarker(text string, labelAt, end, breaks int, closed bool) (int, bool) {
	if englishDelimiterAt(text, end) {
		open := englishPasswordOpeningMarker(text, labelAt)
		if breaks > 1 || open == "" && breaks == 0 {
			return -1, false
		}
		if closed || open == `"` {
			return end, true
		}
		delimEnd := end + 1
		if strings.HasPrefix(text[end:], "=>") {
			delimEnd++
		}
		if englishClosingMarkerEnd(text, delimEnd) > delimEnd {
			return end, true
		}
		return -1, false
	}
	end, nextBreaks := englishFastWhitespaceEnd(text, end)
	breaks += nextBreaks
	if englishDelimiterAt(text, end) {
		return end, breaks <= 1 && (breaks == 1 || englishPasswordOpeningMarker(text, labelAt) != "")
	}
	if breaks <= 1 {
		return englishFastPhraseSuffix(text, end, breaks)
	}
	return -1, false
}

func englishPasswordOpeningMarker(text string, labelAt int) string {
	if open := englishOpeningMarkerStart(text, labelAt); open >= 0 {
		return text[open:labelAt]
	}
	first, ok := englishPreviousWordStart(text, labelAt)
	if !ok {
		return ""
	}
	if open := englishOpeningMarkerStart(text, first); open >= 0 {
		return text[open:first]
	}
	second, ok := englishPreviousWordStart(text, first)
	if !ok {
		return ""
	}
	if open := englishOpeningMarkerStart(text, second); open >= 0 {
		return text[open:second]
	}
	return ""
}

func englishPasswordHasPrefixMarker(text string, labelAt int) bool {
	if hasEnglishOpeningMarkerByte(text, labelAt) {
		return true
	}
	first, ok := englishPreviousWordStart(text, labelAt)
	if !ok {
		return false
	}
	if hasEnglishOpeningMarkerByte(text, first) {
		return true
	}
	second, ok := englishPreviousWordStart(text, first)
	return ok && hasEnglishOpeningMarkerByte(text, second)
}

func englishPasswordHasPairedPrefixMarker(text string, labelAt, labelEnd, delimiterAt int) bool {
	if delimiterAt < labelEnd || delimiterAt-labelAt > contextEnglishHeaderWindow {
		return false
	}
	open := englishPasswordOpeningMarker(text, labelAt)
	if open == "" {
		return false
	}
	openAt := englishOpeningMarkerStart(text, labelAt)
	if openAt < 0 {
		first, ok := englishPreviousWordStart(text, labelAt)
		if !ok {
			return false
		}
		openAt = englishOpeningMarkerStart(text, first)
		if openAt < 0 {
			second, ok := englishPreviousWordStart(text, first)
			if !ok {
				return false
			}
			openAt = englishOpeningMarkerStart(text, second)
		}
	}
	if openAt < 0 || openAt > 0 && isNameByte(text[openAt-1]) {
		return false
	}
	close := open
	switch open {
	case "[":
		close = "]"
	case "«":
		close = "»"
	}
	if strings.Contains(text[labelEnd:delimiterAt], close) {
		return true
	}
	delimEnd := delimiterAt + 1
	if strings.HasPrefix(text[delimiterAt:], ":=") || strings.HasPrefix(text[delimiterAt:], "=>") {
		delimEnd++
	}
	return strings.HasPrefix(text[delimEnd:], close)
}

func englishPasswordIsJSONKey(text string, labelAt int) bool {
	open := englishPasswordOpeningMarker(text, labelAt)
	if open != `"` {
		return false
	}
	openAt := englishOpeningMarkerStart(text, labelAt)
	if openAt < 0 {
		if prefix, ok := englishPrefixHeaderStart(text, labelAt); ok && strings.HasPrefix(text[prefix:], open) {
			openAt = prefix
		}
	}
	if openAt < 0 {
		return false
	}
	for openAt > 0 && (text[openAt-1] == ' ' || text[openAt-1] == '\t' || text[openAt-1] == '\r' || text[openAt-1] == '\n') {
		openAt--
	}
	return openAt > 0 && (text[openAt-1] == '{' || text[openAt-1] == ',')
}

func englishFastWhitespaceEnd(text string, end int) (int, int) {
	for end < len(text) && (text[end] == ' ' || text[end] == '\t') {
		end++
	}
	breaks := 0
	if end < len(text) && text[end] == '\r' && end+1 < len(text) && text[end+1] == '\n' {
		end += 2
		breaks++
	} else if end < len(text) && text[end] == '\n' {
		end++
		breaks++
	}
	for end < len(text) && (text[end] == ' ' || text[end] == '\t') {
		end++
	}
	return end, breaks
}

func englishFastPhraseSuffix(text string, end, breaks int) (int, bool) {
	if end >= len(text) {
		return -1, false
	}
	switch text[end] {
	case '-':
		if breaks == 0 {
			return englishHyphenHeaderAt(text, end)
		}
		return -1, false
	case 'f', 'F', 'o', 'O':
		return englishPrepositionHeaderAt(text, end, breaks)
	default:
		return -1, false
	}
}

func englishDelimiterAt(text string, at int) bool {
	return at < len(text) && (text[at] == ':' || text[at] == '=' || strings.HasPrefix(text[at:], "=>"))
}

func englishHyphenHeaderAt(text string, at int) (int, bool) {
	for at < len(text) && (text[at] == ' ' || text[at] == '\t') {
		at++
	}
	if at >= len(text) || text[at] != '-' {
		return -1, false
	}
	at++
	for at < len(text) && (text[at] == ' ' || text[at] == '\t') {
		at++
	}
	if at+3 > len(text) || !strings.EqualFold(text[at:at+3], "the") || !englishWordEnd(text, at+3) {
		return -1, false
	}
	at += 3
	for at < len(text) && (text[at] == ' ' || text[at] == '\t') {
		at++
	}
	if at+7 > len(text) || !strings.EqualFold(text[at:at+7], "account") || !englishWordEnd(text, at+7) {
		return -1, false
	}
	at = englishClosingMarkerEnd(text, at+7)
	at, _ = englishFastWhitespaceEnd(text, at)
	return at, at < len(text) && text[at] == ':'
}

func englishPrepositionHeaderAt(text string, at, breaks int) (int, bool) {
	if at+3 <= len(text) && strings.EqualFold(text[at:at+3], "for") && englishWordEnd(text, at+3) {
		at += 3
	} else if at+2 <= len(text) && strings.EqualFold(text[at:at+2], "of") && englishWordEnd(text, at+2) {
		at += 2
	} else {
		return -1, false
	}
	at = skipEnglishHorizontalSpace(text, at)
	if at < len(text) && text[at] == '=' {
		at = skipEnglishHorizontalSpace(text, at+1)
	}
	var nextBreaks int
	at, nextBreaks = englishFastWhitespaceEnd(text, at)
	breaks += nextBreaks
	if breaks > 1 {
		return -1, false
	}
	var words int
	at, words, breaks = englishPhraseWords(text, at, breaks)
	if words == 0 || breaks > 1 {
		return -1, false
	}
	at = englishClosingMarkerEnd(text, at)
	at, nextBreaks = englishFastWhitespaceEnd(text, at)
	breaks += nextBreaks
	return at, breaks <= 1 && at < len(text) && (text[at] == ':' || text[at] == '=' || strings.HasPrefix(text[at:], "=>"))
}

func englishPhraseWords(text string, at, breaks int) (int, int, int) {
	words := 0
	for words < 4 {
		end := englishPhraseWordEnd(text, at)
		if end == at {
			return at, words, breaks
		}
		words++
		at = end
		var nextBreaks int
		at, nextBreaks = englishFastWhitespaceEnd(text, at)
		breaks += nextBreaks
		if breaks > 1 {
			return at, words, breaks
		}
		if breaks == 1 {
			end := min(at+contextEnglishHeaderWindow, len(text))
			if line := strings.IndexAny(text[at:end], "\r\n"); line >= 0 && !strings.ContainsAny(text[at:at+line], ":=") {
				return at, words, 2
			}
		}
		if at < len(text) && (text[at] == ':' || text[at] == '=' || strings.HasPrefix(text[at:], "=>")) {
			return at, words, breaks
		}
	}
	return at, words, breaks
}

func englishPhraseWordEnd(text string, at int) int {
	if at >= len(text) {
		return at
	}
	if text[at] == '(' {
		for end := at + 1; end < len(text) && end-at <= 64; end++ {
			if text[end] == ')' {
				return end + 1
			}
			if !isEnglishPrefixByte(text[end]) {
				return at
			}
		}
		return at
	}
	if !isAlphaNum(text[at]) && text[at] != '_' {
		return at
	}
	limit := min(at+contextEnglishHeaderWindow, len(text))
	for at < limit && isEnglishPrefixByte(text[at]) {
		at++
	}
	return at
}

func skipEnglishHorizontalSpace(text string, at int) int {
	for at < len(text) && (text[at] == ' ' || text[at] == '\t') {
		at++
	}
	return at
}

func englishClosingMarkerEnd(text string, at int) int {
	if at >= len(text) {
		return at
	}
	switch text[at] {
	case '*':
		if strings.HasPrefix(text[at:], "***") {
			return at + 3
		}
		if strings.HasPrefix(text[at:], "**") {
			return at + 2
		}
		return at + 1
	case '_':
		if strings.HasPrefix(text[at:], "__") {
			return at + 2
		}
		return at + 1
	case '~':
		if strings.HasPrefix(text[at:], "~~") {
			return at + 2
		}
	case '`', ']', '"':
		return at + 1
	case 0xC2:
		if strings.HasPrefix(text[at:], "»") {
			return at + len("»")
		}
	}
	return at
}

func englishWrapperPairIsValid(header string, labelEnd int, open string, hyphenForm bool) bool {
	if hyphenForm {
		return true
	}
	if open == `"` {
		return true
	}
	if open == "" {
		return !strings.ContainsAny(header[labelEnd:], "*~`[]»\"") && !strings.Contains(header[labelEnd:], "__") && !strings.Contains(header[labelEnd:], "~~")
	}
	close := open
	switch open {
	case "[":
		close = "]"
	case "«":
		close = "»"
	}
	return strings.Contains(header[len(open):], close)
}

func englishPasswordValueIsSecret(text string, nameAt int, name, kind, delimiter string, value contextValue) bool {
	if !namedValueIsSecret(text, nameAt, name, kind, delimiter, value) {
		return false
	}
	if value.quoted || strings.EqualFold(text[value.start:value.end], "changeme") {
		return true
	}
	bare := text[value.start:value.end]
	if shortRussianValue(bare) || strings.HasPrefix(bare, "http://") || strings.HasPrefix(bare, "https://") {
		return false
	}
	return !strings.HasPrefix(bare, "**") || strings.HasSuffix(bare, "**")
}

func englishPrefixHeaderStart(text string, labelAt int) (int, bool) {
	first, ok := englishPreviousWordStart(text, labelAt)
	if !ok {
		return 0, false
	}
	if englishOpeningMarkerAt(text, first) {
		return first, true
	}
	second, hasSecond := englishPreviousWordStart(text, first)
	if hasSecond {
		if open := englishOpeningMarkerStart(text, first); open >= 0 {
			first = open
		} else if open := englishOpeningMarkerStart(text, second); open >= 0 {
			first = open
		} else {
			first = second
		}
	} else if open := englishOpeningMarkerStart(text, first); open >= 0 {
		first = open
	}
	for at := first; at < labelAt; at++ {
		if isEnglishPrefixByte(text[at]) || text[at] == ' ' || text[at] == '\t' {
			continue
		}
		if at == first {
			markerFound := false
			for _, marker := range [...]string{"***", "**", "*", "__", "_", "~~", "`", "[", "«", `"`} {
				if strings.HasPrefix(text[at:], marker) {
					at += len(marker)
					markerFound = true
					break
				}
			}
			if markerFound {
				at--
				continue
			}
		}
		return 0, false
	}
	return first, true
}

func englishOpeningMarkerAt(text string, at int) bool {
	for _, marker := range [...]string{"***", "**", "*", "__", "_", "~~", "`", "[", "«", `"`} {
		if strings.HasPrefix(text[at:], marker) {
			return true
		}
	}
	return false
}

func englishHeaderBoundaryAt(text string, start int) bool {
	if start == 0 {
		return true
	}
	c := text[start-1]
	return !isAlphaNum(c) && c != '_'
}

func englishOpeningMarkerStart(text string, at int) int {
	for _, marker := range [...]string{"***", "**", "*", "__", "_", "~~", "`", "[", "«", "\""} {
		if at >= len(marker) && text[at-len(marker):at] == marker {
			if strings.HasPrefix(marker, "_") && at > len(marker) && isNameByte(text[at-len(marker)-1]) {
				continue
			}
			return at - len(marker)
		}
	}
	return -1
}

func englishPreviousWordStart(text string, at int) (int, bool) {
	if at > 1 && text[at-1] == '_' {
		start := at - 1
		for start > 0 && isNameByte(text[start-1]) {
			start--
		}
		if start < at-1 {
			return start, true
		}
	}
	gap := at
	for gap > 0 && (text[gap-1] == ' ' || text[gap-1] == '\t') {
		gap--
	}
	if gap == at {
		return 0, false
	}
	wordEnd := gap
	for gap > 0 && isEnglishPrefixByte(text[gap-1]) {
		gap--
	}
	if gap == wordEnd {
		return 0, false
	}
	return gap, true
}

func isEnglishPrefixByte(c byte) bool {
	return isAlphaNum(c) || c == '_' || c == '\'' || c == '-'
}

func russianNameFromHeader(header string) (name, kind, delimiter string) {
	delimiterAt, delimiter := russianDelimiterAt(header)
	if delimiter == "" {
		return "", "", ""
	}
	phrase := strings.Trim(header[:delimiterAt], "*_`\"'«»")
	for word := range strings.FieldsSeq(phrase) {
		wordKind, key, ok := russianSecretLabel(word)
		if ok && (name == "" || name == "key" && !key) {
			name, kind = word, wordKind
		}
	}
	return name, kind, delimiter
}

func russianContextValue(text string, end int, name, kind, delimiter string) (contextValue, bool) {
	value, ok := scanValue(text, end, delimiter == ":" || delimiter == ":=")
	if !ok || valueIsStructure(text, value) ||
		!valueIsValueFor(text, value, name, kind, delimiter == ":" || delimiter == ":=", true) {
		return contextValue{}, false
	}
	if !value.quoted && isCyrillicProseWord(text[value.start:value.end]) {
		return contextValue{}, false
	}
	if !value.quoted && (delimiter == ":=" || delimiter == "=>") && !isRussianValueLabel(name) {
		return contextValue{}, false
	}
	return value, true
}

func russianDelimiterAt(header string) (int, string) {
	for i := 0; i < len(header); i++ {
		switch {
		case strings.HasPrefix(header[i:], ":="):
			return i, ":="
		case strings.HasPrefix(header[i:], "=>"):
			return i, "=>"
		case header[i] == '=':
			return i, "="
		case header[i] == ':':
			return i, ":"
		case strings.HasPrefix(header[i:], "—"):
			return i, "—"
		case strings.HasPrefix(header[i:], "–"):
			return i, "–"
		case strings.HasPrefix(header[i:], " - "):
			return i, " - "
		}
	}
	return 0, ""
}

func russianNameBoundaryAt(text string, at int) bool {
	if at == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(text[:at])
	return !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != 95
}

func isRussianValueLabel(name string) bool {
	_, _, ok := russianSecretLabel(name)
	return ok
}

func shortRussianValue(value string) bool {
	if utf8.RuneCountInString(value) > 8 {
		return false
	}
	for _, r := range value {
		if unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// passInProse: a bare "pass" (or "-pass") with a colon inside a sentence is a
// word, not a key: "the first binding pass: read it through", "«…-pass: слово»".
// The name, lower-case, must follow a lower-case word of the value's language
// and a space, or an ellipsis; a key at the start of a line or list item, after
// a comma or a table bar stays a key.
// The value is one word of letters only: a Russian one (closing punctuation
// aside), or lower-case Latin letters with another lower-case word after it.
// A dictionary password written into a sentence ("user bob pass: letmein
// retry") is let through by this rule: prose and such a password differ by no
// form.
func passInProse(text string, nameAt int, name, delimiter string, value contextValue) bool {
	if strings.TrimLeft(name, "-") != "pass" || strings.TrimSpace(delimiter) != ":" {
		return false
	}
	if value.start < 2 || text[value.start-1] != ' ' || text[value.start-2] != ':' {
		return false
	}
	// the word before the name, in the language of the value; an ellipsis stands for any
	before := strings.TrimRight(text[:nameAt], "-")
	var last rune
	if !strings.HasSuffix(before, "…") {
		word, ok := strings.CutSuffix(before, " ")
		if !ok {
			return false
		}
		last, _ = utf8.DecodeLastRuneInString(word)
		if !unicode.IsLower(last) {
			return false
		}
	}
	v := text[value.start:value.end]
	if isCyrillicProseWord(strings.TrimRight(v, "»\"'.,;:!?)")) {
		return last == 0 || unicode.Is(unicode.Cyrillic, last)
	}
	if len(v) < 2 || !onlyLowerASCII(v) || last != 0 && (last < 'a' || last > 'z') {
		return false
	}
	return value.end+1 < len(text) && text[value.end] == ' ' && text[value.end+1] >= 'a' && text[value.end+1] <= 'z'
}

func onlyLowerASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 'a' || s[i] > 'z' {
			return false
		}
	}
	return true
}

func isCyrillicProseWord(value string) bool {
	if value == "" {
		return false
	}
	first := true
	for _, r := range value {
		if !unicode.IsLetter(r) || !(r >= 'А' && r <= 'Я' || r >= 'а' && r <= 'я' || r == 'Ё' || r == 'ё') {
			return false
		}
		if !first && unicode.IsUpper(r) {
			return false
		}
		first = false
	}
	return true
}

func russianSecretLabel(word string) (kind string, key bool, ok bool) {
	switch strings.ToLower(word) {
	case "пароль", "пароля", "паролю", "паролем", "пароле", "пароли", "паролей", "паролям", "паролями", "паролях":
		return "password", false, true
	case "токен", "токена", "токену", "токеном", "токене", "токены", "токенов", "токенам", "токенами", "токенах":
		return "token", false, true
	case "ключ", "ключа", "ключу", "ключом", "ключе", "ключи", "ключей", "ключам", "ключами", "ключах":
		return "token", true, true
	default:
		return "", false, false
	}
}

func nameMatches(text string) []contextMatch {
	var matches []contextMatch
	for at := 0; at < len(text); at++ {
		ix, next, ok := contextNameMatchIndices(text, at)
		if next > at {
			at = next - 1
		}
		if !ok {
			continue
		}
		if match, ok := nameMatchAt(text, ix); ok {
			matches = append(matches, match)
		}
	}
	return matches
}

func contextNameMatchIndices(text string, at int) ([]int, int, bool) {
	if text[at] != ':' && text[at] != '=' {
		return nil, 0, false
	}
	delimEnd := at + 1
	if text[at] == ':' && delimEnd < len(text) && text[delimEnd] == '=' ||
		text[at] == '=' && delimEnd < len(text) && text[delimEnd] == '>' {
		delimEnd++
	}
	spaceStart := at
	for spaceStart > 0 && (text[spaceStart-1] == ' ' || text[spaceStart-1] == '\t') {
		spaceStart--
	}
	nameEnd := spaceStart
	if nameEnd > 0 && (text[nameEnd-1] == '\'' || text[nameEnd-1] == '"') {
		nameEnd--
		for nameEnd > 0 && text[nameEnd-1] == '\\' {
			nameEnd--
		}
	}
	nameStart := nameEnd
	for nameStart > 0 {
		start, ok := contextNameRuneBefore(text, nameStart)
		if !ok {
			break
		}
		nameStart = start
	}
	if nameStart == nameEnd {
		return nil, delimEnd, false
	}
	return []int{nameStart, delimEnd, nameStart, nameEnd, spaceStart, at, at, delimEnd}, delimEnd, true
}

func contextNameRuneBefore(text string, end int) (int, bool) {
	r, size := utf8.DecodeLastRuneInString(text[:end])
	if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '.' || r == '-' {
		return end - size, true
	}
	if r > unicode.MaxASCII {
		for folded := unicode.SimpleFold(r); folded != r; folded = unicode.SimpleFold(folded) {
			if folded >= 'a' && folded <= 'z' || folded >= 'A' && folded <= 'Z' {
				return end - size, true
			}
		}
	}
	return end, false
}

func nameMatchAt(text string, ix []int) (contextMatch, bool) {
	if withinMaskMarker(text, ix[0]) || withinMaskMarker(text, ix[6]) {
		return contextMatch{}, false
	}
	// A name inside the value before it still counts: its own value can lie
	// past that value's end (auth=::X-API-KEY: value). Overlaps are dropped
	// in maskContext.
	name, kind, ok := contextSecretName(text, ix[2], ix[3])
	if !ok {
		return contextMatch{}, false
	}
	leftSpace := text[ix[4]:ix[5]]
	delimiter := text[ix[6]:ix[7]]
	at := ix[1]
	if delimiter == "=" && leftSpace == "" && hasHorizontalSpaceAt(text, at) {
		return contextMatch{}, false
	}
	value, ok := scanValue(text, at, delimiter == ":" || delimiter == ":=")
	if !ok {
		return contextMatch{}, false
	}
	markdownPassword := kind == "password" && markdownPasswordCloseIsValue(text, ix[0], value)
	if markdownPassword {
		value, ok = scanValue(text, value.end, delimiter == ":" || delimiter == ":=")
		if !ok {
			return contextMatch{}, false
		}
	}
	if !markdownPassword && !value.quoted {
		value = extendInvalidKeywordAssignment(text, value, delimiter)
	}
	if !markdownPassword && !value.quoted && codeReferenceExpression(text, value, ix[2], name, kind, delimiter) {
		return contextMatch{}, false
	}
	secret := namedValueIsSecret(text, ix[2], name, kind, delimiter, value)
	if markdownPassword {
		secret = englishPasswordValueIsSecret(text, ix[2], name, kind, delimiter, value)
	}
	if !secret {
		return contextMatch{}, false
	}
	return contextMatch{value.start, value.end, kind}, true
}

func namedValueIsSecret(text string, nameAt int, name, kind, delimiter string, value contextValue) bool {
	if !value.quoted && passIdentifierLabel(name, delimiter, text[value.start:value.end]) {
		return false
	}
	shortValue := strings.TrimRight(text[value.start:value.end], ",;")
	if !value.quoted && strings.EqualFold(name, "credentials") && len(shortValue) <= 2 && isPlainWord(shortValue) {
		return false
	}
	if valueIsStructure(text, value) || plainValueFor(name, text[value.start:value.end]) || nonSecretValueForm(text, value, name) {
		return false
	}
	if !value.quoted && passInProse(text, nameAt, name, delimiter, value) {
		return false
	}
	if !value.quoted && notSecretHere(text, nameAt, name, delimiter, text[value.start:value.end]) {
		return false
	}
	if !value.quoted && codeAssignmentExpression(text, value, delimiter) {
		return false
	}
	// After := and => a bare value is an expression in code; a literal has quotes.
	if !value.quoted && (delimiter == ":=" || delimiter == "=>") {
		return false
	}
	return valueIsValue(text, value, name, kind, delimiter == ":" || delimiter == ":=")
}

// A lowercase slug label ending in pass is not a password key only when its
// value starts with a standalone uppercase status word.
func passIdentifierLabel(name, delimiter, value string) bool {
	if delimiter != ":" || !lowercasePassSlug(name) {
		return false
	}
	for _, status := range [...]string{"FAIL", "PASS", "OK", "SKIP", "WARN", "ERROR"} {
		if strings.HasPrefix(value, status) && (len(value) == len(status) || value[len(status)] == ' ') {
			return true
		}
	}
	return false
}

func lowercasePassSlug(name string) bool {
	words := strings.Split(name, "-")
	if len(words) < 3 || words[len(words)-1] != "pass" {
		return false
	}
	for _, word := range words {
		if word == "" {
			return false
		}
		for i := 0; i < len(word); i++ {
			if word[i] < 'a' || word[i] > 'z' {
				return false
			}
		}
	}
	return true
}

// codeReferenceExpression recognizes only the narrow reference grammar that
// is safe to leave unmasked. Invalid values use the ordinary matcher unchanged.
func codeReferenceExpression(text string, value contextValue, nameAt int, name, kind, delimiter string) bool {
	limit := min(len(text), value.start+256)
	parts, at, dotted, ok := codeExpressionPath(text, value.start, limit)
	if !ok || at >= limit || text[at] != '(' && text[at] != '[' {
		return false
	}
	for _, part := range parts {
		if codePathNameHasMixedCaseDigits(text[part.start:part.end]) {
			return false
		}
		if codeCodePartLooksSecret(text, nameAt, name, kind, delimiter, part, false) {
			return false
		}
	}
	containerParts := parts
	if dotted && len(parts) > 1 && text[parts[len(parts)-1].start:parts[len(parts)-1].end] == "get" {
		containerParts = parts[:len(parts)-1]
	}
	if len(containerParts) == 1 && !codeSinglePartContainerAllowed(text[containerParts[0].start:containerParts[0].end]) {
		return false
	}
	open := text[at]
	close := byte(')')
	if open == '[' {
		close = ']'
	}
	end, ok := codeClosingDelimiter(text, at, limit, open, close)
	if !ok || !codeExpressionEndsAtDelimiter(text, end+1) {
		return false
	}
	if open == '[' {
		return codeSingleKeyArgument(text, at+1, end, nameAt, name, kind, delimiter)
	}
	last := parts[len(parts)-1]
	if len(parts) > 1 && text[last.start:last.end] == "get" {
		return codeGetCallIsReference(text, at+1, end, nameAt, name, kind, delimiter)
	}
	return codeSingleKeyArgument(text, at+1, end, nameAt, name, kind, delimiter)
}

func codeExpressionPath(text string, at, limit int) ([]contextValue, int, bool, bool) {
	if at >= limit || !codeIdentifierStart(text[at]) {
		return nil, at, false, false
	}
	var parts []contextValue
	dotted := false
	for {
		start := at
		at++
		for at < limit && codeIdentifierByte(text[at]) {
			at++
		}
		parts = append(parts, contextValue{start: start, end: at})
		if at >= limit || text[at] != '.' {
			return parts, at, dotted, true
		}
		dotted = true
		at++
		if at >= limit || !codeIdentifierStart(text[at]) {
			return nil, at, dotted, false
		}
	}
}

func codeSingleKeyArgument(text string, at, end, nameAt int, name, kind, delimiter string) bool {
	key, next, ok := codeQuotedKey(text, at, end)
	return ok && skipCodeSpace(text, next, end) == end && !codeCodePartLooksSecret(text, nameAt, name, kind, delimiter, key, true)
}

func codeGetCallIsReference(text string, at, end, nameAt int, name, kind, delimiter string) bool {
	key, next, ok := codeQuotedKey(text, at, end)
	if !ok || codeCodePartLooksSecret(text, nameAt, name, kind, delimiter, key, true) {
		return false
	}
	next = skipCodeSpace(text, next, end)
	if next == end {
		return true
	}
	if next >= end || text[next] != ',' {
		return false
	}
	next = skipCodeSpace(text, next+1, end)
	if next >= end {
		return false
	}
	if text[next] == '"' || text[next] == '\'' {
		fallback, after, ok := codeQuotedString(text, next, end)
		if !ok || codeCodePartLooksSecret(text, nameAt, name, kind, delimiter, fallback, true) {
			return false
		}
		next = after
	} else {
		_, next, ok = codeParseIdentifier(text, next, end)
		if !ok {
			return false
		}
	}
	return skipCodeSpace(text, next, end) == end
}

func codeCodePartLooksSecret(text string, nameAt int, name, kind, delimiter string, part contextValue, quoted bool) bool {
	value := text[part.start:part.end]
	if quoted {
		if isCodeIdentifierWord(value) {
			return false
		}
		part.quoted = true
		return namedValueIsSecret(text, nameAt, name, kind, delimiter, part)
	}
	if codePathNameCanBeIdentifier(value) {
		return false
	}
	if equalSecretName(value, name) {
		return true
	}
	return valueIsValue(text, part, name, kind, false)
}

func isCodeIdentifierWord(value string) bool {
	if value == "" || !codeIdentifierStart(value[0]) {
		return false
	}
	hasDigit := false
	hasUnderscore := false
	for i := 0; i < len(value); i++ {
		if !codeIdentifierByte(value[i]) {
			return false
		}
		if value[i] >= '0' && value[i] <= '9' {
			hasDigit = true
		}
		if value[i] == '_' {
			hasUnderscore = true
		}
	}
	return !codePathNameHasMixedCaseDigits(value) && (!hasDigit || len(value) <= 4 || hasUnderscore)
}

func codePathNameHasMixedCaseDigits(value string) bool {
	hasDigit := false
	hasUpper := false
	hasLower := false
	for i := 0; i < len(value); i++ {
		switch {
		case value[i] >= '0' && value[i] <= '9':
			hasDigit = true
		case value[i] >= 'A' && value[i] <= 'Z':
			hasUpper = true
		case value[i] >= 'a' && value[i] <= 'z':
			hasLower = true
		}
	}
	return hasDigit && hasUpper && hasLower
}

func codeSinglePartContainerAllowed(value string) bool {
	if len(value) <= 4 || strings.Contains(value, "_") {
		return true
	}
	return codePathNameHasContainerSuffix(value)
}

func codePathNameCanBeIdentifier(value string) bool {
	if len(value) <= 4 || codePathNameHasContainerSuffix(value) {
		return true
	}
	return strings.Contains(value, "_") && hasCodeDigit(value) && !codePathNameHasMixedCaseDigits(value)
}

func hasCodeDigit(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] >= '0' && value[i] <= '9' {
			return true
		}
	}
	return false
}

func codePathNameHasContainerSuffix(value string) bool {
	lower := strings.ToLower(value)
	for _, suffix := range []string{
		"env", "environ", "config", "conf", "cfg", "settings", "secrets", "creds", "credentials",
		"data", "opts", "options", "params", "kwargs", "args", "vars", "row", "item", "obj",
		"payload", "resp", "response", "json", "dict", "map", "store", "vault",
	} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

func codeQuotedKey(text string, at, end int) (contextValue, int, bool) {
	value, next, ok := codeQuotedString(text, at, end)
	if !ok || value.start >= value.end || !codeIdentifierStart(text[value.start]) {
		return contextValue{}, at, false
	}
	for i := value.start + 1; i < value.end; i++ {
		if !codeIdentifierByte(text[i]) && text[i] != '.' && text[i] != '-' {
			return contextValue{}, at, false
		}
	}
	return value, next, true
}

func codeQuotedString(text string, at, end int) (contextValue, int, bool) {
	if at >= end || text[at] != '"' && text[at] != '\'' {
		return contextValue{}, at, false
	}
	quote := text[at]
	start := at + 1
	for at = start; at < end; at++ {
		if text[at] == quote {
			return contextValue{start: start, end: at}, at + 1, true
		}
		if text[at] == '\\' {
			return contextValue{}, at, false
		}
	}
	return contextValue{}, at, false
}

func codeParseIdentifier(text string, at, end int) (contextValue, int, bool) {
	if at >= end || !codeIdentifierStart(text[at]) {
		return contextValue{}, at, false
	}
	start := at
	for at < end && codeIdentifierByte(text[at]) {
		at++
	}
	return contextValue{start: start, end: at}, at, true
}

func codeClosingDelimiter(text string, start, limit int, open, close byte) (int, bool) {
	depth := 0
	var quote byte
	for at := start; at < limit; at++ {
		c := text[at]
		if quote != 0 {
			if c == '\\' {
				at++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == open {
			depth++
		} else if c == close {
			depth--
			if depth == 0 {
				return at, true
			}
		}
	}
	return 0, false
}

func codeExpressionEndsAtDelimiter(text string, at int) bool {
	return at == len(text) || strings.ContainsRune(" \t\r\n,);", rune(text[at]))
}

func codeIdentifierStart(c byte) bool {
	return c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

func codeIdentifierByte(c byte) bool {
	return codeIdentifierStart(c) || c >= '0' && c <= '9'
}

func skipCodeSpace(text string, at, end int) int {
	for at < end && (text[at] == ' ' || text[at] == '\t' || text[at] == '\r' || text[at] == '\n') {
		at++
	}
	return at
}

// codeAssignmentExpression leaves common unquoted assignment expressions alone.
// Quoted values still use the normal secret rules, including inside code.
func codeAssignmentExpression(text string, value contextValue, delimiter string) bool {
	if delimiter != "=" {
		return false
	}
	word := text[value.start:value.end]
	switch word {
	case "await", "new":
		return keywordCallOrFieldContinuation(text, value.end)
	case "typeof":
		return typeofContinuation(text, value.end)
	}
	return isCodeFieldPath(word)
}

func typeofContinuation(text string, at int) bool {
	start := at
	for at < len(text) && (text[at] == ' ' || text[at] == '\t') {
		at++
	}
	if at == start || at >= len(text) || !isIdentifierStart(text[at]) {
		return false
	}
	at++
	for at < len(text) && isIdentifierByte(text[at]) {
		at++
	}
	if at < len(text) && (text[at] == '(' || text[at] == '.') {
		return true
	}
	for at < len(text) && (text[at] == ' ' || text[at] == '\t') {
		at++
	}
	for _, op := range [...]string{"===", "!==", "==", "!=", "<=", ">=", "<", ">"} {
		if strings.HasPrefix(text[at:], op) {
			return true
		}
	}
	return false
}

func keywordCallOrFieldContinuation(text string, at int) bool {
	start := at
	for at < len(text) && (text[at] == ' ' || text[at] == '\t') {
		at++
	}
	if at == start || at >= len(text) || !isIdentifierStart(text[at]) {
		return false
	}
	at++
	for at < len(text) && isIdentifierByte(text[at]) {
		at++
	}
	return at < len(text) && (text[at] == '(' || text[at] == '.')
}

func extendInvalidKeywordAssignment(text string, value contextValue, delimiter string) contextValue {
	word := text[value.start:value.end]
	if delimiter != "=" || word != "await" && word != "new" && word != "typeof" || codeAssignmentExpression(text, value, delimiter) {
		return value
	}
	at := value.end
	for at < len(text) && (text[at] == ' ' || text[at] == '\t') {
		at++
	}
	if next, ok := scanBareValue(text, at, false); ok {
		value.end = next.end
	}
	return value
}

func isCodeFieldPath(value string) bool {
	parts := strings.Split(value, ".")
	if len(parts) < 2 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for i := 0; i < len(part); i++ {
			if !isAlphaNum(part[i]) && part[i] != '_' {
				return false
			}
		}
		if strings.IndexFunc(part, unicode.IsDigit) >= 0 {
			return false
		}
	}
	first := parts[0]
	for i := 0; i < len(first); i++ {
		if first[i] < 'a' || first[i] > 'z' {
			return false
		}
	}
	return first != ""
}
func markdownPasswordCloseIsValue(text string, nameStart int, value contextValue) bool {
	if nameStart < 1 {
		return false
	}
	for _, pair := range [...][2]string{{"***", "***"}, {"**", "**"}, {"*", "*"}, {"__", "__"}, {"_", "_"}, {"~~", "~~"}, {"`", "`"}, {"[", "]"}, {"«", "»"}, {"\"", "\""}} {
		if text[value.start:value.end] != pair[1] {
			continue
		}
		at := nameStart
		for range 3 {
			if at >= len(pair[0]) && text[at-len(pair[0]):at] == pair[0] {
				return true
			}
			prev, ok := englishPreviousWordStart(text, at)
			if !ok {
				break
			}
			at = prev
		}
	}
	return false
}

// nonSecretValueForm recognizes code and diagnostic syntax that cannot be a credential.
func nonSecretValueForm(text string, value contextValue, name string) bool {
	if value.quoted {
		return false
	}
	n := strings.TrimRight(strings.ToLower(name), "0123456789")
	if authName(n) {
		if typeExpressionHead(text, value) || goCompositeLiteralHead(text[value.start:value.end]) || shortNumberInNumericList(text, value) {
			return true
		}
	}
	return strings.EqualFold(name, "pwd") && pwdErrorDiagnostic(text, value)
}

func pwdErrorDiagnostic(text string, value contextValue) bool {
	rest := strings.ToLower(text[value.start:])
	if end := strings.IndexAny(rest, "\r\n"); end >= 0 {
		rest = rest[:end]
	}
	const getcwd = "error retrieving current directory: getcwd: cannot access parent directories"
	const shell = "cannot access parent directories"
	if after, ok := strings.CutPrefix(rest, getcwd); ok {
		rest = after
	} else if after, ok := strings.CutPrefix(rest, shell); ok {
		rest = after
	} else {
		return false
	}
	return rest == "" || rest == ": no such file or directory"
}

func typeExpressionHead(text string, value contextValue) bool {
	v := text[value.start:value.end]
	angle := strings.IndexByte(v, '<')
	if angle < 1 || !plainTypeName(v[:angle]) {
		return false
	}
	i := angle + 1
	if i >= len(v) || !isIdentifierStart(v[i]) {
		return false
	}
	argStart := i
	for i < len(v) && isIdentifierByte(v[i]) {
		i++
	}
	if !plainTypeName(v[argStart:i]) {
		return false
	}
	if i < len(v) && v[i] == '>' {
		if i+1 != len(v) {
			return false
		}
		return value.end == len(text) || value.end < len(text) && typeTailBoundary(text[value.end])
	}
	if i < len(v) && v[i] == ',' {
		return i+1 == len(v)
	}
	return i == len(v) && value.end < len(text) && text[value.end] == ','
}

// plainTypeName accepts a plain identifier or a sequence of title-case words,
// such as HashMap. Requiring letter-only title-case parts avoids token-like
// names that mix digits with case changes.
func plainTypeName(value string) bool {
	if value == "" || !isLetterOnly(value) {
		return false
	}
	if isPlainWord(value) && plainTypeCase(value) {
		return true
	}
	return titleCaseTypeParts(value)
}

func isLetterOnly(value string) bool {
	for i := 0; i < len(value); i++ {
		if !(value[i] >= 'A' && value[i] <= 'Z' || value[i] >= 'a' && value[i] <= 'z') {
			return false
		}
	}
	return true
}

func plainTypeCase(value string) bool {
	allLower, allUpper := true, true
	for i := 0; i < len(value); i++ {
		allLower = allLower && value[i] >= 'a' && value[i] <= 'z'
		allUpper = allUpper && value[i] >= 'A' && value[i] <= 'Z'
	}
	if allLower || allUpper {
		return true
	}
	if value[0] < 'A' || value[0] > 'Z' {
		return false
	}
	for i := 1; i < len(value); i++ {
		if value[i] >= 'A' && value[i] <= 'Z' {
			return false
		}
	}
	return true
}

func titleCaseTypeParts(value string) bool {
	parts := 0
	for i := 0; i < len(value); {
		if value[i] < 'A' || value[i] > 'Z' {
			return false
		}
		i++
		start := i
		for i < len(value) && value[i] >= 'a' && value[i] <= 'z' {
			i++
		}
		if i-start < 2 {
			return false
		}
		parts++
	}
	return parts >= 2
}

func typeTailBoundary(c byte) bool {
	return c == ';' || c == '=' || c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

func isIdentifierStart(c byte) bool {
	return c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

func isIdentifierByte(c byte) bool {
	return isIdentifierStart(c) || c >= '0' && c <= '9'
}

// goCompositeLiteralHead accepts map, slice, and short named composite literals.
func goCompositeLiteralHead(value string) bool {
	if !strings.HasSuffix(value, "{") {
		return false
	}
	typeName := value[:len(value)-1]
	if strings.HasPrefix(typeName, "map[") {
		close := strings.IndexByte(typeName[4:], ']')
		if close < 1 {
			return false
		}
		close += 4
		return simpleGoType(typeName[4:close]) && simpleGoType(typeName[close+1:])
	}
	if strings.HasPrefix(typeName, "[]") {
		return simpleGoType(typeName[2:])
	}
	return false
}

func simpleGoType(value string) bool {
	if value == "" || len(value) > 8 || !isIdentifierStart(value[0]) {
		return false
	}
	for i := 1; i < len(value); i++ {
		if !isIdentifierByte(value[i]) || value[i] >= '0' && value[i] <= '9' {
			return false
		}
	}
	return true
}

func shortNumberInNumericList(text string, value contextValue) bool {
	if !shortNumericValue(text[value.start:value.end]) {
		return false
	}
	lineStart := strings.LastIndexByte(text[:value.start], '\n') + 1
	lineEnd := len(text)
	if end := strings.IndexAny(text[value.end:], "\r\n"); end >= 0 {
		lineEnd = value.end + end
	}
	line := text[lineStart:lineEnd]
	count := 0
	for _, ix := range contextNameRE.FindAllStringSubmatchIndex(line, -1) {
		if line[ix[6]:ix[7]] != "=" {
			continue
		}
		candidate, ok := scanValue(line, ix[1], false)
		if ok && shortNumericValue(line[candidate.start:candidate.end]) {
			count++
		}
	}
	return count >= 3
}

func shortNumericValue(value string) bool {
	number := strings.TrimSuffix(value, ",")
	if len(number) == 0 || len(number) > 6 || len(number) != len(value) && !strings.HasSuffix(value, ",") {
		return false
	}
	for i := range len(number) {
		if number[i] < '0' || number[i] > '9' {
			return false
		}
	}
	return true
}

// contextSecretName is secretName for the name at text[start:end]. After a
// written line break the letter of \n can be no part of the name.
func contextSecretName(text string, start, end int) (string, string, bool) {
	name := text[start:end]
	kind, ok := secretName(name)
	if !ok && start > 0 && text[start-1] == '\\' && len(name) > 1 && strings.ContainsRune("nrt", rune(name[0])) {
		name = name[1:]
		kind, ok = secretName(name)
	}
	return name, kind, ok
}

// nextFlag finds an option at or after from: one or two dashes at the start of
// text or after a space or a quote, and a name.
func nextFlag(text string, from int) (start, end int, ok bool) {
	for {
		dash := strings.IndexByte(text[from:], '-')
		if dash < 0 {
			return 0, 0, false
		}
		start = from + dash
		from = start + 1
		if start > 0 && strings.IndexByte(" \t\r\n'\"`", text[start-1]) < 0 {
			continue
		}
		for end = start + 1; end < len(text); {
			size := nameRuneSize(text[end:])
			if size == 0 {
				break
			}
			end += size
		}
		if end > start+1 {
			return start, end, true
		}
	}
}

// nameRuneSize is the length of the letter, digit, _, . or - text starts with,
// or 0; ſ and the Kelvin sign are letters too, as in (?i)[a-z].
func nameRuneSize(text string) int {
	switch {
	case isNameByte(text[0]):
		return 1
	case strings.HasPrefix(text, "\u017f"):
		return len("\u017f")
	case strings.HasPrefix(text, "\u212a"):
		return len("\u212a")
	}
	return 0
}

func flagMatches(text string) []contextMatch {
	var matches []contextMatch
	coveredUntil := 0
	for next := 0; ; {
		start, at, ok := nextFlag(text, next)
		if !ok {
			return matches
		}
		next = at
		if max(start-1, 0) < coveredUntil { // the space or quote before the option counts
			continue
		}
		name := strings.TrimPrefix(text[start+1:at], "-")
		kind, ok := optionSecretName(name)
		if !ok {
			continue
		}
		assigned := at < len(text) && text[at] == '='
		if assigned {
			at++
		} else if at == len(text) || !hasFlagSpaceAt(text, at) {
			continue
		}
		if assigned && hasHorizontalSpaceAt(text, at) {
			continue
		}
		value, ok := scanValue(text, at, false)
		if !ok || valueIsStructure(text, value) {
			continue
		}
		coveredUntil = value.end
		if !assigned && !flagValueAllowed(text[value.start:value.end]) || plainValueFor(name, text[value.start:value.end]) {
			continue
		}
		if valueIsValue(text, value, name, kind, false) {
			matches = append(matches, contextMatch{value.start, value.end, kind})
		}
	}
}

// urlMatches finds credentials in scheme://user:password@ and a token standing
// for the user, scheme://token@ (see urlUserIsToken).
func urlMatches(text string) []contextMatch {
	var matches []contextMatch
	for at := 0; ; {
		next := strings.Index(text[at:], "://")
		if next < 0 {
			return matches
		}
		at += next + len("://")
		if !urlSchemeBefore(text, at-len("://")) {
			continue
		}
		if match, ok := urlCredential(text, at); ok {
			matches = append(matches, match)
		}
	}
}

// urlCredential reads the authority starting at at: a token user before @, or
// the password after user: and before @.
func urlCredential(text string, at int) (contextMatch, bool) {
	userEnd := at
	for userEnd < len(text) && !urlStop(text[userEnd]) && text[userEnd] != ':' {
		userEnd++
	}
	if userEnd == len(text) || text[userEnd] == '/' || withinMaskMarker(text, at) {
		return contextMatch{}, false
	}
	if text[userEnd] == '@' {
		return contextMatch{at, userEnd, "token"}, userEnd > at && urlUserIsToken(text[at:userEnd])
	}
	if text[userEnd] != ':' {
		return contextMatch{}, false
	}
	passwordAt := userEnd + 1
	passwordEnd := passwordAt
	for passwordEnd < len(text) && !urlStop(text[passwordEnd]) {
		passwordEnd++
	}
	if passwordEnd == passwordAt || passwordEnd == len(text) || text[passwordEnd] != '@' || withinMaskMarker(text, passwordAt) {
		return contextMatch{}, false
	}
	value, ok := scanValue(text, passwordAt, false)
	if !ok {
		return contextMatch{}, false
	}
	value.end = min(value.end, passwordEnd)
	return contextMatch{value.start, value.end, "password"}, valueIsValue(text, value, "", "password", false)
}

// urlStop ends the user and the password of a URL.
func urlStop(c byte) bool {
	return c == '@' || c == '/' || c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

// urlSchemeBefore: a scheme with a letter ends at this place.
func urlSchemeBefore(text string, end int) bool {
	for i := end - 1; i >= 0; i-- {
		c := text[i]
		if isLetter(c) {
			return true
		}
		if !(c >= '0' && c <= '9' || c == '+' || c == '.' || c == '-') {
			return false
		}
	}
	return false
}

// urlUserIsToken: a user name of a URL is taken for a token when it is at
// least 8 characters of letters, digits, _ and -, with both a letter and a
// digit. Plain names (git, user, deploy) stay; a name with digits of that
// length (deploy2024) is hidden too.
func urlUserIsToken(user string) bool {
	if len(user) < 8 {
		return false
	}
	letter, digit := false, false
	for i := 0; i < len(user); i++ {
		c := user[i]
		switch {
		case isLetter(c):
			letter = true
		case c >= '0' && c <= '9':
			digit = true
		case c != '_' && c != '-':
			return false
		}
	}
	return letter && digit
}

func addToolPassword(text string, offset, at int, matches *[]contextMatch) {
	value, ok := scanValue(text, at, false)
	if ok && (value.quoted || flagValueAllowed(text[value.start:value.end])) && valueIsValue(text, value, "", "password", false) {
		*matches = append(*matches, contextMatch{offset + value.start, offset + value.end, "password"})
	}
}

func findCommandWord(text, name string, prefix bool) (contextValue, bool) {
	for start := 0; start+len(name) <= len(text); start++ {
		if text[start]|0x20 != name[0] || !asciiEqualFoldAt(text, start, name) || !commandLeftBoundary(text, start) {
			continue
		}
		end := start + len(name)
		if prefix {
			for end < len(text) && !strings.ContainsRune(" \t\r\n'\"`)\\", rune(text[end])) {
				end++
			}
			return contextValue{start, end, false}, true
		}
		if commandRightBoundary(text, end) {
			return contextValue{start, end, false}, true
		}
	}
	return contextValue{}, false
}

func asciiEqualFoldAt(text string, start int, want string) bool {
	for i := 0; i < len(want); i++ {
		c := text[start+i]
		if c >= 'A' && c <= 'Z' {
			c += 32
		}
		if c != want[i] {
			return false
		}
	}
	return true
}

func commandLeftBoundary(text string, at int) bool {
	if at == 0 {
		return true
	}
	if at >= 2 && text[at-2] == '\\' && strings.ContainsRune("\nnrt", rune(text[at-1])) {
		return true
	}
	return strings.ContainsRune(" \t\r\n/('\"`", rune(text[at-1]))
}

// literalSpaceAt returns the length of a written \n, \r or \t at this place, with
// the backslashes of any escaping depth: raw JSON and %q output carry them as text.
func literalSpaceAt(text string, at int) int {
	// Only the head of a series can start the literal: this keeps a long series linear.
	if at > 0 && text[at-1] == '\\' {
		return 0
	}
	end := at
	for end < len(text) && text[end] == '\\' {
		end++
	}
	if end == at || end == len(text) || !strings.ContainsRune("nrt", rune(text[end])) {
		return 0
	}
	return end + 1 - at
}

func commandRightBoundary(text string, at int) bool {
	return at == len(text) || strings.ContainsRune(" \t'\"`)", rune(text[at])) || strings.HasPrefix(text[at:], "\\\n") || literalSpaceAt(text, at) > 0
}

func separatesCommands(c byte) bool {
	return c == ';' || c == '|' || c == '&' || c == '\n'
}

func commandSegments(text string) [][2]int {
	quoted := quoteSpans(text)
	var segments [][2]int
	start := 0
	quoteRange := 0
	for i := 0; i < len(text); i++ {
		for quoteRange < len(quoted) && i >= quoted[quoteRange][1] {
			quoteRange++
		}
		if quoteRange < len(quoted) && i >= quoted[quoteRange][0] {
			continue
		}
		if text[i] == '\n' && i > 0 && text[i-1] == '\\' {
			continue
		}
		if separatesCommands(text[i]) {
			segments = append(segments, [2]int{start, i})
			start = i + 1
		}
	}
	segments = append(segments, [2]int{start, len(text)})
	// Inside a quote, a command can start a new line or follow a separator:
	// each piece is searched once more, the pieces not overlapping.
	for _, span := range quoted {
		piece := span[0] + 1
		for i := piece; i < span[1]-1; i++ {
			n := 0
			switch {
			case separatesCommands(text[i]) || text[i] == '\r':
				n = 1
			case text[i] == '\\':
				if n = literalSpaceAt(text, i); n > 0 && text[i+n-1] == 't' {
					n = 0
				}
			}
			if n == 0 {
				continue
			}
			if piece < i {
				segments = append(segments, [2]int{piece, i})
			}
			piece = i + n
			i += n - 1
		}
		if piece < span[1]-1 {
			segments = append(segments, [2]int{piece, span[1] - 1})
		}
	}
	return segments
}

func skipValueSpace(text string, at int) int {
	for at < len(text) {
		if text[at] == ' ' || text[at] == '\t' {
			at++
			continue
		}
		if strings.HasPrefix(text[at:], "\\\n") {
			at += 2
			continue
		}
		if n := literalSpaceAt(text, at); n > 0 {
			at += n
			continue
		}
		break
	}
	return at
}

func scanValue(text string, at int, colon bool) (contextValue, bool) {
	at = skipValueSpace(text, at)
	if at >= len(text) || strings.HasPrefix(text[at:], maskMarker) || text[at] == '\n' || text[at] == '\r' || text[at] == '=' || text[at] == '>' {
		return contextValue{}, false
	}
	if text[at] == '`' {
		if !colon {
			return contextValue{}, false
		}
		return scanBacktickValue(text, at)
	}
	quoteAt := at
	for quoteAt < len(text) && text[quoteAt] == '\\' {
		quoteAt++
	}
	if slashes := quoteAt - at; quoteAt < len(text) && (text[quoteAt] == '\'' || text[quoteAt] == '"') && opensQuote(text[quoteAt], slashes) {
		return scanQuotedValue(text, quoteAt, slashes, colon)
	}
	if text[at] == '$' && at+1 < len(text) && (text[at+1] == '\'' || text[at+1] == '"') {
		quoteAt := at + 1
		end := closingQuote(text, quoteAt, 0)
		if end < 0 {
			return contextValue{}, false
		}
		return contextValue{quoteAt + 1, end, true}, end > quoteAt+1
	}
	return scanBareValue(text, at, colon)
}

func scanBacktickValue(text string, at int) (contextValue, bool) {
	end := closingQuote(text, at, 0)
	if end < 0 {
		return contextValue{}, false
	}
	value := text[at+1 : end]
	return contextValue{at + 1, end, true}, end > at+1 && !strings.ContainsAny(value, " \t") && !looksLikePath(value)
}

// scanQuotedValue reads a quoted value; backticks right inside double quotes are a value only after a colon,
// since after = or in a flag the shell runs them as command substitution.
func scanQuotedValue(text string, quoteAt, slashes int, colon bool) (contextValue, bool) {
	if colon && slashes == 0 && text[quoteAt] == '"' && quoteAt+1 < len(text) && text[quoteAt+1] == '`' {
		end := closingQuote(text, quoteAt+1, 0)
		if end > quoteAt+2 && end+1 < len(text) && text[end+1] == '"' {
			if strings.ContainsAny(text[quoteAt+2:end], " \t") || looksLikePath(text[quoteAt+2:end]) {
				return contextValue{}, false
			}
			return contextValue{quoteAt + 2, end, true}, true
		}
	}
	end := closingQuote(text, quoteAt, slashes)
	if end < 0 {
		return contextValue{}, false
	}
	// The closing mark of a nested string takes its slashes with it.
	end -= slashes
	return contextValue{quoteAt + 1, end, true}, end > quoteAt+1
}

func scanBareValue(text string, at int, colon bool) (contextValue, bool) {
	start := at
	for at < len(text) {
		c := text[at]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || strings.ContainsRune("\"'&;|)}`", rune(c)) || c == ',' && colon || strings.HasPrefix(text[at:], "\\\n") || literalSpaceAt(text, at) > 0 {
			break
		}
		at++
	}
	return contextValue{start, at, false}, at > start
}

func valueIsValue(text string, value contextValue, name, kind string, colon bool) bool {
	return valueIsValueFor(text, value, name, kind, colon, false)
}

func valueIsValueFor(text string, value contextValue, name, kind string, colon, russian bool) bool {
	v := text[value.start:value.end]
	if russian {
		if len(v) < 8 && (onlyDigits(v) || isPlainWord(v)) || shortRussianValue(v) {
			return false
		}
		if strings.HasPrefix(strings.ToLower(name), "ключ") {
			upper, lower, digit := false, false, false
			for _, c := range v {
				switch {
				case c >= 'A' && c <= 'Z':
					upper = true
				case c >= 'a' && c <= 'z':
					lower = true
				case c >= '0' && c <= '9':
					digit = true
				default:
					return false
				}
			}
			return len(v) >= 8 && upper && lower && digit
		}
	}
	if value.quoted {
		return quotedIsValue(v)
	}
	return bareIsValue(v, name, kind, colon)
}

func quotedIsValue(value string) bool {
	// A value starting with a space is the gap between two neighbouring quotes: "NAME=" .env "...".
	return value != "" && !strings.ContainsRune(" \t\r\n", rune(value[0])) && !isReference(value) && !isPlaceholder(value) && !strings.Contains(value, maskMarker)
}

func looksLikePath(value string) bool {
	return strings.HasPrefix(value, "/") || strings.HasPrefix(value, `\`) || strings.HasPrefix(value, "~/") || strings.HasPrefix(value, "./") || strings.HasPrefix(value, "../") || strings.HasPrefix(value, ".\\") ||
		len(value) >= 3 && ((value[0] >= 'A' && value[0] <= 'Z') || (value[0] >= 'a' && value[0] <= 'z')) && value[1] == ':' && (value[2] == '/' || value[2] == '\\')
}

func bareIsValue(value, name, kind string, colon bool) bool {
	// A lone bracket opens an array or an object; the JSON rules look inside.
	if value == "" || value == "[" || value == "{" || isReference(value) || isPlaceholder(value) || strings.Contains(value, maskMarker) || strings.ContainsAny(value, "('") || equalSecretName(value, name) {
		return false
	}
	if strings.Contains(value, ".") {
		identifier := true
		for i := 0; i < len(value); i++ {
			if !isLetter(value[i]) && value[i] != '.' {
				identifier = false
				break
			}
		}
		if identifier {
			return false
		}
	}
	if kind == "token" {
		if len(value) < 8 && (colon || onlyDigits(value)) {
			return false
		}
	}
	return true
}

const (
	maskMarker     = "[скрыто:"
	maskMarkerSpan = 64 // the longest marker fits: a kind is a short word

	maxQuoteSlashes = 31
)

func withinMaskMarker(text string, at int) bool {
	if at < 0 || at > len(text) {
		return false
	}
	start := max(at-len(maskMarker), 0)
	open := strings.LastIndex(text[start:at], maskMarker)
	if open < 0 {
		return false
	}
	open += start
	close := strings.IndexByte(text[open:min(open+maskMarkerSpan, len(text))], ']')
	return close >= 0 && open+close >= at
}

func isReference(value string) bool {
	return len(value) > 1 && value[0] == '$' && (onlyDigits(value[1:]) || value == "$@" || value == "$*") || strings.HasPrefix(value, "${") || strings.HasPrefix(value, "$(") || strings.HasPrefix(value, "`") || len(value) > 1 && value[0] == '$' && ((value[1] >= 'A' && value[1] <= 'Z') || (value[1] >= 'a' && value[1] <= 'z') || value[1] == '_') || strings.HasPrefix(value, `\"$`)
}

func equalSecretName(value, name string) bool {
	clean := func(s string) string {
		s = strings.TrimLeft(s, "-")
		return strings.NewReplacer("-", "_", ".", "_").Replace(strings.ToLower(s))
	}
	return name != "" && clean(value) == clean(name)
}

var placeholderWords = map[string]bool{"%s": true, "%v": true, "string": true, "str": true, "bool": true, "int": true, "true": true, "false": true, "null": true, "nil": true, "none": true, "undefined": true, "required": true, "optional": true, "yes": true, "no": true}

func isPlaceholder(value string) bool {
	if placeholderWords[strings.ToLower(value)] {
		return true
	}
	return len(value) > 1 && (value[0] == '<' && value[len(value)-1] == '>' || value[0] == '[' && value[len(value)-1] == ']' || value[0] == '{' && value[len(value)-1] == '}')
}

func flagValueAllowed(value string) bool {
	return value != "" && value[0] != '-' && value[0] != '<' && value[0] != '>' && value[0] < 0x80
}

func hasHorizontalSpaceAt(text string, at int) bool {
	return at < len(text) && (text[at] == ' ' || text[at] == '\t')
}

// valueIsStructure: what follows a name is an object, an array or a group with
// a name inside ({password: x}, {note: x}, '{"token":"x"}'), or the next secret
// name with its own value after a space (auth: password: x). The names inside
// get their own match. {a:b}, {a=b} and token:x hold no name: they are values.
func valueIsStructure(text string, value contextValue) bool {
	v := text[value.start:value.end]
	if v == "" {
		return false
	}
	if strings.ContainsRune("{[(", rune(v[0])) {
		return holdsName(text, value.start+1, value.end)
	}
	if value.quoted || v[len(v)-1] != ':' {
		return false
	}
	name := v[:len(v)-1]
	// A trailing digit makes a word (Secret1), not the next name.
	if _, secret := secretName(name); !secret || !onlyNameBytes(name) || name[len(name)-1] >= '0' && name[len(name)-1] <= '9' {
		return false
	}
	at := value.end
	for at < len(text) && (text[at] == ' ' || text[at] == '\t') {
		at++
	}
	return at > value.end && at < len(text) && text[at] != '\n' && text[at] != '\r'
}

// holdsName: a word in text[start:end] is a name with a delimiter: a secret
// name before : or =, or any name before ": " as in YAML and JavaScript objects.
func holdsName(text string, start, end int) bool {
	for i := start; i < end; i++ {
		if !isLetter(text[i]) || i > 0 && isNameByte(text[i-1]) {
			continue
		}
		e := i
		for e < end && isNameByte(text[e]) {
			e++
		}
		name := text[i:e]
		for e < len(text) && text[e] == '\\' {
			e++
		}
		if e < len(text) && (text[e] == '"' || text[e] == '\'') {
			e++
		}
		if e >= len(text) {
			return false
		}
		if _, secret := secretName(name); secret && (text[e] == ':' || text[e] == '=') {
			return true
		}
		if text[e] == ':' && e+1 < len(text) && (text[e+1] == ' ' || text[e+1] == '\t') {
			return true
		}
		i = e - 1
	}
	return false
}

func onlyNameBytes(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isNameByte(s[i]) {
			return false
		}
	}
	return s != ""
}

// plainValueFor: the value of this name is no secret. A name exactly pwd with
// a path (/a/b, ~/a) is the working directory. The auth and credentials names
// often hold a mode, a profile or a file: a plain word (same-origin, oauth2,
// basic) or a path stays; a value looking like a token is hidden.
func plainValueFor(name, value string) bool {
	if strings.EqualFold(name, "pwd") {
		return isPlainPath(value)
	}
	n := strings.TrimRight(strings.ToLower(name), "0123456789")
	return authName(n) && (isPlainPath(value) || isPlainWord(value))
}

// isPlainPath: /a/b, ~/a or ./a, every part a plain word: /Bx4Tq9Wz is no path.
func isPlainPath(value string) bool {
	var rest string
	switch {
	case strings.HasPrefix(value, "~/"), strings.HasPrefix(value, "./"):
		rest = value[2:]
	case strings.HasPrefix(value, "/"):
		rest = value[1:]
	default:
		return false
	}
	for part := range strings.SplitSeq(rest, "/") {
		if part != "" && !isPlainWord(part) && !isTempDirectoryComponent(part) {
			return false
		}
	}
	return true
}

// isTempDirectoryComponent recognizes the letters-plus-number suffix used by
// temporary test directories without treating arbitrary tokens as paths.
func isTempDirectoryComponent(part string) bool {
	digits := len(part)
	for digits > 0 && part[digits-1] >= '0' && part[digits-1] <= '9' {
		digits--
	}
	if digits < 24 || len(part)-digits < 4 {
		return false
	}
	for i := 0; i < digits; i++ {
		if !(part[i] >= 'A' && part[i] <= 'Z' || part[i] >= 'a' && part[i] <= 'z') {
			return false
		}
	}
	return true
}

// isPlainWord: letters, digits, -, _ and . that do not look like a token. A
// token mixes upper, lower case and digits, turns from lower to upper case
// inside a word (base64 such as dXNl; OAuth and NTLM are words), or holds a
// run of 12 hex characters, 12 letters and digits mixed, or 16 letters.
func isPlainWord(value string) bool {
	upper, lower, digit, ok := wordClasses(value)
	if !ok || upper && lower && digit {
		return false
	}
	for _, run := range strings.FieldsFunc(value, func(r rune) bool { return r == '-' || r == '_' || r == '.' }) {
		if len(run) >= 16 || len(run) >= 12 && (isHex(run) || strings.ContainsAny(run, "0123456789") && !onlyDigits(run)) {
			return false
		}
	}
	return true
}

// wordClasses reports the character classes of a word; ok is false for an empty
// word, another character, or a turn from lower to upper case.
func wordClasses(value string) (upper, lower, digit, ok bool) {
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c >= 'A' && c <= 'Z':
			upper = true
			if i > 0 && value[i-1] >= 'a' && value[i-1] <= 'z' {
				return upper, lower, digit, false
			}
		case c >= 'a' && c <= 'z':
			lower = true
		case c >= '0' && c <= '9':
			digit = true
		case c != '-' && c != '_' && c != '.':
			return upper, lower, digit, false
		}
	}
	return upper, lower, digit, value != ""
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		if !(s[i] >= '0' && s[i] <= '9' || s[i] >= 'a' && s[i] <= 'f' || s[i] >= 'A' && s[i] <= 'F') {
			return false
		}
	}
	return true
}

func secretName(name string) (string, bool) {
	n := strings.ToLower(name)
	for len(n) > 0 && n[len(n)-1] >= '0' && n[len(n)-1] <= '9' {
		n = n[:len(n)-1]
	}
	for _, suffix := range [...]string{"password", "passwd", "passphrase"} {
		if strings.HasSuffix(n, suffix) {
			return "password", true
		}
	}
	if strings.HasSuffix(n, "pwd") && name != "PWD" && name != "OLDPWD" {
		return "password", true
	}
	if authName(n) {
		return "token", true
	}
	if n == "pass" || strings.HasSuffix(n, "_pass") || strings.HasSuffix(n, "-pass") {
		return "password", true
	}
	for _, suffix := range [...]string{"token", "secret", "api_key", "api-key", "apikey", "access_key", "private_key"} {
		if strings.HasSuffix(n, suffix) {
			return "token", true
		}
	}
	if strings.Contains(n, "secret") && strings.HasSuffix(n, "key") {
		return "token", true
	}
	return "", false
}

func authName(name string) bool {
	return name == "auth" || name == "credentials" || strings.HasSuffix(name, "_auth") || strings.HasSuffix(name, "-auth") || strings.HasSuffix(name, "_credentials") || strings.HasSuffix(name, "-credentials")
}

func replaceMatches(text string, indices [][]int, kind string, m *masking) string {
	if len(indices) == 0 {
		return text
	}
	spans := make([]contextSpan, 0, len(indices))
	for _, index := range indices {
		spans = append(spans, contextSpan{index[0], index[1], kind})
	}
	return replaceSpans(text, spans, m)
}

func replaceSpans(text string, spans []contextSpan, m *masking) string {
	if len(spans) == 0 {
		return text
	}
	var out strings.Builder
	last := 0
	for _, span := range spans {
		out.WriteString(text[last:span.start])
		last = span.end
		m.found[span.kind]++
		if m.tagger != nil && m.isPlaceholder(text[span.start:span.end]) {
			// A rule that reads a marker as a value hides what is hidden already.
			out.WriteString(text[span.start:span.end])
			continue
		}
		out.WriteString(maskMarker)
		out.WriteString(span.kind)
		if m.tagger != nil {
			out.WriteString(m.ph.value)
			out.WriteString(strconv.Itoa(len(m.values)))
			m.values = append(m.values, m.original(text[span.start:span.end]))
		}
		out.WriteByte(']')
		for i := span.start; i < span.end; i++ {
			if text[i] == '\r' && i+1 < span.end && text[i+1] == '\n' {
				out.WriteByte('\r')
			} else if text[i] == '\n' {
				out.WriteByte('\n')
			}
		}
	}
	out.WriteString(text[last:])
	return out.String()
}

func findTokenMatches(text string, p pattern, scan *scanIndex) ([][]int, *scanIndex) {
	var accepted [][]int
	var bodyEnds [4]bodyEndCache
	heads := prefixHeads(p.variants)
	for offset := 0; offset < len(text); {
		offset = nextPrefixHead(text, offset, heads)
		if offset < 0 {
			break
		}
		variant, matched := matchingPrefix(text, offset, p.variants)
		if !matched {
			offset++
			continue
		}
		body := offset + len(variant.prefix)
		end := bodyEnd(text, body, variant.body, &bodyEnds)
		if end-body < variant.minLength-len(variant.prefix) {
			offset++
			continue
		}
		if scan == nil {
			scan = &scanIndex{}
		}
		if scan.runs == nil {
			scan.runs = newRunIndex(text)
		}
		if acceptsToken(text, offset, body, end, p, scan.runs) {
			accepted = append(accepted, []int{offset, end})
			offset = end
		} else {
			offset++
		}
	}
	return accepted, scan
}

// prefixHead is the start of a variant prefix and its next place in the text
// at or after the offset last asked; the search for each runs over the text once.
type prefixHead struct {
	head string
	at   int // -1: not searched yet; len(text): none left
}

func prefixHeads(variants []tokenVariant) []prefixHead {
	var heads []prefixHead
	for _, variant := range variants {
		head := variant.prefix[:min(3, len(variant.prefix))]
		known := false
		for _, h := range heads {
			known = known || h.head == head
		}
		if !known {
			heads = append(heads, prefixHead{head, -1})
		}
	}
	return heads
}

// nextPrefixHead returns the first place at or after offset where a variant
// prefix can start, or -1.
func nextPrefixHead(text string, offset int, heads []prefixHead) int {
	next := -1
	for i := range heads {
		h := &heads[i]
		if h.at < offset {
			h.at = len(text)
			if at := strings.Index(text[offset:], h.head); at >= 0 {
				h.at = offset + at
			}
		}
		if h.at < len(text) && (next < 0 || h.at < next) {
			next = h.at
		}
	}
	return next
}

func matchingPrefix(text string, start int, variants []tokenVariant) (tokenVariant, bool) {
	for _, variant := range variants {
		if strings.HasPrefix(text[start:], variant.prefix) {
			return variant, true
		}
	}
	return tokenVariant{}, false
}

func acceptsToken(text string, start, body, end int, p pattern, runs *runIndex) bool {
	if p.acceptance == acceptGenericSk {
		if runs.has(body, end, genericAnyRun) {
			return true
		}
		return (boundaryBefore(text, start) || start > 0 && text[start-1] == '_') && runs.hasDigit(start, end)
	}
	if p.acceptance == acceptAlsoStandingAlone && standsAlone(text, start, end) {
		return true
	}
	return runs.hasDigit(start, end) && (boundaryBefore(text, start) || runs.has(start, end, 16))
}

// standsAlone: nothing joins the token to a longer one. Unlike boundaryBefore,
// - and _ do not count as an edge: they make a longer name, or a real key may
// start inside this match and its body must not be left behind the cut.
func standsAlone(text string, start, end int) bool {
	return boundaryBefore(text, start) && (start == 0 || !isJoiner(text[start-1])) && (end == len(text) || !isJoiner(text[end]))
}

func isJoiner(c byte) bool { return c == '-' || c == '_' }

type scanIndex struct {
	runs *runIndex
}

type bodyEndCache struct {
	start, end int
	valid      bool
}

func bodyEnd(text string, start int, class bodyClass, caches *[4]bodyEndCache) int {
	cached := &caches[class]
	if cached.valid && start >= cached.start && start < cached.end {
		return cached.end
	}
	end := start
	for end < len(text) && bodyContains(class, text[end]) {
		end++
	}
	if !cached.valid || start >= cached.start {
		*cached = bodyEndCache{start: start, end: end, valid: true}
	}
	return end
}

func bodyContains(class bodyClass, c byte) bool {
	if isAlphaNum(c) {
		return true
	}
	switch class {
	case alphaUnderscore:
		return c == '_'
	case alphaDash:
		return c == '-'
	case tokenChars:
		return c == '_' || c == '-'
	default:
		return false
	}
}

type runIndex struct {
	starts, ends    []int
	letters, digits []int
	next16, next20  []int
}

func newRunIndex(text string) *runIndex {
	r := &runIndex{letters: make([]int, len(text)+1), digits: make([]int, len(text)+1)}
	for i := 0; i < len(text); i++ {
		c := text[i]
		r.letters[i+1], r.digits[i+1] = r.letters[i], r.digits[i]
		if isLetter(c) {
			r.letters[i+1]++
		}
		if c >= '0' && c <= '9' {
			r.digits[i+1]++
		}
	}
	for start := 0; start < len(text); {
		if !isAlphaNum(text[start]) {
			start++
			continue
		}
		end := start
		for end < len(text) && isAlphaNum(text[end]) {
			end++
		}
		r.starts = append(r.starts, start)
		r.ends = append(r.ends, end)
		start = end
	}
	r.next16, r.next20 = make([]int, len(r.ends)+1), make([]int, len(r.ends)+1)
	r.next16[len(r.ends)], r.next20[len(r.ends)] = len(r.ends), len(r.ends)
	for i := len(r.ends) - 1; i >= 0; i-- {
		good := func(n int) bool {
			return r.ends[i]-r.starts[i] >= n && r.letters[r.ends[i]] > r.letters[r.starts[i]] && r.digits[r.ends[i]] > r.digits[r.starts[i]]
		}
		r.next16[i], r.next20[i] = r.next16[i+1], r.next20[i+1]
		if good(16) {
			r.next16[i] = i
		}
		if good(20) {
			r.next20[i] = i
		}
	}
	return r
}

func (r *runIndex) hasDigit(start, end int) bool {
	return r.digits[end] > r.digits[start]
}

func (r *runIndex) has(start, end, minimum int) bool {
	i := sort.Search(len(r.ends), func(i int) bool { return r.ends[i] >= start+minimum })
	if i == len(r.ends) {
		return false
	}
	if r.hasRunPart(i, start, end, minimum) {
		return true
	}
	if minimum >= 20 {
		i = r.next20[i+1]
	} else {
		i = r.next16[i+1]
	}
	if i < len(r.ends) && r.starts[i] >= start && r.ends[i] <= end {
		return true
	}
	last := sort.Search(len(r.starts), func(i int) bool { return r.starts[i] > end }) - 1
	return last >= 0 && last < len(r.ends) && r.hasRunPart(last, start, end, minimum)
}

func (r *runIndex) hasRunPart(i, start, end, minimum int) bool {
	lo, hi := max(start, r.starts[i]), min(end, r.ends[i])
	return hi-lo >= minimum && r.letters[hi] > r.letters[lo] && r.digits[hi] > r.digits[lo]
}

// genericAnyRun is the random run that lets a generic key be masked after any
// neighbour: the shortest generic body (20) is a single run of this length.
const genericAnyRun = 20

func isAlphaNum(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
}

func isLetter(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

func boundaryBefore(text string, index int) bool {
	if index == 0 {
		return true
	}
	c := text[index-1]
	return !(isLetter(c) || c >= '0' && c <= '9') || escapeBefore(text, index)
}

func escapeBefore(text string, index int) bool {
	start := max(index-32, 0)
	return escapeRE.MatchString(text[start:index])
}

// notSecretHere keeps forms of ordinary output that look like a name and a value:
// test results (PASS: go, pass=0), a message of the passwd tool, a file path before
// a colon. A value mixing letters and digits after PASS: stays hidden: test words
// and status codes do not look like that.
func notSecretHere(text string, at int, name, delimiter, value string) bool {
	if delimiter == ":" && startsFilePath(text, at) {
		return true
	}
	switch {
	case name == "PASS" && delimiter == ":":
		return !strings.ContainsAny(value, "0123456789") || onlyDigits(value) && len(value) < 8
	case strings.EqualFold(name, "pass"):
		return delimiter == "=" && onlyDigits(value) && len(value) < 8
	case strings.EqualFold(name, "passwd"):
		return delimiter == ":" && value == "password"
	}
	return false
}

// startsFilePath: the word ending at `at` is an absolute or relative path. The look
// back is bounded, a path is short and many names must stay linear.
func startsFilePath(text string, at int) bool {
	if at == 0 || text[at-1] != '/' {
		return false
	}
	start := at - 1
	for start > 0 && at-start < 256 && !strings.ContainsRune(" \t\r\n'\"", rune(text[start-1])) {
		start--
	}
	word := text[start:at]
	return word[0] == '/' || strings.HasPrefix(word, "./") || strings.HasPrefix(word, "../") || strings.HasPrefix(word, "~/")
}

// hasFlagSpaceAt: a flag is followed by a space or a line continuation.
func hasFlagSpaceAt(text string, at int) bool {
	return hasHorizontalSpaceAt(text, at) || strings.HasPrefix(text[at:], "\\\n") || literalSpaceAt(text, at) > 0
}

func curlMatches(text string, segments [][2]int) []contextMatch {
	var matches []contextMatch
	for _, segment := range segments {
		part := text[segment[0]:segment[1]]
		command, ok := findCommandWord(part, "curl", false)
		if !ok {
			continue
		}
		words := wordsAfter(part, command.end)
		for {
			start, end, ok := words.next()
			if !ok {
				break
			}
			valueAt, found := curlUserValue(part, start, end, words)
			if !found {
				continue
			}
			if password, ok := curlPassword(part, valueAt); ok {
				matches = append(matches, contextMatch{segment[0] + password.start, segment[0] + password.end, "password"})
			}
		}
	}
	return matches
}

func curlUserValue(text string, start, end int, words *shellWords) (int, bool) {
	token := text[start:end]
	if strings.HasPrefix(token, "--user=") {
		return start + len("--user="), true
	}
	if token == "--user" {
		value, _, ok := words.next()
		return value, ok
	}
	if !strings.HasPrefix(token, "-") || strings.HasPrefix(token, "--") {
		return 0, false
	}
	body := token[1:]
	u := strings.IndexByte(body, 'u')
	if u < 0 || !onlyLetters(body[:u]) {
		return 0, false
	}
	after := start + 1 + u + 1
	if after < end && text[after] == '=' {
		return after + 1, true
	}
	if after < end {
		return after, true
	}
	value, _, ok := words.next()
	return value, ok
}

// curlPassword finds the part after the first colon of user:password, in one
// value or split by quotes: admin:'x' and 'admin':'x'.
func curlPassword(text string, at int) (contextValue, bool) {
	value, ok := scanValue(text, at, false)
	if !ok || strings.Contains(text[value.start:value.end], maskMarker) {
		return contextValue{}, false
	}
	password := contextValue{}
	colon := strings.IndexByte(text[value.start:value.end], ':')
	switch {
	case colon >= 0 && value.start+colon+1 < value.end:
		passwordAt := value.start + colon + 1
		if text[passwordAt] == '"' || text[passwordAt] == '\\' {
			password, ok = scanValue(text, passwordAt, false)
		} else {
			password = contextValue{passwordAt, value.end, value.quoted}
		}
	case colon >= 0 && !value.quoted && value.end < len(text) && (text[value.end] == '\'' || text[value.end] == '"'):
		password, ok = scanValue(text, value.end, false)
	case colon < 0 && value.quoted:
		after := value.end
		for after < len(text) && text[after] == '\\' {
			after++
		}
		if after+1 >= len(text) || text[after+1] != ':' {
			return contextValue{}, false
		}
		password, ok = scanValue(text, after+2, false)
	default:
		return contextValue{}, false
	}
	return password, ok && valueIsValue(text, password, "", "password", false)
}

func toolPasswordMatches(text string, segments [][2]int, groups anchorGroup) []contextMatch {
	var matches []contextMatch
	for _, segment := range segments {
		part := text[segment[0]:segment[1]]
		if groups&anchorSshpass != 0 {
			sshpassMatches(part, segment[0], &matches)
		}
		if groups&anchorMysql != 0 {
			mysqlMatches(part, "mysql", segment[0], &matches)
		}
		if groups&anchorMariadb != 0 {
			mysqlMatches(part, "mariadb", segment[0], &matches)
		}
		if groups&anchorGh != 0 {
			ghTokenMatches(part, segment[0], &matches)
		}
		if groups&anchorRedis != 0 {
			optionPasswordMatches(part, segment[0], "redis-cli", "-a", &matches)
		}
		if groups&anchorMongo != 0 {
			optionPasswordMatches(part, segment[0], "mongo", "-p", &matches)
		}
		if groups&anchorDocker != 0 {
			dockerPasswordMatches(part, segment[0], &matches)
		}
		if groups&anchorHtpasswd != 0 {
			htpasswdMatches(part, segment[0], &matches)
		}
		if groups&anchorSudo != 0 {
			sudoStdinMatches(text, segment, &matches)
		}
	}
	return matches
}

// sudoStdinMatches hides the word echo hands to sudo -S, which reads the
// password from its input: echo VALUE | sudo -S cmd. Echo is the command right
// before the pipe, with no command separator between them.
func sudoStdinMatches(text string, segment [2]int, matches *[]contextMatch) {
	part := text[segment[0]:segment[1]]
	command, ok := findCommandWord(part, "sudo", false)
	if !ok || !sudoReadsStdin(part, command.end) {
		return
	}
	pipe := skipJSONSpaceBack(text, segment[0]+command.start) - 1
	if pipe < 0 || text[pipe] != '|' || pipe > 0 && text[pipe-1] == '|' {
		return
	}
	from := max(pipe-1024, 0)
	for i := pipe - 1; i >= from; i-- {
		if strings.ContainsRune(";&|\n\r", rune(text[i])) || i > 0 && text[i-1] == '\\' && (text[i] == 'n' || text[i] == 'r') {
			from = i + 1
			break
		}
	}
	command, ok = findCommandWord(text[from:pipe], "echo", false)
	if !ok {
		return
	}
	echo := text[from:pipe]
	words := wordsAfter(echo, command.end)
	for {
		start, end, ok := words.next()
		if !ok {
			return
		}
		if !strings.HasPrefix(echo[start:end], "-") {
			value, ok := scanValue(echo, start, false)
			if ok && valueIsValue(echo, value, "", "password", false) {
				*matches = append(*matches, contextMatch{from + value.start, from + value.end, "password"})
			}
			return
		}
	}
}

// unquoteWord is a word of a shell command as the program gets it; one with an expansion stays as written.
func unquoteWord(word string) string {
	if !strings.ContainsAny(word, `'"\`) {
		return word
	}
	value := word
	for w, err := range syntax.NewParser().WordsSeq(strings.NewReader(word)) {
		if err != nil { //nolint:silent-error-handling // A word cut in the middle of quotes has no other value than its text.
			return word
		}
		if text, literal := shellcmd.WordValue(w); literal {
			value = text
		}
		break
	}
	return value
}

// sudoReadsStdin: the options of sudo, before its command, hold -S or --stdin, whichever way escaped blanks are read.
func sudoReadsStdin(part string, at int) bool {
	for _, escapes := range []bool{false, true} {
		words := wordsAfter(part, at)
		words.escapes = escapes
		var args []string
		for {
			start, end, ok := words.next()
			if !ok {
				break
			}
			args = append(args, unquoteWord(part[start:end])) // '-S' is -S for sudo
		}
		options, _ := shellcmd.WrapperOptions("sudo", args)
		if slices.ContainsFunc(options, func(option shellcmd.WrapperOption) bool {
			return option.Name == "-S" || option.Name == "--stdin"
		}) {
			return true
		}
	}
	return false
}

func ghTokenMatches(part string, offset int, matches *[]contextMatch) {
	command, ok := findCommandWord(part, "gh", false)
	if !ok {
		return
	}
	words := wordsAfter(part, command.end)
	for {
		start, end, ok := words.next()
		if !ok {
			return
		}
		if part[start:end] != "--with-token" {
			continue
		}
		marker, _, ok := words.next()
		if !ok || marker+3 > len(part) || part[marker:marker+3] != "<<<" {
			return
		}
		valueAt, _, ok := words.next()
		if ok {
			addToolPassword(part, offset, valueAt, matches)
		}
		return
	}
}

func dockerPasswordMatches(part string, offset int, matches *[]contextMatch) {
	command, ok := findCommandWord(part, "docker", false)
	if !ok {
		return
	}
	words := wordsAfter(part, command.end)
	start, _, ok := words.next()
	if !ok || part[start:words.at] != "login" {
		return
	}
	optionPasswordMatches(part[words.at:], offset+words.at, "", "-p", matches)
}

func htpasswdMatches(part string, offset int, matches *[]contextMatch) {
	command, ok := findCommandWord(part, "htpasswd", false)
	if !ok {
		return
	}
	words := wordsAfter(part, command.end)
	for {
		start, end, ok := words.next()
		if !ok {
			return
		}
		token := part[start:end]
		if token != "-b" {
			continue
		}
		_, _, ok = words.next() // file
		if !ok {
			return
		}
		_, _, ok = words.next() // user
		if !ok {
			return
		}
		valueAt, _, ok := words.next()
		if ok {
			addToolPassword(part, offset, valueAt, matches)
		}
		return
	}
}

func optionPasswordMatches(part string, offset int, tool, option string, matches *[]contextMatch) {
	commandEnd := 0
	if tool != "" {
		command, ok := findCommandWord(part, tool, false)
		if !ok {
			return
		}
		commandEnd = command.end
	}
	words := wordsAfter(part, commandEnd)
	for {
		start, end, ok := words.next()
		if !ok {
			return
		}
		token := part[start:end]
		if token == option {
			if valueAt, _, ok := words.next(); ok {
				addToolPassword(part, offset, valueAt, matches)
			}
			return
		}
		if strings.HasPrefix(token, option) && len(token) > len(option) {
			addToolPassword(part, offset, start+len(option), matches)
			return
		}
	}
}

func curlExtraMatches(text string, segments [][2]int) []contextMatch {
	var matches []contextMatch
	for _, segment := range segments {
		part := text[segment[0]:segment[1]]
		command, ok := findCommandWord(part, "curl", false)
		if !ok {
			continue
		}
		words := wordsAfter(part, command.end)
		for {
			start, end, ok := words.next()
			if !ok {
				break
			}
			token := part[start:end]
			at, valueEnd, mode, ok := curlExtraValue(token, start, &words)
			if !ok {
				continue
			}
			if mode == 'h' {
				matches = append(matches, curlHeaderOptionMatches(part, segment[0], at, valueEnd)...)
				continue
			}
			value, valid := scanValue(part, at, false)
			if !valid {
				continue
			}
			if mode == 'b' {
				cookie := part[value.start:value.end]
				if !strings.Contains(cookie, "=") || strings.Contains(cookie, "/") {
					continue
				}
				matches = append(matches, cookieOptionMatches(part, segment[0], value)...)
				continue
			}
			if valueIsValue(part, value, "token", "token", false) {
				matches = append(matches, contextMatch{segment[0] + value.start, segment[0] + value.end, "token"})
			}
		}
	}
	return matches
}

func curlHeaderOptionMatches(part string, offset, at, end int) []contextMatch {
	if end == 0 {
		header, ok := scanValue(part, at, false)
		if !ok {
			return nil
		}
		end = header.end
	}
	return cookieHeaderMatches(part, offset, at, end)
}

func curlExtraValue(token string, start int, words **shellWords) (int, int, byte, bool) {
	switch {
	case token == "--oauth2-bearer" || token == "-b" || token == "--cookie":
		at, end, ok := (*words).next()
		if token == "-b" || token == "--cookie" {
			return at, end, 'b', ok
		}
		return at, end, 't', ok
	case strings.HasPrefix(token, "--oauth2-bearer="):
		return start + len("--oauth2-bearer="), 0, 't', true
	case strings.HasPrefix(token, "-b") && len(token) > 2:
		return start + 2, 0, 'b', true
	case strings.HasPrefix(token, "--cookie="):
		return start + len("--cookie="), 0, 'b', true
	case token == "-H" || token == "--header":
		at, end, ok := (*words).next()
		return at, end, 'h', ok
	case strings.HasPrefix(token, "-H") && len(token) > 2:
		return start + 2, 0, 'h', true
	case strings.HasPrefix(token, "--header="):
		return start + len("--header="), 0, 'h', true
	default:
		return 0, 0, 0, false
	}
}

func cookieHeaderMatches(part string, offset, start, end int) []contextMatch {
	value := part[start:end]
	colon := strings.IndexByte(value, ':')
	if colon < 0 || !strings.EqualFold(strings.Trim(value[:colon], " \t\r\n'\"`"), "Cookie") {
		return nil
	}
	eq := strings.IndexByte(value[colon+1:], '=')
	if eq < 0 {
		return nil
	}
	at := start + colon + 1
	endAt := end
	if endAt > at && (part[endAt-1] == '\'' || part[endAt-1] == '"') {
		endAt--
	}
	return cookiePairMatches(part, offset, at, endAt)
}

// cookieOptionMatches masks the cookie pairs of a curl -b value whose values pass the same check as other
// option values.
func cookieOptionMatches(part string, offset int, value contextValue) []contextMatch {
	var matches []contextMatch
	for _, m := range cookiePairMatches(part, 0, value.start, value.end) {
		if valueIsValue(part, contextValue{start: m.start, end: m.end, quoted: value.quoted}, "token", "token", false) {
			matches = append(matches, contextMatch{offset + m.start, offset + m.end, "token"})
		}
	}
	return matches
}

// cookiePairMatches masks the value of each name=value pair of a cookie string part[start:end], and a whole
// piece between ';' that has no '='. A value that is only a shell reference ($NAME, ${…}, $(…), `…`) is not a
// secret in the text and stays; a reference with ';' inside does not split the pair.
func cookiePairMatches(part string, offset, start, end int) []contextMatch {
	if !strings.Contains(part[start:end], "=") {
		return nil
	}
	var matches []contextMatch
	for at := start; at < end; {
		valueStart := at
		for valueStart < end && (part[valueStart] == ' ' || part[valueStart] == '\t') {
			valueStart++
		}
		semi := strings.IndexByte(part[valueStart:end], ';')
		if eq := strings.IndexByte(part[valueStart:end], '='); eq >= 0 && (semi < 0 || eq < semi) {
			valueStart += eq + 1
			for valueStart < end && (part[valueStart] == ' ' || part[valueStart] == '\t') {
				valueStart++
			}
		}
		ref := shellReferenceLen(part[valueStart:end])
		valueEnd := valueStart + ref
		next := end
		if semi := strings.IndexByte(part[valueEnd:end], ';'); semi >= 0 {
			next = valueEnd + semi
		}
		if ref == 0 || strings.TrimRight(part[valueEnd:next], " \t") != "" {
			if valueStart < next {
				matches = append(matches, contextMatch{offset + valueStart, offset + next, "token"})
			}
		}
		at = next + 1
	}
	return matches
}

// shellReferenceLen is the length of the shell reference at the start of value ($NAME, $1, ${…}, $(…), `…`), or
// 0 when value does not start with a complete one.
func shellReferenceLen(value string) int {
	if strings.HasPrefix(value, "`") {
		if i := strings.IndexByte(value[1:], '`'); i >= 0 {
			return i + 2
		}
		return 0
	}
	if len(value) < 2 || value[0] != '$' {
		return 0
	}
	switch c := value[1]; {
	case c == '{' || c == '(':
		closer := byte('}')
		if c == '(' {
			closer = ')'
		}
		depth := 0
		for i := 1; i < len(value); i++ {
			switch value[i] {
			case c:
				depth++
			case closer:
				depth--
				if depth == 0 {
					return i + 1
				}
			}
		}
		return 0
	case c >= '0' && c <= '9':
		return 2
	case c == '_' || isAlphaNum(c):
		i := 2
		for i < len(value) && (value[i] == '_' || isAlphaNum(value[i])) {
			i++
		}
		return i
	}
	return 0
}

func mysqlMatches(part, tool string, offset int, matches *[]contextMatch) {
	command, ok := findCommandWord(part, tool, true)
	if !ok {
		return
	}
	words := wordsAfter(part, command.end)
	for {
		start, end, ok := words.next()
		if !ok {
			return
		}
		if strings.HasPrefix(part[start:end], "-p") && end-start > 2 {
			addToolPassword(part, offset, start+2, matches)
		}
	}
}

func sshpassMatches(part string, offset int, matches *[]contextMatch) {
	command, ok := findCommandWord(part, "sshpass", false)
	if !ok {
		return
	}
	words := wordsAfter(part, command.end)
	for {
		start, end, ok := words.next()
		if !ok || !strings.HasPrefix(part[start:end], "-") {
			return
		}
		token := part[start:end]
		switch {
		case token == "-p":
			if valueAt, _, ok := words.next(); ok {
				addToolPassword(part, offset, valueAt, matches)
			}
			return
		case strings.HasPrefix(token, "-p"):
			addToolPassword(part, offset, start+2, matches)
			return
		case token == "-f" || token == "-d" || token == "-P":
			words.next()
		}
	}
}

// quoteSpans lists closed quotes from left to right, so a quote inside another is
// data. A quote without a pair is an ordinary character. Each form is searched to
// the end of the text at most once.
func quoteSpans(text string) [][2]int {
	type quoteForm struct {
		quote   byte
		slashes int
	}
	var spans [][2]int
	unclosed := map[quoteForm]bool{}
	for i := 0; i < len(text); i++ {
		if text[i] != '\'' && text[i] != '"' && text[i] != '`' {
			continue
		}
		start := i
		for start > 0 && text[start-1] == '\\' {
			start--
		}
		form := quoteForm{text[i], i - start}
		if !opensQuote(text[i], form.slashes) || unclosed[form] {
			continue
		}
		end := closingQuote(text, i, form.slashes)
		if end < 0 {
			unclosed[form] = true
			continue
		}
		spans = append(spans, [2]int{start, end + 1})
		i = end
	}
	return spans
}

// opensQuote: a backslash before an apostrophe only escapes it; before a double
// quote backslashes are the quote of a string nested in a string. The limit keeps
// the number of quote forms, each searched once, small.
func opensQuote(quote byte, slashes int) bool {
	if quote != '"' {
		return slashes == 0
	}
	return slashes <= maxQuoteSlashes
}

// closingQuote returns the index of the quote closing the one at quoteAt, or -1.
// Apostrophes have no escapes. A double quote at its nesting level closes with an
// even number of escaped backslashes before it: each such backslash takes
// slashes+1 characters, and an odd one would escape the quote itself.
func closingQuote(text string, quoteAt, slashes int) int {
	quote := text[quoteAt]
	for i := quoteAt + 1; i < len(text); i++ {
		if text[i] != quote {
			continue
		}
		if quote != '"' {
			return i
		}
		count := 0
		for i-count-1 > quoteAt && text[i-count-1] == '\\' {
			count++
		}
		extra := count - slashes
		if extra >= 0 && extra%(slashes+1) == 0 && extra/(slashes+1)%2 == 0 {
			return i
		}
	}
	return -1
}

// shellWords walks the words after a command. Quotes are counted from the end of
// the command word: a command inside a quote ends at that quote's closing mark,
// which then has no pair and is an ordinary character.
type shellWords struct {
	text   string
	at     int
	base   int
	quotes [][2]int
	// escapes: an escaped blank is a part of the word, as in a command. Without it the blank ends the word: %q output
	// escapes the blanks between words too.
	escapes bool
}

func wordsAfter(text string, at int) *shellWords {
	return &shellWords{text: text, at: at, base: at, quotes: quoteSpans(text[at:])}
}

func (w *shellWords) next() (int, int, bool) {
	text, at := w.text, w.at
	for at < len(text) {
		if text[at] == ' ' || text[at] == '\t' || text[at] == '\n' || text[at] == '\r' {
			at++
			continue
		}
		if strings.HasPrefix(text[at:], "\\\n") {
			at += 2
			continue
		}
		if n := literalSpaceAt(text, at); n > 0 {
			at += n
			continue
		}
		break
	}
	w.at = at
	if at >= len(text) {
		return 0, 0, false
	}
	start := at
	for at < len(text) {
		for len(w.quotes) > 0 && at >= w.base+w.quotes[0][1] {
			w.quotes = w.quotes[1:]
		}
		if len(w.quotes) > 0 && at >= w.base+w.quotes[0][0] {
			at = w.base + w.quotes[0][1]
			continue
		}
		if c := text[at]; c == ' ' || c == '\t' || c == '\n' || c == '\r' || strings.HasPrefix(text[at:], "\\\n") || literalSpaceAt(text, at) > 0 {
			break
		}
		if w.escapes && text[at] == '\\' && at+1 < len(text) && strings.IndexByte("\\ \t", text[at+1]) >= 0 {
			at++
		}
		at++
	}
	w.at = at
	return start, at, true
}

func onlyLetters(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isLetter(s[i]) {
			return false
		}
	}
	return true
}

func onlyDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}
