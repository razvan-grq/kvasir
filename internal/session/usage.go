package session

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/razvan-grq/kvasir/internal/execution"
)

const (
	maxUsageScanBytes = 4 << 20 // 4 MiB cap on stdout scanned for usage
	maxUsageEvents    = 4096    // cap on top-level JSON values inspected
	maxNestingDepth   = 64      // cap on lexical container tracking depth
)

var errTrailingUsageData = errors.New("trailing data after usage JSON object")

type counterStatus uint8

const (
	counterUnset counterStatus = iota
	counterSet
	counterConflict
)

type intCounter struct {
	status counterStatus
	val    int64
}

func (c *intCounter) merge(val int64, ok, invalid bool) {
	if invalid {
		c.status = counterConflict
		c.val = 0
		return
	}
	if !ok {
		return
	}
	switch c.status {
	case counterUnset:
		c.status = counterSet
		c.val = val
	case counterSet:
		if c.val != val {
			c.status = counterConflict
			c.val = 0
		}
	case counterConflict:
	}
}

func (c intCounter) ptr() *int64 {
	if c.status != counterSet {
		return nil
	}
	v := c.val
	return &v
}

type floatCounter struct {
	status counterStatus
	val    float64
}

func (c *floatCounter) merge(val float64, ok, invalid bool) {
	if invalid {
		c.status = counterConflict
		c.val = 0
		return
	}
	if !ok {
		return
	}
	switch c.status {
	case counterUnset:
		c.status = counterSet
		c.val = val
	case counterSet:
		if c.val != val {
			c.status = counterConflict
			c.val = 0
		}
	case counterConflict:
	}
}

func (c floatCounter) ptr() *float64 {
	if c.status != counterSet {
		return nil
	}
	v := c.val
	return &v
}

type parsedInt struct {
	val     int64
	ok      bool
	invalid bool
}

type parsedFloat struct {
	val     float64
	ok      bool
	invalid bool
}

type parsedUsageEvent struct {
	eventType    string
	hasID        bool
	hasUsage     bool
	invalidUsage bool
	hasCost      bool
	input        parsedInt
	output       parsedInt
	cached       parsedInt
	cacheCreate  parsedInt
	reasoning    parsedInt
	total        parsedInt
	cost         parsedFloat
}

func (e parsedUsageEvent) hasAnyField() bool {
	return e.input.ok || e.output.ok || e.cached.ok || e.cacheCreate.ok || e.reasoning.ok || e.total.ok || e.cost.ok
}

func (e parsedUsageEvent) hasInvalidField() bool {
	return e.invalidUsage || e.input.invalid || e.output.invalid || e.cached.invalid || e.cacheCreate.invalid || e.reasoning.invalid || e.total.invalid || e.cost.invalid
}

type usageAccumulator struct {
	provider       string
	resumed        bool
	observedEvents int
	rejectedEvents int
	truncated      bool
	input          intCounter
	output         intCounter
	cached         intCounter
	cacheCreate    intCounter
	reasoning      intCounter
	total          intCounter
	cost           floatCounter
}

func (a *usageAccumulator) addEvent(ev parsedUsageEvent) {
	if ev.invalidUsage {
		a.rejectedEvents++
	}
	if !ev.hasAnyField() && !ev.hasInvalidField() {
		return
	}
	if !ev.hasAnyField() {
		if !ev.invalidUsage {
			a.rejectedEvents++
		}
		return
	}
	a.observedEvents++
	a.input.merge(ev.input.val, ev.input.ok, ev.input.invalid)
	a.output.merge(ev.output.val, ev.output.ok, ev.output.invalid)
	a.cached.merge(ev.cached.val, ev.cached.ok, ev.cached.invalid)
	a.cacheCreate.merge(ev.cacheCreate.val, ev.cacheCreate.ok, ev.cacheCreate.invalid)
	a.reasoning.merge(ev.reasoning.val, ev.reasoning.ok, ev.reasoning.invalid)
	a.total.merge(ev.total.val, ev.total.ok, ev.total.invalid)
	a.cost.merge(ev.cost.val, ev.cost.ok, ev.cost.invalid)
}

