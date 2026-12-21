package execution_test

// Independent adversarial review (V-3012, round 2) of the launch and observed
// identity acceptance criteria. Only the exported API is used.

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/razvan-grq/kvasir/internal/execution"
)

const (
	i2Sentinel = "I2SENTINELc71d"
	i2Limit    = 1 << 20

	i2StartBase = `"invocation_id":"` + r2ID + `","attempt":1,"started_at_ns":1797874693743268000,` +
		`"family":"claude","role":"verify","stm":"STM-2001","handoff_id":"V-2002","round":2,"epoch":1,` +
		`"requested_model":"opus","effort":"high"`
	i2Launch = `{"harness":"codex","executor":"build-host.local","session_mode":"resumed",` +
		`"prompt_sha256":null,"agents_md_sha256":"` + sampleSHA2 + `","guide_md_sha256":"` + sampleZeroSHA + `"}`
	i2OutcomeBase = `"invocation_id":"` + r2ID + `","attempt":1,"finished_at_ns":1797874693743268009,` +
		`"started":true,"exit_code":0,"session_lost":true,"result":"runner_error"`
	i2Usage = `{"provider":"gemini","coverage":"partial","attribution":"cumulative","input_tokens":null,` +
		`"output_tokens":0,"cached_input_tokens":null,"cache_creation_input_tokens":null,` +
		`"reasoning_tokens":null,"total_tokens":9,"reported_cost_usd":null,` +
		`"observed_events":1,"rejected_events":2}`
	i2Observed = `{"served_model":null,"served_model_revision":"sha256:` + sampleSHA1 + `","inference_provider":"unknown"}`

	i2StartV1       = `{"schema_version":1,` + i2StartBase + `}`
	i2StartV2       = `{"schema_version":2,` + i2StartBase + `,"launch_identity":` + i2Launch + `}`
	i2OutcomeV1     = `{"schema_version":1,` + i2OutcomeBase + `}`
	i2OutcomeV2     = `{"schema_version":2,` + i2OutcomeBase + `,"usage":` + i2Usage + `}`
	i2OutcomeV3     = `{"schema_version":3,` + i2OutcomeBase + `,"usage":` + i2Usage + `,"observed_identity":` + i2Observed + `}`
	i2OutcomeV3Null = `{"schema_version":3,` + i2OutcomeBase + `,"usage":null,"observed_identity":` + i2Observed + `}`
)

func i2LaunchIdentity() execution.LaunchIdentity {
	return execution.LaunchIdentity{
		Harness: execution.HarnessCodex, Executor: "build-host.local", SessionMode: execution.SessionModeResumed,
		AgentsMDSHA256: strPtr(sampleSHA2), GuideMDSHA256: strPtr(sampleZeroSHA),
	}
}

func i2ObservedIdentity() execution.ObservedIdentity {
	return execution.ObservedIdentity{
		ServedModelRevision: strPtr("sha256:" + sampleSHA1),
		InferenceProvider:   strPtr(execution.IdentityUnknown),
	}
}

func i2Outcome() execution.Outcome {
	return execution.Outcome{
		InvocationID: r2ID, Attempt: 1, FinishedAtNS: 1_797_874_693_743_268_009,
		Started: true, ExitCode: intPtr(0), SessionLost: true, Result: execution.ResultRunnerError,
	}
}

func i2PartialUsage() execution.Usage {
	return execution.Usage{
		Provider: execution.UsageProviderGemini, Coverage: execution.CoveragePartial,
		Attribution: execution.AttributionCumulative, OutputTokens: i64Ptr(0), TotalTokens: i64Ptr(9),
		ObservedEvents: 1, RejectedEvents: 2,
	}
}

// i2Put places raw records on disk, bypassing the writers. An empty body
// removes the record.
func i2Put(t *testing.T, repo string, attempt int, start, outcome string) {
	t.Helper()
	mustWrite(t, os.MkdirAll(r2ExecDir(repo), 0o700))
	for path, body := range map[string]string{
		r2FinalPath(repo, r2ID, attempt): start,
		outcomePath(repo, r2ID, attempt): outcome,
	} {
		if body == "" {
			mustWrite(t, os.RemoveAll(path))
			continue
		}
		mustWrite(t, os.WriteFile(path, []byte(body), 0o600))
	}
}

