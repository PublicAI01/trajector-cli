// Package redact masks secrets and PII in captured data on the user's
// own machine, before anything is uploaded: unredacted data never
// leaves it. Detection is layered pattern matching over text; for JSON
// input the replacements are applied field-aware so masking never
// breaks JSON structure, message order, tool_use pairing, or thinking
// signatures, and unparseable input degrades to a full-text scan rather
// than going out unmasked.
package redact

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/betterleaks/betterleaks/detect"
)

// secretPattern matches high-entropy strings that may be secrets.
// Note: / is excluded to prevent matching entire file paths as single tokens.
// Base64 and JWT tokens are still caught via high-entropy segments between slashes.
var secretPattern = regexp.MustCompile(`[A-Za-z0-9+_=-]{10,}`)

// credentialedURIPattern matches URLs that embed userinfo with a password, such
// as postgres://user:pass@host/db or redis://:pass@host/0. These often have
// moderate entropy and are not reliably covered by vendor-specific scanners.
//
// The userinfo classes exclude `/` on purpose: without that, the path of an
// ordinary URL that happens to contain `@` (https://host:443/@scope/pkg) reads
// as user:password@host and the whole URL is masked as a credential. The cost
// is credentialedDBURIPattern's gap — see there.
var credentialedURIPattern = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]{1,31}://[^\s/?#@"'` + "`" + `<>:]*:[^\s/?#@"'` + "`" + `<>]+@[^\s"'` + "`" + `<>]+`)

// credentialedDBURIPattern covers what credentialedURIPattern's `/`-free
// password class cannot: a password containing `/`, `?` or `#`. Generated
// passwords are routinely base64, so `/` in a DATABASE_URL is common, and
// until 2026-09-04 `postgres://svc:kQ8vTn2/Xw9pLm4Za@db/appdb` survived every
// layer in the clear — layer 4 could not cross the `/`, and layer 5's gate
// only recognized a literal `password=` in the query string.
//
// Relaxing the class is safe only against a closed scheme list. Those schemes
// do not carry `@` in a path the way http(s) does, so the ambiguity that
// forces credentialedURIPattern to stop at `/` does not arise here. The
// password still stops at `@`, which terminates userinfo.
var credentialedDBURIPattern = regexp.MustCompile(`(?i)\b(?:postgres(?:ql)?|mysql|mariadb|mongodb(?:\+srv)?|redis(?:s)?|amqps?|ldaps?|clickhouse|cassandra|kafka)://[^\s/?#@"'` + "`" + `<>:]*:[^\s@"'` + "`" + `<>]+@[^\s"'` + "`" + `<>]+`)

// dbPasswordKeyShape matches a DB-prefixed credential key (vendor prefix +
// optional `_word`/`-word` segments + `password`/`passwd`/`pwd`). Used to
// compose both the env-var assignment regex and the JSON-key regex so the
// vendor list stays in one place.
const dbPasswordKeyShape = `(?:db|database|pg|postgres|postgresql|mysql|mariadb|redis|mongo|mongodb|sqlserver|mssql|jdbc)(?:[_-]+[a-z0-9]+)*[_-]*(?:password|passwd|pwd)` //nolint:gosec // G101: regex literal, not a credential

