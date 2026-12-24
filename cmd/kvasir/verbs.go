package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/session"
)

func cmdOpen(ctx context.Context, opts globalOpts, args []string) int {
	var stmID, actor string
	if !parseSubFlags(opts, "open", args, func(fs *flag.FlagSet) {
		fs.StringVar(&stmID, "stm", "", "stimulus ID (e.g. STM-0001)")
		fs.StringVar(&actor, "actor", "", "registered family ID")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	fam, err := parseFamily(actor)
	if err != nil || stmID == "" {
		return p.usageErr("--stm and --actor are required", "Example: kvasir open --stm STM-0001 --actor claude")
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	stm, err := b.OpenStimulus(ctx, model.StimulusID(stmID), fam)
	if err != nil {
		return p.fail(err, "")
	}
	return p.ok(stm, fmt.Sprintf("opened stimulus %s (owner=%s)", stm.ID, stm.Owner),
		"kvasir delegate --help")
}

func cmdDelegate(ctx context.Context, opts globalOpts, args []string) int {
	var req bus.DelegateRequest
	var parent, prefer, excludes, writes, reads string
	if !parseSubFlags(opts, "delegate", args, func(fs *flag.FlagSet) {
		fs.StringVar((*string)(&req.ID), "id", "", "handoff ID")
		fs.StringVar((*string)(&req.Stm), "stm", "", "stimulus ID")
		fs.StringVar((*string)(&req.Actor), "actor", "", "stimulus owner family ID")
		fs.StringVar(&parent, "parent", "", "parent implement handoff ID (for verify/tiebreak)")
		fs.StringVar((*string)(&req.DedupeKey), "dedupe", "", "idempotency dedupe key")
		fs.StringVar((*string)(&req.Kind), "kind", "implement", "implement | verify | tiebreak")
		fs.StringVar((*string)(&req.Capability), "cap", "core", "capability tag")
		fs.StringVar(&prefer, "prefer", "", "preferred family ID")
		fs.StringVar(&excludes, "exclude", "", "comma-separated family IDs to exclude; the second review of a complex change also excludes the author's vendor")
		fs.StringVar(&writes, "write", "", "comma-separated write_scope entries")
		fs.StringVar(&reads, "read", "", "comma-separated read_scope entries")
		fs.IntVar(&req.Priority.CostOfDelay, "cod", 10, "WSJF cost_of_delay (>= 0)")
		fs.IntVar(&req.Priority.DurationEst, "dur", 1, "WSJF duration_est (>= 1)")
		fs.BoolVar(&req.Complex, "complex", false, "implement only: require two reviews, the second from another vendor, even if no trigger fires")
		fs.IntVar(&req.MaxRounds, "max-rounds", 0, "max_rounds (0 = config default)")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	const flagHint = "Check --id, --stm, --actor, --kind, --write, and --read flags."
	if req.ID == "" || req.Stm == "" || req.Actor == "" || req.DedupeKey == "" {
		return p.usageErr("--id, --stm, --actor, and --dedupe are required", flagHint)
	}
	var err error
	if req.WriteScope, err = parseScopeList(writes); err != nil {
		return p.usageErr(err.Error(), flagHint)
	}
	if req.ReadScope, err = parseScopeList(reads); err != nil {
		return p.usageErr(err.Error(), flagHint)
	}
	req.ExcludeFamilies = parseFamilyList(excludes)
	if parent != "" {
		req.ParentID = new(model.HandoffID(parent))
	}
	if prefer != "" {
		req.PreferFamily = new(model.FamilyID(prefer))
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	h, err := b.Delegate(ctx, req)
	if err != nil {
		return p.fail(err, "")
	}
	return p.ok(h, fmt.Sprintf("delegated %s (%s/%s, status=%s)", h.ID, h.Kind, h.Capability, h.Status),
		"kvasir status")
}

func cmdClaim(ctx context.Context, opts globalOpts, args []string) int {
	var actor string
	if !parseSubFlags(opts, "claim", args, func(fs *flag.FlagSet) {
		fs.StringVar(&actor, "actor", "", "claiming family ID")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	fam, err := parseFamily(actor)
	if err != nil {
		return p.usageErr(err.Error(), "Example: kvasir claim --actor gemini")
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	h, err := b.Claim(ctx, fam)
	if err != nil {
		return p.fail(err, "")
	}
	next := fmt.Sprintf("kvasir deliver --id %s --actor %s --epoch %d --commit <hash> --fidelity <fidelity> --permanence <permanence>", h.ID, fam, h.ClaimEpoch)
	if h.Kind.IsReview() {
		next += " --verdict <approve|reject>"
	}
	return p.ok(h, fmt.Sprintf("claimed %s (epoch=%d, actor=%s)", h.ID, h.ClaimEpoch, fam), next)
}

func cmdRenew(ctx context.Context, opts globalOpts, args []string) int {
	var id, actor string
	var epoch uint64
	if !parseSubFlags(opts, "renew", args, func(fs *flag.FlagSet) {
		fs.StringVar(&id, "id", "", "handoff ID")
		fs.StringVar(&actor, "actor", "", "holder family ID")
		fs.Uint64Var(&epoch, "epoch", 0, "claim_epoch")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	if id == "" || actor == "" {
		return p.usageErr("--id and --actor are required", "")
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	h, err := b.Renew(ctx, model.HandoffID(id), model.FamilyID(actor), model.ClaimEpoch(epoch))
	if err != nil {
		return p.fail(err, "")
	}
	return p.ok(h, fmt.Sprintf("renewed %s (epoch=%d, renew_count=%d)", h.ID, h.ClaimEpoch, h.RenewCount), "")
}

func cmdDeliver(ctx context.Context, opts globalOpts, args []string) int {
	var req bus.DeliverRequest
	var verdict, findingsJSON string
	var check *string
	if !parseSubFlags(opts, "deliver", args, func(fs *flag.FlagSet) {
		fs.StringVar((*string)(&req.ID), "id", "", "handoff ID")
		fs.StringVar((*string)(&req.Actor), "actor", "", "holder family ID")
		fs.Uint64Var((*uint64)(&req.Epoch), "epoch", 0, "claim_epoch")
		fs.StringVar((*string)(&req.DeliveredCommit), "commit", "", "delivered git commit hash")
		fs.Func("check", "require a matching passed check receipt", func(value string) error {
			if check != nil || value == "" {
				return errors.New("expected one check ID")
			}
			check = &value
			return nil
		})
		fs.StringVar((*string)(&req.Evidence.Fidelity), "fidelity", "", "required: none | read | reproduced | live")
		fs.StringVar((*string)(&req.Evidence.Permanence), "permanence", "", "required: none | manual | automated | runtime")
		fs.StringVar(&verdict, "verdict", "", "approve | reject (verify/tiebreak only)")
		fs.StringVar(&findingsJSON, "findings", "[]", "JSON array of findings")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	if err := completeDeliverRequest(&req, verdict, findingsJSON); err != nil {
		return p.usageErr(err.Error(), "Check --id, --actor, --commit, --fidelity, --permanence, and --findings.")
	}
	b, ga, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	// Resolve the revision to a canonical 40/64-hex commit hash at the CLI boundary.
	resolved, err := ga.ResolveCommit(ctx, string(req.DeliveredCommit))
	if err != nil {
		return p.usageErr(err.Error(), "Pass a valid git commit hash to --commit.")
	}
	req.DeliveredCommit = resolved
	if check != nil && !checkDelivery(ctx, opts.repo, *check, b, ga, req) {
		return claimConflict(p, "a matching passed receipt and clean commit are required for --check")
	}
	if err := quickCheck(ctx, b, ga, req); err != nil {
		return p.fail(err, "Fix what the check reports, commit it, and deliver the new commit from a clean claim worktree.")
	}
	h, err := b.Deliver(ctx, req)
	if err != nil {
		return p.fail(err, "")
	}
	return p.ok(h, fmt.Sprintf("delivered %s (status=%s, requires_verify=%v, complex=%v)", h.ID, h.Status, h.RequiresVerify, h.Complex),
		"kvasir status")
}

func completeDeliverRequest(req *bus.DeliverRequest, verdict, findingsJSON string) error {
	if req.ID == "" || req.Actor == "" || req.DeliveredCommit == "" {
		return errors.New("--id, --actor, and --commit are required")
	}
	// Evidence must be stated explicitly: a silent default would record a strength
	// of evidence that nobody claimed.
	ev := req.Evidence
	if ev.Fidelity == "" || ev.Permanence == "" {
		return errors.New("--fidelity and --permanence are required; state the evidence you actually have")
	}
	if !ev.Fidelity.Valid() {
		return fmt.Errorf("invalid --fidelity %q (want none | read | reproduced | live)", ev.Fidelity)
	}
	if !ev.Permanence.Valid() {
		return fmt.Errorf("invalid --permanence %q (want none | manual | automated | runtime)", ev.Permanence)
	}
	if err := json.Unmarshal([]byte(findingsJSON), &req.Findings); err != nil {
		return fmt.Errorf("invalid --findings JSON: %w", err)
	}
	if verdict != "" {
		req.Verdict = new(model.Verdict(verdict))
	}
	return nil
}

func cmdRelease(ctx context.Context, opts globalOpts, args []string) int {
	var id, actor string
	var epoch uint64
	var retryAfter int64
	if !parseSubFlags(opts, "release", args, func(fs *flag.FlagSet) {
		fs.StringVar(&id, "id", "", "handoff ID")
		fs.StringVar(&actor, "actor", "", "holder family ID")
		fs.Uint64Var(&epoch, "epoch", 0, "claim_epoch")
		fs.Int64Var(&retryAfter, "retry-after", 0, "backoff hint in seconds")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	if id == "" || actor == "" {
		return p.usageErr("--id and --actor are required", "Example: kvasir release --id H-0001 --actor gemini --epoch 1")
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	h, err := b.Release(ctx, model.HandoffID(id), model.FamilyID(actor), model.ClaimEpoch(epoch), retryAfter)
	if err != nil {
		return p.fail(err, "")
	}
	return p.ok(h, fmt.Sprintf("released %s (status=%s)", h.ID, h.Status), "")
}

// textOrFile returns the text of a question or an answer. Workers pass a file, because a headless
// provider can refuse a command line for what its quoted text contains.
func textOrFile(text, file string) (string, error) {
	if (text == "") == (file == "") {
		return "", errors.New("pass exactly one of --text and --file")
	}
	if file == "" {
		return text, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(string(data)) == "" {
		return "", fmt.Errorf("%s is empty", file)
	}
	return string(data), nil
}

func cmdAsk(ctx context.Context, opts globalOpts, args []string) int {
	var req bus.AskRequest
	var file string
	if !parseSubFlags(opts, "ask", args, func(fs *flag.FlagSet) {
		fs.StringVar((*string)(&req.ID), "id", "", "handoff ID")
		fs.StringVar((*string)(&req.Actor), "actor", "", "holder family ID")
		fs.Uint64Var((*uint64)(&req.Epoch), "epoch", 0, "claim_epoch")
		fs.StringVar(&req.Text, "text", "", "the question")
		fs.StringVar(&file, "file", "", "path to a text file with the question, instead of --text")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	const example = "Example: kvasir ask --id H-0001 --actor gemini --epoch 1 --file question.txt"
	if req.ID == "" || req.Actor == "" {
		return p.usageErr("--id and --actor are required", example)
	}
	var err error
	if req.Text, err = textOrFile(req.Text, file); err != nil {
		return p.usageErr(err.Error(), example)
	}
	if n, err := strconv.Atoi(os.Getenv(session.EnvTier)); err == nil && model.Tier(n).Valid() {
		req.Tier = model.Tier(n)
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	h, err := b.Ask(ctx, req)
	if err != nil {
		return p.fail(err, "")
	}
	return p.ok(h, fmt.Sprintf("asked about %s; your claim has ended, so stop here", h.ID), "")
}

func cmdAnswer(ctx context.Context, opts globalOpts, args []string) int {
	var req bus.AnswerRequest
	var file string
	if !parseSubFlags(opts, "answer", args, func(fs *flag.FlagSet) {
		fs.StringVar((*string)(&req.ID), "id", "", "handoff ID")
		fs.StringVar((*string)(&req.Actor), "actor", "", "human | owner family ID")
		fs.Uint64Var((*uint64)(&req.Epoch), "epoch", 0, "claim_epoch of the question, as shown by kvasir status")
		fs.StringVar(&req.Text, "text", "", "the answer")
		fs.StringVar(&file, "file", "", "path to a text file with the answer, instead of --text")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	const example = `Example: kvasir answer --id H-0001 --actor human --epoch 1 --text "The first one"`
	if req.ID == "" || req.Actor == "" || req.Epoch == 0 {
		return p.usageErr("--id, --actor and --epoch are required", example)
	}
	var err error
	if req.Text, err = textOrFile(req.Text, file); err != nil {
		return p.usageErr(err.Error(), example)
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	h, err := b.Answer(ctx, req)
	if err != nil {
		return p.fail(err, "")
	}
	return p.ok(h, fmt.Sprintf("answered %s (status=%s)", h.ID, h.Status), "")
}

func cmdFail(ctx context.Context, opts globalOpts, args []string) int {
	var id, actor string
	var epoch uint64
	if !parseSubFlags(opts, "fail", args, func(fs *flag.FlagSet) {
		fs.StringVar(&id, "id", "", "handoff ID")
		fs.StringVar(&actor, "actor", "", "holder family ID")
		fs.Uint64Var(&epoch, "epoch", 0, "claim_epoch")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	if id == "" || actor == "" {
		return p.usageErr("--id and --actor are required", "Example: kvasir fail --id H-0001 --actor gemini --epoch 1")
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	h, err := b.Fail(ctx, model.HandoffID(id), model.FamilyID(actor), model.ClaimEpoch(epoch))
	if err != nil {
		return p.fail(err, "")
	}
	return p.ok(h, fmt.Sprintf("failed %s (status=%s)", h.ID, h.Status), "")
}

func cmdRework(ctx context.Context, opts globalOpts, args []string) int {
	var id, actor string
	if !parseSubFlags(opts, "rework", args, func(fs *flag.FlagSet) {
		fs.StringVar(&id, "id", "", "handoff ID")
		fs.StringVar(&actor, "actor", "", "stimulus owner family ID")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	if id == "" || actor == "" {
		return p.usageErr("--id and --actor are required", "Example: kvasir rework --id H-0001 --actor claude")
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	h, err := b.Rework(ctx, model.HandoffID(id), model.FamilyID(actor))
	if err != nil {
		return p.fail(err, "")
	}
	return p.ok(h, fmt.Sprintf("reworked %s (round=%d, status=%s)", h.ID, h.Round, h.Status), "")
}

func cmdLand(ctx context.Context, opts globalOpts, args []string) int {
	var stmID, actor string
	if !parseSubFlags(opts, "land", args, func(fs *flag.FlagSet) {
		fs.StringVar(&stmID, "stm", "", "stimulus ID")
		fs.StringVar(&actor, "actor", "", "stimulus owner family ID")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	if stmID == "" || actor == "" {
		return p.usageErr("--stm and --actor are required", "Example: kvasir land --stm STM-0001 --actor claude")
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	h, err := b.Land(ctx, model.StimulusID(stmID), model.FamilyID(actor))
	if err != nil {
		return p.fail(err, "")
	}
	if h.FailedLandBase != nil {
		return p.integrationFailure(h, fmt.Sprintf("integration failed on target commit %s. %s was not landed (%s is still %s).", *h.FailedLandBase, stmID, h.ID, h.Status))
	}
	return p.ok(h, fmt.Sprintf("land %s -> %s", stmID, h.Status), "kvasir status")
}

func cmdEscalate(ctx context.Context, opts globalOpts, args []string) int {
	var stmID, id, actor string
	var epoch uint64
	var hasEpoch bool
	if !parseSubFlags(opts, "escalate", args, func(fs *flag.FlagSet) {
		fs.StringVar(&stmID, "stm", "", "stimulus ID")
		fs.StringVar(&id, "id", "", "optional handoff ID")
		fs.StringVar(&actor, "actor", "", "human | family ID")
		fs.Func("epoch", "optional claim_epoch", func(v string) error {
			var parsed uint64
			if _, err := fmt.Sscanf(v, "%d", &parsed); err != nil {
				return err
			}
			epoch = parsed
			hasEpoch = true
			return nil
		})
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	if stmID == "" || actor == "" {
		return p.usageErr("--stm and --actor are required", "Example: kvasir escalate --stm STM-0001 --actor human")
	}
	var hid *model.HandoffID
	if id != "" {
		v := model.HandoffID(id)
		hid = &v
	}
	var ep *model.ClaimEpoch
	if hasEpoch {
		v := model.ClaimEpoch(epoch)
		ep = &v
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	stm, err := b.Escalate(ctx, model.StimulusID(stmID), hid, model.Actor(actor), ep)
	if err != nil {
		return p.fail(err, "")
	}
	return p.ok(stm, fmt.Sprintf("escalated %s -> %s", stm.ID, stm.Status), "")
}

func cmdHalt(ctx context.Context, opts globalOpts, args []string) int {
	var actor, stmID, reason string
	if !parseSubFlags(opts, "halt", args, func(fs *flag.FlagSet) {
		fs.StringVar(&actor, "actor", "", "registered family ID")
		fs.StringVar(&stmID, "stm", "", "optional stimulus ID")
		fs.StringVar(&reason, "reason", "", "non-empty halt reason")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	if actor == "" || reason == "" {
		return p.usageErr("--actor and --reason are required", "Example: kvasir halt --actor gemini --reason \"failing tests\"")
	}
	var sid *model.StimulusID
	if stmID != "" {
		v := model.StimulusID(stmID)
		sid = &v
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	state, err := b.Halt(ctx, model.FamilyID(actor), sid, reason)
	if err != nil {
		return p.fail(err, "")
	}
	return p.ok(state, fmt.Sprintf("halted bus (mode=%s, seq=%d)", state.Mode, state.Seq),
		"kvasir resume --actor human --mode cruise --confirm --reason \"<resolved>\"")
}

func cmdResume(ctx context.Context, opts globalOpts, args []string) int {
	var actor, mode, reason string
	var confirm bool
	if !parseSubFlags(opts, "resume", args, func(fs *flag.FlagSet) {
		fs.StringVar(&actor, "actor", "", "must explicitly pass human")
		fs.StringVar(&mode, "mode", "cruise", "cruise | strict")
		fs.BoolVar(&confirm, "confirm", false, "confirm halt resolution")
		fs.StringVar(&reason, "reason", "", "non-empty resume reason")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	if actor == "" || reason == "" {
		return p.usageErr("--actor and --reason are required", "Example: kvasir resume --actor human --mode cruise --confirm --reason \"resolved\"")
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	state, err := b.Resume(ctx, model.Actor(actor), model.Mode(mode), confirm, reason)
	if err != nil {
		return p.fail(err, "")
	}
	return p.ok(state, fmt.Sprintf("resumed bus (mode=%s, seq=%d)", state.Mode, state.Seq), "kvasir status")
}

func cmdReset(ctx context.Context, opts globalOpts, args []string) int {
	var actor string
	if !parseSubFlags(opts, "reset", args, func(fs *flag.FlagSet) {
		fs.StringVar(&actor, "actor", "", "must explicitly pass human")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	if actor == "" {
		return p.usageErr("--actor human is required", "Example: kvasir reset --actor human")
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	state, err := b.Reset(ctx, model.Actor(actor))
	if err != nil {
		return p.fail(err, "")
	}
	return p.ok(state, fmt.Sprintf("reset bus drain window (drain_until_ns=%d)", state.DrainUntilNs), "kvasir status")
}

func parseScopeList(raw string) ([]model.ScopeEntry, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var out []model.ScopeEntry
	for part := range strings.SplitSeq(raw, ",") {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		se, err := model.ParseScopeEntry(trimmed)
		if err != nil {
			return nil, err
		}
		out = append(out, se)
	}
	return out, nil
}

func parseFamilyList(raw string) []model.FamilyID {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []model.FamilyID
	for part := range strings.SplitSeq(raw, ",") {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			out = append(out, model.FamilyID(trimmed))
		}
	}
	return out
}
