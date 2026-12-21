package execution_test

// Independent adversarial review (V-3011, round 1) of the launch and observed
// identity acceptance criteria. Only the exported API is used.

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/razvan-grq/kvasir/internal/execution"
)

const (
	i1Sentinel = "I1SENTINEL9f2c"

	i1StartV1 = `{"schema_version":1,"invocation_id":"` + r2ID + `","attempt":1,"started_at_ns":1797874693743268000,` +
		`"family":"claude","role":"verify","stm":"STM-2001","handoff_id":"V-2002","round":2,"epoch":1,` +
		`"requested_model":"opus","effort":"high"}`
	i1Launch = `{"harness":"agy","executor":"local","session_mode":"rebuilt",` +
		`"prompt_sha256":"` + sampleSHA1 + `","agents_md_sha256":null,"guide_md_sha256":"` + sampleSHA2 + `"}`
	i1OutcomeBase = `"invocation_id":"` + r2ID + `","attempt":1,"finished_at_ns":1797874693743268001,` +
		`"started":true,"exit_code":null,"session_lost":false,"result":"provider_error"`
	i1Usage = `{"provider":"codex","coverage":"partial","attribution":"turn","input_tokens":0,` +
		`"output_tokens":null,"cached_input_tokens":null,"cache_creation_input_tokens":null,` +
		`"reasoning_tokens":null,"total_tokens":null,"reported_cost_usd":null,` +
		`"observed_events":1,"rejected_events":0}`
	i1Observed = `{"served_model":"vendor/model-x@1","served_model_revision":"unknown","inference_provider":null}`

	i1OutcomeV1 = `{"schema_version":1,` + i1OutcomeBase + `}`
	i1OutcomeV2 = `{"schema_version":2,` + i1OutcomeBase + `,"usage":` + i1Usage + `}`
	i1OutcomeV3 = `{"schema_version":3,` + i1OutcomeBase + `,"usage":` + i1Usage + `,"observed_identity":` + i1Observed + `}`
)

func i1StartV2() string {
	s := strings.Replace(i1StartV1, `"schema_version":1`, `"schema_version":2`, 1)
	return strings.TrimSuffix(s, "}") + `,"launch_identity":` + i1Launch + `}`
}

func i1LaunchIdentity() execution.LaunchIdentity {
	return execution.LaunchIdentity{
		Harness: execution.HarnessAgy, Executor: "local", SessionMode: execution.SessionModeRebuilt,
		PromptSHA256: strPtr(sampleSHA1), GuideMDSHA256: strPtr(sampleSHA2),
	}
}

func i1ObservedIdentity() execution.ObservedIdentity {
	return execution.ObservedIdentity{
		ServedModel: strPtr("vendor/model-x@1"), ServedModelRevision: strPtr(execution.IdentityUnknown),
	}
}

func i1Outcome() execution.Outcome {
	return execution.Outcome{
		InvocationID: r2ID, Attempt: 1, FinishedAtNS: 1_797_874_693_743_268_001,
		Started: true, Result: execution.ResultProviderError,
	}
}

func i1PartialUsage() execution.Usage {
	return execution.Usage{
		Provider: execution.UsageProviderCodex, Coverage: execution.CoveragePartial,
		Attribution: execution.AttributionTurn, InputTokens: i64Ptr(0), ObservedEvents: 1,
	}
}

// i1Seed places raw records on disk, bypassing the writers.
func i1Seed(t *testing.T, start, outcome string) string {
	t.Helper()
	repo := r2Repo(t)
	mustWrite(t, os.Mkdir(r2ExecDir(repo), 0o700))
	mustWrite(t, os.WriteFile(r2FinalPath(repo, r2ID, 1), []byte(start), 0o600))
	if outcome != "" {
		mustWrite(t, os.WriteFile(outcomePath(repo, r2ID, 1), []byte(outcome), 0o600))
	}
	return repo
}

func i1Read(t *testing.T, repo string) execution.Attempt {
	t.Helper()
	got, err := execution.ReadAttempt(repo, r2ID, 1)
	if err != nil {
		t.Fatalf("ReadAttempt: %v", err)
	}
	list, err := execution.ListAttempts(repo)
	if err != nil {
		t.Fatalf("ListAttempts: %v", err)
	}
	if len(list) != 1 || !reflect.DeepEqual(list[0], got) {
		t.Fatalf("ListAttempts = %+v, want the ReadAttempt value %+v", list, got)
	}
	return got
}