var (
	jdbcPattern          = regexp.MustCompile(`(?i)\bjdbc:[^\s"'<>` + "`" + `]+`)
	databaseURLPattern   = regexp.MustCompile(`(?i)\b(?:postgres(?:ql)?|mysql|mariadb|mongodb(?:\+srv)?|redis)://[^\s"'<>` + "`" + `]+`)
	keywordDSNPattern    = regexp.MustCompile(`(?i)\b[a-z_][a-z0-9_]*=(?:"[^"]*"|'[^']*'|[^\s"']+)(?:\s+[a-z_][a-z0-9_]*=(?:"[^"]*"|'[^']*'|[^\s"']+)){2,}`)
	semicolonConnPattern = regexp.MustCompile(`(?i)\b[a-z][a-z0-9 _-]*=(?:\{[^}]*\}|"[^"]*"|'[^']*'|[^=;"'\s]+)(?:;[a-z][a-z0-9 _-]*=(?:\{[^}]*\}|"[^"]*"|'[^']*'|[^=;"'\s]+)){2,}`)
	// credentialValuePattern requires the prefix to start at a non-alphanumeric
	// boundary, so APP_DB_PASSWORD matches via the leading `_` but mydbpassword
	// does not.
	//
	// The separator is `=` or `:`, and the key may close with a quote:
	// this is the text rule, and text spells an assignment both ways —
	// an env file, a YAML block, a prose line naming the key, or a JSON
	// document with prose around it. It is not a second JSON rule. JSON
	// has one home: a string value that is itself a whole document is
	// walked as one (see collectJSONLReplacements), which is where the
	// key normalization (`-`, ` `, `.`) and the credential-shaped
	// enclosing object are decided. The two do not fight, because a
	// value this rule reaches after that walk already reads REDACTED and
	// placeholder values are not masked again.
	//
	// The whole matched span becomes one region, so the value has to run
	// to the end of the password: it stops at whitespace and nothing
	// else. Until 2026-09-13 it stopped at the first `,`, `;` or `&` as
	// well — a character class borrowed from query-string parsing, while
	// this rule also fires on bare env-var assignments where all three
	// are legal password bytes — so DB_PASSWORD=Xk7q,mQ2vR was masked to
	// REDACTED,mQ2vR and the rest of the password went out in the clear.
	// Which of the three is a separator is assignmentTail's decision; it
	// needs to see what follows and so cannot be made here.
	credentialValuePattern = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(` + dbPasswordKeyShape + `)["']?\s*[=:]\s*("[^"]*"|'[^']*'|[^\s]+)`)

	// assignmentTail matches a separator that genuinely separates: one
	// followed by another key=value pair, as in a query string or a
	// semicolon-delimited connection string. A separator with anything
	// else after it is a byte of the password.
	assignmentTail = regexp.MustCompile(`[,;&][A-Za-z_][A-Za-z0-9_. -]*=`)

	keywordHostPattern      = regexp.MustCompile(`(?i)(?:^|\s)host=`)
	keywordUserPattern      = regexp.MustCompile(`(?i)(?:^|\s)user=`)
	semicolonServerPattern  = regexp.MustCompile(`(?i)(?:^|;)\s*(?:server|data source|datasource|addr|address|network address)\s*=`)
	semicolonUserPattern    = regexp.MustCompile(`(?i)(?:^|;)\s*(?:user id|userid|user|uid)\s*=`)
	passwordAssignmentRegex = regexp.MustCompile(`(?i)(?:^|[?&;\s])(?:password|pwd)=("[^"]*"|'[^']*'|[^&;\s"']+)`)
	// credentialJSONKeyRegex operates on output of normalizeCredentialJSONKey
	// (already lowercased, `-`/` `/`.` → `_`), so the `(?i)` flag is unnecessary.
	//
	// The optional `<segments>_` prefix is the structured-key spelling of
	// credentialValuePattern's `(?:^|[^A-Za-z0-9])` boundary: both mean "the
	// vendor token starts at the beginning or just after a separator". Until
	// 2026-09-04 this side was anchored bare `^`, so one shared shape gave two
	// different answers — APP_DB_PASSWORD=x in a text blob was masked, while
	// {"APP_DB_PASSWORD":"x"} in a tool result was uploaded in the clear. A key
	// with no separator (mydbpassword) still fails, as on the text side.
	credentialJSONKeyRegex  = regexp.MustCompile(`^(?:[a-z0-9_]*_)?` + dbPasswordKeyShape + `$`)
	genericPasswordKeyRegex = regexp.MustCompile(`(?i)^(?:password|passwd|pwd)$`)
)

// entropyThreshold is the minimum Shannon entropy for a string to be considered
// a secret. 4.5 was chosen through trial and error: high enough to avoid false
// positives on common words and identifiers, low enough to catch typical API keys
// and tokens which tend to have entropy well above 5.0.
const entropyThreshold = 4.5

// toolUseIDPattern is the whole shape of a Claude Code tool-use id:
// "toolu_01" and 22 base62 characters, 30 bytes in all. Such an id scores
// above entropyThreshold, and in free text (a task notification's
// <tool-use-id>, prose that cites one) no "*id" key protects it, so the
// entropy layer would mask it and cut the link between a notification
// and the call it reports on. No credential format is known to take
// this shape, so it is the id itself that the layer would be masking.
//
// The match must be the id and nothing more. secretPattern's class takes
// `_` and `-`, so a secret written straight after an id forms one longer
// match, and that match still has to face the entropy check; a prefix
// rule would wave it through.
var toolUseIDPattern = regexp.MustCompile(`^toolu_01[A-Za-z0-9]{22}$`)

// isToolUseID reports whether an entropy-layer match is exactly one
// tool-use id. It exempts the match from the entropy layer alone; every
// other layer still scans it.
func isToolUseID(match string) bool {
	return len(match) == 30 && toolUseIDPattern.MatchString(match)
}

// redactedPlaceholder is the replacement text used for redacted secrets.
const redactedPlaceholder = "REDACTED"

// redactedPlaceholderJSON is redactedPlaceholder as a JSON string token.
const redactedPlaceholderJSON = `"` + redactedPlaceholder + `"`

// placeholderSecretValues lists lowercase values that should be treated as
// non-secrets when they appear as a credential value: prior redactions
// (REDACTED / [REDACTED] / <REDACTED>), common documentation placeholders,
// and obviously-non-real defaults. Values matched by shape (mask runs,
// `<…>` brackets, `${…}` shell expansion) are handled separately.
var placeholderSecretValues = func() map[string]struct{} {
	lower := strings.ToLower(redactedPlaceholder)
	values := []string{
		lower, "[" + lower + "]", "<" + lower + ">",
		"changeme", "example", "placeholder",
		"your_password", "your_db_password", "your_secret",
		"secret_here",
	}
	out := make(map[string]struct{}, len(values))
	for _, v := range values {
		out[v] = struct{}{}
	}
	return out
}()

// placeholderMaxLength is the length of the longest of
// placeholderSecretValues. Past it a value is not lowercased to be looked
// up: a verdict may be asked of every suffix of one long text.
var placeholderMaxLength = func() int {
	longest := 0
	for v := range placeholderSecretValues {
		longest = max(longest, len(v))
	}
	return longest
}()

// RedactedBytes represents data that has been through secret redaction.
// Consumers that require pre-redacted input accept this type to enforce
// the contract at compile time: unredacted data must never leave the
// machine, and the type is how a compiler proves a path cannot ship it.
//
// Produced by Masker.JSONLBytes (primary constructor) or AlreadyRedacted for
// trusted sources.
type RedactedBytes struct {
	data []byte
}

// Bytes returns the underlying byte slice.
func (r RedactedBytes) Bytes() []byte {
	return r.data
}

// Len returns the number of bytes in the redacted payload.
func (r RedactedBytes) Len() int {
	return len(r.data)
}

// AlreadyRedacted wraps bytes known to already be redacted: output
// derived mechanically from RedactedBytes (such as the compressed
// record stream a batch carries) or controlled test fixtures. For fresh
// input, use Masker.JSONLBytes.
func AlreadyRedacted(data []byte) RedactedBytes {
	return RedactedBytes{data: data}
}

var (
	// betterleaks holds what loadDetector built: the detector and the
	// error that building it returned. built reports whether the build
	// ran.
	betterleaks struct {
		mu       sync.Mutex
		built    bool
		detector *detect.Detector
		err      error
	}
	// newDetector builds the pattern layer. It is a variable so a test can
	// make construction fail: the refusal in jsonlBytes is the guarantee,
	// and a guarantee no test can reach is not one.
	newDetector = newDefaultDetector
)

// minRuleConfidence keeps betterleaks findings rated at least this
// confident. The findings below it come from the generic key, password
// and username rules when no nearby context marks the value as a
// credential: they match ordinary settings, placeholders and URL query
// values, and an unquoted password match runs on past `&` to the end of
// the URL. A keyed value too short for the entropy layer, such as
// `api_key: ` followed by 20 hex characters, is then no longer masked by
// this layer; layer 6 masks it instead (see credentials.go).
const minRuleConfidence = "medium"

func newDefaultDetector() (*detect.Detector, error) {
	d, err := detect.NewDetectorDefaultConfig()
	if err != nil {
		return nil, err
	}
	d.MinConfidence = minRuleConfidence
	return d, nil
}

// loadDetector builds the betterleaks detector once and remembers how it
// went. The error is kept rather than dropped: this layer carries 260+
// known credential formats no other layer covers, so losing it silently
// would leave every later upload looking masked while it is not.
// 2026-08-25.
func loadDetector() (*detect.Detector, error) {
	betterleaks.mu.Lock()
	defer betterleaks.mu.Unlock()
	if !betterleaks.built {
		betterleaks.detector, betterleaks.err = newDetector()
		betterleaks.built = true
	}
	return betterleaks.detector, betterleaks.err
}

func getDetector() *detect.Detector {
	d, _ := loadDetector()
	return d
}

// region represents a byte range to redact.
type region struct{ start, end int }

// taggedRegion extends region with a label for typed replacement tokens.
// Empty label = secret (produces "REDACTED"). Non-empty = PII (produces "[REDACTED_<LABEL>]").
//
// fullScanOnly marks a region that only a full scan finds: one from the
// entropy layer (1) or the PII layer (7). It selects regions and never
// reaches the replacement token.
type taggedRegion struct {
	region

	label        string
	fullScanOnly bool
}

type jsonReplacement struct {
	key      string
	original string
	// redacted is the value with every layer applied; deterministic is
	// the value with the entropy layer suppressed, for a field whose
	// observed value must survive that layer. Either may equal original,
	// meaning that policy leaves the value alone.
	redacted      string
	deterministic string
	// elementOnly marks a verdict that applies only to a token with no
	// owning key — an array element. It carries a value-level judgement
	// that could not have been reached from the token itself, so it must
	// never reach a field that was judged on its own key. See the
	// credentials note in collectJSONLReplacements.
	elementOnly bool
}

type connectionStringRule struct {
	pattern   *regexp.Regexp
	hasSecret func(string) bool
}

var connectionStringRules = []connectionStringRule{
	{pattern: jdbcPattern, hasSecret: hasJDBCPassword},
	{pattern: databaseURLPattern, hasSecret: hasDatabaseURLSecret},
	{pattern: keywordDSNPattern, hasSecret: hasKeywordDSNPassword},
	{pattern: semicolonConnPattern, hasSecret: hasSemicolonConnectionPassword},
}

// redactString replaces secrets and PII in s using layered detection:
//  1. Entropy-based: high-entropy alphanumeric sequences (threshold 4.5)
//  2. Pattern-based: betterleaks regex rules (260+ known secret formats)
//  3. Provider token prefixes: deterministic prefix rules for credential
//     formats betterleaks misses in isolation (e.g. Supabase sb_secret_)
//  4. Credentialed URIs: URLs containing userinfo passwords
//  5. Database connection strings: JDBC, keyword DSNs, and semicolon strings
//  6. Credentials named by their surroundings: DB_PASSWORD=..., a key
//     that names a secret over a value shaped like one, a password
//     beside a login target (see credentials.go)
//  7. PII detection: email and phone patterns (on by default)
//
// A string is redacted if ANY method flags it.
func redactString(s string) string {
	return applyRegions(s, detectAllLayers(s))
}

// redactReadings returns both readings of s from one scan of all seven
// layers. redacted is redactString(s). deterministic masks only what
// layers 2-6 recognize: a credential named by its own format or by what
// surrounds it, never a value judged random on its own.
//
// The deterministic reading exists for the protected fields of
// jsonFieldPolicy. The entropy layer is the only layer those fields ever
// needed protection from — a message id or a thinking signature is
// high-entropy by nature — and suppressing the rest along with it meant a
// credential parked under any key ending in "id" went out past all seven
// layers. The split is clean against real values: observed ids trigger no
// layer 2-6 rule at all. PII stays out because a protected field keeping
// its PII is a standing decision of its own
// (TestPII_JSONLSkippedFieldWithEmail). 2026-08-31.
//
// Layers 2-6 do not read full, so the regions of a full scan without its
// fullScanOnly regions are the regions of detectLayers(s, false), and
// both readings are byte for byte the readings of two separate scans.
func redactReadings(s string) (redacted, deterministic string) {
	regions := detectLayers(s, true)
	// applyRegions sorts its argument in place, so the deterministic
	// regions are a filtered copy.
	formatOnly := slices.DeleteFunc(slices.Clone(regions), func(r taggedRegion) bool { return r.fullScanOnly })
	return applyRegions(s, regions), applyRegions(s, formatOnly)
}

// detectAllLayers runs the seven always-on/opt-in regex-based redaction
// layers and returns their tagged regions.
func detectAllLayers(s string) []taggedRegion { return detectLayers(s, true) }

// entropyCandidates yields the spans layer 1 would judge, and none at all
// when this is not a full scan — the one layer a protected field opts out
// of. See redactReadings.
func entropyCandidates(s string, full bool) [][]int {
	if !full {
		return nil
	}
	return secretPattern.FindAllStringIndex(s, -1)
}

// detectLayers runs the redaction layers over s. full selects whether the
// two layers that judge by something other than credential format take
// part: the entropy layer (1) and the PII layer (7). Their regions are
// marked fullScanOnly; the other layers do not read full.
func detectLayers(s string, full bool) []taggedRegion {
	var regions []taggedRegion

	// 1. Entropy-based detection (secrets — full scans only; see
	// jsonFieldPolicy for the fields that opt out of this layer).
	for _, loc := range entropyCandidates(s, full) {
		start, end := loc[0], loc[1]

		// Don't consume characters that are part of JSON/string escape sequences.
		// Example: in "controller.go\nmodel.go", the regex could match "nmodel"
		// (consuming the 'n' from '\n'), and after replacement the '\' would be
		// followed by 'R' from "REDACTED", creating invalid escape '\R'.
		// Only skip for known JSON escape letters to avoid trimming real secrets
		// that happen to follow a literal backslash in decoded content.
		if start > 0 && s[start-1] == '\\' {
			switch s[start] {
			case 'n', 't', 'r', 'b', 'f', 'u', '"', '\\', '/':
				start++
				if end-start < 10 {
					continue
				}
			}
		}

		if isToolUseID(s[start:end]) {
			continue
		}
		if shannonEntropy(s[start:end]) > entropyThreshold {
			regions = append(regions, taggedRegion{region: region{start, end}, fullScanOnly: true})
		}
	}

	// 2. Pattern-based detection via betterleaks (secrets — always on).
	if d := getDetector(); d != nil {
		for _, f := range d.DetectString(s) {
			if f.Secret == "" {
				continue
			}
			searchFrom := 0
			for {
				idx := strings.Index(s[searchFrom:], f.Secret)
				if idx < 0 {
					break
				}
				absIdx := searchFrom + idx
				regions = append(regions, taggedRegion{region: region{absIdx, absIdx + len(f.Secret)}})
				searchFrom = absIdx + len(f.Secret)
			}
		}
	}

	// 3. Provider-specific deterministic token prefixes (secrets — always on).
	// Catches low-entropy credential formats (e.g. Supabase sb_secret_) that
	// the entropy and betterleaks layers miss when captured in isolation.
	regions = append(regions, detectProviderTokens(s)...)

	// 4. Credentialed URIs (secrets — always on).
	for _, loc := range credentialedURIPattern.FindAllStringIndex(s, -1) {
		regions = append(regions, taggedRegion{region: region{loc[0], loc[1]}})
	}
	for _, loc := range credentialedDBURIPattern.FindAllStringIndex(s, -1) {
		regions = append(regions, taggedRegion{region: region{loc[0], loc[1]}})
	}

	// 5. Database and connection-string detection (secrets — always on).
	regions = append(regions, detectConnectionStrings(s)...)

	// 6. Credentials named by their surroundings (secrets — always on).
	regions = append(regions, detectCredentialValues(s)...)
	regions = append(regions, detectKeyedCredentials(s)...)
	regions = append(regions, detectLoginPasswords(s)...)

	// 7. PII detection (on by default, and only on a full scan: a
	// protected field keeping its PII is a standing decision of its own,
	// see redactReadings).
	if full {
		for _, r := range detectPII(getPIIPatterns(), s) {
			r.fullScanOnly = true
			regions = append(regions, r)
		}
	}

	return regions
}

// applyRegions sorts, merges, and replaces the given regions in s, returning
// the redacted string. Returns s unchanged when regions is empty.
func applyRegions(s string, regions []taggedRegion) string {
	if len(regions) == 0 {
		return s
	}

	sort.Slice(regions, func(i, j int) bool {
		if regions[i].start != regions[j].start {
			return regions[i].start < regions[j].start
		}
		if regions[i].end != regions[j].end {
			return regions[i].end > regions[j].end // larger region first
		}
		return regions[i].label < regions[j].label // deterministic tie-break
	})
	merged := []taggedRegion{regions[0]}
	for _, r := range regions[1:] {
		last := &merged[len(merged)-1]
		if r.start <= last.end {
			if r.end > last.end {
				last.end = r.end
			}
			// Keep the existing label (first/larger region wins)
		} else {
			merged = append(merged, r)
		}
	}

	var b strings.Builder
	prev := 0
	for _, r := range merged {
		b.WriteString(s[prev:r.start])
		b.WriteString(replacementToken(r.label))
		prev = r.end
	}
	b.WriteString(s[prev:])
	return b.String()
}

func detectConnectionStrings(s string) []taggedRegion {
	if !strings.ContainsRune(s, '=') {
		return nil
	}
	var regions []taggedRegion
	for _, rule := range connectionStringRules {
		regions = append(regions, detectConnectionStringRule(s, rule)...)
	}
	return regions
}

func detectConnectionStringRule(s string, rule connectionStringRule) []taggedRegion {
	var regions []taggedRegion
	for _, loc := range rule.pattern.FindAllStringIndex(s, -1) {
		start, end := loc[0], trimConnectionStringEnd(s, loc[0], loc[1])
		if start >= end {
			continue
		}
		if rule.hasSecret(s[start:end]) {
			regions = append(regions, taggedRegion{region: region{start, end}})
		}
	}
	return regions
}

func trimConnectionStringEnd(s string, start, end int) int {
	for end > start {
		switch s[end-1] {
		case '.', ',', ';', ':', '!', '?', ')', ']':
			end--
		default:
			return end
		}
	}
	return end
}

func hasJDBCPassword(candidate string) bool {
	if !strings.HasPrefix(strings.ToLower(candidate), "jdbc:") {
		return false
	}
	return hasNonPlaceholderPasswordAssignment(candidate)
}

// hasDatabaseURLSecret reports whether a database URL carries a password
// in its query string. databaseURLPattern already settled the scheme.
//
// The search runs on the raw text through the same assignment regex the
// JDBC and keyword-DSN rules use. It went through url.Parse and Query
// until 2026-08-14, and Query silently drops any pair whose value holds
// an invalid percent escape: a password containing a bare '%' made this
// answer "no password here" and left the whole URL unmasked. Redaction
// must not fail open on a parsing quirk.
func hasDatabaseURLSecret(candidate string) bool {
	return hasNonPlaceholderPasswordAssignment(candidate)
}

func hasKeywordDSNPassword(candidate string) bool {
	return keywordHostPattern.MatchString(candidate) &&
		keywordUserPattern.MatchString(candidate) &&
		hasNonPlaceholderPasswordAssignment(candidate)
}

func hasSemicolonConnectionPassword(candidate string) bool {
	return semicolonServerPattern.MatchString(candidate) &&
		semicolonUserPattern.MatchString(candidate) &&
		hasNonPlaceholderPasswordAssignment(candidate)
}

func detectCredentialValues(s string) []taggedRegion {
	var regions []taggedRegion
	for _, loc := range credentialValuePattern.FindAllStringSubmatchIndex(s, -1) {
		if len(loc) < 6 || loc[4] < 0 || loc[5] < 0 {
			continue
		}
		start, end := unquoteRange(s, loc[4], loc[5])
		if start == loc[4] {
			// Unquoted, so where the value ends is a judgement rather than
			// something the text states. Quotes state it, and are left alone.
			end = boundedValueEnd(s, start, end)
		}
		if hasNonPlaceholderPasswordValue(s[start:end]) {
			regions = append(regions, taggedRegion{region: region{start, end}})
		}
	}
	return regions
}

// boundedValueEnd shortens an unquoted credential value at the first
// separator that is followed by another assignment. Erring long is the
// safe direction here: too much masked costs context in an uploaded
// record, too little puts the tail of a password on the wire.
func boundedValueEnd(s string, start, end int) int {
	if loc := assignmentTail.FindStringIndex(s[start:end]); loc != nil {
		return start + loc[0]
	}
	return end
}

func unquoteRange(s string, start, end int) (int, int) {
	if end-start < 2 {
		return start, end
	}
	first, last := s[start], s[end-1]
	if (first == '"' && last == '"') || (first == '\'' && last == '\'') {
		return start + 1, end - 1
	}
	return start, end
}

func hasNonPlaceholderPasswordAssignment(candidate string) bool {
	for _, loc := range passwordAssignmentRegex.FindAllStringSubmatchIndex(candidate, -1) {
		if len(loc) >= 4 && loc[2] >= 0 && loc[3] >= 0 {
			start, end := unquoteRange(candidate, loc[2], loc[3])
			if hasNonPlaceholderPasswordValue(candidate[start:end]) {
				return true
			}
		}
	}
	return false
}

func hasNonPlaceholderPasswordValue(value string) bool {
	return value != "" && !isPlaceholderSecretValue(value)
}

func isPlaceholderSecretValue(value string) bool {
	trimmed := strings.Trim(strings.TrimSpace(value), `"'`)
	if trimmed == "" {
		return true
	}
	if isBracketedPlaceholder(trimmed) {
		return true
	}
	if strings.HasPrefix(trimmed, "${") && strings.HasSuffix(trimmed, "}") {
		return true
	}
	if len(trimmed) <= placeholderMaxLength {
		if _, ok := placeholderSecretValues[strings.ToLower(trimmed)]; ok {
			return true
		}
	}
	return isRepeatedCharPlaceholder(trimmed)
}

// bracketedPlaceholderInteriorRE matches the inside of a "<…>" placeholder
// shape: lowercase letters joined by `-` or `_`. Digits, mixed case, and
// special chars are rejected so values like `<hunter2>` or `<RealPassword>`
// still fall through to redaction.
var bracketedPlaceholderInteriorRE = regexp.MustCompile(`^[a-z][a-z_-]*$`)

// isBracketedPlaceholder reports whether s is a "<name>" doc placeholder
// (e.g. "<password>", "<your-db-password>"). The minimum total length of 5
// keeps this from firing on `<a>` / `<ab>`.
func isBracketedPlaceholder(s string) bool {
	if len(s) < 5 || s[0] != '<' || s[len(s)-1] != '>' {
		return false
	}
	return bracketedPlaceholderInteriorRE.MatchString(s[1 : len(s)-1])
}

// isRepeatedCharPlaceholder reports whether s is a run of a single masking
// character commonly used to redact values in docs and screenshots, e.g.
// "***", "xxxx", "XXXX", "....", "----". The minimum length of 3 keeps single-char
// or 2-char values like `x` or `**` from being treated as masks.
func isRepeatedCharPlaceholder(s string) bool {
	if len(s) < 3 {
		return false
	}
	first := s[0]
	switch first {
	case '*', 'x', 'X', '.', '-':
	default:
		return false
	}
	for i := 1; i < len(s); i++ {
		if s[i] != first && (s[i]|0x20 != 'x' || first|0x20 != 'x') {
			return false
		}
	}
	return true
}

// isCredentialJSONValue is the document walk's verdict on one key and
// its value. A DB-prefixed password key, or a bare password key in a
// credential-shaped object, makes any non-placeholder value a
// credential. Any other key that names a secret needs a value shaped
// like one: the same verdict findKeyedValues reaches in text.
func isCredentialJSONValue(key, value string, credentialContext bool) bool {
	if !hasNonPlaceholderPasswordValue(value) {
		return false
	}
	normalized := normalizeCredentialJSONKey(key)
	if credentialJSONKeyRegex.MatchString(normalized) ||
		credentialContext && genericPasswordKeyRegex.MatchString(normalized) {
		return true
	}
	return namesOpaqueSecret(key, value)
}

func isCredentialJSONObject(obj map[string]any) bool {
	var hasHost, hasUser bool
	for key := range obj {
		switch normalizeCredentialJSONKey(key) {
		case "host", "hostname", "server", "addr", "address", "datasource", "data_source":
			hasHost = true
		case "user", "username", "userid", "user_id", "uid":
			hasUser = true
		}
		if hasHost && hasUser {
			return true
		}
	}
	return false
}

// embeddedJSONDocument parses a string value that is itself a JSON
// object or array, so the walk can enter it. The brace test comes first:
// most string values are prose, and a parse attempt on every one of them
// is the whole cost of this decision.
func embeddedJSONDocument(value string) (any, bool) {
	trimmed := strings.TrimSpace(value)
	if len(trimmed) < 2 {
		return nil, false
	}
	switch {
	case trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}':
	case trimmed[0] == '[' && trimmed[len(trimmed)-1] == ']':
	default:
		return nil, false
	}
	var document any
	if err := json.Unmarshal([]byte(trimmed), &document); err != nil {
		return nil, false
	}
	return document, true
}