func (a *usageAccumulator) finalize() *execution.Usage {
	if a.observedEvents == 0 {
		return nil
	}
	u := execution.Usage{
		Provider:                 a.provider,
		InputTokens:              a.input.ptr(),
		OutputTokens:             a.output.ptr(),
		CachedInputTokens:        a.cached.ptr(),
		CacheCreationInputTokens: a.cacheCreate.ptr(),
		ReasoningTokens:          a.reasoning.ptr(),
		TotalTokens:              a.total.ptr(),
		ReportedCostUSD:          a.cost.ptr(),
		ObservedEvents:           a.observedEvents,
		RejectedEvents:           a.rejectedEvents,
	}
	u.Attribution = a.attribution()
	u.Coverage = a.coverage(u)
	return &u
}

func (a *usageAccumulator) attribution() execution.UsageAttribution {
	if a.observedEvents > 1 || a.truncated || a.rejectedEvents > 0 {
		return execution.AttributionAmbiguous
	}
	if a.resumed {
		return execution.AttributionCumulative
	}
	return execution.AttributionTurn
}

func (a *usageAccumulator) coverage(u execution.Usage) execution.UsageCoverage {
	if !u.HasAnyCounter() {
		return execution.CoverageUnknown
	}
	if u.ObservedEvents == 1 && u.RejectedEvents == 0 && !a.truncated &&
		u.Attribution != execution.AttributionAmbiguous && hasAllExpectedUsageFields(u) {
		return execution.CoverageComplete
	}
	return execution.CoveragePartial
}

func hasAllExpectedUsageFields(u execution.Usage) bool {
	switch u.Provider {
	case execution.UsageProviderCodex:
		return allPresent(u.InputTokens, u.OutputTokens, u.CachedInputTokens, u.ReasoningTokens)
	case execution.UsageProviderClaude:
		return u.ReportedCostUSD != nil && allPresent(u.InputTokens, u.OutputTokens, u.CachedInputTokens, u.CacheCreationInputTokens)
	case execution.UsageProviderGemini:
		return allPresent(u.InputTokens, u.OutputTokens, u.CachedInputTokens, u.ReasoningTokens, u.TotalTokens)
	default:
		return false
	}
}

func allPresent(vals ...*int64) bool {
	for _, v := range vals {
		if v == nil {
			return false
		}
	}
	return true
}

func normalizeUsageProvider(name string) string {
	switch strings.ToLower(name) {
	case "codex":
		return execution.UsageProviderCodex
	case "claude":
		return execution.UsageProviderClaude
	case "gemini", "agy":
		return execution.UsageProviderGemini
	default:
		return ""
	}
}

// extractExecutionUsage parses bounded, typed, provider-specific usage
// observations from stdout only. Stderr, nested objects, embedded JSON strings,
// and model names are ignored. Malformed output never returns an error.
func extractExecutionUsage(provider string, stdout []byte, resumed bool) *execution.Usage {
	norm := normalizeUsageProvider(provider)
	if norm == "" || len(stdout) == 0 {
		return nil
	}
	acc := usageAccumulator{provider: norm, resumed: resumed}
	raw := stdout
	if len(raw) > maxUsageScanBytes {
		raw = raw[:maxUsageScanBytes]
		acc.truncated = true
	}
	scanUsageStream(&acc, raw)
	return acc.finalize()
}

func scanUsageStream(acc *usageAccumulator, raw []byte) {
	seen := 0
	for len(raw) > 0 {
		line, rest, _ := bytes.Cut(raw, []byte{'\n'})
		trimmed := trimUsageLinePrefix(line)
		if len(trimmed) == 0 {
			raw = rest
			continue
		}
		startOffset := len(line) - len(trimmed)
		next, stop := dispatchUsageLine(acc, trimmed, rest, raw[startOffset:], &seen)
		if stop {
			return
		}
		raw = next
	}
}

func dispatchUsageLine(acc *usageAccumulator, trimmed, rest, span []byte, seen *int) ([]byte, bool) {
	switch trimmed[0] {
	case '{':
		if !nextEventAllowed(acc, seen) {
			return nil, true
		}
		return consumeUsageCandidate(acc, trimmed, rest, span)
	case '[':
		return consumeArrayCandidate(acc, trimmed, rest, span, seen)
	case '}', ']':
		acc.rejectedEvents++
		return nil, true
	default:
		if hasUncertainNesting(trimmed) {
			acc.rejectedEvents++
			return nil, true
		}
		return rest, false
	}
}

