package server_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"qits.wohlben.eu/qits-integrations-golib/ids"
)

// SystemApiTest, SwarmListReadsTest, AgentReadAccessTest and TerminalApiTest: every host read and
// terminal door against the fake docker CLI. Nothing is mocked but which program `docker` is.

const (
	portNode      = "iwbwrdui2z0n62kqcjfo1erwh"
	portContainer = "dev-qits-ci.1.k4g0nn1ld7o272jl7fciatg6m"
)

func TestPortSystemApiReads(t *testing.T) {
	p := portStart(t)
	op := p.admin()

	t.Run("the overview is the host, the disk and the swarm in one call", func(t *testing.T) {
		body := p.want(200, op, "GET", "/system/api/overview", "")
		checks(t, body, map[string]any{
			"host.hostname":         "fake-host",
			"host.dockerVersion":    "29.7.2",
			"host.os":               "Fedora Linux 43 (WSL)",
			"host.cpus":             24,
			"host.memoryBytes":      33529409536,
			"usage.imagesBytes":     308300000000,
			"usage.buildCacheBytes": 302500000000,
			"swarm.state":           "active",
			"swarm.nodeId":          portNode,
			"swarm.managers":        1,
		})
	})

	t.Run("the swarm lists are bare arrays", func(t *testing.T) {
		nodes := p.want(200, op, "GET", "/system/api/swarm/nodes", "")
		if plen(nodes, "") != 1 {
			t.Fatalf("nodes = %v, want one", nodes)
		}
		checks(t, nodes, map[string]any{"0.id": portNode, "0.role": "manager", "0.status": "Ready", "0.self": true})

		services := p.want(200, op, "GET", "/system/api/swarm/services", "")
		if plen(services, "") != 2 {
			t.Fatalf("services = %v, want two", services)
		}
		checks(t, services, map[string]any{"0.name": "dev-qits-artifacts", "0.replicas": "1/1"})

		configs := p.want(200, op, "GET", "/system/api/swarm/configs", "")
		checks(t, configs, map[string]any{
			"0.name":      "qits-edge-vhosts",
			"0.createdAt": "2026-08-18T04:31:02.113044212Z",
		})
		if lbl, _ := pat(configs, "0.labels").(map[string]any); lbl["qits.platform.deployments.target"] != "platform" {
			t.Errorf("config labels = %v, want the deployments target label", lbl)
		}
		if d, has := pat(configs, "0").(map[string]any)["data"]; has && d != nil && d != "" {
			t.Errorf("a config list carries data %v; that is the detail door's", d)
		}
	})

	t.Run("a secret names the services that use it and carries no value", func(t *testing.T) {
		_, _, text := p.raw(op, "GET", "/system/api/swarm/secrets", "")
		body := portDecode(text)
		if plen(body, "") != 2 {
			t.Fatalf("secrets = %s, want two", text)
		}
		checks(t, body, map[string]any{
			"0.id":        "x4kq7v2m9p1c8d0w5n3b6e2rt",
			"0.name":      "qits-dns-hetzner-token-2d945672e91b",
			"0.createdAt": "2026-09-21T10:12:44.118302751Z",
			"0.usedBy":    []any{},
			"1.id":        "jvbcnrfhrbn8u9c9c0nfg2rrj",
			"1.name":      "qits-platform-idp-signing-key",
			"1.labels":    map[string]any{},
			"1.usedBy":    []any{"dev-qits-artifacts"},
		})
		if strings.Contains(text, "not-a-real-secret") {
			t.Errorf("an environment VALUE reached the wire: %s", text)
		}
	})

	t.Run("a service detail carries its tasks and no environment values", func(t *testing.T) {
		_, _, text := p.raw(op, "GET", "/system/api/swarm/services/dev-qits-artifacts", "")
		body := portDecode(text)
		checks(t, body, map[string]any{
			"name":              "dev-qits-artifacts",
			"replicas":          "1/1",
			"tasks.0.slot":      1,
			"mounts.0.type":     "volume",
			"mounts.0.source":   "dev-qits-artifacts-store",
			"mounts.0.target":   "/data",
			"mounts.0.readOnly": false,
			"mounts.1.type":     "bind",
			"mounts.1.readOnly": true,
		})
		if plen(body, "tasks") != 2 || !strings.HasPrefix(pstr(body, "tasks.0.state"), "Running") ||
			!strings.Contains(pstr(body, "tasks.1.error"), "No such container") {
			t.Errorf("tasks = %v", pat(body, "tasks"))
		}
		if !strings.Contains(text, "QITS_RESOURCE_DB_PASSWORD") || strings.Contains(text, "not-a-real-secret") {
			t.Errorf("envKeys must name the key and never the value: %s", text)
		}
	})

	t.Run("a service scaled to zero has no tasks and no mounts", func(t *testing.T) {
		body := p.want(200, op, "GET", "/system/api/swarm/services/dev-qits-idle", "")
		checks(t, body, map[string]any{"name": "dev-qits-idle", "replicas": "0/0", "tasks": []any{}, "mounts": []any{}})
	})

	t.Run("configs: detail, by id, empty, binary", func(t *testing.T) {
		checks(t, p.want(200, op, "GET", "/system/api/swarm/configs/qits-edge-vhosts", ""),
			map[string]any{"data": "registry.dev.localhost -> qits-artifacts\n", "binary": false})
		checks(t, p.want(200, op, "GET", "/system/api/swarm/configs/ktnbjxoalbkvbvedmg1urrz8h", ""),
			map[string]any{"id": "ktnbjxoalbkvbvedmg1urrz8h", "name": "qits-edge-vhosts"})
		checks(t, p.want(200, op, "GET", "/system/api/swarm/configs/qits-empty-config", ""),
			map[string]any{"name": "qits-empty-config", "data": "", "binary": false, "labels": map[string]any{}})
		checks(t, p.want(200, op, "GET", "/system/api/swarm/configs/qits-binary-config", ""),
			map[string]any{"data": "", "binary": true})
	})

	t.Run("unknown swarm objects are 404 with docker's words", func(t *testing.T) {
		for _, c := range []struct{ path, msg string }{
			{"/system/api/swarm/services/no-such-service", "no such service: no-such-service"},
			{"/system/api/swarm/configs/no-such-config", "no such config"},
			{"/system/api/swarm/nodes/somebody-elses-node", "no such node"},
			{"/system/api/swarm/nodes/somebody-elses-node/tasks", "no such node: somebody-elses-node"},
		} {
			body := p.want(404, op, "GET", c.path, "")
			if !strings.Contains(pstr(body, "message"), c.msg) {
				t.Errorf("%s: message = %q, want %q", c.path, pstr(body, "message"), c.msg)
			}
		}
	})

	t.Run("a node detail speaks the list's vocabulary and knows it is this node", func(t *testing.T) {
		checks(t, p.want(200, op, "GET", "/system/api/swarm/nodes/"+portNode, ""), map[string]any{
			"status": "Ready", "availability": "Active", "managerStatus": "Leader", "self": true, "labels.zone": "fsn1",
		})
	})

	t.Run("a node's tasks are its history too", func(t *testing.T) {
		body := p.want(200, op, "GET", "/system/api/swarm/nodes/"+portNode+"/tasks", "")
		checks(t, body, map[string]any{
			"0.name": "dev-qits-artifacts.1", "0.slot": 1,
			"1.desiredState": "Shutdown", "1.error": "task: non-zero exit (1)",
		})
	})

	t.Run("the node reads answer for this node and for the alias", func(t *testing.T) {
		for _, node := range []string{portNode, "local"} {
			body := p.want(200, op, "GET", "/system/api/nodes/"+node+"/containers", "")
			if plen(body, "") != 1 {
				t.Fatalf("%s containers = %v, want one running", node, body)
			}
			checks(t, body, map[string]any{"0.name": portContainer, "0.state": "running", "0.status": "Up 4 hours (healthy)"})
		}
		all := p.want(200, op, "GET", "/system/api/nodes/local/containers?all=true", "")
		if plen(all, "") != 2 || pstr(all, "1.state") != "exited" {
			t.Errorf("all=true = %v, want the exited one too", all)
		}
		for _, v := range []string{"", "false", "1", "t", "0", "yes", "%20true", "truex"} {
			if some := p.want(200, op, "GET", "/system/api/nodes/local/containers?all="+v, ""); plen(some, "") != 1 {
				t.Errorf("all=%s = %v, want the running one alone", v, some)
			}
		}
		checks(t, p.want(200, op, "GET", "/system/api/nodes/local/images", ""), map[string]any{
			"0.repository": "registry.dev.localhost:8080/qits/qits-ci", "0.sizeBytes": 325000000,
		})
		checks(t, p.want(200, op, "GET", "/system/api/nodes/local/volumes", ""), map[string]any{"0.name": "qits-shared-m2"})
		checks(t, p.want(200, op, "GET", "/system/api/nodes/local/networks", ""), map[string]any{"0.name": "qits-net"})
	})

	t.Run("a foreign node is a 409 with a code on every node door", func(t *testing.T) {
		for _, sub := range []string{"containers", "containers/" + portContainer, "containers/" + portContainer + "/logs", "images", "volumes", "networks"} {
			body := p.want(409, op, "GET", "/system/api/nodes/someotherwharfnode1234/"+sub, "")
			if pstr(body, "code") != "NODE_REMOTE" || !strings.Contains(pstr(body, "message"), "only the local node") {
				t.Errorf("%s: body = %v, want NODE_REMOTE", sub, body)
			}
		}
	})

	t.Run("a container detail and its logs", func(t *testing.T) {
		_, _, text := p.raw(op, "GET", "/system/api/nodes/local/containers/"+portContainer, "")
		body := portDecode(text)
		checks(t, body, map[string]any{"name": portContainer, "running": true, "health": "healthy", "user": "1001", "networks.0.name": "qits-net"})
		if strings.Contains(text, "not-a-real-secret") {
			t.Errorf("an environment VALUE reached the wire")
		}
		logs := p.want(200, op, "GET", "/system/api/nodes/local/containers/"+portContainer+"/logs?tail=200", "")
		if !strings.Contains(pstr(logs, "text"), "the last line of the log") || pat(logs, "truncated") != false {
			t.Errorf("logs = %v", logs)
		}
		// No tail is the default 200.
		p.want(200, op, "GET", "/system/api/nodes/local/containers/"+portContainer+"/logs", "")
	})

	t.Run("an unknown container is 404 and an implausible reference or tail is 400", func(t *testing.T) {
		if m := pstr(p.want(404, op, "GET", "/system/api/nodes/local/containers/no-such-thing", ""), "message"); !strings.Contains(m, "no such container") {
			t.Errorf("message = %q", m)
		}
		if m := pstr(p.want(404, op, "GET", "/system/api/nodes/local/containers/no-such-thing/logs", ""), "message"); !strings.Contains(m, "no such container") {
			t.Errorf("logs message = %q", m)
		}
		if m := pstr(p.want(400, op, "GET", "/system/api/nodes/local/containers/-f/logs", ""), "message"); !strings.Contains(m, "invalid container reference") {
			t.Errorf("message = %q", m)
		}
		// The Go port clamps a tail past the maximum instead of refusing it; zero is still refused.
		p.want(200, op, "GET", "/system/api/nodes/local/containers/"+portContainer+"/logs?tail=999999", "")
		if m := pstr(p.want(400, op, "GET", "/system/api/nodes/local/containers/"+portContainer+"/logs?tail=0", ""), "message"); !strings.Contains(m, "tail must be positive") {
			t.Errorf("message = %q", m)
		}
		if m := pstr(p.want(400, op, "GET", "/system/api/nodes/local/containers/"+portContainer+"/logs?tail=many", ""), "message"); m != "tail must be an integer" {
			t.Errorf("message = %q", m)
		}
	})
}