func normalizeCredentialJSONKey(key string) string {
	key = strings.ToLower(strings.TrimSpace(key))
	key = strings.ReplaceAll(key, "-", "_")
	key = strings.ReplaceAll(key, " ", "_")
	// Flattened-config exporters (Spring, dotnet, Hashicorp Vault) emit dotted keys
	// like "db.password" or "mysql.root.password"; treat them like underscored.
	key = strings.ReplaceAll(key, ".", "_")
	return key
}

// Masker masks the JSON content of many records against one memo of
// string values. The two readings of a string value depend on the value
// alone, so a value the Masker has masked once is not scanned again. The
// rawcalls of one session repeat the system prompt, the tools and every
// earlier message in each request, and most of their string values are
// such repeats.
//
// The memo keeps every distinct string value until the Masker is
// dropped, so a Masker lives for one batch. It is not safe for
// concurrent use.
type Masker struct {
	memo valueMemo
}

// NewMasker returns a Masker with an empty memo.
func NewMasker() *Masker {
	return &Masker{memo: valueMemo{}}
}

// JSONLBytes redacts secrets in JSONL-formatted byte content and returns
// the result as RedactedBytes, certifying the output has been through
// redaction. The output is the same as with an empty memo.
func (m *Masker) JSONLBytes(b []byte) (RedactedBytes, error) {
	return jsonlBytes(b, m.memo)
}