// i2CheckRefused requires both readers to refuse attempt 1 without echoing any
// of the hidden strings and without touching the ledger.
func i2CheckRefused(t *testing.T, label, repo string, hidden ...string) {
	t.Helper()
	before := r2Snapshot(t, repo)
	got, readErr := execution.ReadAttempt(repo, r2ID, 1)
	list, listErr := execution.ListAttempts(repo)
	if readErr == nil || !errors.Is(listErr, execution.ErrInvalidLedger) {
		t.Errorf("%s: accepted: ReadAttempt err=%v, ListAttempts err=%v", label, readErr, listErr)
		return
	}
	if !reflect.DeepEqual(got, execution.Attempt{}) || list != nil {
		t.Errorf("%s: a refused read returned data: %+v %+v", label, got, list)
	}
	i2CheckHidden(t, label, readErr, hidden...)
	i2CheckHidden(t, label, listErr, hidden...)
	r2AssertUnchanged(t, label, before, r2Snapshot(t, repo))
}

func i2CheckHidden(t *testing.T, label string, err error, hidden ...string) {
	t.Helper()
	for _, h := range hidden {
		if h != "" && strings.Contains(err.Error(), h) {
			t.Errorf("%s: error discloses record content: %q", label, err)
		}
	}
}

func i2ForAttempt(body string, attempt int) string {
	return strings.Replace(body, `"attempt":1,`, fmt.Sprintf(`"attempt":%d,`, attempt), 1)
}

// TestI2VersionMatrixRoundTrips pairs both start versions with every outcome
// state. Fixtures must decode to exact values through both readers, and the
// writers must reproduce the same fixture bytes and no other files.
func TestI2VersionMatrixRoundTrips(t *testing.T) {
	launch, observed, usage := i2LaunchIdentity(), i2ObservedIdentity(), i2PartialUsage()
	starts := []struct {
		body string
		id   *execution.LaunchIdentity
	}{{i2StartV1, nil}, {i2StartV2, &launch}}
	outcomes := []struct {
		body  string
		usage *execution.Usage
		id    *execution.ObservedIdentity
		write func(repo string, o execution.Outcome) error
	}{
		{"", nil, nil, func(string, execution.Outcome) error { return nil }},
		{i2OutcomeV1, nil, nil, execution.WriteOutcome},
		{i2OutcomeV2, &usage, nil, func(r string, o execution.Outcome) error {
			return execution.WriteOutcomeWithUsage(r, o, usage)
		}},
		{i2OutcomeV3Null, nil, &observed, func(r string, o execution.Outcome) error {
			return execution.WriteOutcomeWithIdentity(r, o, nil, observed)
		}},
		{i2OutcomeV3, &usage, &observed, func(r string, o execution.Outcome) error {
			return execution.WriteOutcomeWithIdentity(r, o, &usage, observed)
		}},
	}

	fixtures, written := r2Repo(t), r2Repo(t)
	want := make([]execution.Attempt, 0, len(starts)*len(outcomes))
	for _, sc := range starts {
		for _, oc := range outcomes {
			n := len(want) + 1
			s, o := r2Start(), i2Outcome()
			s.Attempt, o.Attempt = n, n
			att := execution.Attempt{Start: s, LaunchIdentity: sc.id, Usage: oc.usage, ObservedIdentity: oc.id}
			if oc.body != "" {
				att.Outcome = &o
			}
			want = append(want, att)
			i2Put(t, fixtures, n, i2ForAttempt(sc.body, n), i2ForAttempt(oc.body, n))
			mustWrite(t, i2WriteStart(written, s, sc.id))
			mustWrite(t, oc.write(written, o))
		}
	}
	if got, exp := r2Snapshot(t, written), r2Snapshot(t, fixtures); !reflect.DeepEqual(got, exp) {
		t.Fatalf("writers differ from the fixtures:\ngot=%v\nwant=%v", got, exp)
	}
	list, err := execution.ListAttempts(fixtures)
	if err != nil || !reflect.DeepEqual(list, want) {
		t.Fatalf("ListAttempts = %+v err=%v, want %+v", list, err, want)
	}
	for i, w := range want {
		if got, err := execution.ReadAttempt(fixtures, r2ID, i+1); err != nil || !reflect.DeepEqual(got, w) {
			t.Fatalf("ReadAttempt %d = %+v err=%v, want %+v", i+1, got, err, w)
		}
	}
}

