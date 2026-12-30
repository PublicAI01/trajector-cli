package redact

import (
	"cmp"
	"encoding/base64"
	"math"
	"regexp"
	"slices"
	"strings"
)

// This file recognizes a credential by what surrounds it rather than by
// its own format: a key that names a secret, a password beside a host
// someone logs in to, a password handed to a login tool. The format
// layers cannot see these: a hex API key or a generated password has no
// format, and the generic key and password rules of the pattern layer are
// filtered out below medium confidence (see minRuleConfidence).
//
// Each judgement here is stated once, as data in this file: which keys name
// a secret, what a secret value looks like, how far a host may sit from
// a password. The text scan and the JSON document walk both read these
// same tables, so one document gets one verdict however it is spelled.
// The service reads by these tables too. named_random.go has a list of
// names and a measure of randomness of its own: it asks more of the value
// and less of how the name is joined to it.

// secretKeyClass is one family of keys that name a secret. Trailing
// digits and separators of a key are not part of its name (API_KEY_2 is
// API_KEY). A key then belongs to a class when its compact form
// (lowercased; `_`, `-`, `.` and spaces dropped) ends in one of the
// class's suffixes, compacted the same way; or is exactly one of its
// names; or ends in one of its words as a word of its own, after a
// separator or as a camelCase hump (signing_key, signingKey, but not
// monkey).
type secretKeyClass struct {
	suffixes []string
	names    []string
	words    []string
	// password marks the class of passwords. A password may be letters
	// alone, and a nearby host makes any value under it a credential
	// (see hostLoginWindowLines). The other classes hold generated
	// values, which mix letters with digits or symbols.
	password bool
	// minEntropy, when set, raises opaqueMinEntropy for this class.
	minEntropy float64
}

// secretKeyClasses is the list of keys that name a secret. A value under
// one of them is masked when it has the shape of a secret (isOpaque);
// a value that reads as a word, a reference or a placeholder is left.
//
// Plurals are not here: max_tokens counts tokens and holds none. Nor is
// "pass": test runners print `PASS: <test name>`, so it counts only
// right after a login target (loginOnlyPasswordWords). The last class
// holds the generic words of the pattern layer's generic key rule,
// which minRuleConfidence filters out: the value shape does the work
// that rule's confidence rating did, and asks the entropy that rule
// asks (3.5): these words also name cache keys, sort keys and ids. AK
// and SK are the access key pair of several cloud consoles.
var secretKeyClasses = []secretKeyClass{
	{suffixes: []string{"password", "passwd", "pwd", "密码", "口令"}, names: []string{"pw"}, password: true},
	{suffixes: []string{"token"}},
	{suffixes: []string{"secret"}},
	{suffixes: []string{"api_key"}},
	{suffixes: []string{"access_key", "secret_key", "private_key"}},
	{words: []string{"key", "auth", "credential", "credentials", "creds"}, names: []string{"ak", "sk"}, minEntropy: 3.5},
}

// publicValuePrefixes start values that are designed to be published,
// such as a Supabase or Stripe publishable key (see providers.go). A
// key named like a secret does not make one of these a secret.
var publicValuePrefixes = []string{"sb_publishable_", "pk_live_", "pk_test_"}

// loginOnlyPasswordWords name a password only where a login target has
// already said what they are about: `root@10.0.0.5 pass hunter2`.
var loginOnlyPasswordWords = []string{"pass"}

// The shape of a secret value. A value is opaque when it is at least
// opaqueMinLength bytes of opaqueValueBytes, is not a placeholder or a
// reference, and has a run of opaqueMinLength bytes free of `_`, `-`,
// `.` and `/` (so snake_case, kebab-case, dotted and slashed names such
// as prod/db/password are not opaque). That run must hold letters and
// either digits or symbols as well; under a password key it may instead
// be letters that are not spelled as words (wordCasedPattern). The value
// as a whole must reach opaqueMinEntropy bits per byte.
//
// The entropy floor is low on purpose: a random 16-byte value cannot pass
// 4 (log2 16). What the floor rejects is repetition, as in hunter2hunter
// (2.8).
const (
	opaqueMinLength  = 8
	opaqueMinEntropy = 3.0
	opaqueValueBytes = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/=_-.!@#%^&*"
)

