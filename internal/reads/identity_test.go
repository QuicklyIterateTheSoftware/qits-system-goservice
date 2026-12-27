package reads

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"text/template"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/dockercli"
)

// answering is a Reader whose docker prints out, whatever it is asked.
func answering(t *testing.T, out string) *Reader {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "docker")
	script := "#!/bin/sh\ncat '" + filepath.Join(dir, "out") + "'\n"
	if err := errors.Join(os.WriteFile(filepath.Join(dir, "out"), []byte(out+"\n"), 0o600), os.WriteFile(bin, []byte(script), 0o700)); err != nil {
		t.Fatal(err)
	}
	return New(dockercli.New(bin, 10*time.Second, nil), 0, 0)
}

// The probe asks docker for the fields its inspect document really has: the template is run over a
// recorded document, as docker runs it.
func TestTheProbeAnswersTheContainersIdentity(t *testing.T) {
	raw, err := os.ReadFile("testdata/fixtures/docker-container-inspect.json")
	if err != nil {
		t.Fatal(err)
	}
	var docs []map[string]any
	if err := json.Unmarshal(raw, &docs); err != nil {
		t.Fatal(err)
	}
	docs[0]["HostConfig"].(map[string]any)["PidMode"] = "host"
	docs[0]["HostConfig"].(map[string]any)["Privileged"] = true
	docs[0]["Mounts"] = []any{map[string]any{"Type": "bind", "Source": "/var/run/docker.sock", "Destination": "/s"}}
	tmpl := template.Must(template.New("").Option("missingkey=error").Funcs(template.FuncMap{"json": func(v any) string {
		b, _ := json.Marshal(v)
		return string(b)
	}}).Parse(probeFormat))
	var out bytes.Buffer
	if err := tmpl.Execute(&out, docs[0]); err != nil {
		t.Fatal(err)
	}
	r := answering(t, out.String())
	got, err := r.RequireRunningContainer(context.Background(), "c")
	if err != nil {
		t.Fatal(err)
	}
	id := got.Identity
	if id.Labels["com.docker.swarm.service.name"] != "dev-qits-ci" || id.Labels["qits.platform.deployments.app-name"] != "qits-ci" ||
		!id.Privileged || id.PidMode != "host" || len(id.Mounts) != 1 || id.Mounts[0] != (Mount{"bind", "/var/run/docker.sock"}) {
		t.Errorf("identity = %+v", id)
	}
}

// An answer whose last field is missing or unreadable is a container nothing is known about.
func TestAnUnreadableIdentityIsEmpty(t *testing.T) {
	for _, tail := range []string{"", "|", "|{", `|{"labels":{"a":"b"},"mounts":7}`} {
		r := answering(t, strings.Repeat("a", 64)+"|true|/x"+tail)
		got, err := r.RequireRunningContainer(context.Background(), "c")
		if err != nil || got.Identity.Labels != nil || got.Identity.Mounts != nil {
			t.Errorf("%q: %+v %v", tail, got, err)
		}
	}
}
