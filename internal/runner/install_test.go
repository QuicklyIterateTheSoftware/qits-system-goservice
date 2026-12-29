package runner

import (
	"strings"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/config"
)

func renderScript(t *testing.T) string {
	t.Helper()
	cfg := config.Config{Domain: "example.org"}
	cfg.Targets.RunnerPin = "1.2.3"
	cfg.Targets.RunnerRegistry = "registry.example.org"
	cfg.Targets.RunnerImage = GoImageRepository
	out, err := NewInstallScript(NewAddresses(cfg), NewPins(cfg)).Script()
	if err != nil {
		t.Fatalf("Script: %v", err)
	}
	return out
}

func TestScriptCarriesKvmBlockRightAfterKernelLogBlock(t *testing.T) {
	out := renderScript(t)
	if strings.Contains(out, "{{") {
		t.Fatalf("unfilled placeholder in script")
	}
	if !strings.Contains(out, kernelLogBlock+kvmBlock+"    -e \"") {
		t.Fatalf("kvm block does not follow the kernel-log block directly")
	}
	if strings.Count(out, "/dev/kvm") != 3 {
		t.Fatalf("expected /dev/kvm exactly in the comment, test and device flag, got %d", strings.Count(out, "/dev/kvm"))
	}
}

func TestKvmBlockIsTheJavaConstantByteForByte(t *testing.T) {
	// InstallScript.KVM_BLOCK in qits-runner-javalib, with RunnerIdentity.KVM/KVM_DEVICE = /dev/kvm.
	java := "\n" +
		"  # This kind hands /dev/kvm on to its leases, where the node has one: docker run --device\n" +
		"  # fails outright on a host without it, and a runner start must not.\n" +
		"  if [ -c /dev/kvm ]; then\n" +
		"    set -- \"$@\" --device /dev/kvm\n" +
		"  fi\n" +
		"  set -- \"$@\" \\\n"
	if kvmBlock != java {
		t.Fatalf("kvmBlock drifted from the Java KVM_BLOCK:\n%q\n%q", kvmBlock, java)
	}
}

// qits-5481: the line loads install.sh from this service with the registration token it carries, and
// asks nobody else.
func TestLineLoadsTheScriptFromThisService(t *testing.T) {
	cfg := config.Config{Domain: "example.org"}
	cfg.Targets.RunnerPin = "1.2.3"
	s := NewInstallScript(NewAddresses(cfg), NewPins(cfg))
	got, err := s.Line("00000000-0000-4000-8000-000000000001", "qits_tok_reg-1", 3)
	if err != nil {
		t.Fatalf("Line: %v", err)
	}
	want := "curl -fsSL --connect-timeout 15 --speed-limit 1 --speed-time 30 -H 'Authorization: Bearer qits_tok_reg-1'" +
		" https://system.qits.example.org/system/api/targets/install.sh | sudo env" +
		" QITS_SYSTEM_RUNNER_URL='https://system.qits.example.org'" +
		" QITS_SYSTEM_RUNNER_ID='00000000-0000-4000-8000-000000000001'" +
		" QITS_SYSTEM_RUNNER_REGISTRATION_TOKEN='qits_tok_reg-1'" +
		" QITS_SYSTEM_RUNNER_SLOTS='3' sh"
	if got != want {
		t.Fatalf("line:\n got %s\nwant %s", got, want)
	}
}

// qits-5669: the install script no longer joins the old VPN or calls qits-network-access.
func TestScriptDoesNotJoinOldVPN(t *testing.T) {
	out := renderScript(t)
	for _, forbidden := range []string{"qits-node-tunnel", "join_network", "network-access"} {
		if strings.Contains(out, forbidden) {
			t.Errorf("script still mentions %q", forbidden)
		}
	}
}