// jsonlBytes is JSONLBytes against memo; a nil memo remembers nothing.
func jsonlBytes(b []byte, memo valueMemo) (RedactedBytes, error) {
	if err := requireDetector(); err != nil {
		return RedactedBytes{}, err
	}
	s := string(b)
	redacted, err := jsonlContent(s, memo)
	if err != nil {
		return RedactedBytes{}, err
	}
	if redacted == s {
		return RedactedBytes{data: b}, nil
	}
	return RedactedBytes{data: []byte(redacted)}, nil
}

// requireDetector returns an error when the pattern layer cannot run.
// The pattern layer is not optional: content it never saw cannot be
// certified as redacted, so the refusal travels as an error and the
// batch packer turns it into a quarantined record rather than shipping
// it. Failing closed is the only reading of "unredacted data never
// leaves the machine" that survives a detector that will not load.
// 2026-08-25.
func requireDetector() error {
	if _, err := loadDetector(); err != nil {
		return fmt.Errorf("redact: the pattern-based secret detector is unavailable, so this content cannot be masked: %w", err)
	}
	return nil
}

// jsonlContent parses each line as JSON to determine which string values
// need redaction, then performs targeted replacements on the raw JSON bytes.
// Lines with no secrets are returned unchanged, preserving original formatting.
//
// For multi-line JSON content (e.g., pretty-printed single JSON objects like
// OpenCode export), the function first attempts to parse the entire content as
// a single JSON value. This ensures field-aware redaction (which skips ID fields)
// is used instead of falling back to entropy-based detection on raw text lines,
// which would corrupt high-entropy identifiers.
//
// A document or line that names a key twice in one object is scanned as
// raw text instead, like a line that does not parse; see
// hasDuplicateJSONKeys.
func jsonlContent(content string, memo valueMemo) (string, error) {
	// Try parsing the entire content as a single JSON value first.
	// Uses a streaming decoder to avoid copying the full content into []byte.
	// After decoding, attempts a second Decode to confirm EOF — if it succeeds,
	// the content is JSONL (multiple values) and we fall through to line-by-line.
	trimmed := strings.TrimSpace(content)
	if len(trimmed) > 0 {
		dec := json.NewDecoder(strings.NewReader(trimmed))
		var parsed any
		if err := dec.Decode(&parsed); err == nil && isSingleJSONValue(dec) {
			if hasDuplicateJSONKeys(trimmed) {
				return redactString(content), nil
			}
			// Content is a single JSON value (object/array) — redact field-aware.
			masked, _, err := spliceFieldAware(content, parsed, memo, nil)
			return masked, err
		}
	}

	// Fall back to line-by-line JSONL processing.
	lines := strings.Split(content, "\n")
	var b strings.Builder
	for i, line := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		result, err := jsonlLine(line, region{}, memo)
		if err != nil {
			return "", err
		}
		b.WriteString(result)
	}
	return b.String(), nil
}