// A login password is any value next to a login target that is at least
// loginMinLength bytes of printable ASCII, holds none of loginCodeBytes,
// and is not a placeholder, a reference or the bare name of a password, as
// in what passwd prints: `passwd: password updated successfully`. Code that
// builds a login
// (password: getenv("PW"), "-p '" + pw + "'", a; b; c) is the text these
// bytes keep out; a password that holds one of them is rare.
const (
	loginMinLength = 4
	loginCodeBytes = "()\"'`\\${};"
)

// hostLoginWindowLines is how many lines above or below a password key
// a host may sit and still make the key's value a login credential.
// A pasted login is a few lines: the ssh command, then the password; or
// host, user and password as three lines.
const hostLoginWindowLines = 3

var (
	// userHostPattern is a login target: user@host, where the host is an
	// IPv4 address, localhost or a dotted name.
	userHostPattern = `[A-Za-z0-9._%+\-]+@(?:\d{1,3}(?:\.\d{1,3}){3}|localhost|[A-Za-z0-9\-]+(?:\.[A-Za-z0-9\-]+)+)`

	// hostIndicatorPattern is anything that names a machine to log in
	// to: a user@host target, a bare IPv4 address, or a line that
	// starts with a host key.
	hostIndicatorPattern = regexp.MustCompile(`(?im)` + userHostPattern + `|\b\d{1,3}(?:\.\d{1,3}){3}\b|^[ \t]*(?:host|hostname|server|主机|服务器)[ \t]*[=:：]`)

	// inlineLoginPattern is a login target, an optional port, a password
	// word and the password, as prose writes it: `root@10.0.0.5:2222 pass
	// hunter2`. The separator is optional here because the target
	// already says what the word is about, but the word must end at a
	// separator or a space: passwordless and passphrase are other words.
	inlineLoginPattern = regexp.MustCompile(`(?i)` + userHostPattern + `(?::\d{1,5})?[ \t]+(?:` + passwordWordAlternation() + `)(?:[ \t]*[=:：][ \t]*|[ \t]+)("[^"]*"|'[^']*'|[!-~]+)`)

	// trailingLoginPattern is a login target with a port and one more
	// token that ends the line: `root@10.0.0.5:2222 Xk7qmQ2vR9`. Only an
	// opaque token counts; a word there is prose.
	trailingLoginPattern = regexp.MustCompile(`(?im)` + userHostPattern + `:\d{1,5}[ \t]+([!-~]+)[ \t\r]*$`)

	// sshpassPattern is the password argument of sshpass.
	sshpassPattern = regexp.MustCompile(`\bsshpass(?:[ \t]+-[A-Za-oq-z]\S*)*[ \t]+-p[ \t]*("[^"]*"|'[^']*'|[!-~]+)`)

	// databaseClientPattern is the password of a MySQL client, which takes
	// it with no space after -p.
	databaseClientPattern = regexp.MustCompile(`\b(?:mysql|mariadb)[a-z-]*(?:[ \t]+[^\s;|&]+)*?[ \t]+-p("[^"]*"|'[^']*'|[!-~]+)`)

	// basicCredentialsPattern is the user and password of a request.
	basicCredentialsPattern = regexp.MustCompile(`(?i)\bbasic[ \t]+([A-Za-z0-9+/]{8,}={0,2})`)

	// dottedReferencePattern is a member access such as
	// process.env.API_KEY or self.token: a name of a value, not a value.
	dottedReferencePattern = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*(?:\.[A-Za-z_$][A-Za-z0-9_$]*)+$`)

	// wordCasedPattern is letters spelled as words: lower, UPPER,
	// Capitalized, camelCase or PascalCase.
	wordCasedPattern = regexp.MustCompile(`^(?:[a-z]+|[A-Z]+|[A-Z]?[a-z]+(?:[A-Z][a-z]+)*|[a-z]+(?:[A-Z][a-z]+)+)$`)
)

// keyAnchorWords is the last word of every key in secretKeyClasses. A
// key can name a secret only if it ends in one of them, which lets
// findKeyedValues pass over most keys without classifying them; the
// table stays the one list of keys.
var keyAnchorWords = func() []string {
	var terms []string
	for _, class := range secretKeyClasses {
		terms = append(terms, class.suffixes...)
		terms = append(terms, class.names...)
		terms = append(terms, class.words...)
	}
	seen := map[string]bool{}
	var words []string
	for _, term := range terms {
		word := term[strings.LastIndexByte(term, '_')+1:]
		if !seen[word] {
			seen[word] = true
			words = append(words, word)
		}
	}
	return words
}()

// nonASCIIKeyEndings are the terms of secretKeyClasses spelled outside
// ASCII. keyBefore reads one of them as the end of a key, since the key
// bytes it reads back over are ASCII.
var nonASCIIKeyEndings = func() []string {
	var endings []string
	for _, class := range secretKeyClasses {
		for _, term := range slices.Concat(class.suffixes, class.names, class.words) {
			if strings.ContainsFunc(term, func(r rune) bool { return r > '~' }) {
				endings = append(endings, term)
			}
		}
	}
	return endings
}()

// passwordWordAlternation is every word that names a password after a
// login target: the password class of secretKeyClasses and
// loginOnlyPasswordWords, as a regexp alternation.
func passwordWordAlternation() string {
	var words []string
	for _, class := range secretKeyClasses {
		if class.password {
			words = append(words, class.suffixes...)
			words = append(words, class.names...)
		}
	}
	words = append(words, loginOnlyPasswordWords...)
	for i, w := range words {
		words[i] = regexp.QuoteMeta(w)
	}
	return strings.Join(words, "|")
}

// secretKeyClassOf returns the class a key belongs to, or nil. The key
// may be spelled any way normalizeCredentialJSONKey accepts.
func secretKeyClassOf(key string) *secretKeyClass {
	key = strings.TrimRight(key, "0123456789_-. ")
	compact := compactKey(normalizeCredentialJSONKey(key))
	if compact == "" {
		return nil
	}
	for i := range secretKeyClasses {
		class := &secretKeyClasses[i]
		if slices.Contains(class.names, compact) {
			return class
		}
		for _, s := range class.suffixes {
			if strings.HasSuffix(compact, compactKey(s)) {
				return class
			}
		}
		for _, w := range class.words {
			if endsWithWord(key, w) {
				return class
			}
		}
	}
	return nil
}

// endsWithWord reports whether key ends in word as a word of its own:
// the whole key, or after a separator, or as a camelCase hump.
func endsWithWord(key, word string) bool {
	i := len(key) - len(word)
	if i < 0 || !strings.EqualFold(key[i:], word) {
		return false
	}
	if i == 0 {
		return true
	}
	prev, first := key[i-1], key[i]
	return strings.IndexByte("_-. ", prev) >= 0 ||
		first >= 'A' && first <= 'Z' && (prev >= 'a' && prev <= 'z' || prev >= '0' && prev <= '9')
}

func compactKey(normalized string) string {
	return strings.ReplaceAll(normalized, "_", "")
}

// holdsSecret reports whether a value under a key of this class has the
// shape of a secret.
func (c *secretKeyClass) holdsSecret(v *valueShape) bool {
	return v.isOpaque(c.password, cmp.Or(c.minEntropy, opaqueMinEntropy))
}

// valueShape holds what the verdicts ask about the value s[start:end].
// It is read from the end back, so moving start back costs only the
// bytes passed over: the values of nested keys that share one end, as in
// token=token=token=…, are judged in one pass over the text.
type valueShape struct {
	s          string
	start, end int
	// unreadable is set at the first byte that no secret value holds.
	// Nothing before it is read, for no verdict can hold any more.
	unreadable bool
	// loginOnly is set by a byte only a login password may hold.
	loginOnly    bool
	masked       bool
	hasScheme    bool
	counts       [128]int
	run, longest valueRun
	wordCased    struct {
		of  valueRun
		yes bool
	}
}

// valueRun is a run of bytes that holds none of `_`, `-`, `.` and `/`.
type valueRun struct {
	start, end      int
	letters, others bool
}

func emptyShape(s string, end int) valueShape {
	return valueShape{s: s, start: end, end: end, run: valueRun{start: end, end: end}}
}

func shapeOf(value string) *valueShape {
	v := emptyShape(value, len(value))
	v.readBackTo(0)
	return &v
}

func (v *valueShape) value() string { return v.s[v.start:v.end] }

func (v *valueShape) readBackTo(start int) {
	for i := v.start - 1; i >= start && !v.unreadable; i-- {
		c := v.s[i]
		if c <= ' ' || c > '~' || strings.IndexByte(loginCodeBytes, c) >= 0 {
			v.unreadable = true
			break
		}
		v.counts[c]++
		rest := v.s[i:v.end]
		v.masked = v.masked || isShownMaskedOrCutShort(rest)
		v.hasScheme = v.hasScheme || strings.HasPrefix(rest, "://")
		switch {
		case c == '_' || c == '-' || c == '.' || c == '/':
			v.run = valueRun{start: i, end: i}
			continue
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
			v.run.letters = true
		default:
			v.run.others = true
			v.loginOnly = v.loginOnly || strings.IndexByte(opaqueValueBytes, c) < 0
		}
		v.run.start = i
		if v.run.end-v.run.start >= v.longest.end-v.longest.start {
			v.longest = v.run
		}
	}
	v.start = start
}

// isOpaque reports whether the value has the shape of a secret. See the
// constants above for the rule; lettersAlone is set for a password.
func (v *valueShape) isOpaque(lettersAlone bool, minEntropy float64) bool {
	if v.unreadable || v.loginOnly || v.end-v.start < opaqueMinLength || v.namesNoSecret() {
		return false
	}
	core := v.longest
	if core.end-core.start < opaqueMinLength || !core.letters {
		return false
	}
	if !core.others && (!lettersAlone || v.longestIsWordCased()) {
		return false
	}
	return v.entropy() >= minEntropy
}

// isLoginSecret reports whether the value, found next to a login target,
// is a password. See loginMinLength for the rule.
func (v *valueShape) isLoginSecret() bool {
	return !v.unreadable && v.end-v.start >= loginMinLength && !v.namesNoSecret() &&
		!isPasswordWord(strings.TrimSuffix(v.value(), ":"))
}

func isPasswordWord(value string) bool {
	return slices.ContainsFunc([]string{"password", "passwd", "pwd"}, func(word string) bool {
		return strings.EqualFold(value, word)
	})
}

func (v *valueShape) namesNoSecret() bool {
	return v.masked || v.hasScheme || isPlaceholderSecretValue(v.value()) || startsAsReference(v.value())
}

func (v *valueShape) longestIsWordCased() bool {
	if v.wordCased.of != v.longest {
		v.wordCased.of = v.longest
		v.wordCased.yes = wordCasedPattern.MatchString(v.s[v.longest.start:v.longest.end])
	}
	return v.wordCased.yes
}

// entropy returns the Shannon entropy of the value in bits per byte.
func (v *valueShape) entropy() float64 {
	length := float64(v.end - v.start)
	var entropy float64
	for _, count := range v.counts {
		if count == 0 {
			continue
		}
		p := float64(count) / length
		entropy -= p * math.Log2(p)
	}
	return entropy
}

// startsAsReference reports whether a value reads as the name of where a
// secret is kept instead of being one: a path, a variable, a scoped
// package name or a member access. A value that is public by design
// counts too.
func startsAsReference(value string) bool {
	switch value[0] {
	case '/', '.', '$', '%', '{', '<', '(', '[', '~', '@':
		return true
	}
	for _, p := range publicValuePrefixes {
		if strings.HasPrefix(value, p) {
			return true
		}
	}
	return strings.HasPrefix(value, replacementToken("")) || dottedReferencePattern.MatchString(value)
}

// placeholderSecretMarks are the substrings of a key shown masked or cut
// short ("sk-****Ab12", "Ab12...Yz89"): what is left after something
// else hid the secret. A generated secret holds neither. A vendor's
// documented sample ("…EXAMPLE") is not one of them, for the reason
// given in providers.go: masking an example costs a few characters of
// it.
var placeholderSecretMarks = []string{"***", "..."}

// isShownMaskedOrCutShort reports whether text starts with one of
// placeholderSecretMarks. Only the verdicts that read a value by its
// shape (valueShape) ask it. A value under a database password key or in
// a connection string is masked unless it is a placeholder, and a value
// cut short there can still hold most of the password.
func isShownMaskedOrCutShort(text string) bool {
	return slices.ContainsFunc(placeholderSecretMarks, func(mark string) bool {
		return strings.HasPrefix(text, mark)
	})
}

// namesOpaqueSecret is the one verdict that holds with no context at all:
// the key names a secret and the value has the shape of one. The JSON
// document walk asks it; detectKeyedCredentials asks the same two
// questions of a key and value it found in text.
func namesOpaqueSecret(key, value string) bool {
	class := secretKeyClassOf(key)
	return class != nil && class.holdsSecret(shapeOf(value))
}

// trimValueClosers drops the punctuation an unquoted value picks up from
// the text around it: a closing bracket or quote, a comma, a semicolon.
func trimValueClosers(value string) string {
	return strings.TrimRight(value, "`\"')]}>,;")
}

