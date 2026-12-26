package contracts_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/pact-foundation/pact-go/v2/matchers"
	"github.com/pact-foundation/pact-go/v2/models"
	"github.com/pact-foundation/pact-go/v2/provider"

	certificatesgoldenmasters "qits.wohlben.eu/qits-certificates-golden-masters"
	egressgoldenmasters "qits.wohlben.eu/qits-egress-golden-masters"
	eventsgoldenmasters "qits.wohlben.eu/qits-events-golden-masters"
	"qits.wohlben.eu/qits-eventstream-golib"
	idpgoldenmasters "qits.wohlben.eu/qits-idp-golden-masters"
	"qits.wohlben.eu/qits-integrations-golib/auth"
	"qits.wohlben.eu/qits-integrations-golib/contracts"
	"qits.wohlben.eu/qits-integrations-golib/tlscert"
	onboardinggoldenmasters "qits.wohlben.eu/qits-onboarding-golden-masters"
	projectsgoldenmasters "qits.wohlben.eu/qits-projects-goservice-golden-masters"

	"qits.wohlben.eu/qits-system-goservice/internal/bus"
	"qits.wohlben.eu/qits-system-goservice/internal/peers"
	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/server"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

func TestMain(m *testing.M) {
	contracts.RoleFindingsFail = true
	testkit.Main(m)
}

// TestConsumerPacts verifies the pacts the consumers PUBLISHED for this service: every deployed
// and rollback version naming contracts.provider (qits-system-goservice). The release's "fetch
// deployed pacts" step fetches them into QITS_DEPLOYED_PACTS_DIR; without it, the signed-in qits
// CLI fetches them.
func TestConsumerPacts(t *testing.T) {
	const name = "qits-system-goservice"
	dir := os.Getenv(contracts.DeployedPactsDirEnv)
	if dir == "" {
		dir = contracts.FetchDeployedPacts(t, name)
	}

	env := testkit.Start(t)
	operatorBearer := "Bearer " + env.Idp.MintSub(t, "an-operator", "qits:admin")
	ps := &providerStates{t: t, env: env}
	t.Cleanup(ps.closeRunner)

	rawHandlers := ps.handlers()
	stateHandlers := make(models.StateHandlers, len(rawHandlers))
	for stateName := range rawHandlers {
		stateHandlers[stateName] = func(setUp bool, _ models.ProviderState) (models.ProviderStateResponse, error) {
			if !setUp {
				ps.dropRunner()
				return nil, nil
			}
			params := ps.setUp(t, stateName)
			resp := make(models.ProviderStateResponse, len(params))
			for k, v := range params {
				resp[k] = v
			}
			return resp, nil
		}
	}

	contracts.Verify(t, contracts.Options{
		Provider:         name,
		DeployedPactsDir: dir,
		Required:         true,
		Golden:           goldenEvents(t, env, ps),
		Request: provider.VerifyRequest{
			ProviderBaseURL: env.URL,
			StateHandlers:   stateHandlers,
			RequestFilter: func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get("Authorization") == "" {
						r.Header.Set("Authorization", operatorBearer)
					}
					next.ServeHTTP(w, r)
				})
			},
		},
	})
}

// TestOpenAPI verifies that every operation in docs/openapi.yml is routed by
// server.Register and every routed method is documented.
func TestOpenAPI(t *testing.T) {
	contracts.CheckOpenAPI(t, contracts.OpenAPIOptions{
		Register: func(mux contracts.Mux) {
			// The runner socket is routed only when there is one.
			server.Register(mux, server.Deps{RunnerSocket: &runner.SocketHandler{}})
		},
	})
}

