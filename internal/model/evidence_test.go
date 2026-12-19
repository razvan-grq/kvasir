package model_test

import (
	"encoding/json/v2"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
)

func all16Evidences() [16]model.Evidence {
	var all [16]model.Evidence
	idx := 0
	for _, f := range model.AllFidelities {
		for _, p := range model.AllPermanences {
			all[idx] = model.Evidence{Fidelity: f, Permanence: p}
			idx++
		}
	}
	return all
}

// TestEvidenceProductLatticeLawsExhaustive verifies all partial-order and lattice laws
// across every one of the 16^3 = 4,096 triples in Fidelity x Permanence (KV-09).
func TestEvidenceProductLatticeLawsExhaustive(t *testing.T) {
	t.Parallel()
	elems := all16Evidences()

	for _, a := range elems {
		verifySingleElementLaws(t, a)
		for _, b := range elems {
			verifyPairLaws(t, a, b)
			for _, c := range elems {
				verifyTripleLaws(t, a, b, c)
			}
		}
	}
}

func verifySingleElementLaws(t *testing.T, a model.Evidence) {
	t.Helper()
	if !a.Valid() {
		t.Fatalf("expected valid evidence: %+v", a)
	}
	if !a.AtLeast(a) {
		t.Fatalf("reflexivity failed for %+v", a)
	}
	if a.Join(a) != a || a.Meet(a) != a {
		t.Fatalf("idempotence failed for %+v", a)
	}
}

func verifyPairLaws(t *testing.T, a, b model.Evidence) {
	t.Helper()
	if a.AtLeast(b) && b.AtLeast(a) && a != b {
		t.Fatalf("antisymmetry failed for %+v and %+v", a, b)
	}
	if a.Join(b) != b.Join(a) || a.Meet(b) != b.Meet(a) {
		t.Fatalf("commutativity failed for %+v and %+v", a, b)
	}
	if a.Join(a.Meet(b)) != a || a.Meet(a.Join(b)) != a {
		t.Fatalf("absorption failed for %+v and %+v", a, b)
	}
	if a.AtLeast(b) != (a.Join(b) == a) || a.AtLeast(b) != (a.Meet(b) == b) {
		t.Fatalf("order-algebra consistency failed for %+v and %+v", a, b)
	}
}

func verifyTripleLaws(t *testing.T, a, b, c model.Evidence) {
	t.Helper()
	if a.AtLeast(b) && b.AtLeast(c) && !a.AtLeast(c) {
		t.Fatalf("transitivity failed: %+v >= %+v >= %+v", a, b, c)
	}
	if a.Join(b).Join(c) != a.Join(b.Join(c)) {
		t.Fatalf("join associativity failed: %+v, %+v, %+v", a, b, c)
	}
	if a.Meet(b).Meet(c) != a.Meet(b.Meet(c)) {
		t.Fatalf("meet associativity failed: %+v, %+v, %+v", a, b, c)
	}
	if a.AtLeast(b) && (!a.Join(c).AtLeast(b.Join(c)) || !a.Meet(c).AtLeast(b.Meet(c))) {
		t.Fatalf("monotonicity failed: %+v >= %+v with %+v", a, b, c)
	}
}

func TestMinEvidenceFloorsAndJSONV2Validation(t *testing.T) {
	t.Parallel()
	riskFloor := model.Evidence{Fidelity: model.FidelityLive, Permanence: model.PermanenceAutomated}
	verifyFloor := model.DefaultVerifyEvidenceFloor

	if got := model.MinEvidence(model.KindImplement, nil, false, riskFloor, verifyFloor); got != model.DefaultImplementEvidenceFloor {
		t.Fatalf("default implement floor = %+v, want %+v", got, model.DefaultImplementEvidenceFloor)
	}
	capFloor := model.Evidence{Fidelity: model.FidelityRead, Permanence: model.PermanenceRuntime}
	wantCapJoin := model.Evidence{Fidelity: model.FidelityReproduced, Permanence: model.PermanenceRuntime}
	if got := model.MinEvidence(model.KindImplement, &capFloor, false, riskFloor, verifyFloor); got != wantCapJoin {
		t.Fatalf("cap join floor = %+v, want %+v", got, wantCapJoin)
	}
	wantRiskJoin := model.Evidence{Fidelity: model.FidelityLive, Permanence: model.PermanenceRuntime}
	if got := model.MinEvidence(model.KindImplement, &capFloor, true, riskFloor, verifyFloor); got != wantRiskJoin {
		t.Fatalf("risk join floor = %+v, want %+v", got, wantRiskJoin)
	}
	if got := model.MinEvidence(model.KindVerify, &capFloor, true, riskFloor, verifyFloor); got != verifyFloor {
		t.Fatalf("verify floor = %+v, want %+v", got, verifyFloor)
	}

	var decoded model.Evidence
	if err := json.Unmarshal([]byte(`{"fidelity":"bogus","permanence":"none"}`), &decoded); err == nil {
		t.Fatal("expected JSON v2 unmarshal to reject unknown fidelity")
	}
}
