package redact

import (
	"math"
	"regexp"
	"strings"
)

// A random token is masked when the name of a secret stands just before
// it, however the two are joined: `API_KEY || "…"`, `["--token","…"]`,
// `Authorization: ApiKey …`, `| api_key | … |`. The spellings that join a
// name to its value have no end, so this reads none of them; the name and
// the randomness together are the evidence, and neither is enough alone.
const (
	randomMinLength = 16
	// A longer run is content: a sealed thought, an image.
	randomMaxLength = 512
	randomMinDigits = 2
	// nameReach is how many bytes, and joinWords how many other words, may
	// stand between the name and the token.
	nameReach = 32
	joinWords = 1
	// nameMaxLength keeps a long run, such as base64 that happens to spell
	// Key, from being read as a name.
	nameMaxLength = 64
)

var (
	secretNamePattern = regexp.MustCompile(`(?i:secret|token|passw|passphrase|credential|authorization|bearer|cookie|api[_-]?key)` +
		`|(?:^|[_\-/.])(?i:key|auth|pwd|creds?)(?i:s?)(?:$|[_\-/.0-9])` +
		`|^(?:AK|SK)$|(?i:[a-z0-9][_-]pass$)|[a-z0-9](?:Key|Auth|Pwd|Creds?)s?(?:$|[_\-/.0-9A-Z])`)

	idPattern = regexp.MustCompile(`(?:[a-z0-9]I[dD]|(?:^|[_-])(?i:id))s?$`)

	// notSecretPattern starts a random token that says itself it is no
	// secret: the id of a tool call, the digest in a lockfile.
	notSecretPattern = regexp.MustCompile(`^(?:toolu_|sha(?:1|256|384|512)-)`)

	hexadecimalPattern = regexp.MustCompile(`^(?:0x)?[0-9a-fA-F]+$`)

	listSeparatorPattern = regexp.MustCompile("^\\\\?[\"'`]\\s*,\\s*\\\\?[\"'`]$")

	// ownNamePattern follows a word that names what comes after it.
	// neutralWords are the ones that do not: a type, the member value, the
	// verb of a sentence.
	ownNamePattern = regexp.MustCompile("^\\\\?[\"'`]?\\s*(?::|=(?:[^=>]|$))")
	neutralWords   = map[string]bool{"string": true, "String": true, "str": true, "value": true, "is": true, "are": true, "below": true}

	// cookieValuePattern stands between the name of a cookie header and
	// the cookies, in the header itself and in a document that holds it.
	cookieValuePattern = regexp.MustCompile("^(?:\\\\*[\"'`])?[ \\t]*:[ \\t]*\\[?[ \\t]*(?:\\\\*[\"'`])?")

	// nonASCIISecretNames are looked for between the tokens, which are ASCII.
	nonASCIISecretNames = []string{"密钥", "令牌", "密码", "口令", "私钥", "秘钥"}
)

func isTokenByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '+' || c == '/'
}

func detectNamedRandom(s string) []taggedRegion {
	if !mayHoldRandom(s) {
		return nil
	}
	var regions []taggedRegion
	nameEnd, words := -1, 0
	argument, cookies := false, false
	lastWord := ""
	for i := 0; i < len(s); {
		if !isTokenByte(s[i]) {
			gapStart := i
			for i < len(s) && !isTokenByte(s[i]) {
				i++
			}
			gap := s[gapStart:i]
			if cookies && strings.ContainsAny(gap, "\n\"'`\\") {
				nameEnd, cookies = -1, false
			}
			// ["token", "…"] is a list of words. ["--token", "…"] and
			// set("token", "…") are not.
			if nameEnd == gapStart && !argument && listSeparatorPattern.MatchString(gap) {
				nameEnd = -1
			}
			// auth: request: … is the name of a request, not of a secret.
			if words > 0 && !cookies && !neutralWords[lastWord] && ownNamePattern.MatchString(gap) {
				nameEnd = -1
			}
			for _, name := range nonASCIISecretNames {
				if at := strings.LastIndex(gap, name); at >= 0 {
					nameEnd, words = max(nameEnd, gapStart+at+len(name)), 0
				}
			}
			continue
		}
		start := i
		for i < len(s) && isTokenByte(s[i]) {
			i++
		}
		if start > 0 && s[start-1] == '\\' && strings.IndexByte("ntrbfu/", s[start]) >= 0 {
			if s[start] == 'u' && i-start >= len("u0041") {
				start += len("0041")
			}
			start++
		}
		token := s[start:i]
		if nameEnd >= 0 && (cookies || start-nameEnd <= nameReach && words <= joinWords) && (i == len(s) || s[i] != '(') && looksRandom(token) {
			// The operator of ${KEY:-…} is not part of the value.
			if token[0] == '-' || token[0] == '+' {
				start++
			}
			end := i
			for end < len(s) && s[end] == '=' {
				end++
			}
			regions = append(regions, taggedRegion{region: region{start, end}})
			nameEnd, words = i, joinWords
			continue
		}
		if !cookies && namesSecret(token) {
			nameEnd, words = i, 0
			argument = token[0] == '-' || start > 1 && s[start-2] == '('
			if hasSuffixFold(token, "cookie") {
				if joined := cookieValuePattern.FindString(s[i:]); joined != "" {
					cookies = true
					i += len(joined)
				}
			}
			continue
		}
		words++
		lastWord = token
	}
	return regions
}