// keyedValue is one key, separator and value findKeyedValues found.
// The value ends at valueEnd; rawEnd is where it ran before
// boundedValueEnd cut off the assignments that follow it. A verdict
// reads secretStart to secretEnd, which leaves out the quotes and the
// punctuation around the value, and a mask covers the same bytes.
// quoted is set when the value starts with a quote.
type keyedValue struct {
	class                  *secretKeyClass
	keyStart               int
	keyQuoted              bool
	separator              int
	quoted                 bool
	valueEnd, rawEnd       int
	secretStart, secretEnd int
}

// findKeyedValues finds each key of secretKeyClasses followed by a
// separator and a value on the same line. The key is a run of ASCII
// letters, digits, `_`, `.` and `-`, or such a run ending in one of
// nonASCIIKeyEndings. Between the key and the separator there may be
// markdown bold, the quote of a quoted key and the bracket of an index
// expression, in that order, then spaces. The separator is `=`, `:` or
// `：`, or a comma between the two quoted arguments of a call such as
// setenv("API_KEY", "…"); a comma in a JSON array separates elements,
// which have no key. After spaces, the value is a quoted string that
// closes on the same line, or else a run of printable ASCII up to the
// next assignment (boundedValueEnd). In a shell expansion such as
// ${API_KEY:-…} the operator after the colon is not part of the value.
//
// The value of one key can hold another key and its value, as in
// token: api_key: …; both are found.
//
// It is a scan rather than a regexp because it runs over every string
// value: looking back from each separator is linear, where a pattern
// that must find where a key starts is not.
func findKeyedValues(s string) []keyedValue {
	var found []keyedValue
	unquoted := unquotedReader{s: s}
	for i := range len(s) {
		sepLen := 0
		switch {
		case s[i] == '=' || s[i] == ':' || s[i] == ',':
			sepLen = 1
		case strings.HasPrefix(s[i:], "："):
			sepLen = len("：")
		default:
			continue
		}
		m, ok := keyBefore(s, i)
		if !ok || s[i] == ',' && !(m.keyQuoted && calledWith(s, m.keyStart)) {
			continue
		}
		start := i + sepLen
		for start < len(s) && (s[start] == ' ' || s[start] == '\t') {
			start++
		}
		expansion := s[i] == ':' && strings.HasSuffix(s[:m.keyStart], "${")
		if expansion && start < len(s) && strings.IndexByte("-=+?", s[start]) >= 0 {
			start++
		}
		if start == len(s) || s[start] <= ' ' || s[start] > '~' {
			continue
		}
		m.separator = i
		m.quoted = s[start] == '"' || s[start] == '\''
		if m.quoted {
			m.rawEnd = quotedValueEnd(s, start)
			m.valueEnd = m.rawEnd
			m.secretStart, m.secretEnd = unquotedValue(s, start, m.valueEnd)
		} else {
			unquoted.readFrom(start)
			m.rawEnd, m.valueEnd = unquoted.rawEnd, unquoted.end
			m.secretStart = start
			if s[start] == '`' {
				m.secretStart++
			}
			m.secretEnd = unquoted.trimmedEnd
		}
		found = append(found, m)
	}
	return found
}