func TestPortSwarmListReadsCallSequence(t *testing.T) {
	p := portStart(t)
	op := p.admin()

	t.Run("a secret list is one ls and one inspect over every id", func(t *testing.T) {
		p.clearCalls()
		p.want(200, op, "GET", "/system/api/swarm/secrets", "")
		if p.countCalls("secret ls --format {{.ID}}") != 1 || p.countCalls("secret inspect --format ") != 1 ||
			p.countCalls("x4kq7v2m9p1c8d0w5n3b6e2rt jvbcnrfhrbn8u9c9c0nfg2rrj") != 1 {
			t.Errorf("calls = %v", p.dockerCalls())
		}
	})

	t.Run("an empty list inspects nothing", func(t *testing.T) {
		p.clearCalls()
		p.markerT(t, "no-secrets", "")
		p.markerT(t, "no-configs", "")
		if body := p.want(200, op, "GET", "/system/api/swarm/secrets", ""); plen(body, "") != 0 {
			t.Errorf("secrets = %v, want []", body)
		}
		if body := p.want(200, op, "GET", "/system/api/swarm/configs", ""); plen(body, "") != 0 {
			t.Errorf("configs = %v, want []", body)
		}
		if p.countCalls("secret inspect") != 0 || p.countCalls("config inspect") != 0 || p.countCalls("service ") != 0 {
			t.Errorf("calls = %v, want no inspect and no usage pair", p.dockerCalls())
		}
	})

	for _, kind := range []string{"secret", "config"} {
		t.Run(kind+" removed between the ls and the inspect is read again", func(t *testing.T) {
			p.clearCalls()
			p.markerT(t, "inspect-race-"+kind, "1")
			p.want(200, op, "GET", "/system/api/swarm/"+kind+"s", "")
			if p.countCalls(kind+" ls") != 2 || p.countCalls(kind+" inspect") != 2 {
				t.Errorf("calls = %v, want the pair twice", p.dockerCalls())
			}
		})
		t.Run(kind+" race twice is a 503 carrying docker's words", func(t *testing.T) {
			p.clearCalls()
			p.markerT(t, "inspect-race-"+kind, "2")
			body := p.want(503, op, "GET", "/system/api/swarm/"+kind+"s", "")
			if !strings.Contains(pstr(body, "message"), "no such "+kind) {
				t.Errorf("message = %v", body)
			}
			if p.countCalls(kind+" ls") != 2 || p.countCalls(kind+" inspect") != 2 || p.countCalls("service ") != 0 {
				t.Errorf("calls = %v", p.dockerCalls())
			}
		})
	}

	t.Run("a config list never asks for data", func(t *testing.T) {
		p.clearCalls()
		p.want(200, op, "GET", "/system/api/swarm/configs", "")
		var inspects []string
		for _, c := range p.dockerCalls() {
			if strings.Contains(c, "config inspect") {
				inspects = append(inspects, c)
			}
		}
		if len(inspects) != 1 || strings.Contains(inspects[0], "Spec.Data") {
			t.Errorf("inspects = %v", inspects)
		}
	})
}

