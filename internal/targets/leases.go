package targets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// --- Leases ---

type RepositoryInput struct {
	ProjectID string
	Name      string
}

type CreateLeaseInput struct {
	SlotType      string
	OwnerRef      string
	ProjectID     *string
	WorkKey       *string
	Priority      int
	Spec          map[string]any
	PinTargetID   *string
	Adopt         map[string]string
	AvoidTargetID *string
	ReleaseMemory *int
	Repository    *RepositoryInput
	ImageBuild    map[string]any
	// Requires are the capabilities the lease's target must report true (qits-4171), each one
	// of KnownCapabilities; stored in the lease's spec as spec.requires.
	Requires []string
	// Holder is the person an ADHOC lease is for (qits-4754): the subject of their token.
	Holder *string
	// Reserved asks for the capacity a target reserves apart from its other workspaces (qits-4851):
	// only a WORKSPACE lease may.
	Reserved bool
}

type LeaseFilter struct {
	State    *string
	SlotType *string
	TargetID *string
	OwnerApp *string
}

func (s *Service) ListLeases(ctx context.Context, f LeaseFilter) ([]LeaseView, error) {
	if f.TargetID != nil && *f.TargetID != "" {
		if _, err := uuid.Parse(*f.TargetID); err != nil {
			return nil, syserr.BadRequest("targetId is a UUID")
		}
	}
	rows, err := s.q.ListLeasesFiltered(ctx, store.ListLeasesFilteredParams{
		State:    f.State,
		SlotType: f.SlotType,
		TargetID: f.TargetID,
		OwnerApp: f.OwnerApp,
	})
	if err != nil {
		return nil, err
	}
	return s.leaseViews(ctx, rows), nil
}

func (s *Service) GetLease(ctx context.Context, id string) (store.Lease, error) {
	if _, err := uuid.Parse(id); err != nil {
		return store.Lease{}, syserr.LeaseNotFound(id)
	}
	l, err := s.q.GetLease(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return store.Lease{}, syserr.LeaseNotFound(id)
		}
		return store.Lease{}, err
	}
	return l, nil
}

func (s *Service) GetLeaseView(ctx context.Context, id string) (LeaseView, error) {
	l, err := s.GetLease(ctx, id)
	if err != nil {
		return LeaseView{}, err
	}
	return s.leaseView(ctx, l), nil
}

func (s *Service) CreateLease(ctx context.Context, ownerApp string, in CreateLeaseInput) (LeaseView, error) {
	st, ok := ParseSlotType(in.SlotType)
	if !ok {
		return LeaseView{}, syserr.BadRequest("A lease needs a slotType: WORKSPACE, RELEASE, IMAGE_BUILD or ADHOC")
	}
	if strings.TrimSpace(in.OwnerRef) == "" || len(in.OwnerRef) > OwnerRefMax {
		return LeaseView{}, syserr.BadRequest(fmt.Sprintf("A lease needs an ownerRef of at most %d characters", OwnerRefMax))
	}
	if in.WorkKey != nil && !reWorkKey.MatchString(*in.WorkKey) {
		return LeaseView{}, syserr.BadRequest("A work key is a letter or digit, then up to 127 letters, digits, '.', '_' or '-'")
	}

	if err := validateAdhoc(st, in); err != nil {
		return LeaseView{}, err
	}

	if in.Reserved && st != apigen.SlotTypeWorkspace.String() {
		return LeaseView{}, syserr.BadRequest("Only a WORKSPACE lease asks for reserved capacity")
	}

	// Release memory validation
	if !UsesReleaseMemory(st) {
		if in.ReleaseMemory != nil {
			return LeaseView{}, syserr.BadRequest("Only a RELEASE or IMAGE_BUILD lease takes releaseMemory")
		}
	} else {
		if (in.ReleaseMemory == nil && st != apigen.SlotTypeImageBuild.String()) || (in.ReleaseMemory != nil && *in.ReleaseMemory < 0) {
			return LeaseView{}, syserr.BadRequest(fmt.Sprintf("A %s lease needs releaseMemory: the MB it takes, or 0", st))
		}
		if in.WorkKey == nil {
			return LeaseView{}, syserr.BadRequest(fmt.Sprintf("A %s lease needs a workKey: the work volume of its release request", st))
		}
		if err := requireReleaseWorkKey(*in.WorkKey); err != nil {
			return LeaseView{}, err
		}
	}
	var releaseMem *int32
	if st == apigen.SlotTypeImageBuild.String() {
		if in.ReleaseMemory == nil || *in.ReleaseMemory <= 0 {
			v := int32(maxInt(1, s.cfg.Targets.ReleaseImageBuildMemory))
			releaseMem = &v
		} else {
			v := int32(*in.ReleaseMemory)
			releaseMem = &v
		}
	} else if in.ReleaseMemory != nil {
		v := int32(*in.ReleaseMemory)
		releaseMem = &v
	}

	// Repository validation
	var repoName *string
	if in.Repository != nil {
		if st == apigen.SlotTypeImageBuild.String() {
			if err := validateGitBuild(in); err != nil {
				return LeaseView{}, err
			}
		} else if st != apigen.SlotTypeRelease.String() {
			return LeaseView{}, syserr.BadRequest("Only a RELEASE or IMAGE_BUILD lease names a repository")
		}
		if !reRepoName.MatchString(in.Repository.Name) || strings.HasSuffix(in.Repository.Name, ".git") {
			return LeaseView{}, syserr.BadRequest("Invalid repository name: " + in.Repository.Name)
		}
		if in.ProjectID == nil || *in.ProjectID == "" || in.Repository.ProjectID != *in.ProjectID {
			return LeaseView{}, syserr.Forbidden(syserr.RepositoryNotInProject,
				fmt.Sprintf("A lease names only a repository of its own project: the lease's project is %s, the repository's %s",
					strOrEmpty(in.ProjectID), in.Repository.ProjectID))
		}
		rn := in.Repository.Name
		repoName = &rn
	}

	// ImageBuild validation
	var imageBuildBytes []byte
	if st != apigen.SlotTypeImageBuild.String() {
		if in.ImageBuild != nil {
			return LeaseView{}, syserr.BadRequest("Only an IMAGE_BUILD lease takes imageBuild")
		}
	} else {
		if in.ImageBuild == nil {
			return LeaseView{}, syserr.BadRequest("An IMAGE_BUILD lease needs an imageBuild object")
		}
		var err error
		imageBuildBytes, err = CanonicalJSON(in.ImageBuild)
		if err != nil {
			return LeaseView{}, syserr.BadRequest("imageBuild could not be encoded")
		}
	}

	// Adopt validation
	var adoptBytes []byte
	if len(in.Adopt) > 0 {
		c, v := in.Adopt["container"], in.Adopt["volume"]
		if !reDockerName.MatchString(c) || !reDockerName.MatchString(v) {
			return LeaseView{}, syserr.BadRequest("adopt names a container and a volume, both docker names")
		}
		if in.WorkKey == nil {
			return LeaseView{}, syserr.BadRequest("An adopted volume becomes the work volume: adopt needs a workKey")
		}
		adoptBytes, _ = CanonicalJSON(map[string]string{"container": c, "volume": v})
	}

	requires, err := ValidateRequires(in.Requires)
	if err != nil {
		return LeaseView{}, err
	}
	specMap, _, _, err := ValidateSpec(in.Spec, st, s.cfg.Targets.SlotImages)
	if err != nil {
		return LeaseView{}, err
	}
	if st == apigen.SlotTypeAdhoc.String() {
		if specMap, err = adhocSpec(specMap, s.addresses.RegistryHost(), s.cfg.Targets.SlotImages); err != nil {
			return LeaseView{}, err
		}
	}
	specMap = s.applyReleaseLimit(withRequires(specMap, requires), st, releaseMem)
	canonSpec, err := CanonicalJSON(specMap)
	if err != nil {
		return LeaseView{}, syserr.BadRequest("spec could not be encoded")
	}
	hash := SpecHash(canonSpec)

	if OnTarget(st) {
		if err := requireReadable(st, canonSpec, imageBuildBytes); err != nil {
			return LeaseView{}, err
		}
		if err := s.requireIsolationWhereKnown(ctx, canonSpec, ownerApp, in.WorkKey, in.PinTargetID, nil); err != nil {
			return LeaseView{}, err
		}
		if err := s.requireProjectSessionsWhereKnown(ctx, s.q, st, canonSpec, ownerApp, in.WorkKey, in.PinTargetID, nil); err != nil {
			return LeaseView{}, err
		}
	}
	if err := s.requireCapabilitiesWhereKnown(ctx, requires, in.PinTargetID); err != nil {
		return LeaseView{}, err
	}

	now := time.Now().UTC()
	var created store.Lease
	release := st == apigen.SlotTypeRelease.String() && in.WorkKey != nil && strings.HasPrefix(*in.WorkKey, ReleaseWorkKeyPrefix)
	if release {
		s.releaseAdmitMu.Lock()
		defer s.releaseAdmitMu.Unlock()
	}
	err = s.withTx(ctx, func(q *store.Queries) error {
		if in.WorkKey != nil && OnTarget(st) {
			if vol, verr := q.GetWorkVolume(ctx, store.GetWorkVolumeParams{OwnerApp: ownerApp, WorkKey: *in.WorkKey}); verr == nil {
				if vol.LostAt != nil {
					return syserr.Conflict(syserr.WorkVolumeLost,
						fmt.Sprintf("Work volume %s was lost (%s); purge it and hold it again before asking for its leases",
							*in.WorkKey, strOrEmpty(vol.LostDetail)))
				}
			}
		}
		if release {
			// qits-4037, qits-4049: a request that counts on no target now
			// (it waited at a gate, its container ended) gets no container
			// on a target that holds as many requests as it builds at once.
			takes, terr := s.takesItsRequestInTx(ctx, q, ownerApp, *in.WorkKey)
			if terr != nil {
				return terr
			}
			if !takes {
				return syserr.Conflict(syserr.ReleaseTargetUnavailable, "The target that holds work volume "+*in.WorkKey+
					" holds as many release requests as it builds at once, and the request counts on it no longer; move it, or purge the volume and hold it again to wait for the next free place")
			}
		}
		var cerr error
		created, cerr = q.CreateLease(ctx, store.CreateLeaseParams{
			ID:            ids.New().String(),
			SlotType:      st,
			OwnerApp:      ownerApp,
			OwnerRef:      in.OwnerRef,
			ProjectID:     in.ProjectID,
			WorkKey:       in.WorkKey,
			PinTargetID:   in.PinTargetID,
			AvoidTargetID: in.AvoidTargetID,
			Priority:      int32(in.Priority),
			State:         apigen.ListLeasesStateQueued.String(),
			Spec:          canonSpec,
			SpecHash:      &hash,
			Adopt:         adoptBytes,
			RequestedAt:   now,
			ReleaseMemory: releaseMem,
			Repository:    repoName,
			ImageBuild:    imageBuildBytes,
			Holder:        in.Holder,
			Reserved:      in.Reserved,
		})
		return cerr
	})
	if err != nil {
		if isUniqueViolation(err) {
			return LeaseView{}, syserr.Conflict(syserr.LeaseExists, ownerApp+" holds a live lease for "+in.OwnerRef+" already")
		}
		return LeaseView{}, err
	}
	s.events.LeaseChanged(ctx, created, nil)
	if OnTarget(st) {
		s.RequestPass()
	}
	return s.leaseView(ctx, created), nil
}

