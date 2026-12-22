package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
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
	var id, stmID, actor, parent, dedupe, kind, capTag, prefer, excludes, writes, reads string
	var cod, dur, maxRounds int
	if !parseSubFlags(opts, "delegate", args, func(fs *flag.FlagSet) {
		fs.StringVar(&id, "id", "", "handoff ID")
		fs.StringVar(&stmID, "stm", "", "stimulus ID")
		fs.StringVar(&actor, "actor", "", "stimulus owner family ID")
		fs.StringVar(&parent, "parent", "", "parent implement handoff ID (for verify/tiebreak)")
		fs.StringVar(&dedupe, "dedupe", "", "idempotency dedupe key")
		fs.StringVar(&kind, "kind", "implement", "implement | verify | tiebreak")
		fs.StringVar(&capTag, "cap", "core", "capability tag")
		fs.StringVar(&prefer, "prefer", "", "preferred family ID")
		fs.StringVar(&excludes, "exclude", "", "comma-separated excluded family IDs")
		fs.StringVar(&writes, "write", "", "comma-separated write_scope entries")
		fs.StringVar(&reads, "read", "", "comma-separated read_scope entries")
		fs.IntVar(&cod, "cod", 10, "WSJF cost_of_delay (>= 0)")
		fs.IntVar(&dur, "dur", 1, "WSJF duration_est (>= 1)")
		fs.IntVar(&maxRounds, "max-rounds", 0, "max_rounds (0 = config default)")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	req, err := buildDelegateRequest(id, stmID, actor, parent, dedupe, kind, capTag, prefer, excludes, writes, reads, cod, dur, maxRounds)
	if err != nil {
		return p.usageErr(err.Error(), "Check --id, --stm, --actor, --kind, --write, and --read flags.")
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

func buildDelegateRequest(
	id, stmID, actor, parent, dedupe, kind, capTag, prefer, excludes, writes, reads string,
	cod, dur, maxRounds int,
) (bus.DelegateRequest, error) {
	if id == "" || stmID == "" || actor == "" || dedupe == "" {
		return bus.DelegateRequest{}, errors.New("--id, --stm, --actor, and --dedupe are required")
	}
	wScopes, err := parseScopeList(writes)
	if err != nil {
		return bus.DelegateRequest{}, err
	}
	rScopes, err := parseScopeList(reads)
	if err != nil {
		return bus.DelegateRequest{}, err
	}
	req := bus.DelegateRequest{
		ID:              model.HandoffID(id),
		Stm:             model.StimulusID(stmID),
		Actor:           model.FamilyID(actor),
		DedupeKey:       model.DedupeKey(dedupe),
		Kind:            model.HandoffKind(kind),
		Capability:      model.Capability(capTag),
		ExcludeFamilies: parseFamilyList(excludes),
		WriteScope:      wScopes,
		ReadScope:       rScopes,
		Priority:        model.Priority{CostOfDelay: cod, DurationEst: dur},
		MaxRounds:       maxRounds,
	}
	if parent != "" {
		pid := model.HandoffID(parent)
		req.ParentID = &pid
	}
	if prefer != "" {
		pf := model.FamilyID(prefer)
		req.PreferFamily = &pf
	}
	return req, nil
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
	var id, actor, commit, fidelity, permanence, verdict, findingsJSON string
	var check *string
	var epoch uint64
	if !parseSubFlags(opts, "deliver", args, func(fs *flag.FlagSet) {
		fs.StringVar(&id, "id", "", "handoff ID")
		fs.StringVar(&actor, "actor", "", "holder family ID")
		fs.Uint64Var(&epoch, "epoch", 0, "claim_epoch")
		fs.StringVar(&commit, "commit", "", "delivered git commit hash")
		fs.Func("check", "require a matching passed check receipt", func(value string) error {
			if check != nil || value == "" {
				return errors.New("expected one check ID")
			}
			check = &value
			return nil
		})
		fs.StringVar(&fidelity, "fidelity", "", "required: none | read | reproduced | live")
		fs.StringVar(&permanence, "permanence", "", "required: none | manual | automated | runtime")
		fs.StringVar(&verdict, "verdict", "", "approve | reject (verify/tiebreak only)")
		fs.StringVar(&findingsJSON, "findings", "[]", "JSON array of findings")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	req, err := buildDeliverRequest(id, actor, commit, fidelity, permanence, verdict, findingsJSON, epoch)
	if err != nil {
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
	h, err := b.Deliver(ctx, req)
	if err != nil {
		return p.fail(err, "")
	}
	return p.ok(h, fmt.Sprintf("delivered %s (status=%s, requires_verify=%v)", h.ID, h.Status, h.RequiresVerify),
		"kvasir status")
}

func buildDeliverRequest(id, actor, commit, fidelity, permanence, verdict, findingsJSON string, epoch uint64) (bus.DeliverRequest, error) {
	if id == "" || actor == "" || commit == "" {
		return bus.DeliverRequest{}, errors.New("--id, --actor, and --commit are required")
	}
	// Evidence must be stated explicitly: a silent default would record a strength
	// of evidence that nobody claimed.
	if fidelity == "" || permanence == "" {
		return bus.DeliverRequest{}, errors.New("--fidelity and --permanence are required; state the evidence you actually have")
	}
	if !model.Fidelity(fidelity).Valid() {
		return bus.DeliverRequest{}, fmt.Errorf("invalid --fidelity %q (want none | read | reproduced | live)", fidelity)
	}
	if !model.Permanence(permanence).Valid() {
		return bus.DeliverRequest{}, fmt.Errorf("invalid --permanence %q (want none | manual | automated | runtime)", permanence)
	}
	var findings []model.Finding
	if err := json.Unmarshal([]byte(findingsJSON), &findings); err != nil {
		return bus.DeliverRequest{}, fmt.Errorf("invalid --findings JSON: %w", err)
	}
	req := bus.DeliverRequest{
		ID:              model.HandoffID(id),
		Actor:           model.FamilyID(actor),
		Epoch:           model.ClaimEpoch(epoch),
		DeliveredCommit: model.CommitHash(commit),
		Evidence: model.Evidence{
			Fidelity:   model.Fidelity(fidelity),
			Permanence: model.Permanence(permanence),
		},
		Findings: findings,
	}
	if verdict != "" {
		v := model.Verdict(verdict)
		req.Verdict = &v
	}
	return req, nil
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

func cmdSettle(ctx context.Context, opts globalOpts, args []string) int {
	var id, actor string
	if !parseSubFlags(opts, "settle", args, func(fs *flag.FlagSet) {
		fs.StringVar(&id, "id", "", "handoff ID")
		fs.StringVar(&actor, "actor", "", "stimulus owner family ID")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	if id == "" || actor == "" {
		return p.usageErr("--id and --actor are required", "Example: kvasir settle --id H-0001 --actor claude")
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	h, err := b.Settle(ctx, model.HandoffID(id), model.FamilyID(actor))
	if err != nil {
		return p.fail(err, "")
	}
	if h.Status == model.HandoffDelivered && h.FailedSettleHead != nil {
		return p.integrationFailure(h, fmt.Sprintf("integration failed at head %s. %s was not settled (status %s).", *h.FailedSettleHead, h.ID, h.Status))
	}
	return p.ok(h, fmt.Sprintf("settle %s -> %s", h.ID, h.Status), "kvasir status")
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
	stm, failedHead, err := b.LandWithFailedHead(ctx, model.StimulusID(stmID), model.FamilyID(actor))
	if err != nil {
		return p.fail(err, "")
	}
	if failedHead != "" {
		return p.integrationFailure(stm, fmt.Sprintf("integration failed at head %s. %s was not landed (status %s).", failedHead, stm.ID, stm.Status))
	}
	return p.ok(stm, fmt.Sprintf("land %s -> %s", stm.ID, stm.Status), "kvasir status")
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
		fs.StringVar(&actor, "actor", "", "must explicitly pass human (GR-25)")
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
		fs.StringVar(&actor, "actor", "", "must explicitly pass human (GR-25)")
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