// unquotedReader finds where unquoted values end. The values of nested
// keys end together, so an end once found holds for every later start
// before it: each byte is searched once however many values it is in.
type unquotedReader struct {
	s string
	// rawEnd is the end of the run of printable ASCII, end where the next
	// assignment in it cuts the value off, and trimmedEnd is end without
	// the closers before it.
	rawEnd, end, trimmedEnd int
}

// readFrom sets the ends for the value that starts at start, which must
// not lie before the start of an earlier call.
func (r *unquotedReader) readFrom(start int) {
	newRun := start >= r.rawEnd
	if newRun {
		r.rawEnd = printableEnd(r.s, start)
	}
	if newRun || start > r.end {
		r.end = boundedValueEnd(r.s, start, r.rawEnd)
		r.trimmedEnd = start + len(trimValueClosers(r.s[start:r.end]))
	}
}

// keyBefore reads back from the separator at sep to the key before it
// and classifies it.
func keyBefore(s string, sep int) (keyedValue, bool) {
	start, end, quoted := keySpan(s, sep)
	key := s[start:end]
	if key == "" || !endsInAnchorWord(key) {
		return keyedValue{}, false
	}
	class := secretKeyClassOf(key)
	if class == nil {
		return keyedValue{}, false
	}
	quoted = quoted || start > 0 && (s[start-1] == '"' || s[start-1] == '\'')
	return keyedValue{class: class, keyStart: start, keyQuoted: quoted}, true
}