func validateGitBuild(in CreateLeaseInput) error {
	if in.ImageBuild != nil {
		if wt, _ := in.ImageBuild["worktree"].(string); strings.TrimSpace(wt) != "" {
			return syserr.BadRequest("An image build from the git host names no worktree and no outputDir: no volume holds them")
		}
		if od, _ := in.ImageBuild["outputDir"].(string); strings.TrimSpace(od) != "" {
			return syserr.BadRequest("An image build from the git host names no worktree and no outputDir: no volume holds them")
		}
	}
	env, _ := in.Spec["env"].(map[string]any)
	urlStr, _ := env["QITS_IMAGE_BUILD_GIT_URL"].(string)
	shaStr, _ := env["QITS_IMAGE_BUILD_GIT_SHA"].(string)
	tokStr, _ := env["QITS_IMAGE_BUILD_GIT_TOKEN"].(string)
	if !strings.HasPrefix(urlStr, "https://") || !reCommitSHA.MatchString(shaStr) || strings.TrimSpace(tokStr) == "" {
		return syserr.BadRequest("An image build from the git host names an https address, a commit and a token in QITS_IMAGE_BUILD_GIT_URL, QITS_IMAGE_BUILD_GIT_SHA and QITS_IMAGE_BUILD_GIT_TOKEN")
	}
	return nil
}

func (s *Service) applyReleaseLimit(spec map[string]any, st SlotType, releaseMem *int32) map[string]any {
	if releaseMem == nil {
		return spec
	}
	mem := s.cfg.Targets.ReleaseCheckoutMemory
	if st == apigen.SlotTypeRelease.String() {
		if *releaseMem > 0 {
			mem = fmt.Sprintf("%dm", *releaseMem)
		} else {
			mem = s.cfg.Targets.ReleaseIdleMemory
		}
	}
	cp := make(map[string]any, len(spec)+1)
	for k, v := range spec {
		cp[k] = v
	}
	limits := map[string]any{}
	if existing, ok := cp["limits"].(map[string]any); ok {
		for k, v := range existing {
			limits[k] = v
		}
	}
	limits["memory"] = mem
	cp["limits"] = limits
	return cp
}

// knownTarget is the target a lease runs on, or must: where it is placed, else its work volume's,
// else its pin; false while nothing says one, or for one that does not exist.
func knownTarget(ctx context.Context, q *store.Queries, ownerApp string, workKey, pinTargetID, placedOn *string) (store.Target, bool) {
	targetID := strOrEmpty(placedOn)
	if targetID == "" && workKey != nil {
		if vol, err := q.GetWorkVolume(ctx, store.GetWorkVolumeParams{OwnerApp: ownerApp, WorkKey: *workKey}); err == nil {
			targetID = vol.TargetID
		}
	}
	if targetID == "" {
		targetID = strOrEmpty(pinTargetID)
	}
	if targetID == "" {
		return store.Target{}, false
	}
	t, err := q.GetTarget(ctx, targetID)
	return t, err == nil
}

func (s *Service) requireIsolationWhereKnown(ctx context.Context, specBytes []byte, ownerApp string, workKey, pinTargetID, placedOn *string) error {
	if MountPolicyOf(specBytes) == "" {
		return nil
	}
	t, known := knownTarget(ctx, s.q, ownerApp, workKey, pinTargetID, placedOn)
	if known && !SupportsReleaseIsolation(t.Capabilities) {
		return syserr.Conflict(syserr.ReleaseIsolationUnsupported,
			fmt.Sprintf("A lease with spec.mountPolicy requires releaseIsolation, which target %s's runner does not support", t.Name))
	}
	return nil
}

// requireCapabilitiesWhereKnown refuses a lease pinned to a target whose runner's hello reports a
// capability it requires as not true (409 CAPABILITY_UNSUPPORTED, qits-4171). A target that has
// not reported yet is not refused: the lease waits for it. A lease whose work volume sits on such a
// target is not refused either; it waits with its reason in the queue.
func (s *Service) requireCapabilitiesWhereKnown(ctx context.Context, requires []string, pinTargetID *string) error {
	if len(requires) == 0 || strOrEmpty(pinTargetID) == "" {
		return nil
	}
	t, err := s.q.GetTarget(ctx, *pinTargetID)
	if err != nil {
		return nil
	}
	if c := missingCapability(t.Capabilities, requires); c != "" {
		return syserr.Conflict(syserr.CapabilityUnsupported,
			fmt.Sprintf("The lease requires %s, which target %s's runner does not report", c, t.Name))
	}
	return nil
}

