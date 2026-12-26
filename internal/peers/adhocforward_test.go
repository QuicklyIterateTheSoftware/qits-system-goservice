package peers

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// No answer, in whatever way, is a 503, and no log or message has the token or the claimant.
func TestAdhocForwardWithoutAnAnswer(t *testing.T) {
	const lease = "00000000-0000-4000-8000-000000000023"
	slow := newPeer(t, func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	gone := newPeer(t, nil)
	gone.Close()
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))
	for name, c := range map[string]*WorkspacesClient{
		"a timeout":     NewWorkspacesClient(slow.URL, &http.Client{Timeout: 50 * time.Millisecond}, log),
		"no connection": NewWorkspacesClient(gone.URL, nil, log),
		"no address":    NewWorkspacesClient("", nil, log),
		"no client":     nil,
	} {
		_, claimed := c.ClaimLease(context.Background(), "Bearer secret-token", lease, "secret-claimant", "laptop")
		_, reported := c.ReportLease(context.Background(), "Bearer secret-token", lease, "secret-claimant", "RUNNING", nil, nil)
		for _, err := range []error{claimed, reported} {
			var refusal *syserr.Error
			if !errors.As(err, &refusal) || refusal.Status != 503 || refusal.Code != syserr.WorkspacesUnavailable {
				t.Errorf("%s = %v", name, err)
			} else if strings.Contains(refusal.Message, "secret") {
				t.Errorf("%s says %q", name, refusal.Message)
			}
		}
	}
	if strings.Contains(out.String(), "secret") {
		t.Errorf("the log has a secret: %s", out.String())
	}
	if got := NewWorkspacesClient("x", nil, nil).httpClient.Timeout; got != 10*time.Second {
		t.Errorf("the timeout is %s", got)
	}
}