func TestPortAgentReadAccess(t *testing.T) {
	p := portStart(t)
	agent := p.as("dyn-workspace-agent", "qits:agent")
	reads := []string{
		"/system/api/overview",
		"/system/api/swarm/nodes", "/system/api/swarm/services", "/system/api/swarm/configs", "/system/api/swarm/secrets",
		"/system/api/swarm/nodes/" + portNode, "/system/api/swarm/nodes/" + portNode + "/tasks",
		"/system/api/swarm/services/dev-qits-artifacts", "/system/api/swarm/configs/qits-edge-vhosts",
		"/system/api/nodes/local/containers", "/system/api/nodes/local/images",
		"/system/api/nodes/local/volumes", "/system/api/nodes/local/networks",
		"/system/api/nodes/local/containers/" + portContainer, "/system/api/nodes/local/containers/" + portContainer + "/logs",
		"/system/api/terminals",
	}
	for _, path := range reads {
		if status, _, body := p.raw(agent, "GET", path, ""); status != 200 {
			t.Errorf("agent GET %s = %d, want 200; %s", path, status, body)
		}
	}
	// Reading an unknown terminal is a 404, not a refusal.
	p.want(404, agent, "GET", "/system/api/terminals/"+ids.New().String(), "")
	// Opening and ending one is not an agent's.
	p.want(403, agent, "POST", "/system/api/terminals", `{"kind":"GLANCES"}`)
	p.want(403, agent, "DELETE", "/system/api/terminals/"+ids.New().String(), "")
	// Nor is attaching: the upgrade is refused before any socket.
	if status, _, _ := p.raw(agent, "GET", "/system/api/terminals/"+ids.New().String(), "",
		"Upgrade", "websocket", "Connection", "Upgrade"); status != 403 {
		t.Errorf("agent terminal upgrade = %d, want 403", status)
	}
	// A delivery desk holds no terminal either.
	p.want(403, p.as("delivery-desk", "qits:agent", "qits:desk"), "POST", "/system/api/terminals", `{"kind":"GLANCES"}`)
	// A role outside the boundary is refused, and no bearer at all is a 401.
	p.want(403, p.as("someone", "qits:reader"), "GET", "/system/api/overview", "")
	p.want(401, "", "GET", "/system/api/overview", "")

	// qits:admin-agent opens and ends a terminal where qits:agent alone may not.
	adminAgent := p.as("the-coordinator", "qits:admin-agent")
	status, body := p.json(adminAgent, "POST", "/system/api/terminals", `{"kind":"GLANCES"}`)
	if status != 200 && status != 201 {
		t.Fatalf("admin-agent open = %d %v", status, body)
	}
	p.want(204, adminAgent, "DELETE", "/system/api/terminals/"+pstr(body, "id"), "")
}