func nextEventAllowed(acc *usageAccumulator, seen *int) bool {
	*seen++
	if *seen > maxUsageEvents {
		acc.truncated = true
		return false
	}
	return true
}

func consumeArrayCandidate(acc *usageAccumulator, trimmed, rest, span []byte, seen *int) ([]byte, bool) {
	if !looksLikeJSONArrayStart(trimmed) {
		if hasUncertainNesting(trimmed) {
			acc.rejectedEvents++
			return nil, true
		}
		return rest, false
	}
	if !nextEventAllowed(acc, seen) {
		return nil, true
	}
	dec := jsontext.NewDecoder(bytes.NewReader(span))
	if err := dec.SkipValue(); err != nil {
		acc.rejectedEvents++
		if hasUncertainNesting(trimmed) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, true
		}
		return rest, false
	}
	return advanceAfterTopLevelValue(acc, span, int(dec.InputOffset()))
}

func advanceAfterTopLevelValue(acc *usageAccumulator, span []byte, consumed int) ([]byte, bool) {
	if consumed < 0 || consumed > len(span) {
		acc.rejectedEvents++
		return nil, true
	}
	tail, next, _ := bytes.Cut(span[consumed:], []byte{'\n'})
	if len(bytes.TrimSpace(tail)) > 0 {
		acc.rejectedEvents++
		return nil, true
	}
	return next, false
}

func consumeUsageCandidate(acc *usageAccumulator, trimmedLine, rest, span []byte) ([]byte, bool) {
	ev, err := decodeSingleLineUsage(acc.provider, trimmedLine)
	if err == nil {
		if isMatchingUsageEnvelope(acc.provider, ev) {
			acc.addEvent(ev)
		}
		return rest, false
	}
	if errors.Is(err, errTrailingUsageData) {
		acc.rejectedEvents++
		return nil, true
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		acc.rejectedEvents++
		if hasUncertainNesting(trimmedLine) {
			return nil, true
		}
		return rest, false
	}
	return consumeMultilineUsage(acc, rest, span)
}

func consumeMultilineUsage(acc *usageAccumulator, rest, span []byte) ([]byte, bool) {
	if len(rest) == 0 {
		acc.rejectedEvents++
		return nil, true
	}
	dec := jsontext.NewDecoder(bytes.NewReader(span))
	ev, err := decodeUsageObject(acc.provider, dec)
	if err != nil {
		acc.rejectedEvents++
		return nil, true
	}
	next, stop := advanceAfterTopLevelValue(acc, span, int(dec.InputOffset()))
	if stop {
		return nil, true
	}
	if isMatchingUsageEnvelope(acc.provider, ev) {
		acc.addEvent(ev)
	}
	return next, false
}

func looksLikeJSONArrayStart(line []byte) bool {
	if len(line) == 0 || line[0] != '[' {
		return false
	}
	if len(line) == 1 {
		return true
	}
	c := line[1]
	if c >= '0' && c <= '9' {
		return true
	}
	switch c {
	case ' ', '\t', '\r', '{', '[', '"', '-', ']':
		return true
	case 't':
		return hasJSONLiteralPrefix(line[1:], "true")
	case 'f':
		return hasJSONLiteralPrefix(line[1:], "false")
	case 'n':
		return hasJSONLiteralPrefix(line[1:], "null")
	default:
		return false
	}
}

func hasJSONLiteralPrefix(b []byte, lit string) bool {
	if !bytes.HasPrefix(b, []byte(lit)) {
		return false
	}
	if len(b) == len(lit) {
		return true
	}
	switch b[len(lit)] {
	case ' ', '\t', '\r', ',', ']':
		return true
	default:
		return false
	}
}

// hasUncertainNesting scans one line lexically while honoring JSON string
// escapes. It returns true when a container or string remains open, delimiters
// mismatch, or depth exceeds maxNestingDepth, indicating child lines must not
// be promoted to top-level events.
func hasUncertainNesting(line []byte) bool {
	var stack [maxNestingDepth]byte
	depth := 0
	inString := false
	escaped := false
	for _, c := range line {
		if inString {
			inString, escaped = stepJSONString(c, escaped)
			continue
		}
		if c == '"' {
			inString = true
			continue
		}
		if !stepNestingDelimiter(c, &stack, &depth) {
			return true
		}
	}
	return inString || depth > 0
}

