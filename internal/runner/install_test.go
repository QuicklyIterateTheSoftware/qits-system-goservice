package runner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

// joinRun is join_network of the rendered script, run with stubs for everything it calls: the join's
// exit code, how many health requests fail before one is answered, and the clock's step per reading.
type joinRun struct {
	uid, join, unanswered, clockStep int
}

func (j joinRun) run(t *testing.T) (calls, output string, err error) {
	t.Helper()
	dir := t.TempDir()
	stub := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nD='"+dir+"'\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// A tunnel is up: is-active answers 0.
	stub("systemctl", `echo "systemctl $*" >> "$D/calls"`)
	stub("id", fmt.Sprintf("echo %d", j.uid))
	stub("hostname", "echo lab")
	stub("sleep", ":")
	stub("date", fmt.Sprintf(`n=$(cat "$D/clock" 2>/dev/null || echo 0); echo $((n + %d)) > "$D/clock"; echo "$n"`, j.clockStep))
	stub("helper", fmt.Sprintf(`echo "helper $*" >> "$D/calls"; exit %d`, j.join))
	stub("curl", fmt.Sprintf(`for a in "$@"; do case "$a" in
  */api/nodes/qits-node-tunnel) echo "curl $*" >> "$D/argv"; cat > "$D/stdin"; echo download >> "$D/calls"; cp "$D/helper" "$D/qits-node-tunnel.new"; exit 0 ;;
  */q/health/ready)
    echo "health $a" >> "$D/calls"
    n=$(cat "$D/asked" 2>/dev/null || echo 0); echo $((n + 1)) > "$D/asked"
    [ "$n" -ge %d ]; exit $? ;;
esac; done
exit 1`, j.unanswered))
	functions := strings.TrimSuffix(strings.TrimRight(renderScript(t), "\n"), "main \"$@\"")
	functions = strings.ReplaceAll(functions, "/usr/local/bin/qits-node-tunnel", dir+"/qits-node-tunnel")
	cmd := exec.Command("sh")
	cmd.Stdin = strings.NewReader(functions + "\njoin_network\necho installs the runner\n")
	cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "QITS_SYSTEM_RUNNER_URL=https://system.qits.example.org",
		"QITS_SYSTEM_RUNNER_ID=t1", "QITS_SYSTEM_RUNNER_REGISTRATION_TOKEN=SECRET"}
	combined, err := cmd.CombinedOutput()
	recorded, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if strings.Contains(string(combined)+string(recorded), "SECRET") {
		t.Errorf("the token is shown: %s%s", combined, recorded)
	}
	if strings.Contains(string(recorded), "download") {
		argv, _ := os.ReadFile(filepath.Join(dir, "argv"))
		if strings.Contains(string(argv), "SECRET") || !strings.Contains(string(argv), " --connect-timeout 15 --speed-limit 1 --speed-time 30 -H @- ") {
			t.Errorf("the download shows the token, or has no limits: %s", argv)
		}
		if stdin, _ := os.ReadFile(filepath.Join(dir, "stdin")); string(stdin) != "Authorization: Bearer SECRET\n" {
			t.Errorf("the download's header: %q", stdin)
		}
	}
	return string(recorded), string(combined), err
}

const (
	joinCall   = "helper join --url https://network-access.qits.example.org/network-access --target t1 --name lab\n"
	healthCall = "health https://system.qits.example.org/system/q/health/ready\n"
)

// qits-5481: nothing has joined the node before the script, so the script joins it for its target,
// also when a tunnel is up, which may be the one of a target that was deleted. It goes on only when
// the platform answers again.
func TestTheScriptJoinsForItsTargetAndWaitsForThePlatform(t *testing.T) {
	calls, output, err := joinRun{unanswered: 2, clockStep: 1}.run(t)
	if err != nil || !strings.Contains(output, "installs the runner") {
		t.Fatalf("err = %v: %s", err, output)
	}
	if want := "download\n" + joinCall + strings.Repeat(healthCall, 3); calls != want {
		t.Fatalf("calls:\n got %s\nwant %s", calls, want)
	}
}

func TestTheScriptStopsWhenThePlatformDoesNotAnswerAfterTheJoin(t *testing.T) {
	_, output, err := joinRun{unanswered: 1000, clockStep: 20}.run(t)
	if err == nil || strings.Contains(output, "installs the runner") ||
		!strings.Contains(output, "does not answer over the tunnel") ||
		!strings.Contains(output, "packet size / MTU") {
		t.Fatalf("err = %v: %s", err, output)
	}
}

// A node that cannot join has a way to the platform all the same, so it gets its runner.
func TestTheScriptGoesOnWhenItCannotJoin(t *testing.T) {
	calls, output, err := joinRun{join: 4}.run(t)
	if err != nil || !strings.Contains(output, "join failed (exit 4)") || !strings.Contains(output, "installs the runner") {
		t.Fatalf("err = %v: %s", err, output)
	}
	if strings.Contains(calls, "health") {
		t.Fatalf("waited for a tunnel that was not joined: %s", calls)
	}
	calls, output, err = joinRun{uid: 1000}.run(t)
	if err != nil || calls != "" || !strings.Contains(output, "warning: not root") || !strings.Contains(output, "installs the runner") {
		t.Fatalf("not root: err = %v, calls %q: %s", err, calls, output)
	}
}