func TestPortTerminalApi(t *testing.T) {
	p := portStart(t)
	op := p.admin()
	endAll := func() {
		for _, row := range p.want(200, op, "GET", "/system/api/terminals", "").([]any) {
			p.want(204, op, "DELETE", "/system/api/terminals/"+pstr(row, "id"), "")
		}
		p.clearCalls()
	}

	t.Run("an exec terminal is created against the resolved container", func(t *testing.T) {
		defer endAll()
		body := p.want(201, op, "POST", "/system/api/terminals", `{"kind":"exec","container":"`+portContainer+`"}`)
		checks(t, body, map[string]any{"kind": "EXEC", "shell": "sh", "container.name": portContainer, "createdBy": "an-operator", "attachedClients": 0})
		if len(pstr(body, "container.id")) != 64 || !strings.HasPrefix(pstr(body, "socketPath"), "/system/api/terminals/") {
			t.Errorf("view = %v", body)
		}
		id := pstr(body, "id")
		if rows := p.want(200, op, "GET", "/system/api/terminals", ""); plen(rows, "") != 1 {
			t.Errorf("list = %v, want one", rows)
		}
		checks(t, p.want(200, op, "GET", "/system/api/terminals/"+id, ""), map[string]any{"id": id})
		for _, c := range p.dockerCalls() {
			if strings.HasPrefix(c, "exec") && strings.Contains(c, portContainer) {
				t.Errorf("the caller's reference reached the exec argv: %s", c)
			}
		}
		eventually(t, "exec -it spawned", func() bool { return p.countCalls("exec -it "+pstr(body, "container.id")) > 0 })
	})

	t.Run("a bash exec terminal keeps its shell", func(t *testing.T) {
		defer endAll()
		checks(t, p.want(201, op, "POST", "/system/api/terminals", `{"kind":"EXEC","container":"`+portContainer+`","shell":"BASH"}`),
			map[string]any{"shell": "bash"})
	})

	t.Run("a glances terminal is found rather than created twice, and ending it removes its container", func(t *testing.T) {
		defer endAll()
		first := p.want(201, op, "POST", "/system/api/terminals", `{"kind":"GLANCES"}`)
		if pat(first, "container") != nil || pstr(first, "kind") != "GLANCES" {
			t.Errorf("glances = %v", first)
		}
		second := p.want(200, op, "POST", "/system/api/terminals", `{"kind":"glances"}`)
		if pstr(first, "id") != pstr(second, "id") {
			t.Errorf("second glances %v is not the first %v", second, first)
		}
		id := pstr(first, "id")
		p.want(204, op, "DELETE", "/system/api/terminals/"+id, "")
		eventually(t, "glances container removed", func() bool { return p.countCalls("rm -f qits-system-glances-"+id[:8]) > 0 })
		p.want(404, op, "GET", "/system/api/terminals/"+id, "")
	})

	t.Run("a bad request is refused before anything is spawned", func(t *testing.T) {
		for _, c := range []struct{ body, msg string }{
			{`{"kind":"NONSENSE"}`, "kind must be GLANCES or EXEC"},
			{`{}`, "kind is required"},
			{`{"kind":"EXEC","container":"` + portContainer + `","shell":"zsh"}`, "shell must be bash or sh"},
			{`{"kind":"EXEC","shell":"sh"}`, "container is required"},
			{`{"kind":"EXEC","container":"-rf"}`, "invalid container reference"},
			{`{"kind":`, "invalid JSON body"},
		} {
			body := p.want(400, op, "POST", "/system/api/terminals", c.body)
			if !strings.Contains(pstr(body, "message"), c.msg) {
				t.Errorf("%s: message = %q, want %q", c.body, pstr(body, "message"), c.msg)
			}
		}
		if rows := p.want(200, op, "GET", "/system/api/terminals", ""); plen(rows, "") != 0 {
			t.Errorf("list = %v, want none", rows)
		}
	})

	t.Run("an unknown container is 404 and a stopped one is 409", func(t *testing.T) {
		if m := pstr(p.want(404, op, "POST", "/system/api/terminals", `{"kind":"EXEC","container":"no-such-thing"}`), "message"); !strings.Contains(m, "no such container") {
			t.Errorf("message = %q", m)
		}
		if m := pstr(p.want(409, op, "POST", "/system/api/terminals", `{"kind":"EXEC","container":"a-stopped-one"}`), "message"); !strings.Contains(m, "is not running") {
			t.Errorf("message = %q", m)
		}
	})

	t.Run("an unknown terminal is a 404 on every verb", func(t *testing.T) {
		p.want(404, op, "GET", "/system/api/terminals/nonsense", "")
		p.want(404, op, "GET", "/system/api/terminals/11111111-2222-3333-4444-555555555555", "")
		p.want(404, op, "DELETE", "/system/api/terminals/nonsense", "")
		p.want(404, op, "DELETE", "/system/api/terminals/11111111-2222-3333-4444-555555555555", "")
	})

	t.Run("qits:system opens a terminal, a stranger reads none", func(t *testing.T) {
		defer endAll()
		p.want(201, p.as("dev-qits-ci", "qits:system"), "POST", "/system/api/terminals", `{"kind":"GLANCES"}`)
		p.want(401, "", "GET", "/system/api/terminals/"+ids.New().String(), "")
	})

	t.Run("the terminal socket refuses a foreign origin and answers a gone terminal", func(t *testing.T) {
		status, _, _ := p.raw(op, "GET", "/system/api/terminals/"+ids.New().String(), "",
			"Upgrade", "websocket", "Connection", "Upgrade", "Origin", "https://evil.example",
			"Sec-WebSocket-Version", "13", "Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		if status != 403 {
			t.Errorf("foreign origin upgrade = %d, want 403", status)
		}
		// An origin under the anchor is admitted, and an unknown id is told it is gone and closed.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		hdr := http.Header{}
		hdr.Set("Authorization", op)
		hdr.Set("Origin", "https://landing.qits.wohlben.eu")
		conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(p.env.URL, "http")+"/system/api/terminals/"+ids.New().String(),
			&websocket.DialOptions{HTTPHeader: hdr})
		if err != nil {
			t.Fatalf("anchored origin dial: %v", err)
		}
		defer conn.CloseNow()
		_, msg, err := conn.Read(ctx)
		if err != nil || !strings.Contains(string(msg), "no longer running") {
			t.Errorf("first frame = %q, %v; want the terminal is no longer running", msg, err)
		}
	})
}
