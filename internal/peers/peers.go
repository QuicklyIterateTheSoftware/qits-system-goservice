// Package peers holds outbound HTTP clients to qits-idp, qits-projects, qits-egress, qits-artifacts and
// qits-onboarding, matching TargetRunnerCommissioner, HttpProjectListing, HttpLoginIssueDesk, and
// HttpEgressClaudeLogin in qits-system-service (qits-onboarding is new to the Go service).
package peers

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/httpx"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

const (
	RunnerKind       = "target-runner"
	RegistrationKind = "target-runner-registration"
	NodeMirrorKind   = "node-mirror"
)

// BearerSource returns a fresh "Bearer <jwt>" authorization header for machine-to-machine calls.
type BearerSource func(ctx context.Context) (string, error)

// --- IdP Commissioner (qits-idp-service) ---

type RunnerClient struct {
	ClientID string
	Secret   string
}

type IssuedToken struct {
	TokenID string
	Token   string
	Subject string
}

type LiveClient struct {
	ClientID    string
	ContextKind string
	ContextID   string
}

type LiveToken struct {
	TokenID     string
	ContextKind string
	ContextID   string
	CreatedAt   *time.Time
}

// Commissioner commissions and decommissions runner credentials at qits-idp.
type Commissioner struct {
	idpURL       string
	clientID     string
	clientSecret string
	patience     time.Duration
	httpClient   *http.Client
	log          *slog.Logger

	mu              sync.Mutex
	mirrorsInFlight map[string]int
}

func NewCommissioner(idpURL, clientID, clientSecret string, httpClient *http.Client, log *slog.Logger) *Commissioner {
	if httpClient == nil {
		httpClient = httpx.NewClient(nil)
		httpClient.Timeout = 10 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	return &Commissioner{
		idpURL:          strings.TrimRight(strings.TrimSpace(idpURL), "/"),
		clientID:        strings.TrimSpace(clientID),
		clientSecret:    strings.TrimSpace(clientSecret),
		patience:        10 * time.Second,
		httpClient:      httpClient,
		log:             log,
		mirrorsInFlight: map[string]int{},
	}
}

func (c *Commissioner) Enabled() bool {
	return c != nil && c.idpURL != "" && c.clientID != "" && c.clientSecret != ""
}

func (c *Commissioner) basicHeader() string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(c.clientID+":"+c.clientSecret))
}

func (c *Commissioner) RegistrationToken(ctx context.Context, targetID string) (IssuedToken, error) {
	if !c.Enabled() {
		return IssuedToken{}, syserr.BadGateway(syserr.CommissionFailed, "Cannot commission a "+RegistrationKind+" credential for "+targetID+": no idp client secret configured")
	}
	var out IssuedToken
	err := c.patiently(ctx, func() (bool, error) {
		body, retryable, err := c.postJSON(ctx, c.idpURL+"/api/tokens", map[string]string{
			"contextKind": RegistrationKind,
			"contextId":   targetID,
		})
		if err != nil {
			return retryable, err
		}
		tid, _ := body["tokenId"].(string)
		tok, _ := body["token"].(string)
		sub, _ := body["subject"].(string)
		if tid == "" || tok == "" || sub == "" {
			return false, fmt.Errorf("qits-idp answered token commission for %s with incomplete body", targetID)
		}
		out = IssuedToken{TokenID: tid, Token: tok, Subject: sub}
		return false, nil
	})
	if err != nil {
		return IssuedToken{}, syserr.BadGateway(syserr.CommissionFailed, err.Error())
	}
	return out, nil
}

func (c *Commissioner) RunnerClient(ctx context.Context, targetID string) (RunnerClient, error) {
	return c.commissionClient(ctx, RunnerKind, targetID)
}

func (c *Commissioner) NodeMirrorClient(ctx context.Context, targetID string) (RunnerClient, error) {
	c.mu.Lock()
	c.mirrorsInFlight[targetID]++
	c.mu.Unlock()
	rc, err := c.commissionClient(ctx, NodeMirrorKind, targetID)
	if err != nil {
		c.NodeMirrorSettled(targetID)
		return RunnerClient{}, err
	}
	return rc, nil
}

