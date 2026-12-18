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
	cfg.Targets.RunnerImage = "qits/runner"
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