// TestRoles holds the roles docs/openapi.yml names to the running service.
func TestRoles(t *testing.T) {
	env := testkit.Start(t)
	ps := &providerStates{t: t, env: env}
	t.Cleanup(ps.closeRunner)
	// A service reaches only its own leases and volumes, and a registration token only its own
	// target: a caller with that one role is the client the state was set up for.
	owners := map[string]struct{ role, subject string }{
		gmWorkspacesBearer:    {"qits:system", tenantWorkspaces.client},
		gmReleaseBearer:       {"qits:system", tenantReleases.client},
		gmNetworkAccessBearer: {"qits:system", "dev-qits-network-access"},
		gmRegBearer:           {"qits:target-runner-registration", gmRegSubject},
	}
	stateBearer := ""
	exceptions := map[string]string{
		"registerTarget qits:system": "only the holder of the target's own registration token may register it",
	}
	for _, operator := range []string{"qits:admin", "qits:admin-agent", "qits:desk-admin"} {
		exceptions["replaceLeaseSpec "+operator] = "only the lease's owner may change it"
		exceptions["resizeLeaseMemory "+operator] = "only the lease's owner may change it"
		exceptions["putReleasePreparer "+operator] = "only the preparer's owner may change it"
		exceptions["registerTarget "+operator] = "only the holder of the target's own registration token may register it"
	}
	contracts.CheckRoles(t, contracts.RolesOptions{
		Golden: contracts.GoldenOptions{
			BaseURL: env.URL,
			Setup: func(t *testing.T, state string) map[string]any {
				params := ps.setUp(t, state)
				stateBearer = params["authorization"]
				out := make(map[string]any, len(params))
				for k, v := range params {
					out[k] = v
				}
				return out
			},
		},
		Authorization: func(t *testing.T, roles ...string) string {
			subject := "an-operator"
			if o, ok := owners[stateBearer]; ok && len(roles) == 1 && roles[0] == o.role {
				subject = o.subject
			}
			// qits-4754: whatever their role, the holder of an ADHOC lease is one person.
			if stateBearer == gmHolderBearer {
				return "Bearer " + env.Idp.MintPerson(t, gmHolder, roles...)
			}
			return "Bearer " + env.Idp.MintSub(t, subject, roles...)
		},
		Exceptions: exceptions,
	})
}

func basicFrom(t *testing.T, authorization string) (string, string) {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(authorization, "Basic "))
	if err != nil {
		t.Fatalf("decode basic auth %q: %v", authorization, err)
	}
	id, secret, ok := strings.Cut(string(raw), ":")
	if !ok {
		t.Fatalf("malformed basic auth %q", authorization)
	}
	return id, secret
}

