//go:build vmfixture

package main

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func TestCalendarExport(t *testing.T) {
	_, write, call := startDriveFixture(t, record{"calendar_id": "phone2"})
	pin := fmt.Sprintf("%x", sha256.Sum256([]byte(`["calendar","fixture-owner","phone2"]`)))
	get := func() record {
		return call("bound_calendar", record{"action": "phone_export", "identity": pin, "fields": record{}})
	}
	write("phone2_count.json", record{"Code": 1000, "Total": 0})
	write("phone2_ids.json", record{"Code": 1000, "IDs": []string{}})
	if got := get(); got["complete"] != true {
		t.Fatal("empty", got)
	}
	keys := []string{}
	for i := 1; i <= 101; i++ {
		key := fmt.Sprintf("phone_event_%d", i)
		keys = append(keys, key)
		body := strings.Join([]string{"BEGIN:VCALENDAR", "VERSION:2.0", "BEGIN:VEVENT", "UID:" + key, "DTSTART:20261224T100000Z", "DTEND:20261224T110000Z", "SUMMARY:Example", "END:VEVENT", "END:VCALENDAR", ""}, "\r\n")
		write(fmt.Sprintf("phone2_event_%d.json", i), record{"Code": 1000, "Event": record{"ID": key, "CalendarID": "phone2", "SharedEvents": []record{{"Type": 0, "Data": body}}}})
	}
	write("phone2_count.json", record{"Code": 1000, "Total": 513})
	if got := get(); got["fault"] != "calendar_limit" {
		t.Fatal("accepted oversize", got)
	}
	write("phone2_latest.json", record{"Code": 1000, "CalendarModelEventID": "stable"})
	write("phone2_count.json", record{"Code": 1000, "Total": 101})
	write("phone2_ids.json", record{"Code": 1000, "IDs": keys[:100]})
	write("phone2_ids_2.json", record{"Code": 1000, "IDs": keys[:1]})
	if got := get(); got["fault"] != "calendar_ids" {
		t.Fatal("accepted duplicate", got)
	}
	write("phone2_ids_2.json", record{"Code": 1000, "IDs": keys[100:]})
	for i := 1; i <= 25; i++ {
		if got := get(); got["complete"] != false || got["step"] != float64(i*4) || got["items"] != nil {
			t.Fatalf("partial %d %.120s", i, driveJSON(got))
		}
	}
	if got := get(); got["complete"] != true || len(got["items"].([]any)) != 101 {
		t.Fatalf("missing events %.120s", driveJSON(got))
	}
	if got := get(); got["complete"] != true {
		t.Fatal("cursor should allow reuse")
	}
	write("phone2_latest.json", record{"Code": 1000, "CalendarModelEventID": "changed"})
	if got := get(); got["complete"] != false || got["step"] != float64(4) {
		t.Fatal("stale cursor reused")
	}
}