// jsonlLine masks one line of JSONL content. keep is the byte range of
// one string token in line, quotes included, that is left exactly as it
// is: no layer reads its value, and no replacement reaches it. The zero
// region keeps nothing.
//
// The kept token is read as an empty string while the line is decoded,
// so no reading of its value is collected. A line that is not one JSON
// value, or that names a key twice, is scanned whole as raw text, the
// kept token included: its decoded form cannot be trusted to match its
// bytes, and masking too much is the safe side of that.
func jsonlLine(line string, keep region, memo valueMemo) (string, error) {
	decoded := line
	if keep != (region{}) {
		decoded = line[:keep.start] + `""` + line[keep.end:]
	}
	trimmed := strings.TrimSpace(decoded)
	if trimmed == "" {
		return line, nil
	}
	parsed, ok := decodeJSONLLine(trimmed)
	if !ok {
		return redactString(line), nil
	}
	repls, _ := collectJSONLReplacements(parsed, memo, nil)
	return applyJSONReplacements(line, repls, keep)
}

// decodeJSONLLine decodes one trimmed JSONL line for the field-aware
// pass. ok is false when the line is not one JSON value or names a key
// twice. That is not a failure of the line: the caller falls back to
// the raw-text scan, which reads every byte, so the decode error is
// dropped here on purpose.
func decodeJSONLLine(trimmed string) (parsed any, ok bool) {
	if json.Unmarshal([]byte(trimmed), &parsed) != nil || hasDuplicateJSONKeys(trimmed) {
		return nil, false
	}
	return parsed, true
}

// spliceFieldAware is the field-aware pass: the replacements collected
// from parsed, the decoded form of content, are applied to the raw text
// of content. inherited and credentials are the credential verdicts
// collectJSONLReplacements takes in and gives back.
func spliceFieldAware(content string, parsed any, memo valueMemo, inherited map[string]bool) (masked string, credentials map[string]bool, err error) {
	repls, credentials := collectJSONLReplacements(parsed, memo, inherited)
	masked, err = applyJSONReplacements(content, repls, region{})
	return masked, credentials, err
}