func (s *Service) ResizeLease(ctx context.Context, id, ownerApp string, memoryMB *int) (LeaseView, error) {
	if memoryMB == nil || *memoryMB < 0 {
		return LeaseView{}, syserr.BadRequest("memoryMb is the MB of release memory the lease takes, 0 or more")
	}
	existing, err := s.GetLease(ctx, id)
	if err != nil {
		return LeaseView{}, err
	}
	if ownerApp == "" || existing.OwnerApp != ownerApp {
		return LeaseView{}, syserr.Forbidden(syserr.NotYourLease, fmt.Sprintf("Lease %s is %s's", id, existing.OwnerApp))
	}

	var resized store.Lease
	var applied bool
	now := time.Now().UTC()
	err = s.withTx(ctx, func(q *store.Queries) error {
		l, gerr := q.GetLeaseForUpdate(ctx, id)
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return syserr.LeaseNotFound(id)
			}
			return gerr
		}
		if l.SlotType != apigen.SlotTypeRelease.String() {
			return syserr.Conflict(syserr.NotAReleaseLease, fmt.Sprintf("Lease %s is %s; only RELEASE memory is resized", id, l.SlotType))
		}
		mb := int32(*memoryMB)
		switch l.State {
		case apigen.ListLeasesStateQueued.String():
			l.ReleaseMemory = &mb
			var specMap map[string]any
			_ = json.Unmarshal(l.Spec, &specMap)
			specMap = s.applyReleaseLimit(specMap, apigen.SlotTypeRelease.String(), &mb)
			canon, _ := CanonicalJSON(specMap)
			h := SpecHash(canon)
			l.Spec = canon
			l.SpecHash = &h
		case apigen.ListLeasesStateGranted.String(), apigen.ListLeasesStateRunning.String():
			wanted := s.poolHoldAt(*memoryMB)
			curHold := s.grantHoldOf(l)
			if wanted > curHold && l.TargetID != nil {
				if t, terr := q.GetTarget(ctx, *l.TargetID); terr == nil {
					offered := int32OrZero(t.MaxReleaseMemory)
					floor := s.poolHoldAt(0)
					if isPreparer(l) {
						floor = 0
					}
					if wanted+floor > offered {
						return syserr.Conflict(syserr.ReleaseMemoryNeverFits,
							fmt.Sprintf("target %s offers %d MB of release memory, less than the %d MB asked: it never runs there; raise the target's release memory",
								t.Name, offered, wanted))
					}
				}
			}
			if wanted <= curHold {
				applied = int32OrZero(l.ReleaseMemory) != *memoryMB
				limitBefore := s.memoryOf(l)
				l.ReleaseMemory = &mb
				s.bumpMemoryGeneration(&l, limitBefore)
				l.ReleaseMemoryRequested = nil
				l.ReleaseMemoryRequestedAt = nil
				if l.Detail != nil && strings.HasPrefix(*l.Detail, "waits to grow") {
					l.Detail = nil
				}
			} else if l.ReleaseMemoryRequested == nil || *l.ReleaseMemoryRequested != mb {
				if l.ReleaseMemoryRequested == nil {
					l.ReleaseMemoryRequestedAt = &now
				}
				l.ReleaseMemoryRequested = &mb
			}
		default:
			return syserr.Conflict(syserr.LeaseNotRunning, fmt.Sprintf("Lease %s is %s; its memory is not resized", id, l.State))
		}
		var uerr error
		resized, uerr = q.UpdateLease(ctx, leaseToUpdateParams(l))
		return uerr
	})
	if err != nil {
		return LeaseView{}, err
	}
	s.publishLeaseChanged(ctx, resized)
	if applied && resized.TargetID != nil {
		s.PushEstate(ctx, *resized.TargetID)
	}
	s.RequestPass()
	return s.leaseView(ctx, resized), nil
}

func (s *Service) ReplaceLeaseSpec(ctx context.Context, id, ownerApp string, given map[string]any) (LeaseView, error) {
	current, err := s.GetLease(ctx, id)
	if err != nil {
		return LeaseView{}, err
	}
	if ownerApp == "" || current.OwnerApp != ownerApp {
		return LeaseView{}, syserr.Forbidden(syserr.NotYourLease, fmt.Sprintf("Lease %s is %s's", id, current.OwnerApp))
	}
	if isPreparer(current) {
		return LeaseView{}, syserr.Conflict(syserr.LeaseIsPreparer, fmt.Sprintf("Lease %s is a release preparer; its spec is PUT /release-preparer's", id))
	}
	st, _ := ParseSlotType(current.SlotType)
	specMap, _, _, err := ValidateSpec(given, st, s.cfg.Targets.SlotImages)
	if err != nil {
		return LeaseView{}, err
	}
	if st == apigen.SlotTypeAdhoc.String() {
		if specMap, err = adhocSpec(specMap, s.addresses.RegistryHost(), s.cfg.Targets.SlotImages); err != nil {
			return LeaseView{}, err
		}
	}
	// qits-4171: requires is the lease's, not its spec's; a new spec keeps it.
	specMap = s.applyReleaseLimit(withRequires(specMap, RequiresOf(current.Spec)), st, current.ReleaseMemory)
	canon, err := CanonicalJSON(specMap)
	if err != nil {
		return LeaseView{}, syserr.BadRequest("spec could not be encoded")
	}
	hash := SpecHash(canon)
	if OnTarget(st) {
		if err := requireReadable(st, canon, nil); err != nil {
			return LeaseView{}, err
		}
		if err := s.requireIsolationWhereKnown(ctx, canon, ownerApp, current.WorkKey, current.PinTargetID, current.TargetID); err != nil {
			return LeaseView{}, err
		}
	}

	var rolled store.Lease
	err = s.withTx(ctx, func(q *store.Queries) error {
		l, gerr := q.GetLeaseForUpdate(ctx, id)
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return syserr.LeaseNotFound(id)
			}
			return gerr
		}
		if l.State == apigen.ListLeasesStateEnding.String() || l.State == apigen.ListLeasesStateEnded.String() {
			return syserr.Conflict(syserr.LeaseEnding, fmt.Sprintf("Lease %s is %s; it takes no spec", id, l.State))
		}
		if isAdhoc(l) && l.Claimant != nil {
			// qits-4754: nothing tells the holder's CLI of a new spec, and a repeated claim must answer the same.
			return syserr.Conflict(syserr.LeaseClaimed, fmt.Sprintf("Lease %s is claimed; its holder runs the spec it got. End it and create a new lease", id))
		}
		// Asked of the locked row: a pass may have placed the lease since it was read above.
		if err := s.requireProjectSessionsWhereKnown(ctx, q, st, canon, ownerApp, l.WorkKey, l.PinTargetID, l.TargetID); err != nil {
			return err
		}
		l.Spec = canon
		l.SpecHash = &hash
		var uerr error
		rolled, uerr = q.UpdateLease(ctx, leaseToUpdateParams(l))
		return uerr
	})
	if err != nil {
		return LeaseView{}, err
	}
	if rolled.TargetID != nil {
		s.PushEstate(ctx, *rolled.TargetID)
	}
	s.RequestPass()
	return s.leaseView(ctx, rolled), nil
}

func (s *Service) EndLeaseByOwner(ctx context.Context, id, ownerApp, reason string) (LeaseView, error) {
	current, err := s.GetLease(ctx, id)
	if err != nil {
		return LeaseView{}, err
	}
	if ownerApp == "" || current.OwnerApp != ownerApp {
		return LeaseView{}, syserr.Forbidden(syserr.NotYourLease, fmt.Sprintf("Lease %s is %s's", id, current.OwnerApp))
	}
	why := strings.TrimSpace(reason)
	var detailPtr *string
	if why != "" {
		detailPtr = &why
	}
	ended, _, err := s.endOneLease(ctx, id, false, detailPtr)
	if err != nil {
		return LeaseView{}, err
	}
	return s.leaseView(ctx, ended), nil
}

func (s *Service) EndLeaseByOperator(ctx context.Context, id string, op Operator, reason string) (LeaseView, error) {
	why := strings.TrimSpace(reason)
	detail := "ended by " + op.Actor
	var args any
	if why != "" {
		detail += ": " + why
		args = map[string]string{"reason": why}
	}
	ended, before, err := s.endOneLease(ctx, id, true, &detail)
	if err != nil {
		outcome, said := "ERROR", err.Error()
		var se *syserr.Error
		if errors.As(err, &se) {
			if se.Status == 404 {
				outcome, said = "NOT_FOUND", se.Message
			} else if se.Code != "" {
				outcome = se.Code
			}
		}
		lid := id
		s.RecordAudit(ctx, op.Actor, op.Roles, nil, &lid, "LEASE_END", nil, args, outcome, said)
		return LeaseView{}, err
	}
	moved := ended.State != string(before)
	outcome := "NOOP"
	auditDetail := "already " + ended.State
	if moved {
		outcome = ended.State
		auditDetail = detail
	}
	lid := ended.ID
	s.RecordAudit(ctx, op.Actor, op.Roles, ended.TargetID, &lid, "LEASE_END", nil, args, outcome, auditDetail)
	return s.leaseView(ctx, ended), nil
}

func (s *Service) endOneLease(ctx context.Context, id string, byOperator bool, detail *string) (store.Lease, string, error) {
	var ended store.Lease
	var before string
	now := time.Now().UTC()
	err := s.withTx(ctx, func(q *store.Queries) error {
		l, gerr := q.GetLeaseForUpdate(ctx, id)
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return syserr.LeaseNotFound(id)
			}
			return gerr
		}
		before = l.State
		if before == apigen.ListLeasesStateEnded.String() || (before == apigen.ListLeasesStateEnding.String() && !byOperator) {
			ended = l
			return nil
		}
		// The holder ends a claimed ADHOC lease (qits-4754): it learns of the end from its next report.
		targetAbsent := !isAdhoc(l) && (l.TargetID == nil || s.registry.AbsentSince(ctx, *l.TargetID) != nil)
		if before == apigen.ListLeasesStateEnding.String() || before == apigen.ListLeasesStateQueued.String() || before == apigen.ListLeasesStateExited.String() || before == apigen.ListLeasesStateFailed.String() || targetAbsent {
			l.State = apigen.ListLeasesStateEnded.String()
			l.EndedAt = &now
		} else {
			l.State = apigen.ListLeasesStateEnding.String()
			l.EndingSince = &now
			l.EndingNudgedAt = nil
		}
		if detail != nil {
			l.Detail = detail
		}
		var uerr error
		ended, uerr = q.UpdateLease(ctx, leaseToUpdateParams(l))
		return uerr
	})
	if err != nil {
		return store.Lease{}, "", err
	}
	if ended.State != string(before) {
		s.publishLeaseChanged(ctx, ended)
		if ended.TargetID != nil {
			s.PushEstate(ctx, *ended.TargetID)
		}
		s.RequestPass()
	}
	return ended, before, nil
}

