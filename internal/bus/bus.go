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
	// ConsumerWarmImages is the durable SoftwareRelease consumer that keeps warm_image. It is
	// storage: a new value is a new consumer, which reads the whole log again from the epoch.
	// It was "system.targets.warm-images" until qits-4286: that consumer looked the released
	// package up under "qits/qits-workspace", which nothing releases, and settled every slot
	// image release without warming it, so its watermark stands past releases it never applied.
	// The -v2 id replays the log once so the newest workspace and project-agent images are warm
	// without waiting for their next release. qits-4309 did not bump it again: qits/project-agent
	// stopped warming anything and qits/workspace then warmed DESK too, and V0011 copied the current
	// WORKSPACE row onto DESK once, which is the whole catch-up a second replay would have done.
	// The DESK type is gone since (qits-4856).
	ConsumerWarmImages   = "system.targets.warm-images-v2"
	ConsumerCertificates = "system-certificates"
)

type Deps struct {
	Targets     *targets.Service
	Certificate *tlscert.Holder
	Log         *slog.Logger
	// CaughtUp answers nil once the durable listeners have read to the head of the log
	// (eventstream.Bus.Ready). Until then a SoftwareRelease is a replay: it is queued, newest per
	// slot, rather than applied, so a replay never walks a slot through its old images. Nil
	// applies every release at once.
	CaughtUp func(context.Context) error
}

func Listeners(d Deps) []eventstream.Listener {
	list := []eventstream.Listener{
		{
			ConsumerID:      ConsumerWarmImages,
			Names:           []string{"SoftwareRelease"},
			ReplayFromEpoch: true,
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
		RepoName    string `json:"repoName"`
		EventID     string `json:"eventId"`
	}
	if err := json.Unmarshal([]byte(f.Payload), &p); err != nil {
		warn(d, "malformed SoftwareRelease settled without updating a warm image", "event", f.ID, "error", err)
		return nil
	}
	typ := strings.TrimSpace(p.PackageType)
	if typ != "" && !strings.EqualFold(typ, "docker") && !strings.EqualFold(typ, "oci") {
		return nil
	}
	pkg := strings.TrimSpace(p.PackageName)
	ver := strings.TrimSpace(p.Version)
	if pkg == "" || ver == "" {
		warn(d, "image SoftwareRelease without packageName or version settled without updating a warm image",
			"event", f.ID, "packageName", pkg, "version", ver, "repoName", p.RepoName)
		return nil
	}
	if len(d.Targets.WarmSlotsOf(pkg)) == 0 {
		if st, suspect := d.Targets.SlotImageUnmapped(ctx, pkg); suspect {
			warn(d, "SoftwareRelease of an image the slot's leases run names no warm slot, so it is not warmed",
				"event", f.ID, "packageName", pkg, "version", ver, "repoName", p.RepoName, "slotType", string(st))
		}
		return nil
	}
	var cause *string
	if p.EventID != "" {
		c := p.EventID
		cause = &c
	} else if f.ID != "" {
		c := f.ID
		cause = &c
	}
	if d.CaughtUp != nil && d.CaughtUp(ctx) != nil {
		_, err := d.Targets.QueueWarmRelease(ctx, pkg, ver, cause)
		return err
	}
	// Caught up: anything queued during the replay goes first, so a queued release can never
	// land after (and over) this newer one.
	if _, err := d.Targets.FlushWarmReleases(ctx); err != nil {
		return err
	}
	return d.Targets.OnSoftwareRelease(ctx, pkg, ver, cause)
}

func warn(d Deps, msg string, args ...any) {
	if d.Log != nil {
		d.Log.Warn(msg, args...)
	}
}
