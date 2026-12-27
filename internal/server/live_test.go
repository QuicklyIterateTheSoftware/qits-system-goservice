package server_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/ids"
)

// liveDoor opens GET /system/api/live as bearer and answers its frames as text.
func (s *maintenanceSuite) liveDoor(bearer, query string) <-chan string {
	s.t.Helper()
	ctx, cancel := context.WithCancel(s.t.Context())
	s.t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.env.URL+"/system/api/live"+query, nil)
	req.Header.Set("Authorization", bearer)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "text/event-stream" {
		s.t.Fatalf("the live stream = %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	frames := make(chan string, 1000)
	go func() {
		defer close(frames)
		defer res.Body.Close()
		lines := bufio.NewScanner(res.Body)
		lines.Buffer(nil, 1<<20)
		for lines.Scan() {
			if data, ok := strings.CutPrefix(lines.Text(), "data:"); ok {
				frames <- data
			}
		}
	}()
	return frames
}

// liveRows reads the frames up to the first that has the text stop, and answers the rows' ids.
func liveRows(t *testing.T, frames <-chan string, stop string) (rows map[string]json.RawMessage) {
	t.Helper()
	rows = map[string]json.RawMessage{}
	deadline := time.After(10 * time.Second)
	for {
		select {
		case text, open := <-frames:
			if !open {
				t.Fatalf("the stream ended before %s", stop)
			}
			var f struct {
				ID  string
				Row json.RawMessage
			}
			if err := json.Unmarshal([]byte(text), &f); err != nil {
				t.Fatalf("frame %s: %v", text, err)
			}
			if f.ID != "" {
				rows[f.ID] = f.Row
			}
			if strings.Contains(text, stop) {
				return rows
			}
		case <-deadline:
			t.Fatalf("no frame with %s", stop)
		}
	}
}

// The live stream shows each caller the leases that listLeases shows it, by the same filters.
func TestTheLiveStreamShowsWhatListLeasesShows(t *testing.T) {
	s := connectedLab(t)
	s.sql(`update target set max_desk = 0, max_workspace = 0 where id = $1`, s.lab) // an asked lease stays QUEUED
	release := "Bearer " + s.env.Idp.MintSub(t, "dev-qits-release", "qits:system")
	agent := "Bearer " + s.env.Idp.MintSub(t, "dyn-agent", "qits:agent")
	id := s.releaseOnLab("rel-live")
	status, obj, _ := s.call(mtWorkspaceBearer, "POST", "/system/api/leases",
		`{"slotType":"WORKSPACE","ownerRef":"17","spec":{"image":"`+mtWorkspaceImage+`","user":"1000","project":"p-1","env":{"QITS_TOKEN":"t-hidden"}}}`)
	s.expect(status, 201, obj)
	workspace := pstr(obj, "id")

	const ready = `"kind":"ready"`
	for _, c := range []struct {
		who, bearer, query string
	}{
		{"its owner", release, ""},
		{"its owner, who asks for another's", release, "?ownerApp=qits-workspaces-goservice"},
		{"its owner, who asks for the other type", release, "?slotType=WORKSPACE"},
		{"the other owner", mtWorkspaceBearer, "?targetId=lab"},
		{"an operator", s.alice, ""},
		{"an agent", agent, ""},
		{"an agent, by owner", agent, "?ownerApp=qits-release"},
		{"an agent, by type", agent, "?slotType=workspace"},
		{"an agent, by target", agent, "?targetId=lab"},
		{"an agent, by an unknown target's id", agent, "?targetId=" + ids.New().String()},
	} {
		_, _, listed := s.call(c.bearer, "GET", "/system/api/leases"+c.query, "")
		rows := liveRows(t, s.liveDoor(c.bearer, c.query), ready)
		if len(rows) != len(listed) {
			t.Errorf("%s: %d leases live, %d listed", c.who, len(rows), len(listed))
		}
		for _, l := range listed {
			var row map[string]any
			_ = json.Unmarshal(rows[pstr(l, "id")], &row)
			want, _ := json.Marshal(l)
			if got, _ := json.Marshal(row); string(got) != string(want) {
				t.Errorf("%s: the row is\n%s, listed is\n%s", c.who, got, want)
			}
			if strings.Contains(string(rows[pstr(l, "id")]), "t-hidden") {
				t.Errorf("%s: an env value reached the stream", c.who)
			}
		}
	}

	// A change reaches the owner and the agent, and no other owner.
	own, other, all := s.liveDoor(release, ""), s.liveDoor(mtWorkspaceBearer, "?ownerApp=qits-release&slotType=RELEASE"), s.liveDoor(agent, "")
	for _, frames := range []<-chan string{own, other, all} {
		liveRows(t, frames, ready)
	}
	status, obj, _ = s.call(release, "DELETE", "/system/api/leases/"+id, "")
	s.expect(status, 200, obj)
	liveRows(t, own, `"state":"ENDING"`)
	liveRows(t, all, `"state":"ENDING"`)
	status, obj, _ = s.call(mtWorkspaceBearer, "DELETE", "/system/api/leases/"+workspace, "")
	s.expect(status, 200, obj)
	if rows := liveRows(t, all, `"state":"ENDED"`); rows[workspace] == nil {
		t.Errorf("the agent was told %v, not the workspace's end", rows)
	}
	time.Sleep(300 * time.Millisecond)
	if n := len(other); n != 0 {
		t.Errorf("another owner got %d frames: %s", n, <-other)
	}

	for query, want := range map[string]int{"?slotType=NOPE": 400, "?targetId=nowhere": 404} {
		if st, _, _ := s.call(agent, "GET", "/system/api/live"+query, ""); st != want {
			t.Errorf("%s = %d, want %d", query, st, want)
		}
	}
	if st, _, _ := s.call("Bearer "+s.env.Idp.MintSub(t, "x", "qits:user"), "GET", "/system/api/live", ""); st != 403 {
		t.Errorf("a caller without a role = %d, want 403", st)
	}
}