// applyJSONReplacements applies collected (original, redacted) string pairs
// to the raw JSON text, replacing the string tokens whose *decoded* value
// matches a collected original. Returns s unchanged if repls is empty or if
// nothing matched, preserving the original formatting byte for byte.
//
// Matching must be on the decoded value, never on a re-encoded form of the
// original: collectJSONLReplacements works on values decoded by
// encoding/json, while the raw text is free to spell any of them differently
// — `—` for an em dash, `\/` for a slash, upper- or lower-case hex. A byte
// search for one spelling silently misses the others, and a silent miss here
// is a secret leaving the machine unmasked.
//
// The string token that starts at keep.start is left as it is, whatever
// the replacements say; the zero region keeps no token.
func applyJSONReplacements(s string, repls []jsonReplacement, keep region) (string, error) {
	if len(repls) == 0 {
		return s, nil
	}

	// keyed replacements apply only to the value of that exact key; unkeyed
	// ones apply to any string token, which is what the previous ReplaceAll
	// did and what array elements (collected with an empty key) rely on.
	keyed := make(map[string]map[string]encodedReplacement)
	unkeyed := make(map[string]encodedReplacement, len(repls))
	// elementCredential holds the verdicts that may reach only a token
	// with no owning key. They are kept out of unkeyed because unkeyed is
	// also the fallback for an object value no keyed replacement claims,
	// and a value-level credential reading must never overrule a field
	// that was judged on its own key. 2026-09-16.
	elementCredential := make(map[string]encodedReplacement)
	for _, r := range repls {
		enc, err := encodeReplacement(r)
		if err != nil {
			return "", err
		}
		if r.elementOnly {
			elementCredential[r.original] = enc
			continue
		}
		if r.key == "" {
			unkeyed[r.original] = enc
			continue
		}
		byValue := keyed[r.key]
		if byValue == nil {
			byValue = make(map[string]encodedReplacement)
			keyed[r.key] = byValue
		}
		byValue[r.original] = enc
	}

	// The enclosing containers. The top of the stack tells a value token which
	// key owns it; a token directly inside an array has no owning key, which is
	// how array elements stay restricted to the unkeyed replacements.
	//
	// The field policy is enforced here, on the applying side, so that it holds
	// for every replacement regardless of where it was collected: a protected
	// field keeps its observed value even when an unkeyed (array-element)
	// replacement collides with it. keyPolicy is the policy of the value owned
	// by the current key; container is the policy a container living anywhere
	// inside a protected field's subtree inherits.
	//
	// The two are kept apart all the way down, including across an array: an
	// array owned by a protected key inherits that key's policy for its own
	// elements (keyPolicy) but never as a container policy, or the protection
	// would reach into objects nested inside it. See the note on
	// enteringObjectPolicy. 2026-09-02.
	type frame struct {
		isObject  bool
		container fieldPolicy
		keyPolicy fieldPolicy
		key       string
	}
	var stack []frame
	valuePolicy := func() fieldPolicy {
		if len(stack) == 0 {
			return policyScan
		}
		top := stack[len(stack)-1]
		return stricter(top.container, top.keyPolicy)
	}
	// A protected key covers its scalar value and an array it owns (an ids
	// array keeps its elements). An object value, though, re-enters normal
	// evaluation: its fields carry their own names, so each is judged on its
	// own key rather than inheriting an ancestor id/signature/path key's
	// policy. Only a genuine container-wide policy reaches into a nested
	// object.
	//
	// "Wherever it sits" is the whole of that rule, and an array used to
	// break it: the array frame folded the owning key's policy into its
	// container policy, which does reach into nested objects. So an object
	// inside an array owned by a protected key inherited that key's policy
	// after all — under a *signature key (policyVerbatim) every field of
	// every such object went out past all seven layers, and under an
	// *id/*ids/path key past the entropy and PII layers, while the same
	// object written as the key's direct value was masked normally. The
	// shape is not exotic: a recorded request body carries tool schemas and
	// tool_use inputs whose keys third-party tools choose, so
	// {"record_ids":[{...}]} is ordinary traffic. 2026-09-02.
	enteringObjectPolicy := func() fieldPolicy {
		if len(stack) == 0 {
			return policyScan
		}
		return stack[len(stack)-1].container
	}

	var b strings.Builder
	i, written := 0, 0
	for i < len(s) {
		switch s[i] {
		case '{':
			stack = append(stack, frame{isObject: true, container: enteringObjectPolicy()})
			i++
		case '[':
			// Both halves of the owner's policy travel into the array, and
			// stay apart: container is what anything below inherits, keyPolicy
			// covers this array's own elements. A nested array therefore keeps
			// the element protection, and a nested object does not.
			stack = append(stack, frame{container: enteringObjectPolicy(), keyPolicy: valuePolicy()})
			i++
		case '}', ']':
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			i++
		case '"':
			end, ok := jsonStringEnd(s, i)
			if !ok {
				// Unterminated string: the text is not the valid JSON the
				// caller parsed. Leave the remainder alone rather than risk
				// mangling it.
				i = len(s)
				continue
			}
			if keep != (region{}) && i == keep.start {
				i = end
				continue
			}
			value, decoded := decodeJSONStringToken(s[i:end])
			// In valid JSON only an object key can be followed by ':'.
			isKey := false
			if p := skipJSONWhitespace(s, end); p < len(s) && s[p] == ':' {
				isKey = true
			}
			inObject := len(stack) > 0 && stack[len(stack)-1].isObject
			if isKey && inObject && decoded {
				stack[len(stack)-1].key = value
				stack[len(stack)-1].keyPolicy = jsonFieldPolicy(value)
			}
			// Keys are structure, never rewritten; values in protected
			// territory keep as much of their observed bytes as their
			// policy says.
			if policy := valuePolicy(); decoded && !isKey && policy != policyVerbatim {
				replJSON, found := "", false
				if inObject {
					replJSON, found = keyed[stack[len(stack)-1].key][value].forPolicy(policy)
				} else {
					// No owning key, so this token was never judged on one:
					// the credential reading some other occurrence's key
					// established is the only judgement there is.
					replJSON, found = elementCredential[value].forPolicy(policy)
				}
				if !found {
					replJSON, found = unkeyed[value].forPolicy(policy)
				}
				if found {
					if written == 0 {
						b.Grow(len(s))
					}
					b.WriteString(s[written:i])
					b.WriteString(replJSON)
					written = end
				}
			}
			i = end
		default:
			i++
		}
	}
	if written == 0 {
		return s, nil
	}
	b.WriteString(s[written:])
	return b.String(), nil
}

// encodedReplacement is one collected replacement as the applying side
// needs it: the JSON encoding of each reading, empty when that reading
// leaves the value alone. Absent rather than equal-to-the-original, so
// the lookup itself answers found/not-found.
type encodedReplacement struct {
	full          string
	deterministic string
}

// forPolicy picks the reading a field under policy gets. policyVerbatim
// never reaches here: applyJSONReplacements looks nothing up under it.
func (e encodedReplacement) forPolicy(policy fieldPolicy) (string, bool) {
	if policy == policyDeterministic {
		return e.deterministic, e.deterministic != ""
	}
	return e.full, e.full != ""
}

func encodeReplacement(r jsonReplacement) (encodedReplacement, error) {
	var enc encodedReplacement
	var err error
	if r.redacted != r.original {
		if enc.full, err = encodeReplacementReading(r.redacted); err != nil {
			return encodedReplacement{}, err
		}
	}
	if r.deterministic != r.original {
		if enc.deterministic, err = encodeReplacementReading(r.deterministic); err != nil {
			return encodedReplacement{}, err
		}
	}
	return enc, nil
}

// encodeReplacementReading is jsonEncodeString with the one reading every
// credential verdict produces encoded once: a record with a credential in
// it carries that reading for each key that named it and for each array
// element it reached.
func encodeReplacementReading(reading string) (string, error) {
	if reading == redactedPlaceholder {
		return redactedPlaceholderJSON, nil
	}
	return jsonEncodeString(reading)
}

// jsonStringEnd returns the index just past the closing quote of the JSON
// string token that starts at s[start], which must be '"'.
func jsonStringEnd(s string, start int) (int, bool) {
	for i := start + 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++ // skip the escaped byte; the loop's i++ steps past it
		case '"':
			return i + 1, true
		}
	}
	return 0, false
}

// decodeJSONStringToken decodes a complete JSON string token (quotes included)
// to its Go string value. Tokens without escapes — the overwhelming majority —
// take a substring instead of a round trip through encoding/json.
func decodeJSONStringToken(tok string) (string, bool) {
	if len(tok) < 2 {
		return "", false
	}
	if strings.IndexByte(tok, '\\') < 0 {
		return tok[1 : len(tok)-1], true
	}
	var v string
	if err := json.Unmarshal([]byte(tok), &v); err != nil {
		return "", false
	}
	return v, true
}

func skipJSONWhitespace(s string, i int) int {
	for i < len(s) && isJSONWhitespace(s[i]) {
		i++
	}
	return i
}

func isJSONWhitespace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

// isSingleJSONValue returns true if the decoder has reached EOF (no more
// top-level values). This distinguishes a single JSON value (e.g., pretty-printed
// object) from JSONL (multiple concatenated values). We attempt a second Decode
// and require io.EOF rather than relying on dec.More(), which is documented for
// use inside arrays/objects and not for top-level value boundaries.
func isSingleJSONValue(dec *json.Decoder) bool {
	var discard json.RawMessage
	return dec.Decode(&discard) == io.EOF
}

// hasDuplicateJSONKeys reports whether some object in the JSON value s
// names the same key twice. encoding/json keeps the last of the two, so
// the earlier value never reaches collectJSONLReplacements while the raw
// bytes still carry it: a secret there would leave the machine in a
// record that reads as masked. Such content is scanned as raw text,
// which sees every byte.
//
// Keys are compared decoded, as the decoder compares them, so "a" and
// "\u0061" are the same key. s must already have decoded as one value;
// a token error then cannot occur and reports false.
func hasDuplicateJSONKeys(s string) bool {
	return valueHasDuplicateKeys(json.NewDecoder(strings.NewReader(s)))
}

// duplicateKeyListMax is how many keys of one object are compared by a
// linear search before they move to a map. Session file objects have a
// handful of keys, where a map per object is the larger cost; a tool
// result can hold an object of thousands, where the search is quadratic.
const duplicateKeyListMax = 16

