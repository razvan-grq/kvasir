package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/worktree"
)

// confirmTimeout bounds the claim and checkout inspection after a check ends.
const confirmTimeout = 30 * time.Second

const evidenceHelp = `USAGE
  kvasir evidence run --id ID --actor FAMILY --epoch N [--timeout 10m] -- COMMAND [ARG...]
  kvasir evidence show --check CHECK_ID

Run a trusted command directly in the clean claim worktree. Record the commit,
exit status, command and stream hashes, and byte counts locally. A check that
did not pass returns a nonzero exit. No raw arguments or output are saved.
Pass --check CHECK_ID on deliver to require a matching successful check.
`

func cmdEvidence(ctx context.Context, opts globalOpts, args []string) int {
	p := newPrinter(opts)
	if len(args) > 0 {
		switch args[0] {
		case "show":
			return showEvidence(opts, args[1:])
		case "run":
			return runEvidence(ctx, opts, args[1:])
		}
	}
	return p.usageErr("choose run or show", evidenceHelp)
}

func showEvidence(opts globalOpts, args []string) int {
	var id string
	if !parseSubFlags(opts, "evidence show", args, func(fs *flag.FlagSet) {
		fs.StringVar(&id, "check", "", "local check ID")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	if id == "" {
		return p.usageErr("missing --check", evidenceHelp)
	}
	r, err := execution.ReadCheckReceipt(opts.repo, id)
	if errors.Is(err, execution.ErrCheckReceiptNotFound) {
		return p.fail(&bus.Error{Kind: bus.KindNotFound, Rule: "CHECK_NOT_FOUND", Msg: err.Error()}, "Use the check ID printed by kvasir evidence run.")
	}
	if err != nil {
		return p.fail(err, "Check the ID and preserve the original evidence file.")
	}
	return p.ok(r, receiptSummary(r), "")
}

func receiptSummary(r execution.CheckReceipt) string {
	code := "unknown"
	if r.ExitCode != nil {
		code = strconv.Itoa(*r.ExitCode)
	}
	return fmt.Sprintf("check %s %s exit=%s\n%s/%s round=%d epoch=%d actor=%s commit=%s\ncommand sha256=%s\nstdout bytes=%d sha256=%s\nstderr bytes=%d sha256=%s",
		r.ID, r.Result, code, r.Stm, r.HandoffID, r.Round, r.Epoch, r.Family, r.Commit, r.CommandSHA256, r.StdoutBytes, r.StdoutSHA256, r.StderrBytes, r.StderrSHA256)
}

type claimKey struct {
	id, actor string
	epoch     uint64
}

func (k *claimKey) flags(fs *flag.FlagSet) {
	fs.StringVar(&k.id, "id", "", "handoff ID")
	fs.StringVar(&k.actor, "actor", "", "current holder family")
	fs.Uint64Var(&k.epoch, "epoch", 0, "claim epoch")
}

func (k claimKey) valid() bool { return k.id != "" && k.actor != "" && k.epoch > 0 }

func (k claimKey) active(ctx context.Context, b *bus.Bus) (model.Handoff, error) {
	snap, err := b.Status(ctx)
	if err != nil {
		return model.Handoff{}, err
	}
	for _, h := range snap.Handoffs {
		if string(h.ID) == k.id && k.held(h, snap.Bus.LastNowNs) && activeStimulus(snap, h.Stm) {
			return h, nil
		}
	}
	return model.Handoff{}, errors.New("expected an active, unexpired claim with this holder and epoch")
}

func activeStimulus(snap bus.Snapshot, stm model.StimulusID) bool {
	if snap.Bus.Halt != nil || snap.Bus.Mode == model.ModeIncident {
		return false
	}
	return slices.ContainsFunc(snap.Stimuli, func(s model.Stimulus) bool { return s.ID == stm && s.Status == model.StimulusActive })
}

func (k claimKey) held(h model.Handoff, last int64) bool {
	return h.Status == model.HandoffClaimed && h.ClaimedBy != nil && string(*h.ClaimedBy) == k.actor &&
		uint64(h.ClaimEpoch) == k.epoch && h.LeaseExpiresAtNs != nil && *h.LeaseExpiresAtNs > max(time.Now().UnixNano(), last)
}

type checkTarget struct {
	stm   model.StimulusID
	round int
	dir   string
	head  model.CommitHash
}

func (k claimKey) target(ctx context.Context, b *bus.Bus, g *worktree.GitAdapter) (checkTarget, error) {
	h, err := k.active(ctx, b)
	if err != nil {
		return checkTarget{}, err
	}
	dir, head, err := g.ClaimCheckout(ctx, h)
	return checkTarget{h.Stm, h.Round, dir, head}, err
}

func runEvidence(ctx context.Context, opts globalOpts, args []string) int {
	p := newPrinter(opts)
	sep := slices.Index(args, "--")
	if sep < 0 || sep+1 == len(args) {
		return p.usageErr("expected -- followed by the command to run", evidenceHelp)
	}
	var key claimKey
	var timeout time.Duration
	if !parseSubFlags(opts, "evidence run", args[:sep], func(fs *flag.FlagSet) {
		key.flags(fs)
		fs.DurationVar(&timeout, "timeout", 10*time.Minute, "check timeout, up to 1h")
	}) {
		return bus.ExitUsage
	}
	if !key.valid() || timeout <= 0 || timeout > time.Hour {
		return p.usageErr("invalid claim flags or timeout", evidenceHelp)
	}
	return key.capture(ctx, opts, args[sep+1:], timeout)
}

func (k claimKey) capture(ctx context.Context, opts globalOpts, argv []string, timeout time.Duration) int {
	p := newPrinter(opts)
	b, g, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	target, err := k.target(ctx, b, g)
	if err != nil {
		return claimConflict(p, err.Error())
	}
	id, err := execution.NewCheckID()
	if err != nil {
		return p.fail(err, "")
	}
	r := execution.CheckReceipt{
		ID: id, Stm: string(target.stm), HandoffID: k.id, Family: k.actor, Commit: string(target.head), Round: target.round, Epoch: k.epoch,
	}
	// The bus accepts IDs that a receipt cannot hold. Refuse them before the command runs.
	if err := execution.ValidateCheckReceiptIDs(r); err != nil {
		return p.fail(&bus.Error{Kind: bus.KindConflict, Rule: "CHECK_UNRECORDABLE", Msg: err.Error()},
			"The command did not run. A receipt cannot hold this claim's IDs, so deliver without --check.")
	}
	check, err := worktree.RunCheck(ctx, target.dir, argv, timeout)
	if err != nil {
		return p.fail(err, "Check the executable and timeout.")
	}
	// A canceled check still gets a receipt when the claim is unchanged.
	confirmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), confirmTimeout)
	defer cancel()
	current, err := k.target(confirmCtx, b, g)
	if err != nil || current != target {
		return claimConflict(p, "check finished but the claim, checkout or commit could not be confirmed")
	}
	r.CommandSHA256, r.StdoutSHA256, r.StderrSHA256 = check.CommandSHA256, check.StdoutSHA256, check.StderrSHA256
	r.Result, r.ExitCode = check.Result, check.ExitCode
	r.StartedAtNS, r.FinishedAtNS = check.StartedAtNS, check.FinishedAtNS
	r.StdoutBytes, r.StderrBytes = check.StdoutBytes, check.StderrBytes
	if err := execution.WriteCheckReceipt(opts.repo, r); err != nil {
		return p.fail(err, "Inspect the local evidence store.")
	}
	if r.Result != execution.CheckResultPassed {
		return p.reportError(bus.ExitConflict, jsonErrorBody{Code: "CHECK_FAILED", Message: receiptSummary(r), Fix: "Inspect the failure before delivery."}, r)
	}
	return p.ok(r, receiptSummary(r), "Include --check "+id+" on the matching delivery.")
}

func claimConflict(p printer, reason string) int {
	return p.reportError(bus.ExitConflict, jsonErrorBody{Code: "CLAIM_CONFLICT", Message: reason, Fix: "Inspect kvasir status and the claim worktree."}, nil)
}

func checkDelivery(ctx context.Context, repo, id string, b *bus.Bus, g *worktree.GitAdapter, req bus.DeliverRequest) bool {
	r, err := execution.ReadCheckReceipt(repo, id)
	if err != nil || r.Result != execution.CheckResultPassed {
		return false
	}
	k := claimKey{string(req.ID), string(req.Actor), uint64(req.Epoch)}
	t, err := k.target(ctx, b, g)
	if err != nil || t.head != req.DeliveredCommit {
		return false
	}
	return r.Stm == string(t.stm) && r.HandoffID == k.id && r.Family == k.actor && r.Round == t.round && r.Epoch == k.epoch && r.Commit == string(t.head)
}
