package targets

import (
	"context"

	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// The answers name a target and a project by what a person sees. Only a lease's targetId and the
// registration check's still stand beside the name (qits-4943).

// targetNames are the names by id. An answer is right without them, so a failed read is no error.
func (s *Service) targetNames(ctx context.Context) map[string]string {
	rows, err := s.q.ListTargets(ctx)
	if err != nil {
		s.log.Warn("the targets' names cannot be read", "error", err)
	}
	names := make(map[string]string, len(rows))
	for _, t := range rows {
		names[t.ID] = t.Name
	}
	return names
}

func nameOf(names map[string]string, id *string) *string {
	if id == nil {
		return nil
	}
	return strOrNil(names[*id])
}

func (s *Service) leaseViews(ctx context.Context, rows []store.Lease) []LeaseView {
	out := make([]LeaseView, 0, len(rows))
	if len(rows) == 0 {
		return out
	}
	names := s.targetNames(ctx)
	for _, l := range rows {
		v := LeaseToView(l)
		v.TargetName, v.PinTargetName, v.AvoidTargetName = nameOf(names, l.TargetID), nameOf(names, l.PinTargetID), nameOf(names, l.AvoidTargetID)
		if l.ProjectID != nil {
			v.ProjectSlug = strOrNil(s.events.projects.ShownSlugOf(ctx, *l.ProjectID))
		}
		out = append(out, v)
	}
	return out
}

func (s *Service) leaseView(ctx context.Context, l store.Lease) LeaseView {
	return s.leaseViews(ctx, []store.Lease{l})[0]
}

func (s *Service) workVolumeViews(ctx context.Context, rows []store.WorkVolume) []WorkVolumeView {
	out := make([]WorkVolumeView, 0, len(rows))
	if len(rows) == 0 {
		return out
	}
	names := s.targetNames(ctx)
	for _, w := range rows {
		v := WorkVolumeToView(w)
		v.TargetName = nameOf(names, &w.TargetID)
		out = append(out, v)
	}
	return out
}

func (s *Service) workVolumeView(ctx context.Context, w store.WorkVolume) WorkVolumeView {
	return s.workVolumeViews(ctx, []store.WorkVolume{w})[0]
}