// i1AssertRejected requires both readers to refuse the ledger without echoing
// the sentinel and without modifying anything.
func i1AssertRejected(t *testing.T, repo string) {
	t.Helper()
	before := r2Snapshot(t, repo)
	_, readErr := execution.ReadAttempt(repo, r2ID, 1)
	_, listErr := execution.ListAttempts(repo)
	if readErr == nil || !errors.Is(listErr, execution.ErrInvalidLedger) {
		t.Fatalf("accepted invalid record: ReadAttempt err=%v, ListAttempts err=%v", readErr, listErr)
	}
	if msg := readErr.Error() + listErr.Error(); strings.Contains(msg, i1Sentinel) {
		t.Fatalf("error discloses record content: %s", msg)
	}
	r2AssertUnchanged(t, "ledger", before, r2Snapshot(t, repo))
}

// TestI1WritersEmitExactBytes pins every version to literal bytes, so the
// legacy writers cannot drift and the new ones cannot add fields.
func TestI1WritersEmitExactBytes(t *testing.T) {
	u := i1PartialUsage()
	startV1 := func(repo string) error { return execution.WriteStart(repo, r2Start()) }
	startV2 := func(repo string) error {
		return execution.WriteStartWithIdentity(repo, r2Start(), i1LaunchIdentity())
	}
	for _, tc := range []struct {
		name                   string
		start, outcome         func(string) error
		wantStart, wantOutcome string
	}{
		{"v1+v1", startV1, func(r string) error { return execution.WriteOutcome(r, i1Outcome()) }, i1StartV1, i1OutcomeV1},
		{"v1+v2", startV1, func(r string) error { return execution.WriteOutcomeWithUsage(r, i1Outcome(), u) }, i1StartV1, i1OutcomeV2},
		{"v2+v1", startV2, func(r string) error { return execution.WriteOutcome(r, i1Outcome()) }, i1StartV2(), i1OutcomeV1},
		{"v2+v3", startV2, func(r string) error {
			return execution.WriteOutcomeWithIdentity(r, i1Outcome(), &u, i1ObservedIdentity())
		}, i1StartV2(), i1OutcomeV3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := r2Repo(t)
			mustWrite(t, tc.start(repo))
			mustWrite(t, tc.outcome(repo))
			startFile, outcomeFile := r2FinalPath(repo, r2ID, 1), outcomePath(repo, r2ID, 1)
			for path, want := range map[string]string{startFile: tc.wantStart, outcomeFile: tc.wantOutcome} {
				got, err := os.ReadFile(path)
				if err != nil || string(got) != want {
					t.Fatalf("bytes = %s (err=%v)\nwant    %s", got, err, want)
				}
				assertPrivateModes(t, repo, path)
			}
			r2AssertOnlyFinals(t, repo, filepath.Base(startFile), filepath.Base(outcomeFile))
		})
	}
}

// TestI1NoFieldIsInferredFromAnother sets values that disagree everywhere and
// then each observed field alone; every other field must stay as written.
func TestI1NoFieldIsInferredFromAnother(t *testing.T) {
	for name, obs := range map[string]execution.ObservedIdentity{
		"all disagree":  {ServedModel: strPtr("gpt-x"), ServedModelRevision: strPtr("r1"), InferenceProvider: strPtr("bedrock")},
		"none":          {},
		"model only":    {ServedModel: strPtr("claude-opus")},
		"revision only": {ServedModelRevision: strPtr("sha256:" + sampleSHA1)},
		"provider only": {InferenceProvider: strPtr("vertex")},
	} {
		for _, usage := range []*execution.Usage{nil, new(i1PartialUsage())} {
			t.Run(fmt.Sprintf("%s/usage=%v", name, usage != nil), func(t *testing.T) {
				repo := r2Repo(t)
				launch := execution.LaunchIdentity{
					Harness: execution.HarnessUnknown, Executor: execution.IdentityUnknown, SessionMode: execution.SessionModeUnknown,
				}
				mustWrite(t, execution.WriteStartWithIdentity(repo, r2Start(), launch))
				if got := i1Read(t, repo); !reflect.DeepEqual(got, execution.Attempt{Start: r2Start(), LaunchIdentity: &launch}) {
					t.Fatalf("interrupted attempt = %+v", got)
				}
				mustWrite(t, execution.WriteOutcomeWithIdentity(repo, i1Outcome(), usage, obs))
				want := execution.Attempt{
					Start: r2Start(), Outcome: new(i1Outcome()), Usage: usage, LaunchIdentity: &launch, ObservedIdentity: &obs,
				}
				if got := i1Read(t, repo); !reflect.DeepEqual(got, want) {
					t.Fatalf("attempt = %+v, want %+v", got, want)
				}
			})
		}
	}
}