func idpPact(t *testing.T) []contracts.ConsumerPact {
	kit := contracts.IdpPact(t, idpgoldenmasters.FS, contracts.IdpCalls{
		Discover:          auth.PactDiscover,
		JWKS:              auth.PactJWKS,
		Mint:              auth.PactMint,
		Grant:             auth.PactGrant,
		IntrospectToken:   auth.PactIntrospectToken,
		IntrospectSession: auth.PactIntrospectSession,
	})
	gm := contracts.MustReadGoldenMasters(t, idpgoldenmasters.FS, "qits-idp-service")
	reconcile := contracts.OnSchedule("qits.system.targets.commission-reconcile-interval")
	delTarget := contracts.OnOperation("deleteTarget")
	comm := gm.Pact(t, "qits-system-goservice", nil,
		contracts.GoldenRow{
			Trigger:        reconcile,
			State:          "a commissioned client",
			OperationID:    "listClients",
			Client:         "internal/peers.Commissioner.listAt",
			RequestHeaders: map[string]string{"Authorization": "{authorization}"},
			Consumes:       []string{"[].clientId", "[].contextKind", "[].contextId"},
			Call: func(ctx context.Context, base string, op contracts.Operation) error {
				id, secret := basicFrom(t, op.Params["authorization"])
				c := peers.NewCommissioner(base+"/idp", id, secret, http.DefaultClient, slog.Default())
				clients, ok := c.LiveClients(ctx, "contract")
				if !ok || len(clients) == 0 {
					return fmt.Errorf("expected live clients, ok=%v len=%d", ok, len(clients))
				}
				return nil
			},
		},
		contracts.GoldenRow{
			Trigger:        reconcile,
			State:          "a commissioned token",
			OperationID:    "listTokens",
			Client:         "internal/peers.Commissioner.listAt",
			RequestHeaders: map[string]string{"Authorization": "{authorization}"},
			Consumes:       []string{"[].tokenId", "[].contextKind", "[].contextId", "[].createdAt"},
			Call: func(ctx context.Context, base string, op contracts.Operation) error {
				id, secret := basicFrom(t, op.Params["authorization"])
				c := peers.NewCommissioner(base+"/idp", id, secret, http.DefaultClient, slog.Default())
				tokens, ok := c.LiveTokens(ctx)
				if !ok || len(tokens) == 0 {
					return fmt.Errorf("expected live tokens, ok=%v len=%d", ok, len(tokens))
				}
				return nil
			},
		},
		contracts.GoldenRow{
			Trigger:        delTarget,
			State:          "a commissioned client",
			OperationID:    "decommissionClient",
			Client:         "internal/peers.Commissioner.deleteAt",
			RequestHeaders: map[string]string{"Authorization": "{authorization}"},
			Call: func(ctx context.Context, base string, op contracts.Operation) error {
				id, secret := basicFrom(t, op.Params["authorization"])
				c := peers.NewCommissioner(base+"/idp", id, secret, http.DefaultClient, slog.Default())
				if !c.DecommissionClient(ctx, op.Params["clientId"]) {
					return fmt.Errorf("decommissionClient returned false")
				}
				return nil
			},
		},
		contracts.GoldenRow{
			Trigger:        delTarget,
			State:          "no commissioned client with the given id",
			OperationID:    "decommissionClient",
			Variant:        "(already gone)",
			Client:         "internal/peers.Commissioner.deleteAt",
			RequestHeaders: map[string]string{"Authorization": "{authorization}"},
			Call: func(ctx context.Context, base string, op contracts.Operation) error {
				id, secret := basicFrom(t, op.Params["authorization"])
				c := peers.NewCommissioner(base+"/idp", id, secret, http.DefaultClient, slog.Default())
				if !c.DecommissionClient(ctx, op.Params["clientId"]) {
					return fmt.Errorf("decommissionClient (404) returned false")
				}
				return nil
			},
		},
		contracts.GoldenRow{
			Trigger:        delTarget,
			State:          "a commissioned token",
			OperationID:    "deleteToken",
			Client:         "internal/peers.Commissioner.deleteAt",
			RequestHeaders: map[string]string{"Authorization": "{authorization}"},
			Call: func(ctx context.Context, base string, op contracts.Operation) error {
				id, secret := basicFrom(t, op.Params["authorization"])
				c := peers.NewCommissioner(base+"/idp", id, secret, http.DefaultClient, slog.Default())
				if !c.DeleteToken(ctx, op.Params["tokenId"]) {
					return fmt.Errorf("deleteToken returned false")
				}
				return nil
			},
		},
		contracts.GoldenRow{
			Trigger:        delTarget,
			State:          "no commissioned token with the given id",
			OperationID:    "deleteToken",
			Variant:        "(already gone)",
			Client:         "internal/peers.Commissioner.deleteAt",
			RequestHeaders: map[string]string{"Authorization": "{authorization}"},
			Call: func(ctx context.Context, base string, op contracts.Operation) error {
				id, secret := basicFrom(t, op.Params["authorization"])
				c := peers.NewCommissioner(base+"/idp", id, secret, http.DefaultClient, slog.Default())
				if !c.DeleteToken(ctx, op.Params["tokenId"]) {
					return fmt.Errorf("deleteToken (404) returned false")
				}
				return nil
			},
		},
	)
	return contracts.Merge(t, kit, comm)
}

