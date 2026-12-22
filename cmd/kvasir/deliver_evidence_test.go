package main

import (
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

// A delivery must state its evidence. Defaulting to (reproduced, automated) recorded
// evidence nobody had claimed, so omitted or unknown levels are refused before the bus.
func TestDeliverRequiresExplicitEvidence(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	cases := []struct {
		name     string
		evidence model.Evidence
		wantErr  string
	}{
		{"both omitted", model.Evidence{Fidelity: "", Permanence: ""}, "--fidelity and --permanence are required"},
		{"fidelity omitted", model.Evidence{Fidelity: "", Permanence: "automated"}, "--fidelity and --permanence are required"},
		{"permanence omitted", model.Evidence{Fidelity: "reproduced", Permanence: ""}, "--fidelity and --permanence are required"},
		{"unknown fidelity", model.Evidence{Fidelity: "tested", Permanence: "automated"}, `invalid --fidelity "tested"`},
		{"unknown permanence", model.Evidence{Fidelity: "reproduced", Permanence: "ci"}, `invalid --permanence "ci"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := bus.DeliverRequest{ID: "H-1", Actor: "gemini", DeliveredCommit: commit, Evidence: tc.evidence}
			err := completeDeliverRequest(&req, "", "[]")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
			}
		})
	}

	req := bus.DeliverRequest{ID: "H-1", Actor: "gemini", DeliveredCommit: commit, Evidence: model.Evidence{Fidelity: "read", Permanence: "none"}}
	if err := completeDeliverRequest(&req, "", "[]"); err != nil {
		t.Fatalf("explicit evidence refused: %v", err)
	}
}

func TestDeliverWithoutEvidenceIsUsageError(t *testing.T) {
	args := []string{
		"--repo", t.TempDir(), "deliver", "--id", "H-1", "--actor", "gemini", "--epoch", "1",
		"--commit", "0123456789abcdef0123456789abcdef01234567",
	}
	if code, out, stderr := runCLI(t, args...); code != bus.ExitUsage {
		t.Fatalf("deliver without evidence exit=%d, want %d\nstdout=%s\nstderr=%s", code, bus.ExitUsage, out, stderr)
	}
}