// valueHasDuplicateKeys reads exactly one JSON value from dec and reports
// whether an object within it names a key twice.
func valueHasDuplicateKeys(dec *json.Decoder) bool {
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	switch tok {
	case json.Delim('{'):
		var (
			list []string
			set  map[string]struct{}
		)
		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				return false
			}
			key, _ := tok.(string)
			switch {
			case set != nil:
				if _, dup := set[key]; dup {
					return true
				}
				set[key] = struct{}{}
			case slices.Contains(list, key):
				return true
			case len(list) == duplicateKeyListMax:
				set = make(map[string]struct{}, duplicateKeyListMax+1)
				for _, k := range list {
					set[k] = struct{}{}
				}
				set[key] = struct{}{}
				list = nil
			default:
				list = append(list, key)
			}
			if valueHasDuplicateKeys(dec) {
				return true
			}
		}
	case json.Delim('['):
		for dec.More() {
			if valueHasDuplicateKeys(dec) {
				return true
			}
		}
	default:
		return false
	}
	_, _ = dec.Token() // the closing delimiter
	return false
}

// collectJSONLReplacements walks a parsed JSON value and collects unique
// string replacements. Protected fields are not excluded here: the skip
// policy lives in applyJSONReplacements, the one place that decides what
// gets rewritten. The readings of each string value come from memo.
//
// inherited holds the credential verdicts of the documents that enclose
// v, nil at the top level; credentials holds those and every verdict
// reached in v or in a document embedded in it.
func collectJSONLReplacements(v any, memo valueMemo, inherited map[string]bool) (repls []jsonReplacement, credentials map[string]bool) {
	seen := make(map[string]int)
	// credentials collects the values some key named a credential.
	// An array has no field names, so its elements are walked with an
	// empty key (see the []any arm below) and isCredentialJSONValue
	// can never reach them: until 2026-09-16 the same secret in
	// {"db":{"password":"hunter2hunter",…}} and in
	// {"argv":[…,"hunter2hunter"]} was masked in the first place and
	// shipped verbatim in the second, since a low-entropy password
	// matches no format layer and sits far under the entropy threshold.
	// A record that reads as redacted while still carrying the credential
	// is the worse of the two failures — nobody looks at it again.
	//
	// The verdict reaches array elements and nothing else. A field with a
	// key of its own was judged on that key, and a sibling note holding
	// the same text is prose, not a second copy of the credential;
	// masking it would overrule a judgement this pass already made. An
	// element has no such judgement to overrule.
	//
	// A string value that is itself a JSON document is walked as a
	// document of its own (see valueMemo.readings), and the verdict
	// crosses that boundary both ways: a key inside the document reaches
	// an element outside it, and a key outside reaches an element inside.
	// Until 2026-11-04 each walk kept its own set, and the password in
	// {"tool_input":"{\"password\":\"hunter2hunter\",…}","argv":["hunter2hunter"]}
	// was masked inside the document and shipped verbatim in argv.
	// Outward, the verdicts found inside a document come back with its
	// readings. Inward, the document is read again with the whole set,
	// in the pass below the walk.
	credentials = maps.Clone(inherited)
	credential := func(val string) {
		if credentials == nil {
			credentials = make(map[string]bool)
		}
		credentials[val] = true
	}
	// documents lists the string values that are a JSON document, each
	// with the verdicts found inside it, for the pass below the walk.
	type embeddedDocument struct {
		key, value  string
		credentials map[string]bool
	}
	var documents []embeddedDocument
	// record files one reading of one value under the key it was seen
	// with. Every collection point goes through here so the dedup rule
	// below is stated once.
	record := func(key, val, redacted, deterministic string, credential bool) {
		if redacted == val && deterministic == val {
			return
		}
		seenKey := key + "\x00" + val
		if idx, ok := seen[seenKey]; ok {
			// The same key and value can sit in a credential-shaped
			// object ({"password":…,"host":…,"user":…}) and an ordinary
			// one at once, and the credentialContext half of the verdict
			// below belongs to the enclosing object, not to the pair. Go
			// randomizes map iteration, so before 2026-09-04 whichever
			// occurrence walk reached first won and the other was
			// dropped here — the same document redacted to "REDACTED" on
			// one run and "REDACTED/rest" on the next.
			//
			// applyJSONReplacements is keyed by (key, original) and can
			// hold exactly one verdict for the pair, so the dedup cannot
			// be made finer; it has to be made decidable. The credential
			// reading wins, whichever occurrence arrived first.
			if credential {
				repls[idx].redacted = redactedPlaceholder
				repls[idx].deterministic = redactedPlaceholder
			}
			return
		}
		seen[seenKey] = len(repls)
		repls = append(repls, jsonReplacement{
			key:           key,
			original:      val,
			redacted:      redacted,
			deterministic: deterministic,
		})
	}
	var walk func(key string, credentialContext bool, v any)
	walk = func(key string, credentialContext bool, v any) {
		switch val := v.(type) {
		case map[string]any:
			// An image/base64 object carries a binary payload in its data
			// field: that value is preserved verbatim, but the object's other
			// fields (captions, ids, arbitrary siblings) are still text and
			// are scanned normally.
			skipPayload := shouldSkipJSONLObject(val)
			childCredentialContext := credentialContext || isCredentialJSONObject(val)
			for k, child := range val {
				if skipPayload && k == "data" {
					continue
				}
				walk(k, childCredentialContext, child)
			}
		case []any:
			for _, child := range val {
				walk("", credentialContext, child)
			}
		case string:
			// Both readings are collected because the applying side, not
			// this one, knows which a given occurrence gets: the same value
			// can sit in a protected field and an ordinary one at once.
			r := memo.readings(val)
			redacted, deterministic := r.redacted, r.deterministic
			// The key itself says this value is a password, so the whole
			// value goes — never just the parts the pattern layers caught.
			// Until 2026-08-14 this ran only when redactString had changed
			// nothing, which inverted the guarantee: a password holding one
			// recognizable token kept the rest of itself in the clear,
			// while one nothing recognized was masked entirely. It is a
			// key-name verdict, not an entropy one, so it holds under both.
			credentialKey := isCredentialJSONValue(key, val, credentialContext)
			if credentialKey {
				redacted, deterministic = redactedPlaceholder, redactedPlaceholder
			}
			record(key, val, redacted, deterministic, credentialKey)
			if credentialKey && key != "" {
				credential(val)
			}
			for inner := range r.credentials {
				credential(inner)
			}
			if r.document {
				documents = append(documents, embeddedDocument{key: key, value: val, credentials: r.credentials})
			}
		}
	}
	walk("", false, v)

	// A verdict from outside a document reaches the array elements inside
	// it only when the document is read again with it. The readings a
	// document already has were taken with the verdicts found inside it,
	// so only a verdict from elsewhere whose value the document can hold
	// calls for the second reading, and that reading is not memoized: it
	// is not a property of the document alone. The text layers run again
	// only when the second reading changed the document.
	for _, d := range documents {
		if !verdictFromOutsideMayReach(d.value, d.credentials, credentials) {
			continue
		}
		seenKey := d.key + "\x00" + d.value
		idx, recorded := seen[seenKey]
		if recorded && repls[idx].redacted == redactedPlaceholder && repls[idx].deterministic == redactedPlaceholder {
			continue
		}
		document, ok := embeddedJSONDocument(d.value)
		if !ok {
			continue
		}
		masked, _, err := spliceFieldAware(d.value, document, memo, credentials)
		if err != nil || masked == d.value {
			continue
		}
		redacted, deterministic := redactReadings(masked)
		if recorded {
			repls[idx].redacted, repls[idx].deterministic = redacted, deterministic
			continue
		}
		seen[seenKey] = len(repls)
		repls = append(repls, jsonReplacement{
			key:           d.key,
			original:      d.value,
			redacted:      redacted,
			deterministic: deterministic,
		})
	}

	for val := range credentials {
		repls = append(repls, jsonReplacement{
			original:      val,
			redacted:      redactedPlaceholder,
			deterministic: redactedPlaceholder,
			elementOnly:   true,
		})
	}
	return repls, credentials
}

