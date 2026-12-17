// Package bus wires the durable eventstream consumers for qits-system-goservice:
// warm image updates on SoftwareRelease and memory TLS certificate reloads.
package bus

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"

	"qits.wohlben.eu/qits-eventstream-golib"
	"qits.wohlben.eu/qits-integrations-golib/tlscert"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

const (
	ConsumerWarmImages   = "system.targets.warm-images"
	ConsumerCertificates = "system-certificates"
)

type Deps struct {
	Targets     *targets.Service
	Certificate *tlscert.Holder
	Log         *slog.Logger
}

func Listeners(d Deps) []eventstream.Listener {
	list := []eventstream.Listener{
		{
			ConsumerID: ConsumerWarmImages,
			Names:      []string{"SoftwareRelease"},
			Handle: func(ctx context.Context, _ pgx.Tx, f eventstream.Frame) error {
				return handleSoftwareRelease(ctx, d, f)
			},
		},
	}
	if d.Certificate != nil {
		list = append(list, eventstream.Listener{
			ConsumerID: ConsumerCertificates,
			Names:      []string{tlscert.EventIssued, tlscert.EventExpiring},
			Handle: func(_ context.Context, _ pgx.Tx, f eventstream.Frame) error {
				return d.Certificate.HandleEvent(f.Name, []byte(f.Payload))
			},
		})
	}
	return list
}

func handleSoftwareRelease(ctx context.Context, d Deps, f eventstream.Frame) error {
	if d.Targets == nil {
		return nil
	}
	var p struct {
		PackageType string `json:"packageType"`
		PackageName string `json:"packageName"`
		Version     string `json:"version"`
		EventID     string `json:"eventId"`
	}
	if err := json.Unmarshal([]byte(f.Payload), &p); err != nil {
		return nil
	}
	if !strings.EqualFold(strings.TrimSpace(p.PackageType), "docker") && !strings.EqualFold(strings.TrimSpace(p.PackageType), "oci") && strings.TrimSpace(p.PackageType) != "" {
		return nil
	}
	pkg := strings.TrimSpace(p.PackageName)
	ver := strings.TrimSpace(p.Version)
	if pkg == "" || ver == "" {
		return nil
	}
	var cause *string
	if p.EventID != "" {
		c := p.EventID
		cause = &c
	}
	return d.Targets.OnSoftwareRelease(ctx, pkg, ver, cause)
}
