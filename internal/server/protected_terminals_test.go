package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const (
	idpContainer = "dev-qits-idp-goservice.1.nt9u4851jeomwy7uh344is1z5"
	idpID        = "1d9000000000000000000000000000000000000000000000000000000000abcd"
)

// container makes the fake docker answer for one more running container, under each of refs.
func (p *portEnv) container(t *testing.T, id, name, identity string, refs ...string) {
	for _, ref := range append(refs, name) {
		p.markerT(t, "container-"+ref, id+"|true|/"+name+"|"+identity+"\n")
	}
}

func (p *portEnv) dialTerminal(t *testing.T, bearer, id string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return websocket.Dial(ctx, "ws"+strings.TrimPrefix(p.env.URL, "http")+"/system/api/terminals/"+id,
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {bearer}}})
}

func execBody(ref string) string { return `{"kind":"EXEC","container":"` + ref + `"}` }

// qits-5540: an admin agent and the desk get no shell where the identities are, and people keep theirs.
func TestProtectedTerminals(t *testing.T) {
	p := portStart(t)
	labels := func(app string) string {
		return `{"labels":{"com.docker.swarm.service.name":"dev-` + app + `","qits.platform.deployments.app-name":"` + app + `"},"mounts":null,"privileged":false,"pidMode":""}`
	}
	p.container(t, idpID, idpContainer, labels("qits-idp-goservice"), idpID, idpID[:12], idpID[:20])
	p.container(t, strings.Repeat("d", 64), "dev-qits-oci-postgresql-private.1.jvis", labels("qits-oci-postgresql-private"))
	p.container(t, strings.Repeat("e", 64), "dev-qits-deployments-goservice.1.v9wi", labels("qits-deployments-goservice"))
	p.container(t, strings.Repeat("f", 64), "qits-system-glances-0123abcd", `{"labels":{"qits.system.owner":"x"},"mounts":[{"Type":"bind","Source":"/var/run/docker.sock"}],"privileged":false,"pidMode":"host"}`)
	p.container(t, strings.Repeat("a", 64), "qits-pgprov-0011", `{"labels":{},"mounts":[],"privileged":false,"pidMode":""}`)
	p.container(t, strings.Repeat("b", 64), "looks-like-nothing", `not json`)

	person := p.admin()
	agents := map[string]string{
		"an admin agent":                       "Bearer " + p.env.Idp.MintCommissioned(t, "dyn-workspace-admin-1", "workspace-admin", "qits:agent", "qits:admin-agent"),
		"the desk":                             "Bearer " + p.env.Idp.MintCommissioned(t, "tok-desk-delivery-1", "desk-delivery", "qits:agent", "qits:desk", "qits:desk-admin"),
		"an admin agent without its kind":      p.as("the-coordinator", "qits:admin-agent"),
		"an agent that has the admin role too": "Bearer " + p.env.Idp.MintCommissioned(t, "x", "workspace-admin", "qits:admin", "qits:admin-agent"),
		"a commissioned client with admin":     p.as("dyn-x", "qits:admin"),
		"a commissioned token with admin":      p.as("tok-x", "qits:admin"),
		"an agent with qits:system":            p.as("x", "qits:system", "qits:desk-admin"),
	}
	protected := []string{idpContainer, idpID, idpID[:12], idpID[:20], "dev-qits-oci-postgresql-private.1.jvis",
		"dev-qits-deployments-goservice.1.v9wi", "qits-system-glances-0123abcd", "qits-pgprov-0011", "looks-like-nothing"}

	end := func(body any) { p.want(204, person, "DELETE", "/system/api/terminals/"+pstr(body, "id"), "") }
	for who, bearer := range agents {
		t.Run(who+" opens none", func(t *testing.T) {
			p.clearCalls()
			for _, ref := range protected {
				status, body := p.json(bearer, "POST", "/system/api/terminals", execBody(ref))
				if m := pstr(body, "message"); status != 403 || !strings.Contains(m, "protected because") || !strings.Contains(m, "a person with the admin role") {
					t.Errorf("open %s = %d %q", ref, status, m)
				}
			}
			if n := p.countCalls("exec -it " + idpID); n != 0 {
				t.Errorf("%d execs were started in the idp", n)
			}
			end(p.want(201, bearer, "POST", "/system/api/terminals", execBody(portContainer)))
		})
	}

	t.Run("a person opens all, whatever roles are beside the admin's", func(t *testing.T) {
		for _, bearer := range []string{person, p.as("0b0e7b1c-0000-4000-8000-000000000001", "qits:admin", "qits:admin-agent", "qits:desk-admin")} {
			for _, ref := range append(protected, portContainer) {
				end(p.want(201, bearer, "POST", "/system/api/terminals", execBody(ref)))
			}
		}
	})

	t.Run("nobody but a person attaches to the terminal a person opened there", func(t *testing.T) {
		body := p.want(201, person, "POST", "/system/api/terminals", execBody(idpContainer))
		defer end(body)
		for who, bearer := range agents {
			conn, resp, err := p.dialTerminal(t, bearer, pstr(body, "id"))
			if err == nil {
				conn.CloseNow()
				t.Errorf("%s attached", who)
				continue
			}
			var refusal struct{ Message string }
			if resp == nil || resp.StatusCode != 403 || json.NewDecoder(resp.Body).Decode(&refusal) != nil || !strings.Contains(refusal.Message, "qits-idp") {
				t.Errorf("%s: %v, %q", who, err, refusal.Message)
			}
		}
		p.terminalAnswers(t, person, pstr(body, "id"))
	})

	t.Run("a service that opened one there hands it to no agent", func(t *testing.T) {
		body := p.want(201, p.as("dev-qits-ci", "qits:system"), "POST", "/system/api/terminals", execBody(idpID))
		defer end(body)
		if conn, resp, err := p.dialTerminal(t, agents["the desk"], pstr(body, "id")); err == nil || resp == nil || resp.StatusCode != 403 {
			if conn != nil {
				conn.CloseNow()
			}
			t.Errorf("attach = %v", err)
		}
	})

	t.Run("agents still attach to and type in every other terminal", func(t *testing.T) {
		body := p.want(201, person, "POST", "/system/api/terminals", execBody(portContainer))
		defer end(body)
		p.terminalAnswers(t, agents["an admin agent"], pstr(body, "id"))
		p.terminalAnswers(t, agents["the desk"], pstr(body, "id"))
		end(p.want(201, agents["the desk"], "POST", "/system/api/terminals", `{"kind":"GLANCES"}`))
	})

	t.Run("the container that was judged is the one that is entered", func(t *testing.T) {
		p.clearCalls()
		body := p.want(201, person, "POST", "/system/api/terminals", execBody(idpID[:12]))
		defer end(body)
		eventually(t, "the exec names the full id", func() bool { return p.countCalls("exec -it "+idpID+" sh") > 0 })
		if n := p.countCalls("container inspect"); n != 1 {
			t.Errorf("%d inspects, want the id and the identity from one", n)
		}
	})
}

// terminalAnswers types a line and waits for its echo.
func (p *portEnv) terminalAnswers(t *testing.T, bearer, id string) {
	t.Helper()
	conn, _, err := p.dialTerminal(t, bearer, id)
	if err != nil {
		t.Errorf("dial: %v", err)
		return
	}
	defer conn.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"data","data":"hello\n"}`)); err != nil {
		t.Error(err)
	}
	for got := ""; !strings.Contains(got, "echo:hello"); {
		_, msg, err := conn.Read(ctx)
		if err != nil {
			t.Errorf("no echo after %q: %v", got, err)
			return
		}
		got += string(msg)
	}
}
