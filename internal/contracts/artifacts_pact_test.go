package contracts_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/pact-foundation/pact-go/v2/consumer"
	"github.com/pact-foundation/pact-go/v2/matchers"

	"qits.wohlben.eu/qits-integrations-golib/contracts"

	"qits.wohlben.eu/qits-system-goservice/internal/peers"
)

// qits-artifacts-goservice publishes no golden-masters module this service pins, and the state
// below is new with qits-4786, so this pact is written by hand: qits-artifacts adds a state handler
// of exactly this name.
const (
	artifactsProvider   = "qits-artifacts-goservice"
	artifactsTagState   = "the image qits/qits-system-runner-go has the tag 2026.1222.203357"
	artifactsTagImage   = "qits/qits-system-runner-go"
	artifactsTagVersion = "2026.1222.203357"
)

// artifactsPact: a target's runner image is pinned only to a tag qits-artifacts holds (qits-4786),
// so PUT /system/api/targets/{id}/runner-image lists the image's tags first.
func artifactsPact() contracts.ConsumerPact {
	return contracts.ConsumerPact{Consumer: "qits-system-goservice", Provider: artifactsProvider, Rows: []contracts.Row{{
		Trigger:     contracts.OnOperation("setTargetRunnerImage"),
		State:       artifactsTagState,
		OperationID: "listImageTagSummaries",
		Client:      "internal/peers.ArtifactsClient.HasImageTag",
		Exchange: func(i *consumer.V4UnconfiguredInteraction) *consumer.V4InteractionWithResponse {
			return i.WithRequest("GET", "/artifacts/api/repositories/qits/images/qits-system-runner-go/tags", func(b *consumer.V4RequestBuilder) {
				b.Header("Authorization", matchers.Term("Bearer a-contract-test-bearer", `^Bearer .+$`))
				b.Header("Accept", matchers.S("application/json"))
			}).WillRespondWith(200, func(b *consumer.V4ResponseBuilder) {
				b.Header("Content-Type", matchers.Term("application/json", "application/json.*"))
				b.JSONBody(map[string]any{
					"tags": matchers.EachLike(map[string]any{"tag": matchers.Like(artifactsTagVersion)}, 1),
				})
			})
		},
		Call: func(ctx context.Context, base string) error {
			bearer := func(context.Context) (string, error) { return "Bearer a-contract-test-bearer", nil }
			c := peers.NewArtifactsClient(base+"/artifacts", bearer, http.DefaultClient, slog.Default())
			held, err := c.HasImageTag(ctx, artifactsTagImage, artifactsTagVersion)
			if err == nil && !held {
				err = fmt.Errorf("qits-artifacts holds no tag %s of %s", artifactsTagVersion, artifactsTagImage)
			}
			return err
		},
	}}}
}