// verdictFromOutsideMayReach reports whether a verdict in all that is
// not in own, the verdicts found inside the document text, may name a
// string token of text. A value every encoder spells literally is looked
// for as bytes; any other value may be spelled with escapes the bytes
// would miss, so it is taken as present and the document is read again.
func verdictFromOutsideMayReach(text string, own, all map[string]bool) bool {
	for val := range all {
		if own[val] {
			continue
		}
		if !spelledLiterallyInJSON(val) || strings.Contains(text, val) {
			return true
		}
	}
	return false
}

// spelledLiterallyInJSON reports whether every JSON encoder writes s
// into a string token byte for byte. The grammar lets an encoder escape
// any character, and encoders escape more than the quote, the backslash
// and the control characters: the default .NET encoder escapes the plus
// sign, the backtick and the HTML characters, and others escape the
// slash, the apostrophe or everything outside ASCII. A list of escaped
// characters cannot be complete, so only the characters
// alwaysLiteralInJSON accepts count as literal. A value taken as not
// literal costs one more reading of the document; it never masks more.
func spelledLiterallyInJSON(s string) bool {
	for i := range len(s) {
		if !alwaysLiteralInJSON(s[i]) {
			return false
		}
	}
	return true
}

func alwaysLiteralInJSON(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		return true
	}
	return strings.IndexByte(" _.:@=,;-", c) >= 0
}

// valueMemo maps a string value to its readings. A nil valueMemo
// remembers nothing.
//
// The readings are taken before a credential key overrides them: that
// verdict belongs to the key and the enclosing object of one occurrence,
// not to the value, so it is decided again for each occurrence and never
// stored here. The verdicts reached inside a value that is itself a
// document are the opposite case: the keys that reached them are part of
// the value, so they are stored with it.
type valueMemo map[string]valueReadings

// valueReadings is what one scan of a value established. document says
// the value is a JSON document the walk entered; credentials holds the
// values a key inside that document named a credential, nil when there
// are none.
type valueReadings struct {
	redacted, deterministic string
	document                bool
	credentials             map[string]bool
}

// readings returns the readings of val, and scans val only when the memo
// does not hold it. Every reading depends on val alone. A reading that
// leaves val as it is shares the bytes of the key.
func (m valueMemo) readings(val string) valueReadings {
	if r, ok := m[val]; ok {
		return r
	}
	// A string value that is itself a JSON document is walked as one
	// document, so every rule the structured side owns — key
	// normalization, the credential-shaped enclosing object, the field
	// policies — reaches the values inside it. A rawcall carries JSON
	// inside JSON constantly: a tool_result's content, an MCP answer, a
	// `Read` of a .json config file all arrive as a string holding a
	// document, and its keys are the same keys. The text layers still run
	// afterwards over what the document walk left, which is what covers
	// the key names themselves and anything spanning two tokens.
	//
	// The re-entry terminates: every string reached inside the document
	// is strictly shorter than the string that holds it. A document the
	// walk cannot re-apply falls back to the string as it arrived, which
	// the text layers still scan.
	var r valueReadings
	text := val
	if document, ok := embeddedJSONDocument(val); ok {
		if masked, credentials, err := spliceFieldAware(val, document, m, nil); err == nil {
			text = masked
			r.document = true
			r.credentials = credentials
		}
	}
	r.redacted, r.deterministic = redactReadings(text)
	if m != nil {
		m[val] = r
	}
	return r
}

// fieldPolicy says how much of the detection stack the value (subtree
// included) owned by a JSON key is subject to. Enforced by
// applyJSONReplacements.
type fieldPolicy int

const (
	// policyScan applies every layer; the default for any key not named
	// below. policyDeterministic suppresses the entropy layer and keeps
	// the rest, so an observed value survives looking random while a
	// credential named by its own format is still masked. policyVerbatim
	// rewrites nothing at all.
	policyScan fieldPolicy = iota
	policyDeterministic
	policyVerbatim
)

// stricter returns the more protective of two policies, for a value that
// inherits one from its container and one from its own key.
func stricter(a, b fieldPolicy) fieldPolicy {
	if b > a {
		return b
	}
	return a
}

// jsonFieldPolicy classifies a JSON key.
//
// Protection here means protection from the entropy layer, which is the
// whole of what these keys ever needed: their values are high-entropy by
// nature, so layer 1 would mask them and corrupt an observed fact. Until
// 2026-08-31 it was all-or-nothing and suppressed the format layers too,
// which turned a naming coincidence into a hole: "id" is a suffix an
// enormous number of keys carry, and a credential under one of them —
// aws_access_key_id, a connection string under connection_id, a token in
// an *_ids array — went out in the clear past all seven layers.
//
// Signatures stay verbatim rather than dropping to deterministic: they
// are long enough that a format rule could collide with one by chance,
// and no signature is a credential worth masking, so relaxing them would
// buy nothing against a real if small risk.
func jsonFieldPolicy(key string) fieldPolicy {
	lower := strings.ToLower(key)

	// Signature fields: cryptographic attestations, not secrets. Covers
	// "signature" (Claude Code) and provider variants like
	// "thinkingSignature". Corrupting one cannot be recovered from by
	// reassembling the record later, so nothing rewrites them.
	if strings.HasSuffix(lower, "signature") {
		return policyVerbatim
	}

	// ID fields: message, tool-use, request, and session identities.
	if strings.HasSuffix(lower, "id") || strings.HasSuffix(lower, "ids") {
		return policyDeterministic
	}

	// Common path and directory fields from agent session records. These
	// appear frequently in tool calls and are structural, not secrets.
	// A git branch name is structural in the same way, and one that
	// carries a commit hash or a ticket id reads as random to the
	// entropy layer.
	switch lower {
	case "filepath", "file_path", "cwd", "root", "directory", "dir", "path", "gitbranch":
		return policyDeterministic
	}

	return policyScan
}

// shouldSkipJSONLObject reports whether the object carries a binary
// payload — "type":"image"/"image_url" or "type":"base64" — whose data
// field is preserved verbatim rather than scanned.
//
// Only "data" is exempt, and only because it is base64 bytes that no
// text layer can say anything useful about. A sibling "url" was exempt
// too until 2026-08-26, which had no such justification: a url is an
// ordinary short string, and it is the one shape that routinely carries
// a credential — userinfo (https://user:pass@host/x.png) or a signed
// query (?X-Amz-Credential=…&X-Amz-Signature=…). Because "type" is free
// text a model or an MCP tool writes into a recorded body, any tool
// result naming itself image_url handed such a url past all seven
// detection layers and out to the service unmasked.
//
// The type is matched exactly. It was a prefix match on "image" until
// 2026-08-14, but "type" is free text, so anything calling itself
// image_metadata carried its url and data past all seven layers.
func shouldSkipJSONLObject(obj map[string]any) bool {
	t, ok := obj["type"].(string)
	if !ok {
		return false
	}
	switch t {
	case "image", "image_url", "base64":
		return true
	}
	return false
}

func shannonEntropy(s string) float64 {
	if len(s) == 0 {
		return 0
	}
	var freq [256]int
	for i := range len(s) {
		freq[s[i]]++
	}
	length := float64(len(s))
	var entropy float64
	for _, count := range freq {
		if count == 0 {
			continue
		}
		p := float64(count) / length
		entropy -= p * math.Log2(p)
	}
	return entropy
}

// jsonEncodeString returns the JSON encoding of s without HTML escaping.
func jsonEncodeString(s string) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return "", fmt.Errorf("json encode string: %w", err)
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}
