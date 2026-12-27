package server_test

import (
	"testing"
	"time"
)

func TestTheDiskHistoryDoor(t *testing.T) {
	p := aLab(t)
	for ago, free := range map[string]int{"2 hours": 7, "30 hours": 8} {
		p.sql(`insert into target_disk_history (target_id, at, lowest_free_bytes, total_bytes) values ($1, now() - $2::text::interval, $3, 100)`, rtLab, ago, free)
	}
	agent := p.as("an-agent", "qits:agent")
	read := func(query string) []any {
		t.Helper()
		got := p.want(200, agent, "GET", "/system/api/targets/lab/disk-history"+query, "")
		if pstr(got, "name") != "lab" {
			t.Errorf("name = %v", got)
		}
		return pat(got, "points").([]any)
	}
	if day := read(""); len(day) != 1 || pat(day[0], "lowestFreeBytes") != 7.0 || pat(day[0], "totalBytes") != 100.0 {
		t.Errorf("a day = %v", day)
	} else if at, err := time.Parse(time.RFC3339Nano, pstr(day[0], "at")); err != nil || time.Since(at) < time.Hour {
		t.Errorf("at = %v, %v", at, err)
	}
	if all := read("?hours=240"); len(all) != 2 || pat(all[0], "lowestFreeBytes") != 8.0 {
		t.Errorf("ten days, oldest first = %v", all)
	}
	if hour := read("?hours=1"); len(hour) != 0 {
		t.Errorf("an hour = %v", hour)
	}
	for _, bad := range []string{"0", "241", "-1", "a-day"} {
		p.want(400, agent, "GET", "/system/api/targets/lab/disk-history?hours="+bad, "")
	}
	p.want(404, agent, "GET", "/system/api/targets/nowhere/disk-history", "")
}
