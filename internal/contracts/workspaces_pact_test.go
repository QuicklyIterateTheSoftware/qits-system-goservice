package contracts_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"testing"

	"qits.wohlben.eu/qits-integrations-golib/contracts"
	workspacesgoldenmasters "qits.wohlben.eu/qits-workspaces-golden-masters"

	"qits.wohlben.eu/qits-system-goservice/internal/peers"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// workspacesPact: a claim or report of an ADHOC lease that is not here goes on to qits-workspaces.
// It goes when the ADHOC slot type goes (qits-5350).
func workspacesPact(t *testing.T) contracts.ConsumerPact {
	gm := contracts.MustReadGoldenMasters(t, workspacesgoldenmasters.FS, "qits-workspaces-goservice")
	// send makes the recorded call and answers the lease's state.
	send := map[string]func(ctx context.Context, c *peers.WorkspacesClient, id string) (string, error){
		"claimAdhocLease": func(ctx context.Context, c *peers.WorkspacesClient, id string) (string, error) {
			v, err := c.ClaimLease(ctx, "Bearer contract", id, "contract-installation", "contract-laptop")
			return v.Lease.State, err
		},
		"reportAdhocLease": func(ctx context.Context, c *peers.WorkspacesClient, id string) (string, error) {
			v, err := c.ReportLease(ctx, "Bearer contract", id, "contract-installation", "RUNNING", nil, nil)
			return v.State, err
		},
	}
	trigger := map[string]string{"claimAdhocLease": "claimLease", "reportAdhocLease": "reportLease"}
	// row expects the lease in state want, or the refusal with the code want.
	row := func(state, operation, want string, consumes ...string) contracts.GoldenRow {
		r := contracts.GoldenRow{
			Trigger: contracts.OnOperation(trigger[operation]), State: state, OperationID: operation, Variant: "(" + state + ")",
			Client: "internal/peers.WorkspacesClient.call", Consumes: consumes,
			Call: func(ctx context.Context, base string, op contracts.Operation) error {
				got, err := send[operation](ctx, peers.NewWorkspacesClient(base+"/workspaces", http.DefaultClient, slog.Default()), op.Params["leaseId"])
				var refusal *syserr.Error
				if errors.As(err, &refusal) {
					got = refusal.Code
				}
				if got != want {
					return fmt.Errorf("%s of %s is %q, not %q", operation, state, got, want)
				}
				return nil
			},
		}
		if len(consumes) == 0 {
			r.Consumes, r.Exact = []string{"code", "message"}, []string{"code"}
		}
		return r
	}
	const waiting, claimed, ending, ended, elsewhere, none = "an adhoc lease waiting for its claim", "a claimed adhoc lease",
		"an ending adhoc lease", "an ended adhoc lease", "an adhoc lease claimed by another installation", "no adhoc lease with that id"
	const claim, report = "claimAdhocLease", "reportAdhocLease"
	lease := []string{"id", "workspaceRowId", "state", "holder", "host", "requestedAt", "grantedAt"}
	return gm.Pact(t, "qits-system-goservice", nil,
		row(waiting, claim, "GRANTED", "lease.id", "lease.workspaceRowId", "lease.state", "lease.holder", "lease.host",
			"lease.requestedAt", "lease.grantedAt", "spec.image", "spec.env", "spec.user", "spec.limits"),
		row(ending, claim, syserr.LeaseEnding),
		row(ended, claim, syserr.LeaseEnded),
		row(elsewhere, claim, syserr.LeaseClaimed),
		row(none, claim, syserr.NoSuchLease),
		row(waiting, report, syserr.LeaseNotClaimed),
		row(claimed, report, "RUNNING", append(lease, "startedAt")...),
		row(ending, report, "ENDING", append(lease, "detail")...),
		row(ended, report, syserr.LeaseEnded),
		row(elsewhere, report, syserr.LeaseClaimed),
		row(none, report, syserr.NoSuchLease),
	)
}
