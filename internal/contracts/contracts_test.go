package contracts_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pact-foundation/pact-go/v2/matchers"
	"github.com/pact-foundation/pact-go/v2/models"
	"github.com/pact-foundation/pact-go/v2/provider"
	"gopkg.in/yaml.v3"

	certificatesgoldenmasters "qits.wohlben.eu/qits-certificates-golden-masters"
	egressgoldenmasters "qits.wohlben.eu/qits-egress-golden-masters"
	eventsgoldenmasters "qits.wohlben.eu/qits-events-golden-masters"
	"qits.wohlben.eu/qits-eventstream-golib"
	idpgoldenmasters "qits.wohlben.eu/qits-idp-golden-masters"
	"qits.wohlben.eu/qits-integrations-golib/auth"
	"qits.wohlben.eu/qits-integrations-golib/contracts"
	"qits.wohlben.eu/qits-integrations-golib/tlscert"
	projectsgoldenmasters "qits.wohlben.eu/qits-projects-golden-masters"

	"qits.wohlben.eu/qits-system-goservice/internal/bus"
	"qits.wohlben.eu/qits-system-goservice/internal/peers"
	"qits.wohlben.eu/qits-system-goservice/internal/server"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

// TestConsumerPacts verifies the pacts the consumers PUBLISHED for this service: every deployed
// and rollback version. A consumer names this service contracts.provider of .config/qits/release.yml,
// qits-system-goservice, or, until it has moved, a name in contracts.former-providers:
// qits-system-service, the Java service this one replaced. The pacts of every name are verified,
// so none goes unverified while the consumers move. The release's "fetch deployed pacts" step
// fetches them all into QITS_DEPLOYED_PACTS_DIR; without it, the signed-in qits CLI fetches them.
func TestConsumerPacts(t *testing.T) {
	providers := pactProviders(t)
	dirs, total := map[string]string{}, 0
	for _, name := range providers {
		dir := os.Getenv(contracts.DeployedPactsDirEnv)
		if dir == "" {
			dir = contracts.FetchDeployedPacts(t, name)
		}
		files, err := contracts.FindPacts(name, nil, dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) == 0 {
			t.Logf("no deployed consumer has a pact for %s", name)
			continue
		}
		dirs[name], total = dir, total+len(files)
	}
	if total == 0 {
		t.Fatalf("no deployed consumer has a pact for any of %v, so nothing is verified", providers)
	}

	env := testkit.Start(t)
	operatorBearer := "Bearer " + env.Idp.MintSub(t, "an-operator", "qits:admin")
	ps := &providerStates{t: t, env: env}
	t.Cleanup(ps.closeRunner)

	rawHandlers := ps.handlers()
	stateHandlers := make(models.StateHandlers, len(rawHandlers))
	for name, setupFn := range rawHandlers {
		setupFn := setupFn
		stateHandlers[name] = func(setUp bool, _ models.ProviderState) (models.ProviderStateResponse, error) {
			if !setUp {
				ps.closeRunner()
				return nil, nil
			}
			ps.closeRunner()
			env.Reset(t)
			params := setupFn()
			resp := make(models.ProviderStateResponse, len(params))
			for k, v := range params {
				resp[k] = v
			}
			return resp, nil
		}
	}

	for _, name := range providers {
		dir, ok := dirs[name]
		if !ok {
			continue
		}
		t.Run(name, func(t *testing.T) {
			contracts.Verify(t, contracts.Options{
				Provider:         name,
				DeployedPactsDir: dir,
				Required:         true,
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
		})
	}
}

// pactProviders are the names the consumers' pacts may give this service: contracts.provider, then
// contracts.former-providers.
func pactProviders(t *testing.T) []string {
	t.Helper()
	root := contracts.RepositoryRoot(".")
	d, err := contracts.ReadDeclaration(root)
	if err != nil {
		t.Fatal(err)
	}
	if !d.ProviderDeclared {
		t.Fatalf("%s declares no contracts.provider", contracts.ReleaseConfig)
	}
	raw, err := os.ReadFile(filepath.Join(root, contracts.ReleaseConfig))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Contracts struct {
			FormerProviders []string `yaml:"former-providers"`
		} `yaml:"contracts"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return append([]string{d.Provider}, doc.Contracts.FormerProviders...)
}

// TestOpenAPI verifies that every operation in docs/openapi.yml is routed by
// server.Register and every routed method is documented.
func TestOpenAPI(t *testing.T) {
	contracts.CheckOpenAPI(t, contracts.OpenAPIOptions{
		Register: func(mux contracts.Mux) {
			server.Register(mux, server.Deps{})
		},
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
			State:       "two projects exist",
			OperationID: "listProjects",
			Client:      "internal/peers.ProjectsClient.Projects",
			Consumes:    []string{"entries[].project.id", "entries[].project.slug"},
			AnyLength:   []string{"entries"},
			Call: func(ctx context.Context, base string, _ contracts.Operation) error {
				c := peers.NewProjectsClient(base+"/projects/api", bearer, http.DefaultClient, slog.Default())
				ps, err := c.Projects(ctx)
				if err != nil {
					return err
				}
				if len(ps) == 0 {
					return fmt.Errorf("expected non-empty project list")
				}
				return nil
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
			Client:         "internal/peers.EgressClient.ClaudeCredential",
			RequestHeaders: map[string]string{"Authorization": "{authorization}"},
			Consumes:       []string{"held", "usable", "lastRefreshError"},
			Call: func(ctx context.Context, base string, op contracts.Operation) error {
				bearer := func(_ context.Context) (string, error) { return op.Params["authorization"], nil }
				c := peers.NewEgressClient(base+"/egress/api", bearer, http.DefaultClient, slog.Default())
				st, err := c.ClaudeCredential(ctx)
				if err != nil {
					return err
				}
				if st == nil || !st.Held {
					return fmt.Errorf("expected held claude credential, got %+v", st)
				}
				return nil
			},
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