func (s *Service) RefreshLeaseByOwner(ctx context.Context, id, ownerApp string) (LeaseView, error) {
	current, err := s.GetLease(ctx, id)
	if err != nil {
		return LeaseView{}, err
	}
	if ownerApp == "" || current.OwnerApp != ownerApp {
		return LeaseView{}, syserr.Forbidden(syserr.NotYourLease, fmt.Sprintf("Lease %s is %s's", id, current.OwnerApp))
	}
	refreshed, err := s.refreshOneLease(ctx, id)
	if err != nil {
		return LeaseView{}, err
	}
	return s.leaseView(ctx, refreshed), nil
}

func (s *Service) RefreshLeaseByOperator(ctx context.Context, id string, op Operator) (LeaseView, error) {
	refreshed, err := s.refreshOneLease(ctx, id)
	if err != nil {
		outcome, said := "ERROR", err.Error()
		var se *syserr.Error
		if errors.As(err, &se) {
			if se.Status == 404 {
				outcome, said = "NOT_FOUND", se.Message
			} else if se.Code != "" {
				outcome = se.Code
			}
		}
		lid := id
		s.RecordAudit(ctx, op.Actor, op.Roles, nil, &lid, "LEASE_REFRESH", nil, nil, outcome, said)
		return LeaseView{}, err
	}
	lid := refreshed.ID
	s.RecordAudit(ctx, op.Actor, op.Roles, refreshed.TargetID, &lid, "LEASE_REFRESH", nil, nil, "REFRESHED", fmt.Sprintf("generation %d", refreshed.Generation))
	return s.leaseView(ctx, refreshed), nil
}

func (s *Service) refreshOneLease(ctx context.Context, id string) (store.Lease, error) {
	var refreshed store.Lease
	err := s.withTx(ctx, func(q *store.Queries) error {
		l, gerr := q.GetLeaseForUpdate(ctx, id)
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return syserr.LeaseNotFound(id)
			}
			return gerr
		}
		if err := refuseAdhoc(l, "its container is not refreshed"); err != nil {
			return err
		}
		if l.State != apigen.ListLeasesStateRunning.String() {
			return syserr.Conflict(syserr.LeaseNotRunning, fmt.Sprintf("Lease %s is %s; only a RUNNING lease is refreshed", id, l.State))
		}
		// A refresh makes the container again. A target whose runner was put back to an older one
		// would make it with every project's session files (qits-4739). A lease from before
		// PROJECT_REQUIRED names no project and is refreshed all the same: it sees those files
		// already, and without the refresh it would keep resolvers that no longer answer.
		if err := s.requireProjectSessionsWhereKnown(ctx, q, l.SlotType, l.Spec, l.OwnerApp, l.WorkKey, l.PinTargetID, l.TargetID); err != nil {
			return err
		}
		l.Generation++
		var uerr error
		refreshed, uerr = q.UpdateLease(ctx, leaseToUpdateParams(l))
		return uerr
	})
	if err != nil {
		return store.Lease{}, err
	}
	if refreshed.TargetID != nil {
		s.PushEstate(ctx, *refreshed.TargetID)
	}
	return refreshed, nil
}

func (s *Service) ReprioritizeLease(ctx context.Context, id, ownerApp string, priority *int) (LeaseView, error) {
	if priority == nil {
		return LeaseView{}, syserr.BadRequest("priority is the lease's priority, higher first")
	}
	current, err := s.GetLease(ctx, id)
	if err != nil {
		return LeaseView{}, err
	}
	if ownerApp == "" || current.OwnerApp != ownerApp {
		return LeaseView{}, syserr.Forbidden(syserr.NotYourLease, fmt.Sprintf("Lease %s is %s's", id, current.OwnerApp))
	}
	var moved bool
	err = s.withTx(ctx, func(q *store.Queries) error {
		l, gerr := q.GetLeaseForUpdate(ctx, id)
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return syserr.NotFound("No lease " + id + " that waits or runs")
			}
			return gerr
		}
		ls := l.State
		if ls != apigen.ListLeasesStateQueued.String() && ls != apigen.ListLeasesStateGranted.String() && ls != apigen.ListLeasesStateRunning.String() {
			return syserr.NotFound("No lease " + id + " that waits or runs")
		}
		st, _ := ParseSlotType(l.SlotType)
		if !UsesReleaseMemory(st) {
			return syserr.Conflict(syserr.NotAReleaseLease, fmt.Sprintf("Lease %s is %s; only release work is re-ranked", id, l.SlotType))
		}
		if l.WorkKey != nil && strings.HasPrefix(*l.WorkKey, ReleaseWorkKeyPrefix) && !isPreparer(l) {
			if uerr := q.UpdateRequestLeasesPriority(ctx, store.UpdateRequestLeasesPriorityParams{
				Priority: int32(*priority),
				OwnerApp: ownerApp,
				WorkKey:  l.WorkKey,
			}); uerr != nil {
				return uerr
			}
			moved = true
		} else if int(l.Priority) != *priority {
			if uerr := q.SetLeasePriority(ctx, store.SetLeasePriorityParams{ID: l.ID, Priority: int32(*priority)}); uerr != nil {
				return uerr
			}
			moved = true
		}
		return nil
	})
	if err != nil {
		return LeaseView{}, err
	}
	if moved {
		s.RequestPass()
	}
	return s.GetLeaseView(ctx, id)
}

func (s *Service) publishLeaseChanged(ctx context.Context, lease store.Lease) {
	var tname *string
	if lease.TargetID != nil {
		if t, err := s.q.GetTarget(ctx, *lease.TargetID); err == nil {
			n := t.Name
			tname = &n
		}
	}
	s.events.LeaseChanged(ctx, lease, tname)
}

// --- Work Volumes ---

func requireReleaseWorkKey(workKey string) error {
	if !strings.HasPrefix(workKey, ReleaseWorkKeyPrefix) || len(workKey) == len(ReleaseWorkKeyPrefix) {
		return syserr.BadRequestCode(syserr.NotAReleaseWorkKey,
			fmt.Sprintf("A release work key is %s<request>, such as rel-qits-ci-rr-1; not %s", ReleaseWorkKeyPrefix, workKey))
	}
	return nil
}

func (s *Service) ListWorkVolumes(ctx context.Context, ownerApp *string, targetID *string) ([]WorkVolumeView, error) {
	rows, err := s.q.ListWorkVolumesFiltered(ctx, store.ListWorkVolumesFilteredParams{
		OwnerApp: ownerApp,
		TargetID: targetID,
	})
	if err != nil {
		return nil, err
	}
	return s.workVolumeViews(ctx, rows), nil
}

