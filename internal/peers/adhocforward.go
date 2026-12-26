package peers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"qits.wohlben.eu/qits-integrations-golib/httpx"
	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// Temporary (qits-5350): qits-workspaces keeps the new ADHOC leases, and a qits CLI from before that
// still claims and reports them here. This file goes when the ADHOC slot type goes.

// workspacesRepository is the ownerApp of every ADHOC lease.
const workspacesRepository = "qits-workspaces-goservice"

// WorkspacesClient sends a person's claim or report on to qits-workspaces, as that person.
type WorkspacesClient struct {
	baseURL    string // e.g. https://workspaces.qits.<domain>/workspaces
	httpClient *http.Client
	log        *slog.Logger
}

func NewWorkspacesClient(baseURL string, httpClient *http.Client, log *slog.Logger) *WorkspacesClient {
	if httpClient == nil {
		httpClient = httpx.NewClient(nil)
		httpClient.Timeout = 10 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	// The caller's token goes to the configured address only.
	direct := *httpClient
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &WorkspacesClient{baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"), httpClient: &direct, log: log}
}

// workspacesLease is qits-workspaces' AdhocLease.
type workspacesLease struct {
	ID             string     `json:"id"`
	WorkspaceRowID int64      `json:"workspaceRowId"`
	State          string     `json:"state"`
	Detail         *string    `json:"detail"`
	ExitCode       *int32     `json:"exitCode"`
	Holder         *string    `json:"holder"`
	Host           *string    `json:"host"`
	RequestedAt    time.Time  `json:"requestedAt"`
	GrantedAt      *time.Time `json:"grantedAt"`
	StartedAt      *time.Time `json:"startedAt"`
	EndedAt        *time.Time `json:"endedAt"`
}

func (l workspacesLease) view() apigen.Lease {
	return apigen.Lease{
		ID: l.ID, SlotType: apigen.SlotTypeAdhoc, OwnerApp: workspacesRepository, OwnerRef: strconv.FormatInt(l.WorkspaceRowID, 10),
		State: l.State, Detail: l.Detail, ExitCode: l.ExitCode, Holder: l.Holder, Host: l.Host, Resolvers: []string{},
		RequestedAt: l.RequestedAt, GrantedAt: l.GrantedAt, StartedAt: l.StartedAt, EndedAt: l.EndedAt,
		// What an ADHOC lease has not, or qits-workspaces does not say.
		ProjectSlug: nil, WorkKey: nil, PinTargetName: nil, AvoidTargetName: nil, TargetID: nil, TargetName: nil, Priority: 0,
		Spec: nil, SpecHash: nil, Adopt: nil, OomKills: nil, OomScope: nil, MemoryPeakBytes: nil, OomKilled: nil,
		ResolversStale: false, Generation: 0, ReleaseMemory: nil, ReleaseMemoryRequested: nil, MemoryLimitBytes: nil,
		Role: nil, Repository: nil, ImageBuild: nil, Digest: nil,
	}
}

// ClaimLease claims the lease there. authorization is the caller's own header.
func (w *WorkspacesClient) ClaimLease(ctx context.Context, authorization, id, claimant, host string) (apigen.ClaimedLease, error) {
	var got struct {
		Lease workspacesLease         `json:"lease"`
		Spec  apigen.ClaimedLeaseSpec `json:"spec"`
	}
	err := w.call(ctx, authorization, id, "claim", struct {
		Claimant string `json:"claimant"`
		Host     string `json:"host"`
	}{claimant, host}, &got, func() bool { return got.Lease.of(id) && got.Spec.Image != "" })
	if err != nil {
		return apigen.ClaimedLease{}, err
	}
	return apigen.ClaimedLease{Lease: got.Lease.view(), Spec: got.Spec}, nil
}

// ReportLease reports on the lease there. authorization is the caller's own header.
func (w *WorkspacesClient) ReportLease(ctx context.Context, authorization, id, claimant, state string, detail *string, exitCode *int32) (apigen.Lease, error) {
	var got workspacesLease
	err := w.call(ctx, authorization, id, "report", struct {
		Claimant string  `json:"claimant"`
		State    string  `json:"state"`
		Detail   *string `json:"detail,omitempty"`
		ExitCode *int32  `json:"exitCode,omitempty"`
	}{claimant, state, detail, exitCode}, &got, func() bool { return got.of(id) })
	if err != nil {
		return apigen.Lease{}, err
	}
	return got.view(), nil
}

// of tells whether the answer is about the lease id and says its state.
func (l workspacesLease) of(id string) bool {
	asked, err := uuid.Parse(id)
	got, bad := uuid.Parse(l.ID)
	return err == nil && bad == nil && asked == got && l.State != ""
}

// call reads a 200 into out. Its error is qits-workspaces' own refusal, or a 503: the CLI removes the
// container on NO_SUCH_LEASE and LEASE_ENDED, so nothing unclear may look like one of them.
func (w *WorkspacesClient) call(ctx context.Context, authorization, id, verb string, in, out any, usable func() bool) error {
	unavailable := func(why error) error {
		if w != nil {
			w.log.Warn("qits-workspaces gave no usable answer for an ADHOC lease", "leaseId", id, "call", verb, "error", why)
		}
		return syserr.ServiceUnavailable(syserr.WorkspacesUnavailable, "qits-workspaces, which may keep lease "+id+", gives no usable answer now; try again")
	}
	if w == nil || w.baseURL == "" {
		return unavailable(errors.New("no address is configured for qits-workspaces"))
	}
	lease, err := uuid.Parse(id)
	if err != nil {
		return syserr.LeaseNotFound(id)
	}
	payload, err := json.Marshal(in)
	if err != nil {
		return err
	}
	if verb == "claim" { // It shows who still uses an old CLI.
		w.log.Info("a claim of an ADHOC lease is forwarded to qits-workspaces", "leaseId", id)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.baseURL+"/api/adhoc/leases/"+lease.String()+"/"+verb, bytes.NewReader(payload))
	if err != nil {
		return unavailable(err)
	}
	req.Header.Set("Authorization", authorization)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := w.httpClient.Do(req)
	if err != nil {
		return unavailable(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return unavailable(err)
	}
	if resp.StatusCode == http.StatusOK {
		// No decode error in the log: the answer has secrets.
		if json.Unmarshal(body, out) != nil || !usable() {
			return unavailable(errors.New("its 200 is not readable"))
		}
		return nil
	}
	var refusal struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	readable := json.Unmarshal(body, &refusal) == nil
	switch resp.StatusCode {
	case http.StatusNotFound:
		if readable && refusal.Code == syserr.NoSuchLease {
			return syserr.LeaseNotFound(id)
		}
	case http.StatusBadRequest:
		if readable && refusal.Message != "" { // A 400 has no code.
			return syserr.New(resp.StatusCode, refusal.Code, refusal.Message)
		}
	case http.StatusForbidden, http.StatusConflict, http.StatusGone:
		if readable && refusal.Code != "" {
			return syserr.New(resp.StatusCode, refusal.Code, refusal.Message)
		}
	}
	return unavailable(fmt.Errorf("it answered %d", resp.StatusCode))
}
