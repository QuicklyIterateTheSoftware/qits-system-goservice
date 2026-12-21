package targets

import (
	"context"

	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// Doors into the allocation's transactional reads for the external port_alloc tests, which need
// the database (testkit imports this package, so an in-package test cannot open one).

func (s *Service) AllocTakesItsRequest(ctx context.Context, ownerApp, workKey string) (bool, error) {
	var out bool
	err := s.withTx(ctx, func(q *store.Queries) error {
		var err error
		out, err = s.takesItsRequestInTx(ctx, q, ownerApp, workKey)
		return err
	})
	return out, err
}

func (s *Service) AllocTakesAnotherRequest(ctx context.Context, targetID string) (bool, error) {
	var out bool
	err := s.withTx(ctx, func(q *store.Queries) error {
		var err error
		out, err = s.takesAnotherRequestInTx(ctx, q, targetID)
		return err
	})
	return out, err
}

func (s *Service) AllocAnyReleaseTarget(ctx context.Context) (bool, error) {
	var out bool
	err := s.withTx(ctx, func(q *store.Queries) error {
		var err error
		out, err = s.anyReleaseTargetInTx(ctx, q)
		return err
	})
	return out, err
}

func (s *Service) AllocWaitsForCapabilities(ctx context.Context, requires []string) (string, error) {
	var out string
	err := s.withTx(ctx, func(q *store.Queries) error {
		var err error
		out, err = s.waitsForCapabilitiesInTx(ctx, q, requires)
		return err
	})
	return out, err
}

func (s *Service) AllocVolumeTarget(ctx context.Context, excluded map[string]bool, requires []string) (string, error) {
	var out string
	err := s.withTx(ctx, func(q *store.Queries) error {
		var err error
		out, err = s.volumeTargetInTx(ctx, q, excluded, requires)
		return err
	})
	return out, err
}

// AllocRecalculate recalculates targetID's slots as a hello or a settings change does, without
// writing them; it answers whether they moved and the total they would be.
func (s *Service) AllocRecalculate(ctx context.Context, targetID string) (bool, int32, error) {
	var moved bool
	var total int32
	err := s.withTx(ctx, func(q *store.Queries) error {
		t, err := q.GetTarget(ctx, targetID)
		if err != nil {
			return err
		}
		moved, err = s.recalculateInTx(ctx, q, &t, s.globalNodeMemoryReserve())
		total = t.SlotsTotal
		return err
	})
	return moved, total, err
}

func (s *Service) AllocRequireMemoryHoldsSlots(ctx context.Context, targetID string) error {
	return s.withTx(ctx, func(q *store.Queries) error {
		t, err := q.GetTarget(ctx, targetID)
		if err != nil {
			return err
		}
		return s.requireMemoryHoldsSlotsInTx(ctx, q, t, s.globalNodeMemoryReserve())
	})
}

func (s *Service) AllocMaintenanceOf(ctx context.Context, targetID string) (string, error) {
	t, err := s.q.GetTarget(ctx, targetID)
	if err != nil {
		return "", err
	}
	return s.maintenanceInTx(ctx, s.q, t)
}

func (s *Service) AllocRequestEstimate(ctx context.Context) int {
	return s.requestEstimateInTx(ctx, s.q)
}