func projectsPact(t *testing.T) contracts.ConsumerPact {
	gm := contracts.MustReadGoldenMasters(t, projectsgoldenmasters.FS, "qits-projects-goservice")
	const createState = "a project exists"
	op, err := gm.Operation(createState, "createWork")
	if err != nil {
		t.Fatal(err)
	}
	createBody, err := json.Marshal(map[string]any{
		"archetype":   "ISSUE",
		"project":     matchers.FromProviderState(op.Expression("{projectId}"), op.Params["projectId"]),
		"title":       "Target lab is not signed in to claude",
		"description": "Target lab reported claude login ABSENT.",
	})
	if err != nil {
		t.Fatal(err)
	}
	resolveBody, _ := json.Marshal(map[string]string{
		"target": "RESOLVED",
		"reason": "Target lab reported claude login PRESENT.",
	})
	bearer := func(_ context.Context) (string, error) { return "Bearer contract", nil }
	return gm.Pact(t, "qits-system-goservice", nil,
		contracts.GoldenRow{
			Trigger:     contracts.OnCall("targets.Events.LeaseChanged"),
			State:       createState,
			OperationID: "getProject",
			Client:      "internal/peers.ProjectsClient.ProjectSlug",
			Consumes:    []string{"project.slug"},
			Call: func(ctx context.Context, base string, op contracts.Operation) error {
				c := peers.NewProjectsClient(base+"/projects/api", bearer, http.DefaultClient, slog.Default())
				slug, err := c.ProjectSlug(ctx, op.Params["projectId"])
				if err == nil && slug == "" {
					err = fmt.Errorf("no slug")
				}
				return err
			},
		},
		contracts.GoldenRow{
			Trigger:     contracts.OnCall("targets.Events.LeaseChanged"),
			State:       "no project with the given id",
			OperationID: "getProject",
			Variant:     "(no such project)",
			Client:      "internal/peers.ProjectsClient.ProjectSlug",
			Call: func(ctx context.Context, base string, op contracts.Operation) error {
				c := peers.NewProjectsClient(base+"/projects/api", bearer, http.DefaultClient, slog.Default())
				slug, err := c.ProjectSlug(ctx, op.Params["projectId"])
				if err == nil && slug != "" {
					err = fmt.Errorf("the slug %q of no project", slug)
				}
				return err
			},
		},
		contracts.GoldenRow{
			Trigger:     contracts.OnSchedule("qits.system.targets.login-issues.sweep"),
			State:       createState,
			OperationID: "createWork",
			Client:      "internal/peers.ProjectsClient.OpenIssue",
			Consumes:    []string{"qualifiedId"},
			Body:        createBody,
			BodyType:    "application/json",
			Call: func(ctx context.Context, base string, op contracts.Operation) error {
				c := peers.NewProjectsClient(base+"/projects/api", bearer, http.DefaultClient, slog.Default())
				qid, err := c.OpenIssue(ctx, op.Params["projectId"],
					"Target lab is not signed in to claude",
					"Target lab reported claude login ABSENT.")
				if err != nil {
					return err
				}
				if qid == "" {
					return fmt.Errorf("empty qualifiedId")
				}
				return nil
			},
		},
		contracts.GoldenRow{
			Trigger:     contracts.OnSchedule("qits.system.targets.login-issues.sweep"),
			State:       "a project with an open issue",
			OperationID: "setWorkStatus",
			Client:      "internal/peers.ProjectsClient.ResolveIssue",
			Body:        resolveBody,
			BodyType:    "application/json",
			Call: func(ctx context.Context, base string, op contracts.Operation) error {
				c := peers.NewProjectsClient(base+"/projects/api", bearer, http.DefaultClient, slog.Default())
				return c.ResolveIssue(ctx, op.Params["qualifiedId"], "Target lab reported claude login PRESENT.")
			},
		},
	)
}

func egressPact(t *testing.T) contracts.ConsumerPact {
	gm := contracts.MustReadGoldenMasters(t, egressgoldenmasters.FS, "qits-egress-service")
	return gm.Pact(t, "qits-system-goservice", nil,
		contracts.GoldenRow{
			Trigger:        contracts.OnSchedule("qits.system.targets.login-issues.sweep"),
			State:          "a claude credential is held",
			OperationID:    "getClaudeCredential",
			Client:         "internal/peers.EgressClient.credential",
			RequestHeaders: map[string]string{"Authorization": "{authorization}"},
			Consumes:       []string{"held", "usable", "lastRefreshError", "refreshExpiresAt"},
			Call: func(ctx context.Context, base string, op contracts.Operation) error {
				bearer := func(_ context.Context) (string, error) { return op.Params["authorization"], nil }
				c := peers.NewEgressClient(base+"/egress/api", bearer, http.DefaultClient, slog.Default())
				st, err := c.ClaudeCredential(ctx)
				if err != nil {
					return err
				}
				if st == nil || !st.Held || st.RefreshExpiresAt == nil {
					return fmt.Errorf("expected held claude credential with its refresh expiry, got %+v", st)
				}
				return nil
			},
		},
	)
}