func stepJSONString(c byte, escaped bool) (bool, bool) {
	if escaped {
		return true, false
	}
	if c == '\\' {
		return true, true
	}
	return c != '"', false
}

func stepNestingDelimiter(c byte, stack *[maxNestingDepth]byte, depth *int) bool {
	switch c {
	case '{':
		return pushClosing(stack, depth, '}')
	case '[':
		return pushClosing(stack, depth, ']')
	case '}', ']':
		if *depth == 0 || stack[*depth-1] != c {
			return false
		}
		*depth--
		return true
	default:
		return true
	}
}

func pushClosing(stack *[maxNestingDepth]byte, depth *int, want byte) bool {
	if *depth >= maxNestingDepth {
		return false
	}
	stack[*depth] = want
	*depth++
	return true
}

func decodeSingleLineUsage(provider string, line []byte) (parsedUsageEvent, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(line))
	ev, err := decodeUsageObject(provider, dec)
	if err != nil {
		return parsedUsageEvent{}, err
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		return parsedUsageEvent{}, errTrailingUsageData
	}
	return ev, nil
}

func decodeUsageObject(provider string, dec *jsontext.Decoder) (parsedUsageEvent, error) {
	tok, err := dec.ReadToken()
	if err != nil {
		return parsedUsageEvent{}, err
	}
	if tok.Kind() != '{' {
		return parsedUsageEvent{}, errors.New("expected JSON object")
	}
	var ev parsedUsageEvent
	for dec.PeekKind() != '}' {
		if err := readUsageTopMember(provider, dec, &ev); err != nil {
			return parsedUsageEvent{}, err
		}
	}
	end, err := dec.ReadToken()
	if err != nil {
		return parsedUsageEvent{}, err
	}
	if end.Kind() != '}' {
		return parsedUsageEvent{}, errors.New("expected closing brace")
	}
	return ev, nil
}

func readUsageTopMember(provider string, dec *jsontext.Decoder, ev *parsedUsageEvent) error {
	keyTok, err := dec.ReadToken()
	if err != nil {
		return err
	}
	switch keyTok.String() {
	case "type":
		return readEventTypeMember(dec, ev)
	case "conversation_id", "session_id":
		return readGeminiIDMember(provider, dec, ev)
	case "total_cost_usd":
		return readClaudeCostMember(provider, dec, ev)
	case "usage":
		return readUsageMember(provider, dec, ev)
	default:
		return dec.SkipValue()
	}
}

func readEventTypeMember(dec *jsontext.Decoder, ev *parsedUsageEvent) error {
	if dec.PeekKind() != '"' {
		return dec.SkipValue()
	}
	valTok, err := dec.ReadToken()
	if err != nil {
		return err
	}
	ev.eventType = valTok.String()
	return nil
}

func readGeminiIDMember(provider string, dec *jsontext.Decoder, ev *parsedUsageEvent) error {
	if provider != execution.UsageProviderGemini || dec.PeekKind() != '"' {
		return dec.SkipValue()
	}
	valTok, err := dec.ReadToken()
	if err != nil {
		return err
	}
	// Verify non-empty presence without retaining raw session/conversation IDs.
	if valTok.String() != "" {
		ev.hasID = true
	}
	return nil
}

func readClaudeCostMember(provider string, dec *jsontext.Decoder, ev *parsedUsageEvent) error {
	if provider != execution.UsageProviderClaude {
		return dec.SkipValue()
	}
	val, err := dec.ReadValue()
	if err != nil {
		return err
	}
	ev.hasCost = true
	ev.cost = parseStrictFloat64Token(val)
	return nil
}

func readUsageMember(provider string, dec *jsontext.Decoder, ev *parsedUsageEvent) error {
	if dec.PeekKind() != '{' {
		ev.invalidUsage = true
		return dec.SkipValue()
	}
	ev.hasUsage = true
	return readUsageObjectFields(provider, dec, ev)
}

func readUsageObjectFields(provider string, dec *jsontext.Decoder, ev *parsedUsageEvent) error {
	tok, err := dec.ReadToken()
	if err != nil {
		return err
	}
	if tok.Kind() != '{' {
		return errors.New("expected usage object")
	}
	for dec.PeekKind() != '}' {
		if err := readUsageInnerMember(provider, dec, ev); err != nil {
			return err
		}
	}
	_, err = dec.ReadToken()
	return err
}

