package targets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/peers"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

const (
	AwaitingFirstHealthCheck = "awaiting first health check"
	ReleaseWorkKeyPrefix     = "rel-"
	PreparerOwnerRefPrefix   = "preparer-"
	SlotsMax                 = 1024
	DescriptionMax           = 1024
	OwnerRefMax              = 255
	DefaultNodeMemoryReserve = 2 * 1024 * 1024 * 1024
)

var (
	// reTargetName finds a target by its name: every name one was ever given, so it stays wide.
	reTargetName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)
	// reNewTargetName is what a target may be called from now on: a DNS label, as a node has its
	// target's name (qits-4999).
	reNewTargetName = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)
	reWorkKey       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	reDockerName    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)
	reRepoName      = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,199}$`)
	reCommitSHA     = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// UsageSample is the latest live CPU/memory/disk reading from a target's runner (in-memory by design).
type UsageSample struct {
	CPUBusyPercent   *float64
	CPUCount         *int
	MemoryUsedBytes  *int64
	MemoryTotalBytes *int64
	DiskUsedBytes    *int64
	DiskTotalBytes   *int64
	SampledAt        time.Time
}

type publishedUsage struct {
	sample UsageSample
	at     time.Time
}

// Operator carries the authenticated caller's identity for operator audit rows.
type Operator struct {
	Actor string
	Roles string
}

// Service coordinates all target, lease, volume, warm-image, preparer, and runner operations.
type Service struct {
	pool         *pgxpool.Pool
	q            *store.Queries
	cfg          config.Config
	registry     *runner.Registry
	health       *runner.HealthManager
	docker       *runner.DockerManager
	imageBuilds  *runner.ImageBuildManager
	signIns      *runner.SignInManager
	addresses    *runner.Addresses
	pins         *runner.Pins
	mirrorPins   *runner.Pins
	install      *runner.InstallScript
	commissioner *peers.Commissioner
	projects     *peers.ProjectsClient
	onboarding   Onboarding
	imageTags    ImageTags
	events       *Events
	loginIssues  *LoginIssues
	log          *slog.Logger

	// releaseAdmitMu serialises what places a release request on a target
	// (qits-4049): a volume hold and a RELEASE lease's create each check the
	// target's bound and then write, so two at once could both pass it.
	releaseAdmitMu sync.Mutex

	// warmMu serialises warm_image writes (qits-4286): a live release and a queued one moved at
	// the end of a catch-up each read the slot's version and then write, so two at once could
	// put an older image back.
	warmMu sync.Mutex

	// live tells the open streams what changes in the leases (StartLive); nil until then.
	live atomic.Pointer[liveLeases]

	// Single-flight coalesced allocation pass
	allocMu     sync.Mutex
	allocQueued atomic.Bool
	allocCh     chan struct{}
	stopCh      chan struct{}
	stopOnce    sync.Once

	// runnerConnected are the targets whose runner just connected, for RunImagesInUse (qits-5448).
	runnerConnected chan string

	// In-memory live usage samples (by design)
	usageMu        sync.Mutex
	usages         map[string]UsageSample
	publishedUsage map[string]publishedUsage
	usageNames     map[string]string // target id -> name, as last read with a published usage

	// disks is what the disk history takes in (qits-5566), behind its own lock.
	disks diskHistory

	// cpus is what each runner reported of its CPUs (qits-4386), behind its own lock: the usage
	// view reads it while it holds usageMu.
	cpuMu sync.Mutex
	cpus  map[string]*cpuReport

	// ackedProbe holds, per target, the session last sent an Ack and the login-probe image that
	// Ack named (qits-4307), so RefreshProbeImages re-sends the Ack to a connected runner once the
	// probe image moves, instead of leaving it on the one named at its startup handshake.
	probeMu    sync.Mutex
	ackedProbe map[string]ackedProbe
}

// ackedProbe is the login-probe image one session was last sent in an Ack.
type ackedProbe struct {
	session *runner.Session
	image   string
}

// NewService constructs the targets domain Service and wires it to Registry.
func NewService(
	pool *pgxpool.Pool,
	cfg config.Config,
	registry *runner.Registry,
	health *runner.HealthManager,
	docker *runner.DockerManager,
	imageBuilds *runner.ImageBuildManager,
	signIns *runner.SignInManager,
	addresses *runner.Addresses,
	pins *runner.Pins,
	install *runner.InstallScript,
	commissioner *peers.Commissioner,
	projects *peers.ProjectsClient,
	events *Events,
	loginIssues *LoginIssues,
	log *slog.Logger,
) *Service {
	if log == nil {
		log = slog.Default()
	}
	s := &Service{
		pool:            pool,
		q:               store.New(pool),
		cfg:             cfg,
		registry:        registry,
		health:          health,
		docker:          docker,
		imageBuilds:     imageBuilds,
		signIns:         signIns,
		addresses:       addresses,
		pins:            pins,
		mirrorPins:      runner.NewMirrorPins(cfg),
		install:         install,
		commissioner:    commissioner,
		projects:        projects,
		events:          events,
		loginIssues:     loginIssues,
		log:             log,
		allocCh:         make(chan struct{}, 1),
		runnerConnected: make(chan string, 64),
		stopCh:          make(chan struct{}),
		usages:          map[string]UsageSample{},
		publishedUsage:  map[string]publishedUsage{},
		usageNames:      map[string]string{},
	}
	// Wire connection state changes to publish TargetConnectionChanged.
	registry.SetConnectionListener(func(targetID string, connected bool, state apigen.TargetConnectionState, upgradingTo, runnerVersion *string) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		t, err := s.q.GetTarget(ctx, targetID)
		name := targetID
		if err == nil {
			name = t.Name
		}
		s.events.ConnectionChanged(ctx, targetID, name, connected, state, upgradingTo, runnerVersion)
	})
	go s.allocLoop()
	return s
}

// Onboarding mints and revokes the qits-onboarding TARGET tokens install lines carry (qits-4232);
// *peers.OnboardingClient in production.
type Onboarding interface {
	MintTargetToken(ctx context.Context, targetID, label string) (peers.OnboardingToken, error)
	RevokeToken(ctx context.Context, id string) error
}

// SetOnboarding wires qits-onboarding. Without it a declare or rotation answers 503
// ONBOARDING_UNAVAILABLE, as when qits-onboarding cannot be reached.
func (s *Service) SetOnboarding(o Onboarding) { s.onboarding = o }

// mintOnboarding mints the TARGET token of t's install line. qits-onboarding asks qits-system
// whether the target exists, so t must be stored first. Any failure is 503 ONBOARDING_UNAVAILABLE:
// the target stays as it is, and rotating it later gives a line.
func (s *Service) mintOnboarding(ctx context.Context, t store.Target) (peers.OnboardingToken, error) {
	if s.onboarding == nil {
		return peers.OnboardingToken{}, syserr.OnboardingUnavailableError(
			"qits-onboarding is not configured, so there is no install line; target " + t.Name + " is declared, rotate its registration token for a line")
	}
	tok, err := s.onboarding.MintTargetToken(ctx, t.ID, t.Name)
	if err != nil {
		s.log.Warn("qits-onboarding did not mint the install line's token", "targetId", t.ID, "error", err)
		return peers.OnboardingToken{}, syserr.OnboardingUnavailableError(
			"qits-onboarding could not mint the install line's token; target " + t.Name + " is declared, rotate its registration token for a line")
	}
	return tok, nil
}

// revokeOnboarding revokes an onboarding token, best effort: one that is no longer active is fine.
func (s *Service) revokeOnboarding(ctx context.Context, id *string) error {
	if id == nil || *id == "" || s.onboarding == nil {
		return nil
	}
	if err := s.onboarding.RevokeToken(ctx, *id); err != nil {
		s.log.Warn("qits-onboarding did not revoke an install line's token", "onboardingTokenId", *id, "error", err)
		return err
	}
	return nil
}

// ResetInMemory clears all in-memory caches and live maps (used by tests).
func (s *Service) ResetInMemory() {
	s.usageMu.Lock()
	s.usages = map[string]UsageSample{}
	s.publishedUsage = map[string]publishedUsage{}
	s.usageNames = map[string]string{}
	s.usageMu.Unlock()
	s.disks.reset()
	s.cpuMu.Lock()
	s.cpus = nil
	s.cpuMu.Unlock()
	s.probeMu.Lock()
	s.ackedProbe = nil
	s.probeMu.Unlock()
	s.registry.ResetInMemory()
	if s.signIns != nil {
		s.signIns.ResetInMemory()
	}
}

// Close stops background allocation worker goroutines.
func (s *Service) Close() {
	s.stopOnce.Do(func() { close(s.stopCh) })
}

func (s *Service) Registry() *runner.Registry           { return s.registry }
func (s *Service) HealthManager() *runner.HealthManager { return s.health }
func (s *Service) DockerManager() *runner.DockerManager { return s.docker }
func (s *Service) SignInManager() *runner.SignInManager { return s.signIns }
func (s *Service) InstallScript() *runner.InstallScript { return s.install }
func (s *Service) Addresses() *runner.Addresses         { return s.addresses }
func (s *Service) Pins() *runner.Pins                   { return s.pins }
func (s *Service) Queries() *store.Queries              { return s.q }
func (s *Service) LoginIssues() *LoginIssues            { return s.loginIssues }
func (s *Service) Events() *Events                      { return s.events }

// --- DroppedStore implementation (qits-4040: target.dropped_at in PostgreSQL) ---

type DBDroppedStore struct {
	q *store.Queries
}

func NewDBDroppedStore(q *store.Queries) *DBDroppedStore {
	return &DBDroppedStore{q: q}
}

func (d *DBDroppedStore) GetDroppedAt(ctx context.Context, targetID string) (*time.Time, error) {
	t, err := d.q.GetTarget(ctx, targetID)
	if err != nil {
		return nil, err
	}
	return t.DroppedAt, nil
}

func (d *DBDroppedStore) SetDroppedAt(ctx context.Context, targetID string, at time.Time) error {
	return d.q.UpdateTargetDroppedAt(ctx, store.UpdateTargetDroppedAtParams{
		ID:        targetID,
		DroppedAt: &at,
	})
}

func (d *DBDroppedStore) ClearDroppedAt(ctx context.Context, targetID string) error {
	return d.q.UpdateTargetDroppedAt(ctx, store.UpdateTargetDroppedAtParams{
		ID:        targetID,
		DroppedAt: nil,
	})
}

// --- Transaction helper ---

// withTx runs fn in a transaction. Every write of a lease goes through it, or calls tellLive after
// its commit.
func (s *Service) withTx(ctx context.Context, fn func(q *store.Queries) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(s.q.WithTx(tx)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.tellLive()
	return nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// --- Targets CRUD & Configuration ---

// ReservationsInput is a target's reservations as a caller sends them. A ci or agent member from an
// older CLI is ignored (qits-4010: CI removed; qits-4213: AGENT removed).
type ReservationsInput struct {
	Workspace *int
	Desk      *int
}

type CreateTargetInput struct {
	Name         string
	Description  *string
	Reservations *ReservationsInput
	Slots        *int
}

type PatchTargetInput struct {
	// Name renames the target (qits-4999); nil leaves it. Its id stays, and all that hangs on it.
	Name                   *string
	Description            *string
	HasDescription         bool
	Reservations           *ReservationsInput
	Maximums               map[SlotType]*int
	HasMaximums            bool
	NodeMemoryReserveBytes *int64
	HasNodeMemoryReserve   bool
	Slots                  *int
	HasSlots               bool
	GitMirror              *bool
	ArtifactsMirror        *bool
	ImageMirror            *bool
	ReleaseMemory          *int
	HasReleaseMemory       bool
	// HostCleanup is the host cleanup scope to set (qits-4262), OWN or NODE; nil leaves it.
	HostCleanup *string
}

func (s *Service) ListTargets(ctx context.Context) ([]TargetView, error) {
	rows, err := s.q.ListTargets(ctx)
	if err != nil {
		return nil, err
	}
	used, err := s.usedCountsByTarget(ctx, s.q)
	if err != nil {
		return nil, err
	}
	out := make([]TargetView, 0, len(rows))
	for _, t := range rows {
		relMem := s.releaseMemoryView(ctx, t)
		out = append(out, s.TargetToView(ctx, t, used[t.ID], relMem))
	}
	return out, nil
}

func (s *Service) GetTargetView(ctx context.Context, id string) (TargetView, error) {
	t, err := s.getTarget(ctx, id)
	if err != nil {
		return TargetView{}, err
	}
	used, err := s.usedCountsByTarget(ctx, s.q)
	if err != nil {
		return TargetView{}, err
	}
	return s.TargetToView(ctx, t, used[t.ID], s.releaseMemoryView(ctx, t)), nil
}

func (s *Service) getTarget(ctx context.Context, id string) (store.Target, error) {
	if _, err := uuid.Parse(id); err != nil {
		return store.Target{}, syserr.NotFound("No target " + id)
	}
	t, err := s.q.GetTarget(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return store.Target{}, syserr.NotFound("No target " + id)
		}
		return store.Target{}, err
	}
	return t, nil
}

// validateNewTargetName says whether a target, new or renamed, may be given this name. A name a
// target has already is never asked: older ones may break this rule.
func validateNewTargetName(name string) error {
	if !reNewTargetName.MatchString(name) {
		return syserr.BadRequest(
			fmt.Sprintf("A target's name is a DNS label: a lower-case letter, then lower-case letters, digits and hyphens, at most 63 in all and no hyphen at the end; not '%s'", name))
	}
	// The API takes a name wherever it takes an id.
	if _, err := uuid.Parse(name); err == nil {
		return syserr.BadRequest("A target cannot be named '" + name + "': it reads as an id")
	}
	// GET /targets/<name> is another read for these.
	if name == "capacity" || name == "usage" || name == "warm-images" {
		return syserr.BadRequest("A target cannot be named '" + name + "': the API has a path of that name")
	}
	return nil
}

// requireNameFree refuses a name another target has; ownID is the target that may have it already.
// Two changes at once both pass it: the unique constraint refuses the second.
func (s *Service) requireNameFree(ctx context.Context, name, ownID string) error {
	if t, err := s.q.GetTargetByName(ctx, name); err == nil && t.ID != ownID {
		return nameTaken(name)
	}
	return nil
}

func nameTaken(name string) error {
	return syserr.Conflict(syserr.TargetNameTaken, "Target name "+name+" is taken")
}

func (s *Service) CreateTarget(ctx context.Context, in CreateTargetInput) (TargetRegistrationView, error) {
	if err := validateNewTargetName(in.Name); err != nil {
		return TargetRegistrationView{}, err
	}
	if in.Description != nil && len(*in.Description) > DescriptionMax {
		return TargetRegistrationView{}, syserr.BadRequest(
			fmt.Sprintf("A target's description is at most %d characters", DescriptionMax))
	}
	resSum, err := validateReservations(in.Reservations)
	if err != nil {
		return TargetRegistrationView{}, err
	}
	if err := validateInstallSlots(in.Slots, resSum); err != nil {
		return TargetRegistrationView{}, err
	}
	if err := s.requireNameFree(ctx, in.Name, ""); err != nil {
		return TargetRegistrationView{}, err
	}
	if err := s.install.RequireRenderable(); err != nil {
		return TargetRegistrationView{}, err
	}

	targetID := ids.New().String()
	issued, err := s.commissioner.RegistrationToken(ctx, targetID)
	if err != nil {
		return TargetRegistrationView{}, err
	}
	if err := runner.RequireCarriable(issued.Token); err != nil {
		s.commissioner.DeleteToken(ctx, issued.TokenID)
		return TargetRegistrationView{}, err
	}

	now := time.Now().UTC()
	var desc *string
	if in.Description != nil && strings.TrimSpace(*in.Description) != "" {
		d := *in.Description
		desc = &d
	}
	var slotsSetting *int32
	if in.Slots != nil {
		v := int32(*in.Slots)
		slotsSetting = &v
	}
	slotsTotal := int32(EffectiveSlots(slotsSetting, nil, nil))
	ws, dk := reservationsOrZero(in.Reservations)
	reason := AwaitingFirstHealthCheck

	var created store.Target
	err = s.withTx(ctx, func(q *store.Queries) error {
		var cerr error
		created, cerr = q.CreateTarget(ctx, store.CreateTargetParams{
			ID:                       targetID,
			Name:                     in.Name,
			Description:              desc,
			SlotsTotal:               slotsTotal,
			ReservedWorkspace:        int32(ws),
			ReservedDesk:             int32(dk),
			SlotsSetting:             slotsSetting,
			RegistrationTokenID:      &issued.TokenID,
			RegistrationTokenSubject: &issued.Subject,
			QuarantinedAt:            &now,
			QuarantineReason:         &reason,
			CreatedAt:                now,
		})
		return cerr
	})
	if err != nil {
		s.commissioner.DeleteToken(ctx, issued.TokenID)
		if isUniqueViolation(err) {
			return TargetRegistrationView{}, nameTaken(in.Name)
		}
		return TargetRegistrationView{}, err
	}

	// The target is stored, so qits-onboarding's check that it exists passes. Without a token there
	// is no line: 503, and the target stays declared (rotation gives a line later).
	onb, err := s.mintOnboarding(ctx, created)
	if err != nil {
		return TargetRegistrationView{}, err
	}
	if err := s.q.UpdateTargetOnboardingToken(ctx, store.UpdateTargetOnboardingTokenParams{ID: created.ID, OnboardingTokenID: &onb.ID}); err != nil {
		_ = s.revokeOnboarding(ctx, &onb.ID)
		return TargetRegistrationView{}, err
	}
	created.OnboardingTokenID = &onb.ID

	installSlots := maxInt(int(created.SlotsTotal), targetReservationsSum(created))
	if in.Slots != nil && *in.Slots > 0 {
		installSlots = *in.Slots
	}
	line, err := s.install.Line(created.ID, issued.Token, onb.Token, onb.PageURL, installSlots)
	if err != nil {
		return TargetRegistrationView{}, err
	}
	return TargetRegistrationView{
		Target:            s.TargetToView(ctx, created, map[SlotType]int{}, nil),
		RegistrationToken: issued.Token,
		InstallLine:       line,
	}, nil
}

func (s *Service) PatchTarget(ctx context.Context, id string, in PatchTargetInput) (TargetView, error) {
	if in.HasDescription && in.Description != nil && len(*in.Description) > DescriptionMax {
		return TargetView{}, syserr.BadRequest(fmt.Sprintf("A target's description is at most %d characters", DescriptionMax))
	}
	if in.HasNodeMemoryReserve && in.NodeMemoryReserveBytes != nil && *in.NodeMemoryReserveBytes < 0 {
		return TargetView{}, syserr.BadRequest(fmt.Sprintf("A node memory reserve is at least 0 bytes, not %d", *in.NodeMemoryReserveBytes))
	}
	if _, err := validateReservations(in.Reservations); err != nil {
		return TargetView{}, err
	}
	if err := validateMaximums(in.Maximums); err != nil {
		return TargetView{}, err
	}
	if in.HasSlots && in.Slots != nil && (*in.Slots < 0 || *in.Slots > SlotsMax) {
		return TargetView{}, syserr.BadRequest(fmt.Sprintf("A slots setting is between 0 and %d, or null for none, not %d", SlotsMax, *in.Slots))
	}
	if in.HostCleanup != nil {
		scope, ok := ParseHostCleanup(*in.HostCleanup)
		if !ok {
			return TargetView{}, syserr.BadRequest(fmt.Sprintf("A target's hostCleanup is OWN or NODE, not '%s'", *in.HostCleanup))
		}
		in.HostCleanup = &scope
	}

	// Pre-check if mirrors are turning on (auto-enabling git+artifacts when starting release memory).
	existing, err := s.getTarget(ctx, id)
	if err != nil {
		return TargetView{}, err
	}
	if in.Name != nil && *in.Name != existing.Name {
		if err := validateNewTargetName(*in.Name); err != nil {
			return TargetView{}, err
		}
		if err := s.requireNameFree(ctx, *in.Name, id); err != nil {
			return TargetView{}, err
		}
	}
	offeredBefore := targetReleaseMemoryBytes(existing) > 0
	if in.HasReleaseMemory && in.ReleaseMemory != nil && *in.ReleaseMemory > 0 && !offeredBefore {
		if in.GitMirror == nil && !existing.GitMirror {
			t := true
			in.GitMirror = &t
		}
		if in.ArtifactsMirror == nil && !existing.ArtifactsMirror {
			t := true
			in.ArtifactsMirror = &t
		}
	}

	turnsAnyMirrorOn := (in.GitMirror != nil && *in.GitMirror) ||
		(in.ArtifactsMirror != nil && *in.ArtifactsMirror) ||
		(in.ImageMirror != nil && *in.ImageMirror)
	var mirrorClient *peers.RunnerClient
	if turnsAnyMirrorOn && (existing.NodeMirrorClientID == nil || existing.NodeMirrorClientSecret == nil) {
		rc, cerr := s.commissioner.NodeMirrorClient(ctx, id)
		if cerr != nil {
			return TargetView{}, cerr
		}
		mirrorClient = &rc
		defer s.commissioner.NodeMirrorSettled(id)
	}

	globalReserve := s.globalNodeMemoryReserve()
	var patched store.Target
	var slotsMoved, mirrorMoved, scopeMoved bool
	var releasedClients []string
	var nameBefore string

	err = s.withTx(ctx, func(q *store.Queries) error {
		t, gerr := q.GetTargetForUpdate(ctx, id)
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return syserr.NotFound("No target " + id)
			}
			return gerr
		}

		nameBefore = t.Name
		if in.Name != nil && *in.Name != t.Name {
			if rerr := q.RenameTarget(ctx, store.RenameTargetParams{ID: id, Name: *in.Name}); rerr != nil {
				if isUniqueViolation(rerr) {
					return nameTaken(*in.Name)
				}
				return rerr
			}
			t.Name = *in.Name
		}

		// Mirrors
		if in.GitMirror != nil || in.ArtifactsMirror != nil || in.ImageMirror != nil {
			gitBefore, artBefore, imgBefore := t.GitMirror, t.ArtifactsMirror, t.ImageMirror
			git := gitBefore
			if in.GitMirror != nil {
				git = *in.GitMirror
			}
			art := artBefore
			if in.ArtifactsMirror != nil {
				art = *in.ArtifactsMirror
			}
			img := imgBefore
			if in.ImageMirror != nil {
				img = *in.ImageMirror
			}
			if git || art || img {
				if t.NodeMirrorClientID != nil && t.NodeMirrorClientSecret != nil {
					if mirrorClient != nil && mirrorClient.ClientID != *t.NodeMirrorClientID {
						releasedClients = append(releasedClients, mirrorClient.ClientID)
					}
				} else {
					if mirrorClient == nil {
						return syserr.BadGateway(syserr.CommissionFailed, "A node mirror is turned on with its client")
					}
					if t.NodeMirrorClientID != nil {
						releasedClients = append(releasedClients, *t.NodeMirrorClientID)
					}
					cid, sec := mirrorClient.ClientID, mirrorClient.Secret
					t.NodeMirrorClientID = &cid
					t.NodeMirrorClientSecret = &sec
				}
				t.GitMirror = git
				t.ArtifactsMirror = art
				t.ImageMirror = img
			} else {
				if t.NodeMirrorClientID != nil {
					releasedClients = append(releasedClients, *t.NodeMirrorClientID)
				}
				if mirrorClient != nil && (t.NodeMirrorClientID == nil || mirrorClient.ClientID != *t.NodeMirrorClientID) {
					releasedClients = append(releasedClients, mirrorClient.ClientID)
				}
				t.GitMirror = false
				t.ArtifactsMirror = false
				t.ImageMirror = false
				t.NodeMirrorClientID = nil
				t.NodeMirrorClientSecret = nil
			}
			mirrorMoved = gitBefore != t.GitMirror || artBefore != t.ArtifactsMirror || imgBefore != t.ImageMirror
		}

		if in.HasDescription {
			if in.Description == nil || strings.TrimSpace(*in.Description) == "" {
				t.Description = nil
			} else {
				d := *in.Description
				t.Description = &d
			}
		}
		if in.Reservations != nil {
			if in.Reservations.Workspace != nil {
				t.ReservedWorkspace = int32(*in.Reservations.Workspace)
			}
			if in.Reservations.Desk != nil {
				t.ReservedDesk = int32(*in.Reservations.Desk)
			}
		}
		if in.HasMaximums {
			if v, ok := in.Maximums[apigen.SlotTypeWorkspace.String()]; ok {
				t.MaxWorkspace = intPtrToInt32Ptr(v)
			}
			if v, ok := in.Maximums[PoolDesk]; ok {
				t.MaxDesk = intPtrToInt32Ptr(v)
			}
		}
		if in.HasNodeMemoryReserve {
			t.NodeMemoryReserveBytes = in.NodeMemoryReserveBytes
		}
		if in.HasSlots {
			t.SlotsSetting = intPtrToInt32Ptr(in.Slots)
		}
		if in.HostCleanup != nil && *in.HostCleanup != HostCleanupOf(t) {
			t.HostCleanup = *in.HostCleanup
			scopeMoved = true
		}
		wasOffering := targetReleaseMemoryBytes(t) > 0
		if in.HasReleaseMemory {
			newRM := intPtrToInt32Ptr(in.ReleaseMemory)
			if !int32PtrEq(t.MaxReleaseMemory, newRM) {
				slotsMoved = true
			}
			t.MaxReleaseMemory = newRM
			if capBefore := s.capacityBeforeReleaseOf(t, globalReserve); capBefore != nil && targetReleaseMemoryBytes(t) > *capBefore {
				return syserr.BadRequestCode(syserr.ReleaseMemoryExceedsMemory,
					fmt.Sprintf("Target %s holds at most %d MB of release memory (its memory less its node memory reserve), not %d",
						t.Name, *capBefore/MBBytes, int32OrZero(t.MaxReleaseMemory)))
			}
		}

		// requireMirrorsForRelease
		if targetReleaseMemoryBytes(t) > 0 && !(t.GitMirror && t.ArtifactsMirror) {
			turnedOff := (in.GitMirror != nil && !*in.GitMirror) || (in.ArtifactsMirror != nil && !*in.ArtifactsMirror)
			if turnedOff || (in.HasReleaseMemory && !wasOffering) {
				return syserr.Conflict(syserr.ReleaseNeedsMirrors,
					fmt.Sprintf("Target %s offers release memory, so it keeps its git and artifacts node mirrors: a release step reads dependencies only through the artifacts mirror and fetches repositories through the git mirror. Offer no release memory first", t.Name))
			}
		}

		if in.Reservations != nil || in.HasMaximums || in.HasNodeMemoryReserve || in.HasSlots || in.HasReleaseMemory {
			moved, rerr := s.recalculateInTx(ctx, q, &t, globalReserve)
			if rerr != nil {
				return rerr
			}
			slotsMoved = slotsMoved || moved
		}
		if in.Reservations != nil || in.HasMaximums || in.HasSlots || in.HasReleaseMemory {
			if err := requireReservationsWithinTotal(t); err != nil {
				return err
			}
			if err := requireMaximumsCoverReservations(t); err != nil {
				return err
			}
			if err := s.requireMemoryHoldsSlotsInTx(ctx, q, t, globalReserve); err != nil {
				return err
			}
		}

		var uerr error
		patched, uerr = q.UpdateTarget(ctx, targetToUpdateParams(t))
		return uerr
	})
	if err != nil {
		if mirrorClient != nil {
			s.commissioner.DecommissionClient(ctx, mirrorClient.ClientID)
		}
		return TargetView{}, err
	}

	for _, cid := range releasedClients {
		s.commissioner.DecommissionClient(ctx, cid)
	}
	if patched.Name != nameBefore {
		s.renamed(ctx, patched, nameBefore)
	}
	if slotsMoved || mirrorMoved {
		s.SendAck(ctx, patched.ID)
		s.RequestPass()
	}
	if scopeMoved {
		// The runner keeps the latest Estate's scope for its on-demand and scheduled cleanup.
		s.PushEstate(ctx, patched.ID)
	}
	used, _ := s.usedCountsByTarget(ctx, s.q)
	return s.TargetToView(ctx, patched, used[patched.ID], s.releaseMemoryView(ctx, patched)), nil
}

// renamed tells all who hold the target's name of the new one (qits-4999). The gauges read it from
// usageNames, and a queued lease's detail is written by the next pass. TargetRenamed is for other
// services; TargetLoginChanged, with the login as it was, reaches the consumers that keep the name
// from it already. The runner knows its target by id only, so it is told nothing.
func (s *Service) renamed(ctx context.Context, t store.Target, before string) {
	s.log.Info("target renamed", "targetId", t.ID, "from", before, "to", t.Name)
	s.usageMu.Lock()
	s.usageNames[t.ID] = t.Name
	s.usageMu.Unlock()
	s.events.TargetRenamed(ctx, t.ID, t.Name, before)
	s.events.LoginChanged(ctx, t)
	s.RequestPass()
}

func (s *Service) ResetNodeMirror(ctx context.Context, id, mirror string) (TargetView, error) {
	if mirror != "git" && mirror != "artifacts" && mirror != "images" {
		return TargetView{}, syserr.BadRequestCode(syserr.UnknownMirror,
			fmt.Sprintf("There is no node mirror '%s' to reset; the ones there are: git, artifacts, images", mirror))
	}
	now := time.Now().UTC()
	var updated store.Target
	err := s.withTx(ctx, func(q *store.Queries) error {
		t, gerr := q.GetTargetForUpdate(ctx, id)
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return syserr.NotFound("No target " + id)
			}
			return gerr
		}
		switch mirror {
		case "git":
			t.NodeMirrorGitResetGeneration++
			t.NodeMirrorGitResetAt = &now
		case "artifacts":
			t.NodeMirrorArtifactsResetGeneration++
			t.NodeMirrorArtifactsResetAt = &now
		case "images":
			t.NodeMirrorImagesResetGeneration++
			t.NodeMirrorImagesResetAt = &now
		}
		var uerr error
		updated, uerr = q.UpdateTarget(ctx, targetToUpdateParams(t))
		return uerr
	})
	if err != nil {
		return TargetView{}, err
	}
	s.SendAck(ctx, updated.ID)
	used, _ := s.usedCountsByTarget(ctx, s.q)
	return s.TargetToView(ctx, updated, used[updated.ID], s.releaseMemoryView(ctx, updated)), nil
}

func (s *Service) RecalculateTarget(ctx context.Context, id string) (TargetView, error) {
	globalReserve := s.globalNodeMemoryReserve()
	var updated store.Target
	var moved bool
	err := s.withTx(ctx, func(q *store.Queries) error {
		t, gerr := q.GetTargetForUpdate(ctx, id)
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return syserr.NotFound("No target " + id)
			}
			return gerr
		}
		var rerr error
		moved, rerr = s.recalculateInTx(ctx, q, &t, globalReserve)
		if rerr != nil {
			return rerr
		}
		var uerr error
		updated, uerr = q.UpdateTargetSlotsTotal(ctx, store.UpdateTargetSlotsTotalParams{
			ID:            t.ID,
			SlotsByMemory: t.SlotsByMemory,
			SlotsTotal:    t.SlotsTotal,
		})
		return uerr
	})
	if err != nil {
		return TargetView{}, err
	}
	if moved {
		s.SendAck(ctx, updated.ID)
		s.RequestPass()
	}
	used, _ := s.usedCountsByTarget(ctx, s.q)
	return s.TargetToView(ctx, updated, used[updated.ID], s.releaseMemoryView(ctx, updated)), nil
}

func (s *Service) RecalculateAllTargets(ctx context.Context) {
	rows, err := s.q.ListTargets(ctx)
	if err != nil {
		s.log.Warn("failed to list targets for startup recalculation", "error", err)
		return
	}
	for _, t := range rows {
		if _, err := s.RecalculateTarget(ctx, t.ID); err != nil {
			s.log.Warn("failed to recalculate target slots", "targetId", t.ID, "error", err)
		}
	}
}

func (s *Service) DeleteTarget(ctx context.Context, id string) error {
	var gone store.Target
	err := s.withTx(ctx, func(q *store.Queries) error {
		t, gerr := q.GetTargetForUpdate(ctx, id)
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return syserr.NotFound("No target " + id)
			}
			return gerr
		}
		tid := id
		live, cerr := q.CountLiveLeasesOnTarget(ctx, &tid)
		if cerr != nil {
			return cerr
		}
		if live > 0 {
			return syserr.Conflict(syserr.TargetBusy,
				fmt.Sprintf("Target %s holds %d lease(s) that have not ended; end them first", t.Name, live))
		}
		if err := q.DeleteWorkVolumesByTarget(ctx, id); err != nil {
			return err
		}
		if err := q.DeleteTarget(ctx, id); err != nil {
			return err
		}
		gone = t
		return nil
	})
	if err != nil {
		return err
	}

	s.registry.Deleted(gone.ID, "target deleted")
	if gone.ClientID != nil {
		s.commissioner.DecommissionClient(ctx, *gone.ClientID)
	}
	if gone.NodeMirrorClientID != nil {
		s.commissioner.DecommissionClient(ctx, *gone.NodeMirrorClientID)
	}
	if gone.RegistrationTokenID != nil {
		s.commissioner.DeleteToken(ctx, *gone.RegistrationTokenID)
	}
	// An unused install line of a decommissioned target must not still join a node.
	_ = s.revokeOnboarding(ctx, gone.OnboardingTokenID)
	if s.loginIssues != nil {
		s.loginIssues.TargetDeleted(ctx, gone.ID, gone.Name)
	}
	s.events.TargetDeleted(ctx, gone.ID, gone.Name)
	return nil
}

func (s *Service) RotateRegistrationToken(ctx context.Context, id string, slots *int) (TargetRegistrationView, error) {
	t, err := s.getTarget(ctx, id)
	if err != nil {
		return TargetRegistrationView{}, err
	}
	if err := validateInstallSlots(slots, targetReservationsSum(t)); err != nil {
		return TargetRegistrationView{}, err
	}
	if err := s.install.RequireRenderable(); err != nil {
		return TargetRegistrationView{}, err
	}
	issued, err := s.commissioner.RegistrationToken(ctx, id)
	if err != nil {
		return TargetRegistrationView{}, err
	}
	if err := runner.RequireCarriable(issued.Token); err != nil {
		s.commissioner.DeleteToken(ctx, issued.TokenID)
		return TargetRegistrationView{}, err
	}

	// The previous line's onboarding token goes first (one already redeemed, expired or revoked is
	// fine), then the new line's is minted. Either failing is 503: the new registration token is
	// given back and the target keeps its registration token; rotating again gives a line.
	if err := s.revokeOnboarding(ctx, t.OnboardingTokenID); err != nil {
		s.commissioner.DeleteToken(ctx, issued.TokenID)
		return TargetRegistrationView{}, syserr.OnboardingUnavailableError(
			"qits-onboarding could not revoke the previous install line's token; rotate again for a line")
	}
	onb, err := s.mintOnboarding(ctx, t)
	if err != nil {
		s.commissioner.DeleteToken(ctx, issued.TokenID)
		return TargetRegistrationView{}, err
	}

	var prevTokenID, prevOnboardingID *string
	var updated store.Target
	err = s.withTx(ctx, func(q *store.Queries) error {
		row, gerr := q.GetTargetForUpdate(ctx, id)
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return syserr.NotFound("No target " + id)
			}
			return gerr
		}
		prevTokenID = row.RegistrationTokenID
		prevOnboardingID = row.OnboardingTokenID
		var uerr error
		updated, uerr = q.UpdateTargetRegistrationToken(ctx, store.UpdateTargetRegistrationTokenParams{
			ID:                       id,
			RegistrationTokenID:      &issued.TokenID,
			RegistrationTokenSubject: &issued.Subject,
		})
		if uerr != nil {
			return uerr
		}
		if uerr = q.UpdateTargetOnboardingToken(ctx, store.UpdateTargetOnboardingTokenParams{ID: id, OnboardingTokenID: &onb.ID}); uerr != nil {
			return uerr
		}
		updated.OnboardingTokenID = &onb.ID
		return nil
	})
	if err != nil {
		s.commissioner.DeleteToken(ctx, issued.TokenID)
		_ = s.revokeOnboarding(ctx, &onb.ID)
		return TargetRegistrationView{}, err
	}
	if prevTokenID != nil {
		s.commissioner.DeleteToken(ctx, *prevTokenID)
	}
	// A rotation that ran alongside this one stored a token this one did not revoke above.
	if prevOnboardingID != nil && (t.OnboardingTokenID == nil || *prevOnboardingID != *t.OnboardingTokenID) {
		_ = s.revokeOnboarding(ctx, prevOnboardingID)
	}
	if slots != nil {
		if _, perr := s.PatchTarget(ctx, id, PatchTargetInput{Slots: slots, HasSlots: true}); perr == nil {
			if fresh, ferr := s.getTarget(ctx, id); ferr == nil {
				updated = fresh
			}
		}
	}
	installSlots := maxInt(int(updated.SlotsTotal), targetReservationsSum(updated))
	if slots != nil && *slots > 0 {
		installSlots = *slots
	}
	line, err := s.install.Line(updated.ID, issued.Token, onb.Token, onb.PageURL, installSlots)
	if err != nil {
		return TargetRegistrationView{}, err
	}
	used, _ := s.usedCountsByTarget(ctx, s.q)
	return TargetRegistrationView{
		Target:            s.TargetToView(ctx, updated, used[updated.ID], s.releaseMemoryView(ctx, updated)),
		RegistrationToken: issued.Token,
		InstallLine:       line,
	}, nil
}

func (s *Service) CheckRegistrationToken(ctx context.Context, id, subject string) (RegistrationCheckView, error) {
	t, err := s.getTarget(ctx, id)
	if err != nil {
		return RegistrationCheckView{}, err
	}
	if subject == "" || t.RegistrationTokenSubject == nil || *t.RegistrationTokenSubject != subject {
		return RegistrationCheckView{}, syserr.Forbidden("", "This registration token is not this target's")
	}
	return RegistrationCheckView{TargetID: t.ID, TargetName: t.Name}, nil
}

func (s *Service) RegisterTarget(ctx context.Context, id, subject string, capabilities map[string]any) (TargetRegisteredView, error) {
	t, err := s.getTarget(ctx, id)
	if err != nil {
		return TargetRegisteredView{}, err
	}
	if targetRegistered(t) && t.RegistrationTokenSubject == nil {
		return TargetRegisteredView{}, syserr.Conflict(syserr.AlreadyRegistered,
			fmt.Sprintf("Target %s is registered already; rotate its registration token to reinstall it", t.Name))
	}
	if subject == "" || t.RegistrationTokenSubject == nil || *t.RegistrationTokenSubject != subject {
		return TargetRegisteredView{}, syserr.Forbidden("", "This registration token is not this target's")
	}
	if err := s.addresses.RequireConfigured(); err != nil {
		return TargetRegisteredView{}, err
	}
	rc, err := s.commissioner.RunnerClient(ctx, id)
	if err != nil {
		return TargetRegisteredView{}, err
	}

	var capsBytes []byte
	if capabilities != nil {
		capsBytes = runner.MarshalCapabilities(capabilities)
	}
	now := time.Now().UTC()
	var prevClientID *string
	var spentTokenID *string

	err = s.withTx(ctx, func(q *store.Queries) error {
		row, gerr := q.GetTargetForUpdate(ctx, id)
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return syserr.NotFound("No target " + id)
			}
			return gerr
		}
		if row.RegistrationTokenSubject == nil || *row.RegistrationTokenSubject != subject {
			if targetRegistered(row) {
				return syserr.Conflict(syserr.AlreadyRegistered,
					fmt.Sprintf("Target %s is registered already; rotate its registration token to reinstall it", row.Name))
			}
			return syserr.Forbidden("", "This registration token is not this target's")
		}
		prevClientID = row.ClientID
		spentTokenID = row.RegistrationTokenID
		qAt := row.QuarantinedAt
		qReason := row.QuarantineReason
		if qAt == nil {
			qAt = &now
			r := AwaitingFirstHealthCheck
			qReason = &r
		}
		caps := row.Capabilities
		if len(capsBytes) > 0 {
			caps = capsBytes
		}
		cid := rc.ClientID
		_, uerr := q.UpdateTargetRegistered(ctx, store.UpdateTargetRegisteredParams{
			ID:               id,
			ClientID:         &cid,
			RegisteredAt:     &now,
			Capabilities:     caps,
			QuarantinedAt:    qAt,
			QuarantineReason: qReason,
		})
		return uerr
	})
	if err != nil {
		s.commissioner.DecommissionClient(ctx, rc.ClientID)
		return TargetRegisteredView{}, err
	}

	if prevClientID != nil && *prevClientID != rc.ClientID {
		s.registry.ReplacedClient(id, *prevClientID)
		s.commissioner.DecommissionClient(ctx, *prevClientID)
	}
	if spentTokenID != nil {
		s.commissioner.DeleteToken(ctx, *spentTokenID)
	}

	socketURL := strings.Replace(strings.TrimRight(s.addresses.ServiceBase(), "/"), "https://", "wss://", 1)
	socketURL = strings.Replace(socketURL, "http://", "ws://", 1) + protocol.SocketPath
	return TargetRegisteredView{
		ClientID:  rc.ClientID,
		Secret:    rc.Secret,
		TokenURL:  s.addresses.TokenURL(),
		Audience:  "qits-platform",
		SocketURL: socketURL,
	}, nil
}

func (s *Service) QuarantineTarget(ctx context.Context, id, reason string) (TargetView, error) {
	if strings.TrimSpace(reason) == "" {
		return TargetView{}, syserr.BadRequest("A quarantine reason is required")
	}
	t, began, err := s.quarantineFor(ctx, id, strings.TrimSpace(reason))
	if err != nil {
		return TargetView{}, err
	}
	if began {
		s.notifyQuarantined(ctx, t)
	}
	used, _ := s.usedCountsByTarget(ctx, s.q)
	return s.TargetToView(ctx, t, used[t.ID], s.releaseMemoryView(ctx, t)), nil
}

type unstartedLeaseInfo struct {
	LeaseID   string
	GrantedAt *time.Time
	SettledAt time.Time
}

func (s *Service) quarantineFor(ctx context.Context, id, reason string) (store.Target, bool, error) {
	var updated store.Target
	var began bool
	err := s.withTx(ctx, func(q *store.Queries) error {
		var err error
		updated, began, err = quarantineInTx(ctx, q, id, reason, nil)
		return err
	})
	return updated, began, err
}

func quarantineInTx(ctx context.Context, q *store.Queries, id, reason string, unstarted *unstartedLeaseInfo) (store.Target, bool, error) {
	t, gerr := q.GetTargetForUpdate(ctx, id)
	if gerr != nil {
		if errors.Is(gerr, pgx.ErrNoRows) {
			return store.Target{}, false, syserr.NotFound("No target " + id)
		}
		return store.Target{}, false, gerr
	}
	now := time.Now().UTC()
	if unstarted != nil {
		lid := unstarted.LeaseID
		t.UnstartedLeaseID = &lid
		t.UnstartedLeaseGrantedAt = unstarted.GrantedAt
		st := unstarted.SettledAt
		t.UnstartedLeaseAt = &st
	}
	began := t.QuarantinedAt == nil
	if began {
		t.QuarantinedAt = &now
	}
	r := reason
	t.QuarantineReason = &r
	updated, uerr := q.UpdateTargetQuarantine(ctx, store.UpdateTargetQuarantineParams{
		ID:                      id,
		QuarantinedAt:           t.QuarantinedAt,
		QuarantineReason:        t.QuarantineReason,
		UnstartedLeaseID:        t.UnstartedLeaseID,
		UnstartedLeaseGrantedAt: t.UnstartedLeaseGrantedAt,
		UnstartedLeaseAt:        t.UnstartedLeaseAt,
	})
	return updated, began, uerr
}

func (s *Service) notifyQuarantined(ctx context.Context, t store.Target) {
	since := time.Now().UTC().Format(time.RFC3339Nano)
	if t.QuarantinedAt != nil {
		since = t.QuarantinedAt.UTC().Format(time.RFC3339Nano)
	}
	s.registry.SendAll(t.ID, protocol.BuildQuarantined(strOrEmpty(t.QuarantineReason), since))
	s.SendAck(ctx, t.ID)
}

func (s *Service) GreenlightTarget(ctx context.Context, id, by string) (TargetView, error) {
	updated, err := s.q.UpdateTargetGreenlight(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return TargetView{}, syserr.NotFound("No target " + id)
		}
		return TargetView{}, err
	}
	s.registry.SendAll(id, protocol.BuildReinstated(by))
	s.SendAck(ctx, id)
	s.RequestPass()
	used, _ := s.usedCountsByTarget(ctx, s.q)
	return s.TargetToView(ctx, updated, used[updated.ID], s.releaseMemoryView(ctx, updated)), nil
}

func (s *Service) GetTargetHealth(ctx context.Context, id string) (map[string]any, error) {
	t, err := s.getTarget(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(t.Health) == 0 {
		return map[string]any{
			"ok":     t.LastHealthCheckOk != nil && *t.LastHealthCheckOk,
			"detail": nil,
			"checks": []any{},
		}, nil
	}
	var m map[string]any
	if err := json.Unmarshal(t.Health, &m); err != nil {
		return map[string]any{"ok": false, "checks": []any{}}, nil
	}
	return m, nil
}

func (s *Service) TriggerHealthCheck(ctx context.Context, id string) (HealthCheckRequestedView, error) {
	t, err := s.getTarget(ctx, id)
	if err != nil {
		return HealthCheckRequestedView{}, err
	}
	reqID := ids.New().String()
	if !s.registry.SendToServing(id, protocol.BuildHealthCheck(reqID), true) {
		return HealthCheckRequestedView{}, syserr.Conflict("TARGET_UNAVAILABLE", "Target "+t.Name+" is not connected, so it cannot run a health check now")
	}
	return HealthCheckRequestedView{RequestID: reqID}, nil
}

func (s *Service) ProbeLogin(ctx context.Context, id string) error {
	t, err := s.getTarget(ctx, id)
	if err != nil {
		return err
	}
	if !s.registry.SendToServing(id, protocol.BuildProbeLogin(), true) {
		return syserr.Conflict("TARGET_UNAVAILABLE", "Target "+t.Name+" is not connected, so it cannot check its sign-in now")
	}
	return nil
}

// --- WarmImages ---

func (s *Service) ListWarmImages(ctx context.Context) ([]WarmImageView, error) {
	rows, err := s.q.ListWarmImages(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]WarmImageView, 0, len(rows))
	for _, r := range rows {
		out = append(out, WarmImageToView(r))
	}
	return out, nil
}

// --- Audit Log ---

func (s *Service) RecordAudit(ctx context.Context, actor, roles string, targetID, leaseID *string, op string, resource *string, args any, outcome, detail string) {
	var argsBytes []byte
	if args != nil {
		argsBytes, _ = json.Marshal(args)
	}
	var det *string
	if detail != "" {
		det = &detail
	}
	if err := s.q.InsertTargetAudit(ctx, store.InsertTargetAuditParams{
		ID:        ids.New().String(),
		At:        time.Now().UTC(),
		Actor:     actor,
		Roles:     roles,
		TargetID:  targetID,
		LeaseID:   leaseID,
		Operation: op,
		Resource:  resource,
		Args:      argsBytes,
		Outcome:   outcome,
		Detail:    det,
	}); err != nil {
		s.log.Warn("failed to insert target_audit row", "op", op, "error", err)
	}
}

func (s *Service) ListAudit(ctx context.Context, targetID, leaseID *string, limit int) ([]TargetAuditView, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	rows, err := s.q.ListTargetAudit(ctx, store.ListTargetAuditParams{
		TargetID: targetID,
		Limit:    int32(limit),
	})
	if err != nil {
		return nil, err
	}
	names := s.targetNames(ctx)
	out := make([]TargetAuditView, 0, len(rows))
	for _, r := range rows {
		if leaseID != nil && *leaseID != "" && strOrEmpty(r.LeaseID) != *leaseID {
			continue
		}
		v := AuditToView(r)
		v.TargetName = nameOf(names, r.TargetID)
		out = append(out, v)
	}
	return out, nil
}

// --- Live Target Usage (GET /targets/usage) ---

func (s *Service) RecordUsage(ctx context.Context, targetID string, u protocol.NodeUsage) {
	now := time.Now().UTC()
	var memUsed *int64
	if u.MemoryTotalBytes != nil && u.MemoryAvailableBytes != nil {
		v := maxInt64(0, *u.MemoryTotalBytes-*u.MemoryAvailableBytes)
		memUsed = &v
	}
	sample := UsageSample{
		CPUBusyPercent:   u.CPUBusyPercent,
		CPUCount:         u.CPUCount,
		MemoryUsedBytes:  memUsed,
		MemoryTotalBytes: u.MemoryTotalBytes,
		DiskUsedBytes:    u.DiskUsedBytes,
		DiskTotalBytes:   u.DiskTotalBytes,
		SampledAt:        now,
	}

	if s.recordCPUUse(targetID, u.CPUBusyPercent, now) {
		s.RequestPass()
	}

	s.usageMu.Lock()
	s.usages[targetID] = sample
	prev, hadPrev := s.publishedUsage[targetID]
	shouldPublish := usageDue(hadPrev, prev, sample, now, s.cfg.Targets.UsagePublishInterval, s.cfg.Targets.UsageHeartbeatInterval)
	if shouldPublish {
		s.publishedUsage[targetID] = publishedUsage{sample: sample, at: now}
	}
	s.usageMu.Unlock()
	s.recordDisk(ctx, targetID, sample.DiskUsedBytes, sample.DiskTotalBytes, now)

	if shouldPublish {
		t, err := s.q.GetTarget(ctx, targetID)
		if err == nil {
			s.usageMu.Lock()
			s.usageNames[targetID] = t.Name
			s.usageMu.Unlock()
			s.events.UsageChanged(ctx, targetID, t.Name, sample.CPUBusyPercent, sample.CPUCount,
				sample.MemoryUsedBytes, sample.MemoryTotalBytes, sample.DiskUsedBytes, sample.DiskTotalBytes, sample.SampledAt)
		}
	}
}

// usageDue: whether a target's new sample is published as TargetUsageChanged — its first, and
// after that at most once per publish interval when a figure moved, and at least once per
// heartbeat interval even when none did (qits-4266), so the events log keeps every target's disk
// history with no gap longer than the heartbeat. A heartbeat of 0 publishes only on a move.
func usageDue(hadPrev bool, prev publishedUsage, sample UsageSample, now time.Time, interval, heartbeat time.Duration) bool {
	if !hadPrev {
		return true
	}
	elapsed := now.Sub(prev.at)
	if elapsed < interval {
		return false
	}
	return usageMoved(prev.sample, sample) || (heartbeat > 0 && elapsed >= heartbeat)
}

func usageMoved(a, b UsageSample) bool {
	const bytesStep = 64 * 1024 * 1024
	if floatMoved(a.CPUBusyPercent, b.CPUBusyPercent, 1.0) {
		return true
	}
	if int64Moved(a.MemoryUsedBytes, b.MemoryUsedBytes, bytesStep) {
		return true
	}
	if int64Moved(a.DiskUsedBytes, b.DiskUsedBytes, bytesStep) {
		return true
	}
	return false
}

func floatMoved(a, b *float64, step float64) bool {
	if a == nil && b == nil {
		return false
	}
	if a == nil || b == nil {
		return true
	}
	return math.Abs(*a-*b) >= step
}

func int64Moved(a, b *int64, step int64) bool {
	if a == nil && b == nil {
		return false
	}
	if a == nil || b == nil {
		return true
	}
	d := *a - *b
	if d < 0 {
		d = -d
	}
	return d >= step
}

func (s *Service) TargetsUsage(ctx context.Context) (TargetsUsageView, error) {
	rows, err := s.q.ListTargets(ctx)
	if err != nil {
		return TargetsUsageView{}, err
	}
	runningRows, err := s.q.RunningLeaseCountsExcludingPreparer(ctx)
	if err != nil {
		return TargetsUsageView{}, err
	}
	runningByTarget := map[string]int{}
	for _, r := range runningRows {
		if r.TargetID != nil {
			runningByTarget[*r.TargetID] = int(r.Cnt)
		}
	}
	queuedLeases, err := s.q.ListQueuedLeases(ctx)
	if err != nil {
		return TargetsUsageView{}, err
	}
	vols, err := s.q.ListAllWorkVolumes(ctx)
	if err != nil {
		return TargetsUsageView{}, err
	}
	volTarget := map[string]string{}
	for _, v := range vols {
		volTarget[v.OwnerApp+"\x00"+v.WorkKey] = v.TargetID
	}
	queuedByTarget := map[string]int{}
	unplaced := 0
	for _, l := range queuedLeases {
		pinned := strOrEmpty(l.PinTargetID)
		if l.WorkKey != nil {
			if vt, ok := volTarget[l.OwnerApp+"\x00"+*l.WorkKey]; ok {
				pinned = vt
			}
		}
		if pinned != "" {
			queuedByTarget[pinned]++
		} else {
			unplaced++
		}
	}

	out := make([]TargetUsageView, 0, len(rows))
	s.usageMu.Lock()
	for _, t := range rows {
		state, _, _ := s.registry.ConnectionStateOf(t.ID)
		sample, hasSample := s.usages[t.ID]
		var cpu TargetUsageCPUView
		var mem, stor TargetUsageBytesView
		var sampledAt *time.Time
		if hasSample {
			cpu = TargetUsageCPUView{BusyPercent: sample.CPUBusyPercent, Cores: int32Ptr(sample.CPUCount)}
			mem = TargetUsageBytesView{UsedBytes: sample.MemoryUsedBytes, TotalBytes: sample.MemoryTotalBytes}
			stor = TargetUsageBytesView{UsedBytes: sample.DiskUsedBytes, TotalBytes: sample.DiskTotalBytes}
			ts := sample.SampledAt
			sampledAt = &ts
		}
		out = append(out, TargetUsageView{
			Name:            t.Name,
			Online:          state == apigen.TargetConnectionStateConnected || state == apigen.TargetConnectionStateUpgrading,
			ConnectionState: state.String(),
			Quarantined:     targetQuarantined(t),
			Cpu:             cpu,
			Memory:          mem,
			Storage:         stor,
			ReleaseMemory:   s.releaseMemoryView(ctx, t),
			Leases: TargetUsageLeasesView{
				Running: int32(runningByTarget[t.ID]),
				Queued:  int32(queuedByTarget[t.ID]),
			},
			SampledAt: sampledAt,
		})
	}
	s.usageMu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return TargetsUsageView{Targets: out, UnplacedQueued: int32(unplaced)}, nil
}

// --- Validation & Helper functions ---

func validateReservations(r *ReservationsInput) (int, error) {
	if r == nil {
		return 0, nil
	}
	sum := 0
	for _, v := range []*int{r.Workspace, r.Desk} {
		if v != nil {
			if *v < 0 || *v > SlotsMax {
				return 0, syserr.BadRequest(fmt.Sprintf("A reservation is between 0 and %d, not %d", SlotsMax, *v))
			}
			sum += *v
		}
	}
	return sum, nil
}

func reservationsOrZero(r *ReservationsInput) (ws, dk int) {
	if r == nil {
		return 0, 0
	}
	if r.Workspace != nil {
		ws = *r.Workspace
	}
	if r.Desk != nil {
		dk = *r.Desk
	}
	return
}

func validateInstallSlots(slots *int, resSum int) error {
	if slots == nil {
		return nil
	}
	if *slots < 0 || *slots > SlotsMax {
		return syserr.BadRequest(fmt.Sprintf("A slots total is between 0 and %d, not %d", SlotsMax, *slots))
	}
	if *slots < resSum {
		return syserr.BadRequest(fmt.Sprintf("A slots total of %d is below the reservations, which reserve %d slot(s)", *slots, resSum))
	}
	return nil
}

func validateMaximums(m map[SlotType]*int) error {
	for _, v := range m {
		if v != nil && (*v < 0 || *v > SlotsMax) {
			return syserr.BadRequest(fmt.Sprintf("A maximum is between 0 and %d, or null for none, not %d", SlotsMax, *v))
		}
	}
	return nil
}

func requireReservationsWithinTotal(t store.Target) error {
	sum := targetReservationsSum(t)
	if t.SlotsTotal > 0 && sum > int(t.SlotsTotal) {
		return syserr.Conflict(syserr.ReservationsExceedTotal,
			fmt.Sprintf("The reservations sum to %d, above the %d slot(s) of target %s's total", sum, t.SlotsTotal, t.Name))
	}
	return nil
}

func requireMaximumsCoverReservations(t store.Target) error {
	res := targetReservations(t)
	maxm := targetMaximums(t)
	for _, st := range AllSlotTypes {
		if !CountsSlots(st) {
			continue
		}
		if c := maxm[st]; c != nil && *c < res[st] {
			return syserr.Conflict(syserr.MaximumBelowReservation,
				fmt.Sprintf("The %s maximum of %d is below its reservation of %d on target %s", st, *c, res[st], t.Name))
		}
	}
	return nil
}

func intPtrToInt32Ptr(p *int) *int32 {
	if p == nil {
		return nil
	}
	v := int32(*p)
	return &v
}

func int32PtrEq(a, b *int32) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func targetToUpdateParams(t store.Target) store.UpdateTargetParams {
	return store.UpdateTargetParams{
		ID:                                 t.ID,
		Description:                        t.Description,
		SlotsTotal:                         t.SlotsTotal,
		ReservedWorkspace:                  t.ReservedWorkspace,
		ReservedDesk:                       t.ReservedDesk,
		MaxWorkspace:                       t.MaxWorkspace,
		MaxDesk:                            t.MaxDesk,
		SlotsReported:                      t.SlotsReported,
		SlotsSetting:                       t.SlotsSetting,
		SlotsByMemory:                      t.SlotsByMemory,
		NodeMemoryReserveBytes:             t.NodeMemoryReserveBytes,
		GitMirror:                          t.GitMirror,
		NodeMirrorClientID:                 t.NodeMirrorClientID,
		NodeMirrorClientSecret:             t.NodeMirrorClientSecret,
		NodeMirrorGitResetGeneration:       t.NodeMirrorGitResetGeneration,
		NodeMirrorGitResetAt:               t.NodeMirrorGitResetAt,
		ArtifactsMirror:                    t.ArtifactsMirror,
		NodeMirrorArtifactsResetGeneration: t.NodeMirrorArtifactsResetGeneration,
		NodeMirrorArtifactsResetAt:         t.NodeMirrorArtifactsResetAt,
		ImageMirror:                        t.ImageMirror,
		NodeMirrorImagesResetGeneration:    t.NodeMirrorImagesResetGeneration,
		NodeMirrorImagesResetAt:            t.NodeMirrorImagesResetAt,
		MaxReleaseMemory:                   t.MaxReleaseMemory,
		HostCleanup:                        HostCleanupOf(t),
	}
}

// HostCleanupOf is the target's host cleanup scope (qits-4262): NODE when it says so, else OWN.
func HostCleanupOf(t store.Target) string {
	if t.HostCleanup == apigen.HostCleanupNode.String() {
		return apigen.HostCleanupNode.String()
	}
	return apigen.HostCleanupOwn.String()
}

// ParseHostCleanup reads a host cleanup scope as an operator writes it: OWN or NODE, in any case.
func ParseHostCleanup(raw string) (string, bool) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case apigen.HostCleanupOwn.String():
		return apigen.HostCleanupOwn.String(), true
	case apigen.HostCleanupNode.String():
		return apigen.HostCleanupNode.String(), true
	default:
		return "", false
	}
}

func (s *Service) globalNodeMemoryReserve() int64 {
	if b, ok := ParseDockerSize(s.cfg.Targets.NodeMemoryReserve); ok {
		return b
	}
	return DefaultNodeMemoryReserve
}

func (s *Service) nodeMemoryReserveBytes(t store.Target) int64 {
	if t.NodeMemoryReserveBytes != nil {
		return maxInt64(0, *t.NodeMemoryReserveBytes)
	}
	return s.globalNodeMemoryReserve()
}

func (s *Service) capacityOf(t store.Target, globalReserve int64) *int64 {
	res := globalReserve
	if t.NodeMemoryReserveBytes != nil {
		res = maxInt64(0, *t.NodeMemoryReserveBytes)
	}
	return Capacity(res+targetReleaseMemoryBytes(t), t.MemoryMaxBytes, t.MemoryTotalBytes)
}

func (s *Service) capacityBeforeReleaseOf(t store.Target, globalReserve int64) *int64 {
	res := globalReserve
	if t.NodeMemoryReserveBytes != nil {
		res = maxInt64(0, *t.NodeMemoryReserveBytes)
	}
	return Capacity(res, t.MemoryMaxBytes, t.MemoryTotalBytes)
}

// probeImage is the image the runners' login probe runs, and so protects from their image
// sweep: the current workspace launch image, which is the WORKSPACE warm image (qits-4307).
// warm_image follows every qits/workspace release (qits-4309), every runner able to run a
// workspace already pulls it, and a just-released image is still in the registry. It used to be
// the image of the most recently requested live WORKSPACE lease, so one long-running
// workspace on a superseded image pinned the probe for the whole estate, long after that image
// had left the registry. The newest lease image is now only the fallback for an estate with no
// warm image yet, and the configured fallback after that. "" is no workspace image yet, as on a
// fresh platform before its first qits/workspace release (qits-4813).
func (s *Service) probeImage() string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if wi, err := s.q.GetWarmImage(ctx, apigen.SlotTypeWorkspace.String()); err == nil && wi.Image != "" {
		return wi.Image
	}
	if img, err := s.q.NewestImageBySlotType(ctx, apigen.SlotTypeWorkspace.String()); err == nil && img != "" {
		return img
	}
	return s.cfg.Targets.ProbeImageFallback
}

// RequireWorkspaceImage refuses a sign-in while there is no workspace image to run it in, which
// the runner would only answer with "the host named no probe image" (qits-4813).
func (s *Service) RequireWorkspaceImage() error {
	if s.probeImage() == "" {
		return syserr.Conflict(syserr.NoWorkspaceImage,
			"There is no workspace image yet: a sign-in runs in it, so start again once "+config.WorkspaceImagePackage+" has been released")
	}
	return nil
}

// IsTargetName says whether text can be the name of an existing target.
func IsTargetName(text string) bool { return reTargetName.MatchString(text) }