func i2WriteStart(repo string, s execution.Start, id *execution.LaunchIdentity) error {
	if id == nil {
		return execution.WriteStart(repo, s)
	}
	return execution.WriteStartWithIdentity(repo, s, *id)
}

// TestI2ActorHarnessAndModelsNeverConflate reports one fact at a time while
// every neighbouring value disagrees or is unknown. Nothing may be filled in.
func TestI2ActorHarnessAndModelsNeverConflate(t *testing.T) {
	repo := r2Repo(t)
	usage := i2PartialUsage() // provider gemini
	observed := []execution.ObservedIdentity{
		{},
		{ServedModel: strPtr("anthropic/claude-x@20260101")},
		{ServedModelRevision: strPtr("r7")},
		{InferenceProvider: strPtr("bedrock")},
		{ServedModel: strPtr("unknown"), InferenceProvider: strPtr("unknown")},
	}
	for i, obs := range observed {
		s, o := r2Start(), i2Outcome()
		s.Attempt, o.Attempt = i+1, i+1
		s.Family, s.RequestedModel, s.Effort = "claude", "gpt-requested", ""
		id := execution.LaunchIdentity{
			Harness: execution.HarnessUnknown, Executor: execution.IdentityUnknown, SessionMode: execution.SessionModeUnknown,
		}
		if i%2 == 1 {
			id.Harness = execution.HarnessAgy
		}
		mustWrite(t, execution.WriteStartWithIdentity(repo, s, id))
		mustWrite(t, execution.WriteOutcomeWithIdentity(repo, o, &usage, obs))
		want := execution.Attempt{Start: s, Outcome: &o, Usage: &usage, LaunchIdentity: &id, ObservedIdentity: &obs}
		if got, err := execution.ReadAttempt(repo, r2ID, i+1); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("case %d = %+v err=%v, want %+v", i, got, err, want)
		}
	}
}