// HoldWorkVolume holds ownerApp's release work volume workKey, on targetID or on a target it
// chooses; a new volume goes only to a target that reports every capability in requires
// (qits-4171), because the request's leases follow it there.
func (s *Service) HoldWorkVolume(ctx context.Context, ownerApp, workKey string, targetID *string, force bool, requires []string) (WorkVolumeView, bool, error) {
	if !reWorkKey.MatchString(workKey) {
		return WorkVolumeView{}, false, syserr.BadRequest("Invalid workKey: " + workKey)
	}
	if err := requireReleaseWorkKey(workKey); err != nil {
		return WorkVolumeView{}, false, err
	}
	requires, err := ValidateRequires(requires)
	if err != nil {
		return WorkVolumeView{}, false, err
	}
	now := time.Now().UTC()
	var vol store.WorkVolume
	var created bool
	s.releaseAdmitMu.Lock()
	defer s.releaseAdmitMu.Unlock()
	err = s.withTx(ctx, func(q *store.Queries) error {
		existing, gerr := q.GetWorkVolumeForUpdate(ctx, store.GetWorkVolumeForUpdateParams{
			OwnerApp: ownerApp,
			WorkKey:  workKey,
		})
		if gerr == nil {
			if existing.PurgeRequestedAt != nil {
				return syserr.Conflict(syserr.WorkVolumeInUse, "Work volume "+workKey+" is being purged")
			}
			if existing.LostAt != nil {
				return syserr.Conflict(syserr.WorkVolumeLost, "Work volume "+workKey+" was lost; purge it first")
			}
			if targetID != nil && *targetID != "" && existing.TargetID != *targetID {
				return syserr.Conflict(syserr.WorkVolumeTargetMismatch,
					fmt.Sprintf("Work volume %s is already held on target %s, not %s", workKey, existing.TargetID, *targetID))
			}
			vol = existing
			return nil
		}
		if !errors.Is(gerr, pgx.ErrNoRows) {
			return gerr
		}

		lostList, _ := q.ListLostWorkVolumesByOwnerAndWorkKey(ctx, store.ListLostWorkVolumesByOwnerAndWorkKeyParams{
			OwnerApp: ownerApp,
			WorkKey:  workKey,
		})
		excluded := map[string]bool{}
		for _, lv := range lostList {
			excluded[lv.TargetID] = true
		}

		chosen := ""
		if targetID != nil && *targetID != "" {
			if rerr := RequireTargetID(*targetID); rerr != nil {
				return rerr
			}
			t, terr := q.GetTarget(ctx, *targetID)
			if terr != nil && !errors.Is(terr, pgx.ErrNoRows) {
				return terr
			}
			if terr != nil {
				return syserr.NotFound("No target " + *targetID)
			}
			if why, merr := s.maintenanceInTx(ctx, q, t); merr != nil {
				return merr
			} else if why != "" {
				// qits-3705: a target in maintenance takes no new request, not even by force.
				return syserr.Conflict(syserr.ReleaseTargetUnavailable, strings.ToUpper(why[:1])+why[1:])
			}
			if !s.registry.Connected(t.ID) || targetQuarantined(t) || t.MaxReleaseMemory == nil || *t.MaxReleaseMemory <= 0 {
				return syserr.Conflict(syserr.ReleaseTargetUnavailable, "Target "+t.Name+" is not available for release work")
			}
			if excluded[t.ID] {
				return syserr.Conflict(syserr.ReleaseTargetUnavailable, "Target "+t.Name+" still holds this request's lost volume")
			}
			if c := missingCapability(t.Capabilities, requires); c != "" {
				return syserr.Conflict(syserr.CapabilityUnsupported,
					fmt.Sprintf("The request requires %s, which target %s's runner does not report", c, t.Name))
			}
			if !force {
				// qits-4022, qits-4049: a move is placed by the same bound as
				// a new request.
				takes, terr := s.takesAnotherRequestInTx(ctx, q, t.ID)
				if terr != nil {
					return terr
				}
				if !takes {
					return syserr.Conflict(syserr.ReleaseTargetUnavailable, "Target "+t.Name+
						" holds as many release requests as it builds at once; hold the volume without a target to wait for the next free place, or with force to exceed it")
				}
			}
			chosen = t.ID
		} else {
			var verr error
			chosen, verr = s.volumeTargetInTx(ctx, q, excluded, requires)
			if verr != nil {
				return verr
			}
			if chosen == "" && len(requires) > 0 {
				// qits-4171: with no capable target connected, the request waits for one.
				if waits, werr := s.waitsForCapabilitiesInTx(ctx, q, requires); werr != nil {
					return werr
				} else if waits != "" {
					return syserr.Conflict(syserr.ReleaseTargetsBusy, strings.ToUpper(waits[:1])+waits[1:])
				}
			}
			if chosen == "" {
				// qits-3950: with a release target that is only full, the
				// request waits unprovisioned at its place in the queue.
				offered, aerr := s.anyReleaseTargetInTx(ctx, q)
				if aerr != nil {
					return aerr
				}
				if offered {
					return syserr.Conflict(syserr.ReleaseTargetsBusy,
						"Every release target holds as many requests as it runs at once, or the only one with room still holds this request's lost volume; asked again later, this one is placed once one of them ends")
				}
				return syserr.Conflict(syserr.ReleaseTargetUnavailable, NoReleaseTarget)
			}
		}

		startedAt := s.priorRunStartedAtInTx(ctx, q, ownerApp, workKey, now)
		var cerr error
		vol, cerr = q.CreateWorkVolume(ctx, store.CreateWorkVolumeParams{
			OwnerApp:     ownerApp,
			WorkKey:      workKey,
			TargetID:     chosen,
			VolumeName:   WorkVolumeName(workKey, chosen),
			CreatedAt:    now,
			RunStartedAt: &startedAt,
		})
		created = true
		return cerr
	})
	if err != nil {
		return WorkVolumeView{}, false, err
	}
	if created {
		s.PushEstate(ctx, vol.TargetID)
	}
	return s.workVolumeView(ctx, vol), created, nil
}

func (s *Service) PurgeWorkVolume(ctx context.Context, ownerApp, workKey string, isOperator bool) (WorkVolumeView, bool, error) {
	now := time.Now().UTC()
	var vol store.WorkVolume
	var deleted bool
	var targetID string
	err := s.withTx(ctx, func(q *store.Queries) error {
		v, gerr := q.GetWorkVolumeForUpdate(ctx, store.GetWorkVolumeForUpdateParams{
			OwnerApp: ownerApp,
			WorkKey:  workKey,
		})
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return syserr.WorkVolumeNotFound(workKey)
			}
			return gerr
		}
		if !isOperator && v.OwnerApp != ownerApp {
			return syserr.Forbidden(syserr.NotYourWorkVolume, "Work volume "+workKey+" is "+v.OwnerApp+"'s")
		}
		wk := workKey
		inUse, cerr := q.CountInUseWorkVolumeLeases(ctx, store.CountInUseWorkVolumeLeasesParams{
			OwnerApp: v.OwnerApp,
			WorkKey:  &wk,
		})
		if cerr != nil {
			return cerr
		}
		if inUse > 0 {
			return syserr.Conflict(syserr.WorkVolumeInUse, fmt.Sprintf("Work volume %s is mounted by %d live lease(s)", workKey, inUse))
		}
		// Record peak memory and original run_started_at for release requests
		// before purge so a yielded or relocated request keeps its queue spot
		// when re-held (qits-4151). ListNewestReleaseRequestPeaks filters out
		// zero/idle peaks, so recording zero-peak yields does not affect it.
		if strings.HasPrefix(v.WorkKey, ReleaseWorkKeyPrefix) {
			startedAt := runStartedAtOf(v)
			_ = q.UpsertReleaseRequestPeak(ctx, store.UpsertReleaseRequestPeakParams{
				OwnerApp:          v.OwnerApp,
				WorkKey:           v.WorkKey,
				TargetID:          v.TargetID,
				PeakReleaseMemory: v.PeakReleaseMemory,
				PurgedAt:          now,
				RunStartedAt:      &startedAt,
			})
		}
		targetID = v.TargetID
		if v.LostAt != nil {
			_ = q.UpsertLostWorkVolume(ctx, store.UpsertLostWorkVolumeParams{
				TargetID:   v.TargetID,
				VolumeName: v.VolumeName,
				OwnerApp:   v.OwnerApp,
				WorkKey:    v.WorkKey,
				LostAt:     *v.LostAt,
			})
			if derr := q.DeleteWorkVolume(ctx, store.DeleteWorkVolumeParams{OwnerApp: v.OwnerApp, WorkKey: v.WorkKey}); derr != nil {
				return derr
			}
			deleted = true
			vol = v
			return nil
		}
		var uerr error
		vol, uerr = q.UpdateWorkVolumePurgeRequested(ctx, store.UpdateWorkVolumePurgeRequestedParams{
			OwnerApp:         v.OwnerApp,
			WorkKey:          v.WorkKey,
			PurgeRequestedAt: &now,
		})
		return uerr
	})
	if err != nil {
		return WorkVolumeView{}, false, err
	}
	if targetID != "" {
		s.PushEstate(ctx, targetID)
	}
	return s.workVolumeView(ctx, vol), deleted, nil
}

// --- Release Preparers ---

func (s *Service) GetReleasePreparer(ctx context.Context) (ReleasePreparerView, error) {
	row, err := s.q.GetReleasePreparer(ctx)
	hasRow := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return ReleasePreparerView{}, err
	}
	leases, err := s.q.ListPreparerLeases(ctx)
	if err != nil {
		return ReleasePreparerView{}, err
	}
	views := s.leaseViews(ctx, leases)
	if !hasRow {
		return ReleasePreparerView{Leases: views, OwnerApp: nil, Spec: nil, SpecHash: nil, UpdatedAt: nil}, nil
	}
	owner := row.OwnerApp
	hash := row.SpecHash
	upd := row.UpdatedAt
	return ReleasePreparerView{
		OwnerApp:  &owner,
		Spec:      rawJSON(RedactSpec(row.Spec)),
		SpecHash:  &hash,
		UpdatedAt: &upd,
		Leases:    views,
	}, nil
}

