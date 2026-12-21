package bus

import (
	"context"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-eventstream-golib"
	"qits.wohlben.eu/qits-integrations-golib/ids"
	"qits.wohlben.eu/qits-integrations-golib/tlscert"
)

type fixedToken string

func (f fixedToken) Token(context.Context) (string, error) { return string(f), nil }

func listener(t *testing.T, ls []eventstream.Listener, id string) eventstream.Listener {
	t.Helper()
	for _, l := range ls {
		if l.ConsumerID == id {
			return l
		}
	}
	t.Fatalf("no listener %s among %d", id, len(ls))
	return eventstream.Listener{}
}

func TestTheCertificatesListenerOnlyWithACertificate(t *testing.T) {
	if got := len(Listeners(Deps{})); got != 1 {
		t.Fatalf("without a certificate: %d listeners, want only warm images", got)
	}
	holder, err := tlscert.New(tlscert.Options{
		URL:               "https://certificates.qits.example.test/certificates/api/public-certificate",
		Tokens:            fixedToken("tok"),
		ServedHosts:       []string{"system.qits.example.test"},
		StartWithoutFiles: true,
	})
	if err != nil {
		t.Fatalf("tlscert.New: %v", err)
	}
	ls := Listeners(Deps{Certificate: holder})
	if len(ls) != 2 {
		t.Fatalf("with a certificate: %d listeners, want 2", len(ls))
	}
	l := listener(t, ls, ConsumerCertificates)
	names := strings.Join(l.Names, ",")
	if !strings.Contains(names, tlscert.EventIssued) || !strings.Contains(names, tlscert.EventExpiring) {
		t.Errorf("certificate listener names = %v", l.Names)
	}
	if l.ReplayFromEpoch {
		t.Error("the certificates consumer replays from the epoch")
	}
	// A well-formed issued event is accepted, a malformed one refused, an unrelated name ignored.
	ok := eventstream.Frame{Name: tlscert.EventIssued, Payload: `{"kind":"public","serial":"ab","names":["system.qits.example.test"]}`}
	if err := l.Handle(context.Background(), nil, ok); err != nil {
		t.Errorf("issued event: %v", err)
	}
	bad := eventstream.Frame{Name: tlscert.EventIssued, Payload: `{nope`}
	if err := l.Handle(context.Background(), nil, bad); err == nil {
		t.Error("a malformed issued event was accepted")
	}
	if err := l.Handle(context.Background(), nil, eventstream.Frame{Name: "Other", Payload: `{nope`}); err != nil {
		t.Errorf("an unrelated name: %v", err)
	}
}

func TestTheWarmImagesListenerHandlesThroughHandleSoftwareRelease(t *testing.T) {
	f := newFixture(t)
	l := listener(t, Listeners(f.deps), ConsumerWarmImages)
	if err := l.Handle(f.ctx, nil, release("qits/workspace", "2026.1221.1", "qits-workspace-godaemon")); err != nil {
		t.Fatal(err)
	}
	if got := f.image(t, "WORKSPACE"); got != "registry.qits.wohlben.eu/qits/workspace:2026.1221.1" {
		t.Fatalf("WORKSPACE = %q", got)
	}
}

func TestWithoutTargetsEveryReleaseSettles(t *testing.T) {
	if err := handleSoftwareRelease(context.Background(), Deps{}, eventstream.Frame{Payload: `{not json`}); err != nil {
		t.Fatalf("no targets: %v", err)
	}
}

func TestANonImageReleaseIsIgnoredQuietly(t *testing.T) {
	f := newFixture(t)
	for _, typ := range []string{"maven", "npm", "go"} {
		fr := eventstream.Frame{ID: ids.New().String(), Name: "SoftwareRelease",
			Payload: `{"packageType":"` + typ + `","packageName":"qits/workspace","version":"1"}`}
		if err := handleSoftwareRelease(f.ctx, f.deps, fr); err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
	}
	if got := f.image(t, "WORKSPACE"); got != "" {
		t.Errorf("a non-image release warmed WORKSPACE: %q", got)
	}
	if f.logs.Len() != 0 {
		t.Errorf("a non-image release logged: %s", f.logs.String())
	}
	// An oci package type is an image, in any case.
	fr := eventstream.Frame{ID: ids.New().String(), Name: "SoftwareRelease",
		Payload: `{"packageType":"OCI","packageName":"qits/workspace","version":"2026.1221.2"}`}
	if err := handleSoftwareRelease(f.ctx, f.deps, fr); err != nil {
		t.Fatal(err)
	}
	if got := f.image(t, "WORKSPACE"); got != "registry.qits.wohlben.eu/qits/workspace:2026.1221.2" {
		t.Errorf("an OCI release did not warm WORKSPACE: %q", got)
	}
}

// The release's own eventId, when the payload carries one, is the cause recorded on the queue.
func TestAPayloadEventIDIsTheCause(t *testing.T) {
	f := newFixture(t)
	f.deps.CaughtUp = func(context.Context) error { return context.DeadlineExceeded }
	cause := ids.New().String()
	fr := eventstream.Frame{ID: ids.New().String(), Name: "SoftwareRelease",
		Payload: `{"packageType":"docker","packageName":"qits/workspace","version":"2026.1221.3","eventId":"` + cause + `"}`}
	if err := handleSoftwareRelease(f.ctx, f.deps, fr); err != nil {
		t.Fatal(err)
	}
	f.deps.CaughtUp = nil
	if _, err := f.deps.Targets.FlushWarmReleases(f.ctx); err != nil {
		t.Fatal(err)
	}
	w, err := f.q.GetWarmImage(f.ctx, "WORKSPACE")
	if err != nil {
		t.Fatalf("GetWarmImage: %v", err)
	}
	if w.Image != "registry.qits.wohlben.eu/qits/workspace:2026.1221.3" {
		t.Fatalf("WORKSPACE = %q", w.Image)
	}
	if w.CausationID == nil || *w.CausationID != cause {
		t.Errorf("cause = %v, want the payload's eventId %s", w.CausationID, cause)
	}
}