// keySpan reads back from the separator at sep over the key before it.
// quoted is set when a quote closes the key.
func keySpan(s string, sep int) (start, end int, quoted bool) {
	j := sep
	for j > 0 && (s[j-1] == ' ' || s[j-1] == '\t') {
		j--
	}
	if j > 0 && s[j-1] == ']' {
		j--
	}
	if j > 0 && (s[j-1] == '"' || s[j-1] == '\'') {
		quoted = true
		j--
	}
	for j > 0 && s[j-1] == '*' {
		j--
	}
	keyEnd := j
	for _, ending := range nonASCIIKeyEndings {
		if strings.HasSuffix(s[:j], ending) {
			j -= len(ending)
			break
		}
	}
	for j > 0 && isKeyByte(s[j-1]) {
		j--
	}
	return j, keyEnd, quoted
}

func isKeyByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-'
}

// endsInAnchorWord reports whether key, less any trailing number, ends
// in one of keyAnchorWords.
func endsInAnchorWord(key string) bool {
	key = strings.TrimRight(key, "0123456789_-.")
	for _, w := range keyAnchorWords {
		if len(key) >= len(w) && strings.EqualFold(key[len(key)-len(w):], w) {
			return true
		}
	}
	return false
}

// quotedValueEnd returns where the value whose opening quote is at start
// ends: after the closing quote on the same line, or else after the run
// of printable ASCII.
func quotedValueEnd(s string, start int) int {
	for k := start + 1; k < len(s) && s[k] != '\n'; k++ {
		if s[k] == s[start] {
			return k + 1
		}
	}
	return printableEnd(s, start)
}