func (s *Service) PutReleasePreparer(ctx context.Context, ownerApp string, spec map[string]any) (ReleasePreparerView, error) {
	specMap, _, _, err := ValidateSpec(spec, apigen.SlotTypeRelease.String(), s.cfg.Targets.SlotImages)
	if err != nil {
		return ReleasePreparerView{}, err
	}
	zero := int32(0)
	specMap = s.applyReleaseLimit(specMap, apigen.SlotTypeRelease.String(), &zero)
	canon, err := CanonicalJSON(specMap)
	if err != nil {
		return ReleasePreparerView{}, syserr.BadRequest("spec could not be encoded")
	}
	if err := requireReadable(apigen.SlotTypeRelease.String(), canon, nil); err != nil {
		return ReleasePreparerView{}, err
	}
	hash := SpecHash(canon)

	if existing, gerr := s.q.GetReleasePreparer(ctx); gerr == nil && existing.OwnerApp != ownerApp {
		return ReleasePreparerView{}, syserr.Forbidden(syserr.PreparerNotOwned, "Release preparer is owned by "+existing.OwnerApp)
	}
	if _, err := s.q.UpsertReleasePreparer(ctx, store.UpsertReleasePreparerParams{
		OwnerApp:  ownerApp,
		Spec:      canon,
		SpecHash:  hash,
		UpdatedAt: time.Now().UTC(),
	}); err != nil {
		return ReleasePreparerView{}, err
	}
	s.ReconcileReleasePreparers(ctx)
	return s.GetReleasePreparer(ctx)
}

func (s *Service) DeleteReleasePreparer(ctx context.Context, ownerApp string, isOperator bool) error {
	existing, err := s.q.GetReleasePreparer(ctx)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	if !isOperator && existing.OwnerApp != ownerApp {
		return syserr.Forbidden(syserr.PreparerNotOwned, "Release preparer is owned by "+existing.OwnerApp)
	}
	if err := s.q.DeleteReleasePreparer(ctx); err != nil {
		return err
	}
	s.ReconcileReleasePreparers(ctx)
	return nil
}

func (s *Service) ReconcileReleasePreparers(ctx context.Context) {
	prep, err := s.q.GetReleasePreparer(ctx)
	hasPrep := err == nil
	leases, lerr := s.q.ListPreparerLeases(ctx)
	if lerr != nil {
		return
	}
	byPin := map[string]store.Lease{}
	for _, l := range leases {
		if !hasPrep {
			det := "the release preparers were removed"
			_, _, _ = s.endOneLease(ctx, l.ID, false, &det)
			continue
		}
		if strOrEmpty(l.SpecHash) != prep.SpecHash {
			l = s.rollPreparer(ctx, l, prep)
		}
		// One that ended meanwhile must not keep its target from getting a new preparer (qits-5159).
		if pin := strOrEmpty(l.PinTargetID); pin != "" && l.State != apigen.ListLeasesStateEnded.String() {
			byPin[pin] = l
		}
	}
	if !hasPrep {
		return
	}
	targetRows, terr := s.q.ListTargets(ctx)
	if terr != nil {
		return
	}
	known := map[string]bool{}
	for _, t := range targetRows {
		known[t.ID] = true
	}
	for pin, l := range byPin {
		if !known[pin] {
			// qits-4725: made between the end of its last preparer and the target's deletion.
			det := "its target was deleted"
			_, _, _ = s.endOneLease(ctx, l.ID, false, &det)
		}
	}
	now := time.Now().UTC()
	for _, t := range targetRows {
		offers := t.MaxReleaseMemory != nil && *t.MaxReleaseMemory > 0
		existing, has := byPin[t.ID]
		if !offers && has {
			det := "target offers no release memory"
			_, _, _ = s.endOneLease(ctx, existing.ID, false, &det)
			continue
		}
		if offers && !has {
			zero := int32(0)
			role := apigen.LeaseRolePreparer.String()
			pin := t.ID
			h := prep.SpecHash
			created, cerr := s.q.CreateLease(ctx, store.CreateLeaseParams{
				ID:            ids.New().String(),
				SlotType:      apigen.SlotTypeRelease.String(),
				OwnerApp:      prep.OwnerApp,
				OwnerRef:      PreparerOwnerRefPrefix + t.ID,
				PinTargetID:   &pin,
				Priority:      0,
				State:         apigen.ListLeasesStateQueued.String(),
				Spec:          prep.Spec,
				SpecHash:      &h,
				RequestedAt:   now,
				ReleaseMemory: &zero,
				Role:          &role,
			})
			if cerr == nil {
				s.events.LeaseChanged(ctx, created, nil)
				s.RequestPass()
			}
		}
	}
}

// rollPreparer gives the preparer lease read the spec of prep, unless it ends or ended since it was
// read, and answers the lease as it is now.
func (s *Service) rollPreparer(ctx context.Context, read store.Lease, prep store.ReleasePreparer) store.Lease {
	now, rolled := read, false
	err := s.withTx(ctx, func(q *store.Queries) error {
		l, err := q.GetLeaseForUpdate(ctx, read.ID)
		if err != nil {
			return err
		}
		if l.State != apigen.ListLeasesStateEnding.String() && l.State != apigen.ListLeasesStateEnded.String() {
			l.Spec = prep.Spec
			l.SpecHash = &prep.SpecHash
			if l, err = q.UpdateLease(ctx, leaseToUpdateParams(l)); err != nil {
				return err
			}
			rolled = true
		}
		now = l
		return nil
	})
	if err != nil {
		s.log.Warn("a release preparer did not get its new spec", "leaseId", read.ID, "error", err)
		return read
	}
	if rolled && now.TargetID != nil {
		s.PushEstate(ctx, *now.TargetID)
	}
	return now
}

// --- Lease Execs ---

type StartExecInput struct {
	Argv        []string
	Script      string
	Env         map[string]string
	Workdir     *string
	WorkKey     *string
	Key         *string
	SecretEnv   bool
	SecretFiles bool
}

const (
	// execUnconfirmedGrace matches Java LeaseCommands.UNCONFIRMED: how long a start
	// the runner never confirmed stays RUNNING before it is settled FAILED.
	execUnconfirmedGrace = 2 * time.Minute

	runnerMissingExecDetail = "its runner no longer has it: its container was recreated, or it never started"
)

// refreshRunningExecs brings a lease's RUNNING commands up to date from its runner
// while the lease runs (failing any the runner no longer reports), or fails all of
// them once the lease stopped running. A runner that does not answer changes nothing.
// Matches Java LeaseCommands.refresh(leaseId).
func (s *Service) refreshRunningExecs(ctx context.Context, l store.Lease) {
	running, err := s.q.ListRunningLeaseExecs(ctx, l.ID)
	if err != nil || len(running) == 0 {
		return
	}
	now := time.Now().UTC()
	if l.State != apigen.ListLeasesStateRunning.String() || l.TargetID == nil {
		s.settleRunningExecs(ctx, l, running, nil, nil, "its lease is "+l.State, false, now)
		return
	}
	ids := make([]string, 0, len(running))
	asked := make(map[string]bool, len(running))
	for _, r := range running {
		if r.StartedAt != nil {
			ids = append(ids, r.ID)
			asked[r.ID] = true
		}
	}
	reports := make(map[string]protocol.ExecReport, len(ids))
	if len(ids) > 0 {
		if s.execs == nil {
			return
		}
		res, cerr := s.execs.Call(ctx, *l.TargetID, "STATES", l.ID, nil, nil, nil, nil, nil, nil, nil, ids, false, s.cfg.Targets.ExecTimeout)
		if cerr != nil || res.Status != "OK" {
			return
		}
		for _, rep := range res.Execs {
			reports[rep.ExecID] = rep
		}
	}
	s.settleRunningExecs(ctx, l, running, reports, asked, runnerMissingExecDetail, true, now)
}

