package bus

import (
	"context"

	"github.com/razvan-grq/kvasir/internal/model"
)

// HeadReader is the part of GitRepo needed to observe integration refs.
type HeadReader interface {
	Head(ctx context.Context, ref string) (model.CommitHash, error)
}

// ObserveIntegrationHeads reads the integration ref of each active stimulus that could land
// or has a recorded failed land. Call it without holding bus.lock. The refs can therefore be
// newer than the snapshot, in which case LandState reports an unverified head until the next
// read. A failed read is kept with its stimulus and does not hide the rest of the snapshot.
func (s *Snapshot) ObserveIntegrationHeads(ctx context.Context, refs HeadReader) {
	s.IntegrationHeads = make(map[model.StimulusID]model.IntegrationHead)
	for i := range s.Stimuli {
		stm := &s.Stimuli[i]
		if stm.Status != model.StimulusActive || (stm.FailedLandCommit == nil && !model.ReadyToLand(stm.ID, s.Handoffs)) {
			continue
		}
		head, err := refs.Head(ctx, integrationRef(stm.ID))
		s.IntegrationHeads[stm.ID] = model.IntegrationHead{Commit: head, Err: err}
	}
}

// IntegrationHead returns the observed head for stm. Snapshots built without Git have no
// observation and fall back to the last tested commit.
func (s Snapshot) IntegrationHead(stm model.Stimulus) model.IntegrationHead {
	if head, ok := s.IntegrationHeads[stm.ID]; ok {
		return head
	}
	return model.IntegrationHead{Commit: stm.TestedCommit}
}

// LandState classifies stm against its observed integration head.
func (s Snapshot) LandState(stm model.Stimulus) model.LandState {
	return stm.LandState(s.IntegrationHead(stm))
}