func readUsageInnerMember(provider string, dec *jsontext.Decoder, ev *parsedUsageEvent) error {
	keyTok, err := dec.ReadToken()
	if err != nil {
		return err
	}
	dst := usageIntTarget(provider, keyTok.String(), ev)
	if dst == nil {
		return dec.SkipValue()
	}
	val, err := dec.ReadValue()
	if err != nil {
		return err
	}
	*dst = parseStrictInt64Token(val)
	return nil
}

func usageIntTarget(provider, key string, ev *parsedUsageEvent) *parsedInt {
	switch key {
	case "input_tokens":
		return &ev.input
	case "output_tokens":
		return &ev.output
	}
	switch provider {
	case execution.UsageProviderCodex:
		return codexUsageTarget(key, ev)
	case execution.UsageProviderClaude:
		return claudeUsageTarget(key, ev)
	case execution.UsageProviderGemini:
		return geminiUsageTarget(key, ev)
	default:
		return nil
	}
}

func codexUsageTarget(key string, ev *parsedUsageEvent) *parsedInt {
	switch key {
	case "cached_input_tokens":
		return &ev.cached
	case "reasoning_output_tokens":
		return &ev.reasoning
	default:
		return nil
	}
}

func claudeUsageTarget(key string, ev *parsedUsageEvent) *parsedInt {
	switch key {
	case "cache_read_input_tokens":
		return &ev.cached
	case "cache_creation_input_tokens":
		return &ev.cacheCreate
	default:
		return nil
	}
}

func geminiUsageTarget(key string, ev *parsedUsageEvent) *parsedInt {
	switch key {
	case "cache_read_tokens":
		return &ev.cached
	case "thinking_tokens":
		return &ev.reasoning
	case "total_tokens":
		return &ev.total
	default:
		return nil
	}
}

func isMatchingUsageEnvelope(provider string, ev parsedUsageEvent) bool {
	hasUsage := ev.hasUsage || ev.invalidUsage
	switch provider {
	case execution.UsageProviderCodex:
		return ev.eventType == "turn.completed" && hasUsage
	case execution.UsageProviderClaude:
		return ev.eventType == "result" && (hasUsage || ev.hasCost)
	case execution.UsageProviderGemini:
		return ev.hasID && hasUsage
	default:
		return false
	}
}

func parseStrictInt64Token(raw jsontext.Value) parsedInt {
	if raw.Kind() != '0' || bytes.ContainsAny(raw, ".eE-") {
		return parsedInt{invalid: true}
	}
	v, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil || v < 0 {
		return parsedInt{invalid: true}
	}
	return parsedInt{val: v, ok: true}
}

func parseStrictFloat64Token(raw jsontext.Value) parsedFloat {
	if raw.Kind() != '0' || bytes.HasPrefix(raw, []byte("-")) {
		return parsedFloat{invalid: true}
	}
	v, err := strconv.ParseFloat(string(raw), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || math.Signbit(v) {
		return parsedFloat{invalid: true}
	}
	if v == 0 && !isZeroUsageMantissa(raw) {
		return parsedFloat{invalid: true}
	}
	return parsedFloat{val: v, ok: true}
}

func isZeroUsageMantissa(raw []byte) bool {
	for _, b := range raw {
		if b == 'e' || b == 'E' {
			return true
		}
		if b >= '1' && b <= '9' {
			return false
		}
	}
	return true
}

func trimUsageLinePrefix(line []byte) []byte {
	for len(line) > 0 {
		switch line[0] {
		case ' ', '\t', '\r':
			line = line[1:]
		case 0x1b:
			n := ansiPrefixLen(line)
			if n == 0 {
				return line
			}
			line = line[n:]
		default:
			return line
		}
	}
	return line
}

func ansiPrefixLen(b []byte) int {
	if len(b) < 3 || b[0] != 0x1b || b[1] != '[' {
		return 0
	}
	for i := 2; i < len(b); i++ {
		c := b[i]
		if c == 'm' {
			return i + 1
		}
		if (c < '0' || c > '9') && c != ';' && c != ':' {
			return 0
		}
	}
	return 0
}