// TestI1RejectsSessionIDForms covers "no raw session ID". The adapter treats
// any UUID version, letter case or prefix as a session ID when it redacts
// diagnostics (reUUID in internal/session/diagnostics.go).
func TestI1RejectsSessionIDForms(t *testing.T) {
	for name, id := range map[string]string{
		"v4 lowercase": r2ID,
		"v4 uppercase": strings.ToUpper(r2ID),
		"v7":           "0199a213-81c0-7800-8aa1-bbab2a035a53",
		"v1":           "6ba7b810-9dad-11d1-80b4-00c04fd430c8",
		"prefixed v4":  "session-" + r2ID,
	} {
		launch := i1LaunchIdentity()
		launch.Executor = id
		i1CheckIDRefused(t, name+"/executor", execution.ObservedIdentity{}, &launch)
		i1CheckIDRefused(t, name+"/served_model", execution.ObservedIdentity{ServedModel: &id}, nil)
		i1CheckIDRefused(t, name+"/served_model_revision", execution.ObservedIdentity{ServedModelRevision: &id}, nil)
		i1CheckIDRefused(t, name+"/inference_provider", execution.ObservedIdentity{InferenceProvider: &id}, nil)
	}
}

func i1CheckIDRefused(t *testing.T, name string, obs execution.ObservedIdentity, launch *execution.LaunchIdentity) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		repo := r2Repo(t)
		var err error
		if launch != nil {
			err = execution.WriteStartWithIdentity(repo, r2Start(), *launch)
		} else {
			mustWrite(t, execution.WriteStart(repo, r2Start()))
			err = execution.WriteOutcomeWithIdentity(repo, i1Outcome(), nil, obs)
		}
		if err == nil {
			t.Fatal("raw session ID form was persisted")
		}
	})
}

// TestI1NestedMembersAreStrict mutates every nested identity member in turn.
func TestI1NestedMembersAreStrict(t *testing.T) {
	for _, rec := range []struct {
		object   string
		fields   []string
		nullable int // index of the first field that may be null
	}{
		{i1Launch, []string{"harness", "executor", "session_mode", "prompt_sha256", "agents_md_sha256", "guide_md_sha256"}, 3},
		{i1Observed, []string{"served_model", "served_model_revision", "inference_provider"}, 0},
	} {
		for i, field := range rec.fields {
			for name, object := range i1Mutations(rec.object, field, i < rec.nullable) {
				t.Run(field+"/"+name, func(t *testing.T) {
					if object == rec.object {
						t.Fatal("mutation did not change the record")
					}
					start := strings.Replace(i1StartV2(), rec.object, object, 1)
					outcome := strings.Replace(i1OutcomeV3, rec.object, object, 1)
					i1AssertRejected(t, i1Seed(t, start, outcome))
				})
			}
		}
	}
}