func (c *Commissioner) NodeMirrorSettled(targetID string) {
	c.mu.Lock()
	if n := c.mirrorsInFlight[targetID]; n > 1 {
		c.mirrorsInFlight[targetID] = n - 1
	} else {
		delete(c.mirrorsInFlight, targetID)
	}
	c.mu.Unlock()
}

func (c *Commissioner) CommissioningNodeMirror(contextID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mirrorsInFlight[contextID] > 0
}

func (c *Commissioner) commissionClient(ctx context.Context, kind, targetID string) (RunnerClient, error) {
	if !c.Enabled() {
		return RunnerClient{}, syserr.BadGateway(syserr.CommissionFailed, "Cannot commission a "+kind+" credential for "+targetID+": no idp client secret configured")
	}
	var out RunnerClient
	err := c.patiently(ctx, func() (bool, error) {
		body, retryable, err := c.postJSON(ctx, c.idpURL+"/api/clients", map[string]string{
			"contextKind": kind,
			"contextId":   targetID,
		})
		if err != nil {
			return retryable, err
		}
		cid, _ := body["clientId"].(string)
		sec, _ := body["secret"].(string)
		if cid == "" || sec == "" {
			return false, fmt.Errorf("qits-idp answered client commission for %s with incomplete body", targetID)
		}
		out = RunnerClient{ClientID: cid, Secret: sec}
		return false, nil
	})
	if err != nil {
		return RunnerClient{}, syserr.BadGateway(syserr.CommissionFailed, err.Error())
	}
	return out, nil
}

func (c *Commissioner) DecommissionClient(ctx context.Context, clientID string) bool {
	return c.deleteAt(ctx, c.idpURL+"/api/clients", clientID)
}

func (c *Commissioner) DeleteToken(ctx context.Context, tokenID string) bool {
	return c.deleteAt(ctx, c.idpURL+"/api/tokens", tokenID)
}

func (c *Commissioner) LiveClients(ctx context.Context, kind string) ([]LiveClient, bool) {
	rows, ok := c.listAt(ctx, c.idpURL+"/api/clients")
	if !ok {
		return nil, false
	}
	out := make([]LiveClient, 0, len(rows))
	for _, r := range rows {
		rk, _ := r["contextKind"].(string)
		cid, _ := r["clientId"].(string)
		ctxID, _ := r["contextId"].(string)
		if rk == kind && cid != "" {
			out = append(out, LiveClient{ClientID: cid, ContextKind: rk, ContextID: ctxID})
		}
	}
	return out, true
}

func (c *Commissioner) LiveTokens(ctx context.Context) ([]LiveToken, bool) {
	rows, ok := c.listAt(ctx, c.idpURL+"/api/tokens")
	if !ok {
		return nil, false
	}
	out := make([]LiveToken, 0, len(rows))
	for _, r := range rows {
		tid, _ := r["tokenId"].(string)
		if tid == "" {
			continue
		}
		rk, _ := r["contextKind"].(string)
		ctxID, _ := r["contextId"].(string)
		var created *time.Time
		if ts, _ := r["createdAt"].(string); ts != "" {
			if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
				created = &t
			}
		}
		out = append(out, LiveToken{TokenID: tid, ContextKind: rk, ContextID: ctxID, CreatedAt: created})
	}
	return out, true
}

func (c *Commissioner) patiently(ctx context.Context, fn func() (bool, error)) error {
	deadline := time.Now().Add(c.patience)
	for {
		retryable, err := fn()
		if err == nil || !retryable || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(1 * time.Second):
		}
	}
}

func (c *Commissioner) postJSON(ctx context.Context, targetURL string, payload any) (map[string]any, bool, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(raw))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Authorization", c.basicHeader())
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, true, err
	}
	defer resp.Body.Close()
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode == http.StatusUnauthorized || resp.StatusCode >= 500,
			fmt.Errorf("qits-idp answered %d: %s", resp.StatusCode, strings.TrimSpace(string(bodyBytes)))
	}
	var out map[string]any
	if err := json.Unmarshal(bodyBytes, &out); err != nil {
		return nil, false, err
	}
	return out, false, nil
}