// printableEnd returns the end of the run of printable ASCII at start.
func printableEnd(s string, start int) int {
	end := start
	for end < len(s) && s[end] > ' ' && s[end] <= '~' {
		end++
	}
	return end
}

// calledWith reports whether the quoted key that starts at keyStart is
// the first argument of a call: an opening parenthesis before its quote.
func calledWith(s string, keyStart int) bool {
	i := keyStart - 2
	for i >= 0 && (s[i] == ' ' || s[i] == '\t') {
		i--
	}
	return i >= 0 && s[i] == '('
}

// unquotedValue returns the span of a captured value without its
// quotes. A quoted value keeps every byte between them, except a pair
// of backticks, the markdown for code, around the whole of it. An
// unquoted value loses the closers it picked up from the text around
// it, and an opening quote with no closing one: that is the start of a
// value cut off at the end of a line, as a log or a diff shows one.
func unquotedValue(s string, start, end int) (int, int) {
	if qs, qe := unquoteRange(s, start, end); qs != start {
		if qe-qs >= 2 && s[qs] == '`' && s[qe-1] == '`' {
			return qs + 1, qe - 1
		}
		return qs, qe
	}
	if start < end && strings.IndexByte("`\"'", s[start]) >= 0 {
		start++
	}
	return start, start + len(trimValueClosers(s[start:end]))
}

type keyedVerdict int

const (
	notSecret keyedVerdict = iota
	secretByShape
	secretByLogin
)

