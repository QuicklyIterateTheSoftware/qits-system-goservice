package targets_test

import (
	"encoding/json"
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
)

// The nodeMirror of a target with every mirror, as the Ack carried it before QITS_GO_MODULE_PREFIX.
// A runner makes the mirror's container from these values and replaces it when one changes, so
// while the setting is unset not a byte may move.
const nodeMirrorBeforeGoPrefix = `{"artifacts":true,"clientId":"mirror-lab","clientSecret":"s",` +
	`"eventsUrl":"https://events.qits.wohlben.eu","git":true,"githostUrl":"https://githost.qits.wohlben.eu/git",` +
	`"goModulePrefix":"qits.wohlben.eu","image":"registry.qits.wohlben.eu/qits/qits-mirror-node-go:1.2.3",` +
	`"imageMirrorUrl":"https://registry.qits.wohlben.eu","images":true,"mirrorUrl":"https://registry.qits.wohlben.eu",` +
	`"projectsUrl":"https://projects.qits.wohlben.eu","registryUrl":"https://registry.qits.wohlben.eu",` +
	`"tokenUrl":"https://idp.qits.wohlben.eu/idp/token"}`

// A set prefix changes the mirror's goModulePrefix and nothing else of the Ack (qits-4823).
func TestTheAckCarriesTheGoModulePrefix(t *testing.T) {
	ack := func(prefix *string) (whole, nodeMirror string) {
		r := leaseNewRig(t, func(cfg *config.Config) {
			cfg.GoPrefix = prefix
			cfg.Targets.MirrorNodeImage, cfg.Targets.MirrorNodeImageVersion = "qits/qits-mirror-node-go", "1.2.3"
		}, nil)
		lab := r.target("lab", 8000)
		r.exec("update target set image_mirror=true, node_mirror_client_id='mirror-lab', node_mirror_client_secret='s' where id=$1", lab)
		frame := r.connect(lab).last(protocol.TypeAck)
		return leaseJSON(t, frame), leaseJSON(t, frame["nodeMirror"])
	}
	unset, mirror := ack(nil)
	if mirror != nodeMirrorBeforeGoPrefix {
		t.Errorf("unset:\n%s\nwant\n%s", mirror, nodeMirrorBeforeGoPrefix)
	}
	set, _ := ack(leasePtr("qits.sources.example"))
	if want := strings.Replace(unset, `"goModulePrefix":"qits.wohlben.eu"`, `"goModulePrefix":"qits.sources.example"`, 1); set == unset || set != want {
		t.Errorf("set:\n%s\nwant\n%s", set, want)
	}
}

func leaseJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