func i1Mutations(object, field string, required bool) map[string]string {
	key := `"` + field + `":`
	_, rest, _ := strings.Cut(object, key)
	member := key + rest[:strings.IndexAny(rest, ",}")]
	swap := func(repl string) string { return strings.Replace(object, member, repl, 1) }
	out := map[string]string{
		"upper key": swap(strings.ToUpper(key) + strings.TrimPrefix(member, key)),
		"unknown":   swap(member + `,"` + i1Sentinel + `":"` + i1Sentinel + `"`),
		"renamed":   swap(`"` + i1Sentinel + `":null`),
		"duplicate": swap(member + "," + member),
		"path":      swap(key + `"/Users/` + i1Sentinel + `/x"`),
		"control":   swap(key + `"` + i1Sentinel + `\u0000"`),
		"non-ascii": swap(key + `"` + i1Sentinel + `é"`),
		"empty":     swap(key + `""`),
	}
	for _, v := range []string{`0`, `true`, `["` + i1Sentinel + `"]`, `{"` + i1Sentinel + `":1}`} {
		out["type "+v[:1]] = swap(key + v)
	}
	if required {
		out["null"] = swap(key + `null`)
	}
	return out
}

// TestI1CrossVersionFieldsAreRejected relabels valid records with every other
// version and moves nested members to the top level.
func TestI1CrossVersionFieldsAreRejected(t *testing.T) {
	relabel := func(rec, from, to string) string {
		return strings.Replace(rec, `"schema_version":`+from, `"schema_version":`+to, 1)
	}
	add := func(rec, member string) string { return strings.TrimSuffix(rec, "}") + "," + member + "}" }
	for name, rec := range map[string][2]string{
		"start v1 as v2":          {relabel(i1StartV1, "1", "2"), ""},
		"start v2 as v1":          {relabel(i1StartV2(), "2", "1"), ""},
		"start v2 as v3":          {relabel(i1StartV2(), "2", "3"), ""},
		"start v2 string version": {relabel(i1StartV2(), "2", `"2"`), ""},
		"start v2 hoisted member": {add(i1StartV2(), `"harness":"agy"`), ""},
		"start v2 plus observed":  {add(i1StartV2(), `"observed_identity":`+i1Observed), ""},
		"outcome v1 as v3":        {i1StartV1, relabel(i1OutcomeV1, "1", "3")},
		"outcome v2 as v3":        {i1StartV1, relabel(i1OutcomeV2, "2", "3")},
		"outcome v3 as v1":        {i1StartV1, relabel(i1OutcomeV3, "3", "1")},
		"outcome v3 as v2":        {i1StartV1, relabel(i1OutcomeV3, "3", "2")},
		"outcome v3 as v4":        {i1StartV1, relabel(i1OutcomeV3, "3", "4")},
		"outcome v3 plus launch":  {i1StartV1, add(i1OutcomeV3, `"launch_identity":`+i1Launch)},
		"outcome v2 null usage":   {i1StartV1, strings.Replace(i1OutcomeV2, i1Usage, "null", 1)},
	} {
		t.Run(name, func(t *testing.T) { i1AssertRejected(t, i1Seed(t, rec[0], rec[1])) })
	}
}

func TestI1ReadSizeLimitAppliesToNewVersions(t *testing.T) {
	const limit = 1 << 20
	pad := func(rec string, size int) string { return rec + strings.Repeat(" ", size-len(rec)) }
	i1Read(t, i1Seed(t, pad(i1StartV2(), limit), pad(i1OutcomeV3, limit)))
	i1AssertRejected(t, i1Seed(t, pad(i1StartV2(), limit+1), ""))
	i1AssertRejected(t, i1Seed(t, i1StartV1, pad(i1OutcomeV3, limit+1)))
}

