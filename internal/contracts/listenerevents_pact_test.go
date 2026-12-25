package contracts_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	certificatesgoldenmasters "qits.wohlben.eu/qits-certificates-golden-masters"
	"qits.wohlben.eu/qits-eventstream-golib"
	"qits.wohlben.eu/qits-integrations-golib/contracts"
	"qits.wohlben.eu/qits-integrations-golib/tlscert"
	releasegoldenmasters "qits.wohlben.eu/qits-release-golden-masters"

	"qits.wohlben.eu/qits-system-goservice/internal/bus"
	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/testkit"
)

// softwareReleasePact is what the warm-images listener reads of qits-release's
// SoftwareRelease (packageType, packageName, version, repoName), from the
// payload its "release" scenario recorded for the docker image (the first;
// the second is the npm package, which the handler settles
// without a warm image), through the production listener (bus.Listeners) over
// the booted service: the package is mapped to the WORKSPACE slot and the
// listener must warm it at the payload's version. eventId is not in the payload
// (the handler falls back to the frame's id, a uuid here: it is stored as the causation) and is not bound.
func softwareReleasePact(t *testing.T) contracts.ConsumerPact {
	gm := contracts.MustReadGoldenMasters(t, releasegoldenmasters.FS, "qits-release-service")
	return gm.EventPact(t, "qits-system-goservice", contracts.GoldenEvent{
		Event: "SoftwareRelease", Scenario: "release", Listener: bus.ConsumerWarmImages,
		Consumes: []string{"packageType", "packageName", "version", "repoName"}, Exact: []string{"packageType"},
		Handle: func(ctx context.Context, payload []byte) error {
			var sent struct{ PackageName, Version string }
			if err := json.Unmarshal(payload, &sent); err != nil {
				return err
			}
			env := testkit.Start(t, func(c *config.Config) {
				c.Targets.WarmImagePackages = map[string][]string{sent.PackageName: {"WORKSPACE"}}
			})
			var l eventstream.Listener
			for _, c := range bus.Listeners(bus.Deps{Targets: env.Targets, Log: slog.New(slog.DiscardHandler)}) {
				if c.ConsumerID == bus.ConsumerWarmImages {
					l = c
				}
			}
			if l.Handle == nil {
				return fmt.Errorf("no listener %s", bus.ConsumerWarmImages)
			}
			if err := l.Handle(ctx, nil, eventstream.Frame{ID: "00000000-0000-4000-8000-0000000000e1", Name: "SoftwareRelease", Payload: string(payload)}); err != nil {
				return err
			}
			warm, err := env.Q.GetWarmImage(ctx, "WORKSPACE")
			if err != nil {
				return fmt.Errorf("the release of %s warmed nothing: %w", sent.PackageName, err)
			}
			if !strings.HasSuffix(warm.Image, "/"+sent.PackageName+":"+sent.Version) {
				return fmt.Errorf("the release of %s:%s warmed %s", sent.PackageName, sent.Version, warm.Image)
			}
			return nil
		},
	})
}

// certificateEventsPact is what the certificate listener reads of the two
// qits-certificates events (kind, serial, names; kind, serial, currentSerial),
// through the production listener (bus.Listeners with a holder) and the
// tlscert.Holder behind it. kind is bound exactly: the holder ignores any
// kind but "public". It writes
// pacts/qits-system-goservice_qits-certificates-service.json, beside the
// tlscert kit's file, which Merge cannot join to it (another Via).
func certificateEventsPact(t *testing.T) contracts.ConsumerPact {
	gm := contracts.MustReadGoldenMasters(t, certificatesgoldenmasters.FS, "qits-certificates-service")
	return gm.EventPact(t, "qits-system-goservice",
		contracts.GoldenEvent{
			Event: tlscert.EventIssued, Scenario: "a-public-certificate-is-issued", Listener: bus.ConsumerCertificates,
			Consumes: []string{"kind", "serial", "names"}, Exact: []string{"kind"},
			Handle: handleCertificateEvent(t, tlscert.EventIssued),
		},
		contracts.GoldenEvent{
			Event: tlscert.EventExpiring, Scenario: "a-holder-keeps-a-superseded-certificate", Listener: bus.ConsumerCertificates,
			Consumes: []string{"kind", "serial", "currentSerial"}, Exact: []string{"kind"},
			Handle: handleCertificateEvent(t, tlscert.EventExpiring),
		},
	)
}

// handleCertificateEvent gives the payload to the certificate listener over a
// holder that starts with the placeholder and never runs: HandleEvent only
// asks Run to fetch, so nothing is fetched.
func handleCertificateEvent(t *testing.T, name string) func(context.Context, []byte) error {
	return func(ctx context.Context, payload []byte) error {
		holder, err := tlscert.New(tlscert.Options{
			URL:               "https://certificates.invalid/certificates/api/public-certificate",
			Tokens:            noTokens{},
			ServedHosts:       []string{"system.qits.example.test"},
			StartWithoutFiles: true,
			Log:               slog.New(slog.DiscardHandler),
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range bus.Listeners(bus.Deps{Certificate: holder, Log: slog.New(slog.DiscardHandler)}) {
			if l.ConsumerID == bus.ConsumerCertificates {
				return l.Handle(ctx, nil, eventstream.Frame{ID: "contract-event", Name: name, Payload: string(payload)})
			}
		}
		return fmt.Errorf("no listener %s", bus.ConsumerCertificates)
	}
}

// noTokens is a TokenSource for a holder that never fetches.
type noTokens struct{}

func (noTokens) Token(context.Context) (string, error) { return "", nil }
