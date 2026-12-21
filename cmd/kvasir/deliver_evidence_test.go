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
		name, fidelity, permanence, wantErr string
	}{
		{"both omitted", "", "", "--fidelity and --permanence are required"},
		{"fidelity omitted", "", "automated", "--fidelity and --permanence are required"},
		{"permanence omitted", "reproduced", "", "--fidelity and --permanence are required"},
		{"unknown fidelity", "tested", "automated", `invalid --fidelity "tested"`},
		{"unknown permanence", "reproduced", "ci", `invalid --permanence "ci"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := buildDeliverRequest("H-1", "gemini", commit, tc.fidelity, tc.permanence, "", "[]", 1)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
			}
		})
	}

	req, err := buildDeliverRequest("H-1", "gemini", commit, "read", "none", "", "[]", 1)
	if err != nil {
		t.Fatalf("explicit evidence refused: %v", err)
	}
	if want := (model.Evidence{Fidelity: model.FidelityRead, Permanence: model.PermanenceNone}); req.Evidence != want {
		t.Fatalf("evidence = %+v, want %+v", req.Evidence, want)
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