// detectKeyedCredentials returns the regions of the keyed credentials
// and login passwords in s. A value masked for its shape hides the keys
// inside it; the keys inside any other value are judged on their own. That
// includes a login password: little is asked of one, so what reads as one
// may run into the next key, as in `password: hunter2,api_key: …`.
func detectKeyedCredentials(s string) []taggedRegion {
	values := findKeyedValues(s)
	if len(values) == 0 {
		return nil
	}
	verdicts := make([]keyedVerdict, len(values))
	var hosts *hostLines
	// Nested unquoted values share an end, and their shape is read back
	// from it, so the last value comes first. A quoted value among them
	// has a shape of its own: it must not make the shared one start over.
	var shared, own valueShape
	for i, m := range slices.Backward(values) {
		if m.secretStart >= m.secretEnd {
			continue
		}
		shape := &shared
		if m.quoted {
			shape = &own
		}
		if m.quoted || shape.end != m.secretEnd {
			*shape = emptyShape(s, m.secretEnd)
		}
		shape.readBackTo(m.secretStart)
		if m.class.holdsSecret(shape) {
			verdicts[i] = secretByShape
			continue
		}
		// A quoted key is a JSON spelling, and the document walk owns the
		// context of JSON: it reads host and user keys, not nearby text.
		// A value that ends in `,` or `;` is an entry of a code literal.
		last := s[m.rawEnd-1]
		if !m.class.password || m.keyQuoted || last == ',' || last == ';' || !shape.isLoginSecret() {
			continue
		}
		if hosts == nil {
			hosts = findHostLines(s)
		}
		if hosts.near(m.keyStart) {
			verdicts[i] = secretByLogin
		}
	}

	var regions []taggedRegion
	from := 0
	for i, m := range values {
		if verdicts[i] == notSecret || m.separator < from {
			continue
		}
		regions = append(regions, taggedRegion{region: region{m.secretStart, m.secretEnd}})
		if verdicts[i] == secretByShape {
			from = m.valueEnd
		}
	}
	return regions
}

// detectLoginPasswords returns the regions of passwords written beside a
// login target or handed to sshpass.
func detectLoginPasswords(s string) []taggedRegion {
	var regions []taggedRegion
	add := func(pattern *regexp.Regexp, accept func(*valueShape) bool) {
		for _, loc := range pattern.FindAllStringSubmatchIndex(s, -1) {
			start, end := unquotedValue(s, loc[2], loc[3])
			if accept(shapeOf(s[start:end])) {
				regions = append(regions, taggedRegion{region: region{start, end}})
			}
		}
	}
	if strings.IndexByte(s, '@') >= 0 {
		add(inlineLoginPattern, (*valueShape).isLoginSecret)
		add(trailingLoginPattern, func(v *valueShape) bool { return v.isOpaque(true, opaqueMinEntropy) })
	}
	if strings.Contains(s, "sshpass") {
		add(sshpassPattern, (*valueShape).isLoginSecret)
	}
	if strings.Contains(s, "mysql") || strings.Contains(s, "mariadb") {
		add(databaseClientPattern, func(v *valueShape) bool { return v.isOpaque(true, opaqueMinEntropy) })
	}
	for _, loc := range basicCredentialsPattern.FindAllStringSubmatchIndex(s, -1) {
		if isBasicCredentials(s[loc[2]:loc[3]]) {
			regions = append(regions, taggedRegion{region: region{loc[2], loc[3]}})
		}
	}
	return regions
}

// isBasicCredentials reports whether value is the base64 of printable
// text with a colon in it.
func isBasicCredentials(value string) bool {
	decoded, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(value, "="))
	return err == nil && len(decoded) >= loginMinLength && slices.Contains(decoded, ':') &&
		!slices.ContainsFunc(decoded, func(c byte) bool { return c < ' ' || c > '~' })
}

// hostLines holds the offsets of the line breaks of s and the numbers,
// in ascending order, of the lines that name a host. A value can hold
// a whole log, so a line number is found by a binary search over the
// breaks, never by counting them again.
type hostLines struct {
	breaks []int
	lines  []int
}

func findHostLines(s string) *hostLines {
	h := &hostLines{}
	for i := range len(s) {
		if s[i] == '\n' {
			h.breaks = append(h.breaks, i)
		}
	}
	for _, loc := range hostIndicatorPattern.FindAllStringIndex(s, -1) {
		h.lines = append(h.lines, h.lineOf(loc[0]))
	}
	return h
}

// lineOf returns the number of the line that holds the byte offset at.
func (h *hostLines) lineOf(at int) int {
	line, _ := slices.BinarySearch(h.breaks, at)
	return line
}

// near reports whether a host is named within hostLoginWindowLines
// lines of the byte offset at.
func (h *hostLines) near(at int) bool {
	line := h.lineOf(at)
	first, _ := slices.BinarySearch(h.lines, line-hostLoginWindowLines)
	return first < len(h.lines) && h.lines[first] <= line+hostLoginWindowLines
}