// i2Refusals lists values that no free-form identity field may hold.
func i2Refusals() map[string]string {
	const v7 = "0197c2f4-6b1e-7a33-9c55-0d1e2f3a4b5c"
	return map[string]string{
		"empty":                  "",
		"v7 session":             v7,
		"upper session":          strings.ToUpper(v7),
		"prefixed session":       "thread_" + v7,
		"suffixed session":       v7 + ".jsonl",
		"session inside hex":     "ab" + v7 + "cd",
		"provider key":           "sk-ant-" + i2Sentinel,
		"embedded provider key":  "key.sk-" + i2Sentinel,
		"github token":           "ghs_" + i2Sentinel + "0123456789",
		"embedded github token":  "x-gho_" + i2Sentinel + "0123456789",
		"absolute path":          "/home/" + i2Sentinel,
		"home path":              "~/" + i2Sentinel,
		"windows path":           `C:\` + i2Sentinel,
		"windows slash path":     "C:/" + i2Sentinel,
		"parent path":            "../" + i2Sentinel,
		"url":                    "https://" + i2Sentinel + ".example",
		"instruction text":       "You are " + i2Sentinel,
		"trailing newline":       i2Sentinel + "\n",
		"embedded nul":           i2Sentinel + "\x00x",
		"non-ascii letter":       "mod\u00e8le" + i2Sentinel,
		"fullwidth unknown":      "\uff55nknown",
		"mixed-case unknown":     "unKnown",
		"leading space":          " " + i2Sentinel,
		"json fragment":          `x","session_id":"` + i2Sentinel,
		"longer than any bound":  strings.Repeat("m", 129),
		"key=value secret":       "token=" + i2Sentinel,
		"bearer header":          "Bearer " + i2Sentinel,
		"terminal control bytes": "\x1b[2J" + i2Sentinel,
	}
}

func i2Quote(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	mustWrite(t, err)
	return string(b)
}

// i2Fields maps every string identity member to a writer call and to an
// on-disk record holding the same value.
func i2Fields() map[string]struct {
	write func(repo, val string) error
	disk  func(quoted string) (start, outcome string)
} {
	type field = struct {
		write func(repo, val string) error
		disk  func(quoted string) (start, outcome string)
	}
	launch := func(member, old string, set func(*execution.LaunchIdentity, string)) field {
		return field{
			write: func(repo, val string) error {
				id := i2LaunchIdentity()
				set(&id, val)
				return execution.WriteStartWithIdentity(repo, r2Start(), id)
			},
			disk: func(q string) (string, string) {
				return strings.Replace(i2StartV2, `"`+member+`":`+old, `"`+member+`":`+q, 1), ""
			},
		}
	}
	observed := func(member, old string, set func(*execution.ObservedIdentity, string)) field {
		return field{
			write: func(repo, val string) error {
				id := i2ObservedIdentity()
				set(&id, val)
				return execution.WriteOutcomeWithIdentity(repo, i2Outcome(), nil, id)
			},
			disk: func(q string) (string, string) {
				return i2StartV2, strings.Replace(i2OutcomeV3, `"`+member+`":`+old, `"`+member+`":`+q, 1)
			},
		}
	}
	return map[string]field{
		"harness":               launch("harness", `"codex"`, func(id *execution.LaunchIdentity, v string) { id.Harness = execution.Harness(v) }),
		"executor":              launch("executor", `"build-host.local"`, func(id *execution.LaunchIdentity, v string) { id.Executor = v }),
		"session_mode":          launch("session_mode", `"resumed"`, func(id *execution.LaunchIdentity, v string) { id.SessionMode = execution.SessionMode(v) }),
		"prompt_sha256":         launch("prompt_sha256", "null", func(id *execution.LaunchIdentity, v string) { id.PromptSHA256 = &v }),
		"agents_md_sha256":      launch("agents_md_sha256", `"`+sampleSHA2+`"`, func(id *execution.LaunchIdentity, v string) { id.AgentsMDSHA256 = &v }),
		"guide_md_sha256":       launch("guide_md_sha256", `"`+sampleZeroSHA+`"`, func(id *execution.LaunchIdentity, v string) { id.GuideMDSHA256 = &v }),
		"served_model":          observed("served_model", "null", func(id *execution.ObservedIdentity, v string) { id.ServedModel = &v }),
		"served_model_revision": observed("served_model_revision", `"sha256:`+sampleSHA1+`"`, func(id *execution.ObservedIdentity, v string) { id.ServedModelRevision = &v }),
		"inference_provider":    observed("inference_provider", `"unknown"`, func(id *execution.ObservedIdentity, v string) { id.InferenceProvider = &v }),
	}
}

// TestI2UnsafeIdentityValuesRefusedEverywhere sends each unsafe value through
// the writers and, for the same member, through both readers.
func TestI2UnsafeIdentityValuesRefusedEverywhere(t *testing.T) {
	for member, f := range i2Fields() {
		t.Run(member, func(t *testing.T) {
			for label, val := range i2Refusals() {
				repo := r2Repo(t)
				if strings.HasPrefix(member, "served_") || member == "inference_provider" {
					i2Put(t, repo, 1, i2StartV2, "")
				}
				before := r2Snapshot(t, repo)
				if err := f.write(repo, val); err == nil {
					t.Errorf("%s: writer accepted %q", label, val)
				} else {
					i2CheckHidden(t, label, err, val, i2Sentinel)
				}
				r2AssertUnchanged(t, label, before, r2Snapshot(t, repo))

				start, outcome := f.disk(i2Quote(t, val))
				if start == i2StartV2 && outcome == i2OutcomeV3 {
					t.Fatalf("%s: fixture was not mutated", label)
				}
				i2Put(t, repo, 1, start, outcome)
				i2CheckRefused(t, label, repo, val, i2Sentinel)
			}
		})
	}
}

// TestI2RevisionDigestsAreExact covers near misses of the lowercase 64-hex
// rule that the shared refusal list does not reach.
func TestI2RevisionDigestsAreExact(t *testing.T) {
	fields := i2Fields()
	for _, member := range []string{"prompt_sha256", "agents_md_sha256", "guide_md_sha256"} {
		for _, val := range []string{
			strings.ToUpper(sampleSHA1), sampleSHA1[:63], sampleSHA1 + "0", sampleSHA1[:63] + "g",
			"sha256:" + sampleSHA1, sampleSHA1[:40], execution.IdentityUnknown, sampleSHA1[:63] + "\n",
		} {
			repo := r2Repo(t)
			if err := fields[member].write(repo, val); err == nil {
				t.Errorf("%s: writer accepted %q", member, val)
			}
			start, _ := fields[member].disk(i2Quote(t, val))
			i2Put(t, repo, 1, start, "")
			i2CheckRefused(t, member, repo, val)
		}
	}
}

// i2Mutants derives structurally invalid variants of one JSON object from its
// own members: missing, renamed, duplicated, mistyped and added.
func i2Mutants(t *testing.T, obj string, nullable ...string) map[string]string {
	t.Helper()
	var members map[string]jsontext.Value
	mustWrite(t, json.Unmarshal([]byte(obj), &members))
	out := map[string]string{
		"unknown member": `{"` + i2Sentinel + `":null,` + obj[1:],
		"session member": `{"session_id":"` + i2Sentinel + `",` + obj[1:],
		"empty object":   "{}",
	}
	for key, val := range members {
		pair := `"` + key + `":` + string(val)
		escaped := fmt.Sprintf(`"\u%04x%s":%s`, key[0], key[1:], val)
		swap := func(repl string) string { return strings.Replace(obj, pair, repl, 1) }
		out[key+" repeated"] = "{" + pair + "," + obj[1:]
		out[key+" repeated by escape"] = "{" + escaped + "," + obj[1:]
		out[key+" capitalised"] = swap(`"` + strings.ToUpper(key[:1]) + key[1:] + `":` + string(val))
		out[key+" renamed"] = swap(`"` + i2Sentinel + `":` + string(val))
		out[key+" missing"] = strings.Replace(strings.Replace(swap(""), "{,", "{", 1), ",,", ",", 1)
		for _, wrong := range i2WrongValues(val.Kind(), slices.Contains(nullable, key)) {
			out[key+" = "+wrong] = swap(`"` + key + `":` + wrong)
		}
	}
	return out
}

func i2WrongValues(kind jsontext.Kind, nullable bool) []string {
	wrong := []string{`["` + i2Sentinel + `"]`, `{"` + i2Sentinel + `":1}`, "-1.5"}
	if kind != '"' && !nullable {
		wrong = append(wrong, `"`+i2Sentinel+`"`)
	}
	if kind != 't' && kind != 'f' {
		wrong = append(wrong, "true")
	}
	if !nullable {
		wrong = append(wrong, "null")
	}
	return wrong
}

// TestI2EveryMemberIsStrict applies i2Mutants to each object in both new
// record versions.
func TestI2EveryMemberIsStrict(t *testing.T) {
	counters := []string{
		"input_tokens", "output_tokens", "cached_input_tokens", "cache_creation_input_tokens",
		"reasoning_tokens", "total_tokens", "reported_cost_usd",
	}
	for _, tc := range []struct {
		name     string
		record   string
		object   string
		nullable []string
	}{
		{"start", i2StartV2, i2StartV2, nil},
		{"launch_identity", i2StartV2, i2Launch, []string{"prompt_sha256", "agents_md_sha256", "guide_md_sha256"}},
		{"outcome", i2OutcomeV3, i2OutcomeV3, []string{"exit_code", "usage"}},
		{"usage", i2OutcomeV3, i2Usage, counters},
		{"observed_identity", i2OutcomeV3, i2Observed, []string{"served_model", "served_model_revision", "inference_provider"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := r2Repo(t)
			for label, mutant := range i2Mutants(t, tc.object, tc.nullable...) {
				if mutant == tc.object {
					t.Fatalf("%s: mutant equals its source", label)
				}
				body := strings.Replace(tc.record, tc.object, mutant, 1)
				if tc.record == i2StartV2 {
					i2Put(t, repo, 1, body, "")
				} else {
					i2Put(t, repo, 1, i2StartV2, body)
				}
				i2CheckRefused(t, label, repo, i2Sentinel)
			}
		})
	}
}

// TestI2VersionsDoNotBorrowMembers relabels whole records and moves identity
// objects to places where another version or record kind keeps them.
func TestI2VersionsDoNotBorrowMembers(t *testing.T) {
	relabel := func(body string, from, to int) string {
		return strings.Replace(body, fmt.Sprintf(`"schema_version":%d`, from), fmt.Sprintf(`"schema_version":%d`, to), 1)
	}
	add := func(body, member string) string { return strings.TrimSuffix(body, "}") + "," + member + "}" }
	launch, observed := `"launch_identity":`+i2Launch, `"observed_identity":`+i2Observed
	repo := r2Repo(t)
	for label, start := range map[string]string{
		"v1 labelled 2":        relabel(i2StartV1, 1, 2),
		"v2 labelled 1":        relabel(i2StartV2, 2, 1),
		"v2 labelled 3":        relabel(i2StartV2, 2, 3),
		"v2 labelled 0":        relabel(i2StartV2, 2, 0),
		"v1 plus launch":       add(i2StartV1, launch),
		"v2 plus observed":     add(i2StartV2, observed),
		"v2 observed for own":  strings.Replace(i2StartV2, launch, observed, 1),
		"v2 flattened harness": strings.Replace(i2StartV2, launch, `"harness":"codex"`, 1),
		"outcome as start":     i2OutcomeV3,
	} {
		i2Put(t, repo, 1, start, "")
		i2CheckRefused(t, "start "+label, repo)
	}
	for label, outcome := range map[string]string{
		"v1 labelled 3":     relabel(i2OutcomeV1, 1, 3),
		"v2 labelled 3":     relabel(i2OutcomeV2, 2, 3),
		"v3 labelled 1":     relabel(i2OutcomeV3, 3, 1),
		"v3 labelled 2":     relabel(i2OutcomeV3, 3, 2),
		"v3 labelled 4":     relabel(i2OutcomeV3, 3, 4),
		"v1 plus observed":  add(i2OutcomeV1, observed),
		"v2 plus observed":  add(i2OutcomeV2, observed),
		"v3 plus launch":    add(i2OutcomeV3, launch),
		"v2 null usage":     relabel(strings.Replace(i2OutcomeV3Null, ","+observed, "", 1), 3, 2),
		"v3 launch for own": strings.Replace(i2OutcomeV3, observed, launch, 1),
		"start as outcome":  i2StartV2,
	} {
		i2Put(t, repo, 1, i2StartV1, outcome)
		i2CheckRefused(t, "outcome "+label, repo)
	}
}

func TestI2SizeLimitsHoldForNewVersions(t *testing.T) {
	pad := func(body string, size int) string { return body + strings.Repeat("\n", size-len(body)) }
	repo := r2Repo(t)
	i2Put(t, repo, 1, pad(i2StartV2, i2Limit), pad(i2OutcomeV3, i2Limit))
	if got, err := execution.ReadAttempt(repo, r2ID, 1); err != nil || got.LaunchIdentity == nil || got.ObservedIdentity == nil {
		t.Fatalf("records of exactly the limit refused: %v", err)
	}
	i2Put(t, repo, 1, pad(i2StartV2, i2Limit+1), "")
	i2CheckRefused(t, "start", repo)
	i2Put(t, repo, 1, i2StartV2, pad(i2OutcomeV3, i2Limit+1))
	i2CheckRefused(t, "outcome", repo)

	fresh := r2Repo(t)
	s := r2Start()
	s.RequestedModel = strings.Repeat("m", i2Limit-len(i2StartV2)+len(s.RequestedModel)+1)
	if err := execution.WriteStartWithIdentity(fresh, s, i2LaunchIdentity()); err == nil {
		t.Fatal("writer accepted a record one byte over the limit")
	}
	if _, err := os.Lstat(r2ExecDir(fresh)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oversized write left state behind: %v", err)
	}
}

// TestI2InterruptedAndOrphanedAttempts keeps identity visible without an
// outcome and refuses outcomes that have no valid start.
func TestI2InterruptedAndOrphanedAttempts(t *testing.T) {
	repo := r2Repo(t)
	write := func() error { return execution.WriteOutcomeWithIdentity(repo, i2Outcome(), nil, i2ObservedIdentity()) }
	if err := write(); !errors.Is(err, execution.ErrStartNotFound) {
		t.Fatalf("outcome without a ledger err = %v, want ErrStartNotFound", err)
	}
	i2Put(t, repo, 1, i2StartV2, "")
	i2Put(t, repo, 2, i2ForAttempt(i2StartV2, 2), i2ForAttempt(i2OutcomeV3Null, 2))
	list, err := execution.ListAttempts(repo)
	if err != nil || len(list) != 2 {
		t.Fatalf("ListAttempts = %+v err=%v, want two attempts", list, err)
	}
	launch := i2LaunchIdentity()
	if want := (execution.Attempt{Start: r2Start(), LaunchIdentity: &launch}); list[0].Complete() || !reflect.DeepEqual(list[0], want) {
		t.Fatalf("interrupted attempt = %+v, want %+v", list[0], want)
	}

	i2Put(t, repo, 1, strings.Replace(i2StartV2, `"resumed"`, `"`+i2Sentinel+`"`, 1), "")
	before := r2Snapshot(t, repo)
	if err := write(); err == nil {
		t.Fatal("outcome accepted over a start with an invalid launch identity")
	} else {
		i2CheckHidden(t, "invalid start", err, i2Sentinel)
	}
	r2AssertUnchanged(t, "ledger", before, r2Snapshot(t, repo))

	i2Put(t, repo, 1, "", i2OutcomeV3)
	if _, err := execution.ListAttempts(repo); !errors.Is(err, execution.ErrOrphanOutcome) {
		t.Fatalf("orphan v3 outcome err = %v, want ErrOrphanOutcome", err)
	}
}

// TestI2SymlinksNeverEscape swaps each directory or record used by the new
// versions for a link to a valid copy outside the repository.
func TestI2SymlinksNeverEscape(t *testing.T) {
	for label, path := range map[string]func(repo string) string{
		"kvasir dir":     func(r string) string { return filepath.Join(r, ".kvasir") },
		"executions dir": r2ExecDir,
		"start record":   func(r string) string { return r2FinalPath(r, r2ID, 1) },
		"outcome record": func(r string) string { return outcomePath(r, r2ID, 1) },
	} {
		t.Run(label, func(t *testing.T) {
			base := t.TempDir()
			repo, moved := filepath.Join(base, "repo"), filepath.Join(base, "moved")
			mustWrite(t, os.MkdirAll(filepath.Join(repo, ".kvasir"), 0o700))
			i2Put(t, repo, 1, i2StartV2, i2OutcomeV3)
			mustWrite(t, os.Rename(path(repo), moved))
			if err := os.Symlink(moved, path(repo)); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			i2CheckRefused(t, label, repo)

			before := r2Snapshot(t, base)
			second := r2Start()
			if strings.HasSuffix(label, "dir") {
				second.Attempt = 2 // a new key, so only confinement can refuse it
			}
			startErr := execution.WriteStartWithIdentity(repo, second, i2LaunchIdentity())
			outcomeErr := execution.WriteOutcomeWithIdentity(repo, i2Outcome(), nil, i2ObservedIdentity())
			if startErr == nil || outcomeErr == nil {
				t.Fatalf("writer followed a symlink: start err=%v, outcome err=%v", startErr, outcomeErr)
			}
			r2AssertUnchanged(t, "fixture tree", before, r2Snapshot(t, base))
		})
	}
}

// TestI2FirstPublicationWinsWhole races v1 and v2 starts carrying distinct
// identities. The one published record must be the winner's, unmixed, and all
// later writers of any version must leave the bytes alone.
func TestI2FirstPublicationWinsWhole(t *testing.T) {
	repo := r2Repo(t)
	want := make([]execution.Attempt, 8)
	errs := make([]error, len(want))
	gate := make(chan struct{})
	var wg sync.WaitGroup
	for i := range want {
		want[i].Start = r2Start()
		want[i].Start.Effort = fmt.Sprintf("writer-%d", i)
		if i%4 != 0 {
			id := i2LaunchIdentity()
			id.Executor = fmt.Sprintf("host-%d", i)
			want[i].LaunchIdentity = &id
		}
		wg.Go(func() {
			<-gate
			errs[i] = i2WriteStart(repo, want[i].Start, want[i].LaunchIdentity)
		})
	}
	close(gate)
	wg.Wait()
	winner := assertSingleWinner(t, errs)
	if got, err := execution.ReadAttempt(repo, r2ID, 1); err != nil || !reflect.DeepEqual(got, want[winner]) {
		t.Fatalf("published %+v err=%v, want writer %d: %+v", got, err, winner, want[winner])
	}

	usage := i2PartialUsage()
	mustWrite(t, execution.WriteOutcomeWithIdentity(repo, i2Outcome(), &usage, i2ObservedIdentity()))
	before := r2Snapshot(t, repo)
	for label, err := range map[string]error{
		"start v1": execution.WriteStart(repo, r2Start()),
		"start v2": execution.WriteStartWithIdentity(repo, r2Start(), i2LaunchIdentity()),
	} {
		if !errors.Is(err, execution.ErrStartExists) {
			t.Errorf("%s err = %v, want ErrStartExists", label, err)
		}
	}
	for label, err := range map[string]error{
		"outcome v1": execution.WriteOutcome(repo, i2Outcome()),
		"outcome v2": execution.WriteOutcomeWithUsage(repo, i2Outcome(), usage),
		"outcome v3": execution.WriteOutcomeWithIdentity(repo, i2Outcome(), nil, execution.ObservedIdentity{}),
	} {
		if !errors.Is(err, execution.ErrOutcomeExists) {
			t.Errorf("%s err = %v, want ErrOutcomeExists", label, err)
		}
	}
	r2AssertUnchanged(t, "ledger", before, r2Snapshot(t, repo))
}

// TestI2OrdinaryIdentifiersStayUsable guards against the refusal patterns
// swallowing real model, revision, provider and host names.
func TestI2OrdinaryIdentifiersStayUsable(t *testing.T) {
	fields := i2Fields()
	for member, vals := range map[string][]string{
		"executor": {"local", "unknown", "disk-worker-01", "ci.runner_7", strings.Repeat("e", 64)},
		"served_model": {
			"claude-opus-5-6", "us.anthropic.claude-sonnet-4-20250514-v1:0", "claude-opus-5-6[1m]",
			"publishers/google/models/gemini-4-neon", "task-sk-model", strings.Repeat("m", 128),
		},
		"served_model_revision": {"20260101", "sha256:" + sampleSHA1, sampleSHA3[:40], "fp_44709d6fcb"},
		"inference_provider":    {"anthropic", "google-vertex", "amazon.bedrock", strings.Repeat("p", 64)},
	} {
		for _, val := range vals {
			start, outcome := fields[member].disk(i2Quote(t, val))
			repo := r2Repo(t)
			i2Put(t, repo, 1, start, outcome)
			if _, err := execution.ReadAttempt(repo, r2ID, 1); err != nil {
				t.Errorf("%s %q refused: %v", member, val, err)
			}
		}
	}
}