// TestI1NewWritersStayConfined points each path the new writers touch at a
// location outside .kvasir and requires that nothing changes anywhere.
func TestI1NewWritersStayConfined(t *testing.T) {
	writeStart := func(repo string) error {
		return execution.WriteStartWithIdentity(repo, r2Start(), i1LaunchIdentity())
	}
	writeOutcome := func(repo string) error {
		return execution.WriteOutcomeWithIdentity(repo, i1Outcome(), nil, i1ObservedIdentity())
	}
	for _, tc := range []struct {
		name  string
		link  func(repo string) string
		write func(string) error
	}{
		{"start via executions dir", r2ExecDir, writeStart},
		{"outcome via executions dir", r2ExecDir, writeOutcome},
		{"start final path", func(r string) string { return r2FinalPath(r, r2ID, 1) }, writeStart},
		{"outcome start record", func(r string) string { return r2FinalPath(r, r2ID, 1) }, writeOutcome},
		{"outcome final path", func(r string) string { return outcomePath(r, r2ID, 1) }, writeOutcome},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			repo, outside := filepath.Join(base, "repo"), filepath.Join(base, "outside")
			mustWrite(t, os.MkdirAll(r2ExecDir(repo), 0o700))
			mustWrite(t, os.Mkdir(outside, 0o700))
			mustWrite(t, os.WriteFile(filepath.Join(outside, r2ID+"-a1.start.json"), []byte(i1StartV2()), 0o600))
			mustWrite(t, os.WriteFile(r2FinalPath(repo, r2ID, 1), []byte(i1StartV2()), 0o600))
			link, target := tc.link(repo), outside
			if link != r2ExecDir(repo) {
				target = filepath.Join(outside, r2ID+"-a1.start.json")
			}
			mustWrite(t, os.RemoveAll(link))
			if err := os.Symlink(target, link); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			before := r2Snapshot(t, base)
			if err := tc.write(repo); err == nil {
				t.Fatal("writer followed a symlink")
			}
			r2AssertUnchanged(t, "fixture tree", before, r2Snapshot(t, base))
		})
	}
}

// TestI1OutcomeNeedsValidLaunchIdentity proves that every outcome writer
// refuses a start record whose identity is invalid.
func TestI1OutcomeNeedsValidLaunchIdentity(t *testing.T) {
	bad := strings.Replace(i1StartV2(), `"harness":"agy"`, `"harness":"`+i1Sentinel+`"`, 1)
	repo := i1Seed(t, bad, "")
	before := r2Snapshot(t, repo)
	for name, err := range map[string]error{
		"v1": execution.WriteOutcome(repo, i1Outcome()),
		"v2": execution.WriteOutcomeWithUsage(repo, i1Outcome(), i1PartialUsage()),
		"v3": execution.WriteOutcomeWithIdentity(repo, i1Outcome(), nil, i1ObservedIdentity()),
	} {
		if err == nil || strings.Contains(err.Error(), i1Sentinel) {
			t.Fatalf("%s err = %v, want a refusal without record content", name, err)
		}
	}
	r2AssertUnchanged(t, "ledger", before, r2Snapshot(t, repo))
}

// TestI1MixedVersionRacePublishesOneRecord races all three outcome versions on
// one key while a reader polls: only whole, unchanging records may be visible.
func TestI1MixedVersionRacePublishesOneRecord(t *testing.T) {
	repo := i1Seed(t, i1StartV2(), "")
	u := i1PartialUsage()
	writers := []func() error{
		func() error { return execution.WriteOutcome(repo, i1Outcome()) },
		func() error { return execution.WriteOutcomeWithUsage(repo, i1Outcome(), u) },
		func() error { return execution.WriteOutcomeWithIdentity(repo, i1Outcome(), &u, i1ObservedIdentity()) },
	}
	records := []string{i1OutcomeV1, i1OutcomeV2, i1OutcomeV3}
	gate, stop := make(chan struct{}), make(chan struct{})
	pollErr := make(chan error, 1)
	go func() { pollErr <- i1PollStable(repo, stop) }()

	errs := make([]error, 24)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() {
			<-gate
			errs[i] = writers[i%len(writers)]()
		})
	}
	close(gate)
	wg.Wait()
	close(stop)
	mustWrite(t, <-pollErr)
	winner := assertSingleOutcomeWinner(t, errs)
	got, err := os.ReadFile(outcomePath(repo, r2ID, 1))
	if err != nil || !bytes.Equal(got, []byte(records[winner%len(records)])) {
		t.Fatalf("published %s (err=%v), want the record of writer %d", got, err, winner)
	}
	assertNoTempFiles(t, repo)
}

func i1PollStable(repo string, stop <-chan struct{}) error {
	var seen execution.Attempt
	for {
		select {
		case <-stop:
			return nil
		default:
		}
		got, err := execution.ReadAttempt(repo, r2ID, 1)
		if err != nil {
			return fmt.Errorf("reader saw an invalid record: %w", err)
		}
		if seen.Complete() && !reflect.DeepEqual(got, seen) {
			return errors.New("published record changed after first observation")
		}
		seen = got
	}
}
