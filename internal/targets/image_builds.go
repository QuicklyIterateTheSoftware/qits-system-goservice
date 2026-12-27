package targets

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// An image build inside a RELEASE lease on its node's shared builder (qits-5338). The runner keeps
// the builds; nothing is stored here.

type LeaseImageBuildView = apigen.LeaseImageBuild

var imageBuildID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// BeginLeaseImageBuild asks the runner of a RUNNING RELEASE lease for its node's shared builder. A
// repeat is sent again: the runner answers a build that has not ended the same.
func (s *Service) BeginLeaseImageBuild(ctx context.Context, leaseID, buildID, ownerApp string, isOperator bool, image string) (LeaseImageBuildView, error) {
	if strings.TrimSpace(image) == "" {
		return LeaseImageBuildView{}, syserr.BadRequest("An image build needs an image")
	}
	l, err := s.imageBuildLease(ctx, leaseID, buildID, ownerApp, isOperator)
	if err != nil {
		return LeaseImageBuildView{}, err
	}
	if l.State != apigen.ListLeasesStateRunning.String() || l.TargetID == nil {
		return LeaseImageBuildView{}, syserr.Conflict(syserr.LeaseNotRunning, fmt.Sprintf("Lease %s is %s; images are built only in a RUNNING lease", leaseID, l.State))
	}
	res, err := s.callImageBuild(ctx, l, protocol.ImageBuildOpBegin, buildID, &image)
	if err != nil {
		return LeaseImageBuildView{}, err
	}
	switch res.Status {
	case "OK":
		return LeaseImageBuildView{Address: res.Address, Detail: res.Detail}, nil
	case "REFUSED":
		return LeaseImageBuildView{}, syserr.Conflict(syserr.ImageBuildRefused, imageBuildDetail(res, "the runner refused the image build"))
	case "NOT_FOUND":
		return LeaseImageBuildView{}, syserr.Conflict(syserr.LeaseNotRunning, fmt.Sprintf(
			"The runner of lease %s does not hold it running now (%s)", leaseID, imageBuildDetail(res, "no answer")))
	default:
		return LeaseImageBuildView{}, syserr.BadGateway(syserr.DockerFailed, imageBuildDetail(res, "failed to begin the image build"))
	}
}

// EndLeaseImageBuild says a build is over, whatever the state of its lease: the runner may still
// have the build when the lease has ENDED.
func (s *Service) EndLeaseImageBuild(ctx context.Context, leaseID, buildID, ownerApp string, isOperator bool) error {
	l, err := s.imageBuildLease(ctx, leaseID, buildID, ownerApp, isOperator)
	if err != nil {
		return err
	}
	if l.TargetID == nil {
		// Never placed, or its target was deleted: no runner has a build of it.
		return nil
	}
	res, err := s.callImageBuild(ctx, l, protocol.ImageBuildOpEnd, buildID, nil)
	if err != nil {
		return err
	}
	switch res.Status {
	case "OK", "NOT_FOUND":
		return nil
	default:
		return syserr.BadGateway(syserr.DockerFailed, imageBuildDetail(res, "failed to end the image build"))
	}
}

// imageBuildLease is the RELEASE lease of a build, if the caller may build in it.
func (s *Service) imageBuildLease(ctx context.Context, leaseID, buildID, ownerApp string, isOperator bool) (store.Lease, error) {
	if !imageBuildID.MatchString(buildID) || buildID == "." || buildID == ".." {
		return store.Lease{}, syserr.BadRequest("An image build's id is 1 to 128 of [A-Za-z0-9._-], and not . or ..")
	}
	l, err := s.GetLease(ctx, leaseID)
	if err != nil {
		return store.Lease{}, err
	}
	if !isOperator && l.OwnerApp != ownerApp {
		return store.Lease{}, syserr.Forbidden(syserr.NotYourLease, fmt.Sprintf("Lease %s is %s's", leaseID, l.OwnerApp))
	}
	if l.SlotType != apigen.SlotTypeRelease.String() {
		return store.Lease{}, syserr.Conflict(syserr.NotAReleaseLease, fmt.Sprintf("Lease %s is %s; the shared builder is a RELEASE lease's", leaseID, l.SlotType))
	}
	return l, nil
}

// callImageBuild asks the runner of l's target, if it knows the call: another one never answers it.
func (s *Service) callImageBuild(ctx context.Context, l store.Lease, op, buildID string, image *string) (protocol.ImageBuildResult, error) {
	t, err := s.q.GetTarget(ctx, *l.TargetID)
	if err != nil {
		return protocol.ImageBuildResult{}, err
	}
	if !SupportsSharedBuilder(t.Capabilities) {
		return protocol.ImageBuildResult{}, syserr.Conflict(syserr.SharedBuilderUnsupported,
			fmt.Sprintf("The runner of target %s does not report %s", t.Name, protocol.CapabilitySharedBuilder))
	}
	res, err := s.imageBuilds.Call(ctx, t.ID, op, l.ID, buildID, image)
	var se *syserr.Error
	if errors.As(err, &se) && se.Code == syserr.TargetOffline {
		return res, syserr.Conflict(syserr.TargetUnavailable, "The runner of lease "+l.ID+"'s target is not connected")
	}
	return res, err
}

func imageBuildDetail(res protocol.ImageBuildResult, none string) string {
	if d := strOrEmpty(res.Detail); strings.TrimSpace(d) != "" {
		return d
	}
	return none
}