// mayHoldRandom reports whether s has a run of bytes that looksRandom
// could accept. Most text has none, and no name in it is then looked for.
func mayHoldRandom(s string) bool {
	length, digits := 0, 0
	for i := range len(s) {
		if !isTokenByte(s[i]) {
			length, digits = 0, 0
			continue
		}
		length++
		if s[i] >= '0' && s[i] <= '9' {
			digits++
		}
		if length >= randomMinLength && digits >= randomMinDigits {
			return true
		}
	}
	return false
}

func hasSuffixFold(s, suffix string) bool {
	return len(s) >= len(suffix) && strings.EqualFold(s[len(s)-len(suffix):], suffix)
}

// namesSecret reports whether name is the name of a secret. The id of one,
// such as token_id, is what other records refer to it by.
func namesSecret(name string) bool {
	return len(name) <= nameMaxLength && secretNamePattern.MatchString(name) && !idPattern.MatchString(name)
}

// isRandomNamedBy reports whether value is one random token, after an
// authentication scheme if it has one, and name is the name of a secret.
func isRandomNamedBy(name, value string) bool {
	if !mayHoldRandom(value) || !namesSecret(name) {
		return false
	}
	if scheme, token, ok := strings.Cut(value, " "); ok && lettersOnly(scheme) {
		value = token
	}
	value = strings.TrimRight(value, "=")
	for i := range len(value) {
		if !isTokenByte(value[i]) {
			return false
		}
	}
	return looksRandom(value)
}

// maskNamedBy masks the random tokens of value, a string of a JSON
// document that name is the name of. The rest of a header stays: its
// scheme, the cookies that hold no secret.
func maskNamedBy(name, value string) string {
	if !mayHoldRandom(value) || !namesSecret(name) {
		return value
	}
	prefix := name + ": "
	var regions []taggedRegion
	for _, r := range detectNamedRandom(prefix + value) {
		// The name may hold a random token of its own.
		if r.start >= len(prefix) {
			regions = append(regions, taggedRegion{region: region{r.start - len(prefix), r.end - len(prefix)}})
		}
	}
	return applyRegions(value, regions)
}

// jsonName returns the text that names the member key of object: the key,
// or for {"name":"API_KEY","value":"…"} the name beside it, or for
// {"token":{"value":"…"}} the name of the object. In
// {"cookies":[{"name":"sid","value":"…"}]} both name the value, and the
// one that is the name of a secret counts.
func jsonName(object map[string]any, key, objectName string) string {
	if key != "value" {
		return key
	}
	for _, sibling := range []string{"name", "key"} {
		if name, ok := object[sibling].(string); ok && (namesSecret(name) || !namesSecret(objectName)) {
			return name
		}
	}
	return objectName
}

// looksRandom tells a random token from a name. A name keeps to one class
// of character, lower case, upper case or digits, for the length of a
// word, and seldom holds two digits; a random token changes class at about
// every second byte. A token
// whose only random part is hexadecimal is left alone: that is how a
// commit, a digest, a uuid and a chain address are written.
func looksRandom(token string) bool {
	if len(token) < randomMinLength || len(token) > randomMaxLength || isPublicValue(token) || notSecretPattern.MatchString(token) {
		return false
	}
	var last byte
	changes, pairs, digits := 0, 0, 0
	random := false
	for part := range strings.FieldsFuncSeq(token, func(r rune) bool { return classOf(r) == 0 }) {
		random = random || len(part) >= opaqueMinLength && !hexadecimalPattern.MatchString(part)
		for i := range len(part) {
			class := classOf(rune(part[i]))
			if class == '0' {
				digits++
			}
			if last != 0 {
				pairs++
				if class != last {
					changes++
				}
			}
			last = class
		}
	}
	if !random {
		return false
	}
	return digits >= randomMinDigits && 5*changes >= 2*pairs && shannonEntropy(token) >= 3.5
}

func classOf(c rune) byte {
	switch {
	case c >= 'a' && c <= 'z':
		return 'a'
	case c >= 'A' && c <= 'Z':
		return 'A'
	case c >= '0' && c <= '9':
		return '0'
	}
	return 0
}

func isPublicValue(token string) bool {
	for _, prefix := range publicValuePrefixes {
		if strings.HasPrefix(token, prefix) {
			return true
		}
	}
	return false
}

func shannonEntropy(s string) float64 {
	var count [256]int
	for i := range len(s) {
		count[s[i]]++
	}
	var entropy float64
	for _, n := range count {
		if n > 0 {
			p := float64(n) / float64(len(s))
			entropy -= p * math.Log2(p)
		}
	}
	return entropy
}
