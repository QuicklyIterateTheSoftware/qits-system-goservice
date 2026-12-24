package targets

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"qits.wohlben.eu/qits-system-goservice/internal/store"
)

// WarmSlotsOf answers the slot types whose warm image a released package is, from
// config.Targets.WarmImagePackages. One package can warm several slots.
func (s *Service) WarmSlotsOf(pkg string) []SlotType {
	var slots []SlotType
	for _, raw := range s.cfg.Targets.WarmImagePackages[pkg] {
		if st, ok := ParseSlotType(raw); ok && st.OnTarget() {
			slots = append(slots, st)
		}
	}
	return slots
}

// warmsTarget reports whether a target with these slots pulls the warm image of slotType ahead: it
// may run a lease that uses it. A WORKSPACE image is a reserved lease's too, and a target whose
// slots are all in the desk pool runs only those. The DESK row nothing moves any more (qits-4856)
// warms nothing.
func warmsTarget(slotType string, total int, reservations map[SlotType]int, maximums map[SlotType]*int) bool {
	st, ok := ParseSlotType(slotType)
	if !ok || st == SlotDesk {
		return false
	}
	return CanEverRun(total, reservations, maximums, st) ||
		st == SlotWorkspace && CanEverRun(total, reservations, maximums, PoolDesk)
}

// SlotImageUnmapped answers the slot type whose live leases run pkg's image although no
// warm-image package names pkg (qits-4286): such a release is a slot image this service
// cannot warm, which is worth a WARN rather than a silent skip.
func (s *Service) SlotImageUnmapped(ctx context.Context, pkg string) (SlotType, bool) {
	if len(s.WarmSlotsOf(pkg)) > 0 {
		return "", false
	}
	img, err := s.q.NewestImageBySlotType(ctx, string(SlotWorkspace))
	if err != nil || imageRepository(img, s.addresses.RegistryHost()) != pkg {
		return "", false
	}
	return SlotWorkspace, true
}

// imageRepository strips the registry host and the tag or digest from an image reference.
func imageRepository(image, registryHost string) string {
	repo := image
	if at := strings.Index(repo, "@"); at >= 0 {
		repo = repo[:at]
	}
	if colon := strings.LastIndex(repo, ":"); colon > strings.LastIndex(repo, "/") {
		repo = repo[:colon]
	}
	if host := strings.TrimRight(registryHost, "/"); host != "" {
		repo = strings.TrimPrefix(repo, host+"/")
	}
	return repo
}

func (s *Service) warmImageRef(pkg, version string) string {
	if reg := strings.TrimRight(s.addresses.RegistryHost(), "/"); reg != "" {
		return reg + "/" + pkg + ":" + version
	}
	return pkg + ":" + version
}

// OnSoftwareRelease makes a released warm slot image the warm image of every slot it warms,
// unless a slot already holds the same or a newer version of that package, and pushes every
// connected target's estate once when one moved. A package no warm slot names is ignored.
func (s *Service) OnSoftwareRelease(ctx context.Context, pkg, version string, causationID *string) error {
	anyMoved := false
	for _, st := range s.WarmSlotsOf(pkg) {
		moved, err := s.applyWarmImage(ctx, st, pkg, version, causationID)
		if err != nil {
			return err
		}
		anyMoved = anyMoved || moved
	}
	if anyMoved {
		s.pushAllEstates(ctx)
	}
	return nil
}

// QueueWarmRelease holds a release of a warm slot image that arrived while the consumer was
// catching up, for every slot it warms, keeping only the newest version per slot. It reports
// whether it was kept for any slot.
func (s *Service) QueueWarmRelease(ctx context.Context, pkg, version string, causationID *string) (bool, error) {
	s.warmMu.Lock()
	defer s.warmMu.Unlock()
	kept := false
	for _, st := range s.WarmSlotsOf(pkg) {
		held, err := s.q.GetWarmImagePendingRelease(ctx, string(st))
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return kept, err
		case held.PackageName == pkg && CompareCalver(version, held.Version) <= 0:
			continue
		}
		if err := s.q.UpsertWarmImagePendingRelease(ctx, store.UpsertWarmImagePendingReleaseParams{
			SlotType:    string(st),
			PackageName: pkg,
			Version:     version,
			QueuedAt:    time.Now().UTC(),
			CausationID: causationID,
		}); err != nil {
			return kept, err
		}
		kept = true
	}
	return kept, nil
}

// FlushWarmReleases moves the queued releases to warm_image (each only if it is newer than
// what the slot holds) and pushes every connected target's estate once when one moved. It
// answers how many slots moved.
func (s *Service) FlushWarmReleases(ctx context.Context) (int, error) {
	pending, err := s.q.ListWarmImagePendingReleases(ctx)
	if err != nil {
		return 0, err
	}
	moved := 0
	for _, p := range pending {
		st, ok := ParseSlotType(p.SlotType)
		if !ok {
			continue
		}
		m := false
		if st != SlotDesk { // queued by a version that still warmed the retired type (qits-4856)
			if m, err = s.applyWarmImage(ctx, st, p.PackageName, p.Version, p.CausationID); err != nil {
				return moved, err
			}
		}
		if m {
			moved++
			s.log.Info("warm image caught up", "slotType", p.SlotType, "package", p.PackageName, "version", p.Version)
		}
		if err := s.q.DeleteWarmImagePendingRelease(ctx, store.DeleteWarmImagePendingReleaseParams{
			SlotType: p.SlotType,
			Version:  p.Version,
		}); err != nil {
			return moved, err
		}
	}
	if moved > 0 {
		s.pushAllEstates(ctx)
	}
	return moved, nil
}

func (s *Service) applyWarmImage(ctx context.Context, st SlotType, pkg, version string, causationID *string) (bool, error) {
	s.warmMu.Lock()
	defer s.warmMu.Unlock()
	held, err := s.q.GetWarmImage(ctx, string(st))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return false, err
	case held.PackageName == pkg && CompareCalver(version, held.Version) <= 0:
		return false, nil
	}
	if _, err := s.q.UpsertWarmImage(ctx, store.UpsertWarmImageParams{
		SlotType:    string(st),
		PackageName: pkg,
		Version:     version,
		Image:       s.warmImageRef(pkg, version),
		UpdatedAt:   time.Now().UTC(),
		CausationID: causationID,
	}); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) pushAllEstates(ctx context.Context) {
	for _, tid := range s.registry.ConnectedTargetIDs() {
		s.PushEstate(ctx, tid)
	}
	// A moved warm image can move the login-probe image too (qits-4307).
	s.RefreshProbeImages(ctx)
}

// CompareCalver orders two release versions (YYYY.MMDD.HHMMSS, segments not zero-padded) by
// comparing their dot-separated segments as numbers; a segment that is not a number compares
// as text. It answers -1, 0 or 1.
func CompareCalver(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		if i >= len(as) {
			return -1
		}
		if i >= len(bs) {
			return 1
		}
		an, aerr := strconv.ParseInt(as[i], 10, 64)
		bn, berr := strconv.ParseInt(bs[i], 10, 64)
		if aerr == nil && berr == nil {
			if an != bn {
				if an < bn {
					return -1
				}
				return 1
			}
			continue
		}
		if c := strings.Compare(as[i], bs[i]); c != 0 {
			return c
		}
	}
	return 0
}