func (s *Service) settleRunningExecs(
	ctx context.Context,
	l store.Lease,
	running []store.LeaseExec,
	reports map[string]protocol.ExecReport,
	asked map[string]bool,
	missing string,
	fromRunner bool,
	now time.Time,
) {
	var finished []store.LeaseExec
	err := s.withTx(ctx, func(q *store.Queries) error {
		for _, stale := range running {
			row, gerr := q.GetLeaseExecForUpdate(ctx, stale.ID)
			if gerr != nil {
				if errors.Is(gerr, pgx.ErrNoRows) {
					continue
				}
				return gerr
			}
			if row.State != "RUNNING" {
				continue
			}
			if rep, ok := reports[row.ID]; ok {
				state := rep.State
				if state == "" {
					state = "RUNNING"
				}
				if state == "RUNNING" {
					continue
				}
				updated, uerr := q.UpdateLeaseExec(ctx, store.UpdateLeaseExecParams{
					ID:        row.ID,
					State:     state,
					ExitCode:  intPtrToInt32Ptr(rep.ExitCode),
					OomKilled: rep.OomKilled,
					Detail:    rep.Detail,
					StartedAt: row.StartedAt,
					EndedAt:   &now,
				})
				if uerr != nil {
					return uerr
				}
				finished = append(finished, updated)
			} else if asked[row.ID] || (row.StartedAt == nil && row.CreatedAt.Add(execUnconfirmedGrace).Before(now)) || !fromRunner {
				// Missing only from an answer that was asked about it (qits-4857): a start
				// confirmed while the runner was being asked about the others is not in
				// that answer, and the next read asks for it.
				det := missing
				updated, uerr := q.UpdateLeaseExec(ctx, store.UpdateLeaseExecParams{
					ID:        row.ID,
					State:     "FAILED",
					Detail:    &det,
					StartedAt: row.StartedAt,
					EndedAt:   &now,
				})
				if uerr != nil {
					return uerr
				}
				finished = append(finished, updated)
			}
		}
		return nil
	})
	if err != nil {
		if s.log != nil {
			s.log.Warn("failed settling running lease execs", "leaseId", l.ID, "error", err)
		}
		return
	}
	for _, done := range finished {
		s.events.ExecChanged(ctx, l, done)
	}
}

func (s *Service) ListLeaseExecs(ctx context.Context, leaseID string, startKey *string) ([]LeaseExecView, error) {
	l, err := s.GetLease(ctx, leaseID)
	if err != nil {
		return nil, err
	}
	if err := refuseAdhoc(l, "it has no commands"); err != nil {
		return nil, err
	}
	s.refreshRunningExecs(ctx, l)
	var rows []store.LeaseExec
	if startKey != nil && strings.TrimSpace(*startKey) != "" {
		k := strings.TrimSpace(*startKey)
		rows, err = s.q.ListLeaseExecsByStartKey(ctx, store.ListLeaseExecsByStartKeyParams{
			LeaseID:  leaseID,
			StartKey: &k,
		})
	} else {
		rows, err = s.q.ListLeaseExecs(ctx, leaseID)
	}
	if err != nil {
		return nil, err
	}
	out := make([]LeaseExecView, 0, len(rows))
	for _, r := range rows {
		out = append(out, LeaseExecToView(r))
	}
	return out, nil
}

func (s *Service) GetLeaseExecView(ctx context.Context, leaseID, execID string) (LeaseExecView, error) {
	if _, err := uuid.Parse(execID); err != nil {
		return LeaseExecView{}, syserr.NotFound("No exec " + execID)
	}
	row, err := s.q.GetLeaseExec(ctx, execID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return LeaseExecView{}, err
	}
	if err != nil || row.LeaseID != leaseID {
		if l, lerr := s.GetLease(ctx, leaseID); lerr == nil {
			if aerr := refuseAdhoc(l, "it has no commands"); aerr != nil {
				return LeaseExecView{}, aerr
			}
		}
		return LeaseExecView{}, syserr.NotFound("No exec " + execID)
	}
	if row.State == "RUNNING" {
		if l, lerr := s.q.GetLease(ctx, leaseID); lerr == nil {
			s.refreshRunningExecs(ctx, l)
			if refreshed, rerr := s.q.GetLeaseExec(ctx, execID); rerr == nil && refreshed.LeaseID == leaseID {
				row = refreshed
			}
		}
	}
	return LeaseExecToView(row), nil
}

func (s *Service) StartLeaseExec(ctx context.Context, leaseID, ownerApp string, isOperator bool, in StartExecInput) (LeaseExecView, bool, error) {
	l, err := s.GetLease(ctx, leaseID)
	if err != nil {
		return LeaseExecView{}, false, err
	}
	if !isOperator && l.OwnerApp != ownerApp {
		return LeaseExecView{}, false, syserr.Forbidden(syserr.NotYourLease, fmt.Sprintf("Lease %s is %s's", leaseID, l.OwnerApp))
	}
	if err := refuseAdhoc(l, "no command runs in it from here"); err != nil {
		return LeaseExecView{}, false, err
	}
	if l.State != apigen.ListLeasesStateRunning.String() || l.TargetID == nil {
		return LeaseExecView{}, false, syserr.Conflict(syserr.LeaseNotRunning, fmt.Sprintf("Lease %s is %s; commands run only in a RUNNING lease", leaseID, l.State))
	}

	argv := in.Argv
	if len(argv) == 0 && strings.TrimSpace(in.Script) != "" {
		argv = []string{
			"/bin/sh", "-c",
			`if command -v bash >/dev/null 2>&1; then exec bash -c "$1"; fi; exec sh -c "$1"`,
			"qits-step", in.Script,
		}
	}
	if len(argv) == 0 {
		return LeaseExecView{}, false, syserr.BadRequest("An exec needs argv or script")
	}

	// Idempotent start by startKey
	if in.Key != nil && strings.TrimSpace(*in.Key) != "" {
		if existing, gerr := s.q.GetLeaseExecByStartKey(ctx, store.GetLeaseExecByStartKeyParams{
			LeaseID:  leaseID,
			StartKey: in.Key,
		}); gerr == nil {
			return LeaseExecToView(existing), false, nil
		}
	}

	envKeysList := SortedKeys(in.Env)
	argvJSON, _ := json.Marshal(argv)
	envKeysJSON, _ := json.Marshal(envKeysList)
	wk := in.WorkKey
	if wk == nil {
		wk = l.WorkKey
	}

	secretEnv := in.SecretEnv || hasSecretEnvKey(in.Env)
	now := time.Now().UTC()
	execID := ids.New().String()
	row, err := s.q.CreateLeaseExec(ctx, store.CreateLeaseExecParams{
		ID:        execID,
		LeaseID:   leaseID,
		WorkKey:   wk,
		Argv:      argvJSON,
		EnvKeys:   envKeysJSON,
		SecretEnv: secretEnv,
		Workdir:   in.Workdir,
		StartKey:  in.Key,
		State:     "RUNNING",
		CreatedAt: now,
	})
	if err != nil {
		if isUniqueViolation(err) && in.Key != nil {
			if existing, gerr := s.q.GetLeaseExecByStartKey(ctx, store.GetLeaseExecByStartKeyParams{
				LeaseID:  leaseID,
				StartKey: in.Key,
			}); gerr == nil {
				return LeaseExecToView(existing), false, nil
			}
		}
		return LeaseExecView{}, false, err
	}

	se := secretEnv
	res, rerr := s.execs.Call(ctx, *l.TargetID, "START", leaseID, &execID, argv, in.Env, in.Workdir, nil, wk, &se, nil, in.SecretFiles, s.cfg.Targets.ExecStartTimeout)
	var timedOut *syserr.Error
	if errors.As(rerr, &timedOut) && timedOut.Status == http.StatusGatewayTimeout {
		// The runner did not answer, so the command may run (Java's LeaseCommands.start): it stays
		// RUNNING with its key, confirmed as started, and the runner's own report settles it
		// (OnExecExited, or a read's STATES refresh failing it once the runner does not know it).
		startedAt := time.Now().UTC()
		_, _ = s.q.UpdateLeaseExec(ctx, store.UpdateLeaseExecParams{
			ID:        execID,
			State:     "RUNNING",
			StartedAt: &startedAt,
		})
		return LeaseExecView{}, false, syserr.GatewayTimeout(timedOut.Code,
			fmt.Sprintf("%s; command %s may run: read it", timedOut.Message, execID))
	}
	if rerr != nil || res.Status != "OK" {
		det := "failed to start command"
		if rerr != nil {
			det = rerr.Error()
		} else if res.Detail != nil {
			det = *res.Detail
		}
		endedAt := time.Now().UTC()
		row, _ = s.q.UpdateLeaseExec(ctx, store.UpdateLeaseExecParams{
			ID:      execID,
			State:   "FAILED",
			Detail:  &det,
			EndedAt: &endedAt,
		})
		_ = s.q.ClearLeaseExecStartKey(ctx, execID)
		if rerr != nil {
			return LeaseExecView{}, false, rerr
		}
		if res.Status == "REFUSED" {
			// The runner will not start it now and says why, for example that its node mirror is not
			// routed yet: the caller waits and asks again (qits-4386). Any other answer is a failure.
			return LeaseExecView{}, false, syserr.Conflict(syserr.ExecRefused, det)
		}
		return LeaseExecView{}, false, syserr.BadGateway(syserr.ExecFailed, det)
	}
	startedAt := time.Now().UTC()
	row, _ = s.q.UpdateLeaseExec(ctx, store.UpdateLeaseExecParams{
		ID:        execID,
		State:     "RUNNING",
		StartedAt: &startedAt,
	})
	return LeaseExecToView(row), true, nil
}