func (c *Commissioner) deleteAt(ctx context.Context, base, id string) bool {
	if !c.Enabled() || strings.TrimSpace(id) == "" {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, base+"/"+url.PathEscape(id), nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", c.basicHeader())
	resp, err := c.httpClient.Do(req)
	if err != nil {
		c.log.Warn("failed to delete commissioned idp credential", "id", id, "error", err)
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNotFound
}

func (c *Commissioner) listAt(ctx context.Context, targetURL string) ([]map[string]any, bool) {
	if !c.Enabled() {
		return nil, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("Authorization", c.basicHeader())
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		c.log.Warn("failed to list idp credentials", "url", targetURL, "error", err)
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	var rows []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		return nil, false
	}
	return rows, true
}

// --- Projects Client (qits-projects-goservice) ---

type ProjectsClient struct {
	baseURL    string // e.g. https://projects.qits.<domain>/projects
	bearer     BearerSource
	httpClient *http.Client
	log        *slog.Logger

	mu      sync.Mutex
	slugs   map[string]string
	unknown map[string]time.Time // when qits-projects last had no project of an id
	failed  time.Time            // when qits-projects last did not say
}

const (
	unknownProjectFor = time.Minute
	projectsFailedFor = 30 * time.Second
	shownSlugWait     = 2 * time.Second
)

func NewProjectsClient(baseURL string, bearer BearerSource, httpClient *http.Client, log *slog.Logger) *ProjectsClient {
	if httpClient == nil {
		httpClient = httpx.NewClient(nil)
		httpClient.Timeout = 5 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	return &ProjectsClient{
		baseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		bearer:     bearer,
		httpClient: httpClient,
		log:        log,
		slugs:      map[string]string{},
		unknown:    map[string]time.Time{},
	}
}

func (p *ProjectsClient) apiBase() string {
	if strings.HasSuffix(p.baseURL, "/api") {
		return p.baseURL
	}
	return p.baseURL + "/api"
}

// ProjectSlug calls GET /projects/api/projects/{id}: the slug of the project with that id, "" when
// there is none.
func (p *ProjectsClient) ProjectSlug(ctx context.Context, projectID string) (string, error) {
	if p == nil || p.baseURL == "" {
		return "", fmt.Errorf("no address is configured for qits-projects")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.apiBase()+"/projects/"+url.PathEscape(projectID), nil)
	if err != nil {
		return "", err
	}
	if err := p.attachAuth(ctx, req); err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", nil
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("qits-projects answered %d to GET /projects/%s", resp.StatusCode, projectID)
	}
	var doc struct {
		Project struct {
			Slug string `json:"slug"`
		} `json:"project"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return "", err
	}
	if doc.Project.Slug == "" {
		return "", fmt.Errorf("qits-projects answered GET /projects/%s without a slug", projectID)
	}
	return doc.Project.Slug, nil
}

// SlugOf is the slug of the project a lease names by its id; "" while it is not known. A slug never
// changes, so a known one stays. An id without a project is asked for again after a minute, and after
// a failure nothing is asked for 30 s.
func (p *ProjectsClient) SlugOf(ctx context.Context, projectID string) string {
	return p.slugOf(ctx, projectID, 0)
}

// ShownSlugOf is SlugOf for an answer, which is right without the slug too: it waits at most 2 s.
func (p *ProjectsClient) ShownSlugOf(ctx context.Context, projectID string) string {
	return p.slugOf(ctx, projectID, shownSlugWait)
}

func (p *ProjectsClient) slugOf(ctx context.Context, projectID string, wait time.Duration) string {
	if p == nil || p.baseURL == "" || projectID == "" {
		return ""
	}
	p.mu.Lock()
	slug := p.slugs[projectID]
	ask := time.Since(p.unknown[projectID]) >= unknownProjectFor && time.Since(p.failed) >= projectsFailedFor
	p.mu.Unlock()
	if slug != "" || !ask {
		return slug
	}
	asking := ctx
	if wait > 0 {
		var cancel context.CancelFunc
		asking, cancel = context.WithTimeout(ctx, wait)
		defer cancel()
	}
	slug, err := p.ProjectSlug(asking, projectID)
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case err != nil && ctx.Err() != nil: // the caller left; that says nothing about qits-projects
	case err != nil:
		p.failed = time.Now()
		p.log.Warn("a project's slug cannot be read", "projectId", projectID, "error", err)
	case slug == "":
		maps.DeleteFunc(p.unknown, func(_ string, at time.Time) bool { return time.Since(at) >= unknownProjectFor })
		p.unknown[projectID] = time.Now()
	default:
		p.slugs[projectID] = slug
	}
	return slug
}

// OpenIssue creates an ISSUE work item in qits-projects (POST /projects/api/work).
func (p *ProjectsClient) OpenIssue(ctx context.Context, project, title, description string) (string, error) {
	if p == nil || p.baseURL == "" {
		return "", fmt.Errorf("no address is configured for qits-projects")
	}
	payload := map[string]string{
		"archetype":   "ISSUE",
		"project":     project,
		"title":       title,
		"description": description,
	}
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.apiBase()+"/work", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	if err := p.attachAuth(ctx, req); err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("qits-projects answered %d to POST /work: %s", resp.StatusCode, strings.TrimSpace(string(bodyBytes)))
	}
	var out struct {
		QualifiedID string `json:"qualifiedId"`
	}
	if err := json.Unmarshal(bodyBytes, &out); err != nil || out.QualifiedID == "" {
		return "", fmt.Errorf("qits-projects answered POST /work without qualifiedId")
	}
	return out.QualifiedID, nil
}

// ResolveIssue resolves a work item (POST /projects/api/work/{qualifiedId}/status).
func (p *ProjectsClient) ResolveIssue(ctx context.Context, qualifiedID, reason string) error {
	if p == nil || p.baseURL == "" {
		return fmt.Errorf("no address is configured for qits-projects")
	}
	payload := map[string]string{
		"target": "RESOLVED",
		"reason": reason,
	}
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.apiBase()+"/work/"+url.PathEscape(qualifiedID)+"/status", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	if err := p.attachAuth(ctx, req); err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusOK {
		return nil
	}
	return fmt.Errorf("qits-projects answered %d resolving %s", resp.StatusCode, qualifiedID)
}

func (p *ProjectsClient) attachAuth(ctx context.Context, req *http.Request) error {
	if p.bearer == nil {
		return nil
	}
	authz, err := p.bearer(ctx)
	if err != nil {
		return err
	}
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	return nil
}

// --- Egress Client (qits-egress-service) ---

type EgressClaudeState struct {
	Held             bool
	Usable           bool
	LastRefreshError *string
	// RefreshExpiresAt is when the login itself ends and only a new sign-in helps; nil when
	// qits-egress names no date (qits-4997).
	RefreshExpiresAt *time.Time
}

type EgressClient struct {
	baseURL    string // e.g. https://egress.qits.<domain>/egress
	bearer     BearerSource
	httpClient *http.Client
	log        *slog.Logger
}

func NewEgressClient(baseURL string, bearer BearerSource, httpClient *http.Client, log *slog.Logger) *EgressClient {
	if httpClient == nil {
		httpClient = httpx.NewClient(nil)
		httpClient.Timeout = 5 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	return &EgressClient{
		baseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		bearer:     bearer,
		httpClient: httpClient,
		log:        log,
	}
}

func (e *EgressClient) apiBase() string {
	if strings.HasSuffix(e.baseURL, "/api") {
		return e.baseURL
	}
	return e.baseURL + "/api"
}

// ClaudeCredential calls GET /egress/api/claude-credential.
func (e *EgressClient) ClaudeCredential(ctx context.Context) (*EgressClaudeState, error) {
	return e.credential(ctx, "/claude-credential")
}

// AgyCredential calls GET /egress/api/agy-credential (qits-5265).
func (e *EgressClient) AgyCredential(ctx context.Context) (*EgressClaudeState, error) {
	return e.credential(ctx, "/agy-credential")
}

func (e *EgressClient) credential(ctx context.Context, path string) (*EgressClaudeState, error) {
	if e == nil || e.baseURL == "" {
		return nil, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.apiBase()+path, nil)
	if err != nil {
		return nil, err
	}
	if e.bearer != nil {
		if authz, err := e.bearer(ctx); err == nil && authz != "" {
			req.Header.Set("Authorization", authz)
		}
	}
	req.Header.Set("Accept", "application/json")
	resp, err := e.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("qits-egress answered %d to GET %s", resp.StatusCode, path)
	}
	var doc map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return nil, err
	}
	held, _ := doc["held"].(bool)
	usable := true
	if u, ok := doc["usable"].(bool); ok {
		usable = u
	}
	var refreshErr *string
	if s, ok := doc["lastRefreshError"].(string); ok && strings.TrimSpace(s) != "" {
		refreshErr = &s
	}
	var refreshExpiresAt *time.Time
	if s, ok := doc["refreshExpiresAt"].(string); ok && s != "" {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			t = t.UTC()
			refreshExpiresAt = &t
		} else {
			e.log.Warn("qits-egress names a refreshExpiresAt that is no date", "value", s)
		}
	}
	return &EgressClaudeState{
		Held:             held,
		Usable:           usable,
		LastRefreshError: refreshErr,
		RefreshExpiresAt: refreshExpiresAt,
	}, nil
}

// --- Onboarding Client (qits-onboarding-goservice, qits-4232) ---

// OnboardingTTL is the lifetime of the TARGET token every install line carries: seven days, the
// longest qits-onboarding mints.
const OnboardingTTL = "168h"

// OnboardingToken is a minted TARGET token: its id, which qits-system keeps, and the token, which
// it only hands on inside the install line. PageURL is where qits-onboarding redeems it, and may be
// empty; it holds the token, so it is as secret.
type OnboardingToken struct {
	ID      string
	Token   string
	PageURL string
}

// OnboardingClient mints and revokes qits-onboarding TARGET tokens with qits-system's own client
// token (qits:system): POST /onboarding/api/tokens and DELETE /onboarding/api/tokens/{id}.
type OnboardingClient struct {
	baseURL    string // e.g. https://onboarding.qits.<domain>/onboarding
	bearer     BearerSource
	httpClient *http.Client
	log        *slog.Logger
}

func NewOnboardingClient(baseURL string, bearer BearerSource, httpClient *http.Client, log *slog.Logger) *OnboardingClient {
	if httpClient == nil {
		httpClient = httpx.NewClient(nil)
		httpClient.Timeout = 10 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	return &OnboardingClient{
		baseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		bearer:     bearer,
		httpClient: httpClient,
		log:        log,
	}
}

func (o *OnboardingClient) apiBase() string {
	if strings.HasSuffix(o.baseURL, "/api") {
		return o.baseURL
	}
	return o.baseURL + "/api"
}

func (o *OnboardingClient) attachAuth(ctx context.Context, req *http.Request) error {
	if o.bearer == nil {
		return nil
	}
	authz, err := o.bearer(ctx)
	if err != nil {
		return err
	}
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	return nil
}

// MintTargetToken mints a TARGET token for targetID, labelled with the target's name, for
// OnboardingTTL. qits-onboarding asks qits-system whether the target exists, so the target must be
// stored before this is called.
func (o *OnboardingClient) MintTargetToken(ctx context.Context, targetID, label string) (OnboardingToken, error) {
	if o == nil || o.baseURL == "" {
		return OnboardingToken{}, fmt.Errorf("no address is configured for qits-onboarding")
	}
	raw, _ := json.Marshal(map[string]string{
		"kind":     "TARGET",
		"label":    label,
		"targetId": targetID,
		"ttl":      OnboardingTTL,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.apiBase()+"/tokens", bytes.NewReader(raw))
	if err != nil {
		return OnboardingToken{}, err
	}
	if err := o.attachAuth(ctx, req); err != nil {
		return OnboardingToken{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := o.httpClient.Do(req)
	if err != nil {
		return OnboardingToken{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated {
		return OnboardingToken{}, fmt.Errorf("qits-onboarding answered %d to POST /tokens: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var doc struct {
		ID      string `json:"id"`
		Token   string `json:"token"`
		PageURL string `json:"pageUrl"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return OnboardingToken{}, fmt.Errorf("qits-onboarding answered POST /tokens with no token: %w", err)
	}
	if doc.ID == "" || doc.Token == "" {
		return OnboardingToken{}, fmt.Errorf("qits-onboarding answered POST /tokens without id or token")
	}
	return OnboardingToken{ID: doc.ID, Token: doc.Token, PageURL: doc.PageURL}, nil
}

// RevokeToken revokes the token id. A token that is no longer ACTIVE (409 not-active: redeemed,
// expired or revoked) or gone (404) is as good as revoked, and answers nil.
func (o *OnboardingClient) RevokeToken(ctx context.Context, id string) error {
	if o == nil || o.baseURL == "" {
		return fmt.Errorf("no address is configured for qits-onboarding")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, o.apiBase()+"/tokens/"+url.PathEscape(id), nil)
	if err != nil {
		return err
	}
	if err := o.attachAuth(ctx, req); err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := o.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch resp.StatusCode {
	case http.StatusOK, http.StatusConflict, http.StatusNotFound:
		return nil
	}
	return fmt.Errorf("qits-onboarding answered %d to DELETE /tokens/%s: %s", resp.StatusCode, id, strings.TrimSpace(string(body)))
}

// --- Artifacts Client (qits-artifacts-goservice, qits-4786) ---

// ArtifactsClient asks qits-artifacts which tags of an image the registry holds, with qits-system's
// own client token (qits:system): GET /artifacts/api/repositories/{repo}/images/{image}/tags.
type ArtifactsClient struct {
	baseURL    string // e.g. https://registry.qits.<domain>/artifacts
	bearer     BearerSource
	httpClient *http.Client
	log        *slog.Logger
}

func NewArtifactsClient(baseURL string, bearer BearerSource, httpClient *http.Client, log *slog.Logger) *ArtifactsClient {
	if httpClient == nil {
		httpClient = httpx.NewClient(nil)
		httpClient.Timeout = 10 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	return &ArtifactsClient{
		baseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		bearer:     bearer,
		httpClient: httpClient,
		log:        log,
	}
}

func (a *ArtifactsClient) apiBase() string {
	if strings.HasSuffix(a.baseURL, "/api") {
		return a.baseURL
	}
	return a.baseURL + "/api"
}

// HasImageTag answers whether qits-artifacts holds tag of repository, an image's repository
// without the registry host (qits/qits-system-runner-go: the artifacts repository qits, the image
// qits-system-runner-go). An image qits-artifacts does not know answers false, as it answers an
// empty list; an unreachable qits-artifacts or any answer but 200 is an error.
func (a *ArtifactsClient) HasImageTag(ctx context.Context, repository, tag string) (bool, error) {
	if a == nil || a.baseURL == "" {
		return false, fmt.Errorf("no address is configured for qits-artifacts")
	}
	repo, image, ok := strings.Cut(strings.Trim(strings.TrimSpace(repository), "/"), "/")
	if !ok || repo == "" || image == "" {
		return false, fmt.Errorf("'%s' names no <repo>/<image>", repository)
	}
	segments := strings.Split(image, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	path := "/repositories/" + url.PathEscape(repo) + "/images/" + strings.Join(segments, "/") + "/tags"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.apiBase()+path, nil)
	if err != nil {
		return false, err
	}
	if a.bearer != nil {
		authz, err := a.bearer(ctx)
		if err != nil {
			return false, err
		}
		if authz != "" {
			req.Header.Set("Authorization", authz)
		}
	}
	req.Header.Set("Accept", "application/json")
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("qits-artifacts answered %d to GET %s: %s", resp.StatusCode, path, strings.TrimSpace(string(body)))
	}
	var doc struct {
		Tags []struct {
			Tag string `json:"tag"`
		} `json:"tags"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return false, fmt.Errorf("qits-artifacts answered GET %s with no tag list: %w", path, err)
	}
	for _, t := range doc.Tags {
		if t.Tag == tag {
			return true, nil
		}
	}
	return false, nil
}