// onboardingPact: every install line mints a qits-onboarding TARGET token (qits-4232), and a
// rotation or decommission revokes the previous one, where one no longer active (409) or gone (404)
// is as good as revoked.
func onboardingPact(t *testing.T) contracts.ConsumerPact {
	gm := contracts.MustReadGoldenMasters(t, onboardinggoldenmasters.FS, "qits-onboarding-goservice")
	const mintState = "a target registered in qits-system"
	op, err := gm.Operation(mintState, "mintToken")
	if err != nil {
		t.Fatal(err)
	}
	mintBody, err := json.Marshal(map[string]any{
		"kind":     "TARGET",
		"label":    "lab",
		"targetId": matchers.FromProviderState(op.Expression("{targetId}"), op.Params["targetId"]),
		"ttl":      peers.OnboardingTTL,
	})
	if err != nil {
		t.Fatal(err)
	}
	bearer := func(_ context.Context) (string, error) { return "Bearer contract", nil }
	client := func(base string) *peers.OnboardingClient {
		return peers.NewOnboardingClient(base+"/onboarding", bearer, http.DefaultClient, slog.Default())
	}
	rotate := contracts.OnOperation("rotateTargetRegistrationToken")
	revoke := func(ctx context.Context, base string, op contracts.Operation) error {
		return client(base).RevokeToken(ctx, op.Params["tokenId"])
	}
	return gm.Pact(t, "qits-system-goservice", nil,
		contracts.GoldenRow{
			Trigger:     contracts.OnOperation("createTarget"),
			State:       mintState,
			OperationID: "mintToken",
			Client:      "internal/peers.OnboardingClient.MintTargetToken",
			Consumes:    []string{"id", "token"},
			Body:        mintBody,
			BodyType:    "application/json",
			Call: func(ctx context.Context, base string, op contracts.Operation) error {
				tok, err := client(base).MintTargetToken(ctx, op.Params["targetId"], "lab")
				if err != nil {
					return err
				}
				if tok.ID == "" || tok.Token == "" {
					return fmt.Errorf("minted no id or token: %+v", tok)
				}
				return nil
			},
		},
		contracts.GoldenRow{
			Trigger:     rotate,
			State:       "an active device token",
			OperationID: "revokeToken",
			Client:      "internal/peers.OnboardingClient.RevokeToken",
			Call:        revoke,
		},
		contracts.GoldenRow{
			Trigger:     rotate,
			State:       "a revoked device token",
			OperationID: "revokeToken",
			Variant:     "(no longer active)",
			Client:      "internal/peers.OnboardingClient.RevokeToken",
			Call:        revoke,
		},
		contracts.GoldenRow{
			Trigger:     contracts.OnOperation("deleteTarget"),
			State:       "no token with the given id",
			OperationID: "revokeToken",
			Variant:     "(already gone)",
			Client:      "internal/peers.OnboardingClient.RevokeToken",
			Call:        revoke,
		},
	)
}

func ownPacts(t *testing.T) []contracts.ConsumerPact {
	out := idpPact(t)
	return append(out,
		contracts.CertificatesPact(t, certificatesgoldenmasters.FS, contracts.CertificatesCalls{
			Fetch: tlscert.PactFetch,
		}),
		contracts.EventsPact(t, eventsgoldenmasters.FS, contracts.EventsCalls{
			Publish:  eventstream.PactPublish,
			Body:     eventstream.PactEventBody,
			Newest:   eventstream.PactNewest,
			After:    eventstream.PactAfter,
			PageSize: eventstream.PactPageSize,
			Listeners: []contracts.CatchUpListener{
				{ConsumerID: bus.ConsumerWarmImages, Names: []string{"SoftwareRelease"}},
				{ConsumerID: bus.ConsumerCertificates, Names: []string{tlscert.EventIssued, tlscert.EventExpiring}},
			},
		}),
		projectsPact(t),
		egressPact(t),
		onboardingPact(t),
		artifactsPact(),
		workspacesPact(t),
		softwareReleasePact(t),
		certificateEventsPact(t),
	)
}

func TestOwnPacts(t *testing.T) {
	for _, p := range ownPacts(t) {
		p.Run(t)
	}
}

func TestEveryCallHasAPact(t *testing.T) {
	contracts.Guard(t, contracts.GuardOptions{
		Pacts: ownPacts(t),
		Excluded: map[string]string{
			"internal/peers.Commissioner.postJSON": "qits-idp has no golden-master states for target-runner/target-runner-registration commissions yet (same exclusion as Java IdpConsumerPactTest)",
		},
	})
}