func (s *Service) ReadLeaseExecLog(ctx context.Context, leaseID, execID, ownerApp string, isOperator bool, cursor int64) (LeaseExecLogPageView, error) {
	l, err := s.GetLease(ctx, leaseID)
	if err != nil {
		return LeaseExecLogPageView{}, err
	}
	if !isOperator && l.OwnerApp != ownerApp {
		return LeaseExecLogPageView{}, syserr.Forbidden(syserr.NotYourLease, fmt.Sprintf("Lease %s is %s's", leaseID, l.OwnerApp))
	}
	if err := refuseAdhoc(l, "it has no commands"); err != nil {
		return LeaseExecLogPageView{}, err
	}
	// A command this service does not know is the only 404 (NO_SUCH_EXEC), as in Java's
	// LeaseCommands.page.
	if _, err := uuid.Parse(execID); err != nil {
		return LeaseExecLogPageView{}, syserr.New(http.StatusNotFound, syserr.NoSuchExec, "No exec "+execID)
	}
	execRow, err := s.q.GetLeaseExec(ctx, execID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return LeaseExecLogPageView{}, syserr.New(http.StatusNotFound, syserr.NoSuchExec, "No exec "+execID)
		}
		return LeaseExecLogPageView{}, err
	}
	if execRow.LeaseID != leaseID {
		return LeaseExecLogPageView{}, syserr.New(http.StatusNotFound, syserr.NoSuchExec, "No exec "+execID+" in lease "+leaseID)
	}
	if l.TargetID == nil || l.State != apigen.ListLeasesStateRunning.String() {
		return LeaseExecLogPageView{}, syserr.Conflict(syserr.LeaseNotRunning, fmt.Sprintf("Lease %s is %s; its commands' logs went with its container", leaseID, l.State))
	}
	se := execRow.SecretEnv
	res, err := s.execs.Call(ctx, *l.TargetID, "LOG_PAGE", leaseID, &execID, nil, nil, nil, &cursor, nil, &se, nil, false, s.cfg.Targets.ExecTimeout)
	if err != nil {
		return LeaseExecLogPageView{}, execLogCallRefusal(err, leaseID)
	}
	if res.Status == "OK" {
		nextCursor := cursor
		if res.Offset != nil {
			nextCursor = *res.Offset
		}
		return LeaseExecLogPageView{
			ExecID:    execID,
			Text:      strOrEmpty(res.Text),
			Cursor:    nextCursor,
			Truncated: res.More,
		}, nil
	}
	return LeaseExecLogPageView{}, execLogRefusal(res, leaseID, execID, execRow)
}

// RunnerNoExec is the prefix of a runner's NOT_FOUND answer for a command it has no directory of
// in the lease's container; its other NOT_FOUND answers are about the lease.
const RunnerNoExec = "no exec "

// execLogRefusal is the refusal of a log read the runner answered other than OK, as Java's
// LeaseCommands.page gives it (qits-3969). A command this service knows is never a 404: a runner
// NOT_FOUND is 409 EXEC_LOG_GONE when the runner has no such command (its container was recreated),
// else 409 TARGET_UNAVAILABLE (the runner does not hold the lease running now), which a later read
// may find. qits-release reads the second again and gives up on the first.
func execLogRefusal(res protocol.ExecResult, leaseID, execID string, row store.LeaseExec) error {
	detail := strOrEmpty(res.Detail)
	switch res.Status {
	case "REFUSED":
		if strings.Contains(detail, "withheld") {
			return syserr.Conflict(syserr.ExecLogWithheld, detail)
		}
		return syserr.Conflict(syserr.ExecRefused, detail)
	case "NOT_FOUND":
		said := detail
		if strings.TrimSpace(said) == "" {
			said = "no answer"
		}
		if strings.HasPrefix(detail, RunnerNoExec) {
			exit := ""
			if row.ExitCode != nil {
				exit = fmt.Sprintf(", exit code %d", *row.ExitCode)
			}
			return syserr.Conflict(syserr.ExecLogGone, fmt.Sprintf(
				"Command %s (%s%s) ran in lease %s, but its runner holds no log for it: its container was recreated (%s)",
				execID, row.State, exit, leaseID, said))
		}
		return syserr.Conflict(syserr.TargetUnavailable, fmt.Sprintf(
			"The runner of lease %s does not hold it running now, so command %s's log is not read yet (%s)",
			leaseID, execID, said))
	default:
		return syserr.BadGateway(syserr.DockerFailed, detail)
	}
}

// execLogCallRefusal is the refusal of a log read the runner did not answer, as Java gives it: 409
// TARGET_UNAVAILABLE while the target is not connected, 504 DOCKER_TIMEOUT when it is late.
func execLogCallRefusal(err error, leaseID string) error {
	var se *syserr.Error
	if errors.As(err, &se) {
		switch se.Code {
		case syserr.TargetOffline:
			return syserr.Conflict(syserr.TargetUnavailable, "The runner of lease "+leaseID+"'s target is not connected")
		case syserr.ExecTimeout:
			return syserr.GatewayTimeout(syserr.DockerTimeout, se.Message)
		}
	}
	return err
}

func (s *Service) CancelLeaseExec(ctx context.Context, leaseID, execID, ownerApp string, isOperator bool) (LeaseExecView, error) {
	l, err := s.GetLease(ctx, leaseID)
	if err != nil {
		return LeaseExecView{}, err
	}
	if !isOperator && l.OwnerApp != ownerApp {
		return LeaseExecView{}, syserr.Forbidden(syserr.NotYourLease, fmt.Sprintf("Lease %s is %s's", leaseID, l.OwnerApp))
	}
	if err := refuseAdhoc(l, "it has no commands"); err != nil {
		return LeaseExecView{}, err
	}
	if _, err := uuid.Parse(execID); err != nil {
		return LeaseExecView{}, syserr.NotFound("No exec " + execID)
	}
	row, err := s.q.GetLeaseExec(ctx, execID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return LeaseExecView{}, err
	}
	if err != nil || row.LeaseID != leaseID {
		return LeaseExecView{}, syserr.NotFound("No exec " + execID)
	}
	// Bring it up to date first: one that ended already is answered as it is, with its real
	// end (Java's LeaseCommands.cancel).
	if row.State == "RUNNING" {
		s.refreshRunningExecs(ctx, l)
		if refreshed, rerr := s.q.GetLeaseExec(ctx, execID); rerr == nil {
			row = refreshed
		}
	}
	if row.State != "RUNNING" || l.TargetID == nil {
		return LeaseExecToView(row), nil
	}
	// Only the runner's own report ends it. A runner that did not answer, could not cancel, or
	// answered without a report leaves it RUNNING, so its real end (its exit push, or a later
	// read) still lands rather than being dropped behind a CANCELLED row.
	res, cerr := s.execs.Call(ctx, *l.TargetID, "CANCEL", leaseID, &execID, nil, nil, nil, nil, nil, nil, nil, false, s.cfg.Targets.ExecStartTimeout)
	if cerr != nil {
		return LeaseExecView{}, cerr
	}
	switch res.Status {
	case "OK":
	case "NOT_FOUND":
		return LeaseExecView{}, syserr.New(http.StatusNotFound, syserr.NoSuchExec, "Lease "+leaseID+"'s runner has no command "+execID)
	default:
		det := "failed to cancel command"
		if res.Detail != nil && *res.Detail != "" {
			det = *res.Detail
		}
		return LeaseExecView{}, syserr.BadGateway(syserr.ExecFailed, det)
	}
	var rep *protocol.ExecReport
	for i := range res.Execs {
		if res.Execs[i].ExecID == execID {
			rep = &res.Execs[i]
			break
		}
	}
	if rep == nil || rep.State == "" || rep.State == "RUNNING" {
		return LeaseExecToView(row), nil
	}
	now := time.Now().UTC()
	var updated store.LeaseExec
	changed := false
	uerr := s.withTx(ctx, func(q *store.Queries) error {
		cur, gerr := q.GetLeaseExecForUpdate(ctx, execID)
		if gerr != nil {
			return gerr
		}
		updated = cur
		if cur.State != "RUNNING" {
			return nil // settled meanwhile by the runner's own push
		}
		u, err := q.UpdateLeaseExec(ctx, store.UpdateLeaseExecParams{
			ID:        execID,
			State:     rep.State,
			ExitCode:  intPtrToInt32Ptr(rep.ExitCode),
			OomKilled: rep.OomKilled,
			Detail:    rep.Detail,
			StartedAt: cur.StartedAt,
			EndedAt:   &now,
		})
		if err != nil {
			return err
		}
		updated, changed = u, true
		return nil
	})
	if uerr != nil {
		return LeaseExecView{}, uerr
	}
	if !changed {
		return LeaseExecToView(updated), nil
	}
	s.events.ExecChanged(ctx, l, updated)
	return LeaseExecToView(updated), nil
}
