//go:build vmfixture

package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestContactRevisionRecovery(t *testing.T) {
	dir, write, call := startDriveFixture(t, record{"contacts": true})
	args := record{"address": "fixture@example.invalid", "account_identity": fmt.Sprintf("%x", sha256.Sum256([]byte(`["account","fixture-owner"]`)))}
	card := func(id, name string) record {
		body := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + id + "\r\nFN:" + name + "\r\nEND:VCARD\r\n"
		return record{"ID": id, "Cards": []record{{"Data": body, "Type": 0}}}
	}
	var index, rows []record
	for i := 0; i < 100; i++ {
		id := fmt.Sprintf("entry%d", i)
		index = append(index, record{"ID": id, "ModifyTime": 100})
		rows = append(rows, card(id, "Initial"))
	}
	list := func() { write("index0.json", record{"Code": 1000, "Total": 100, "Contacts": index}) }
	list()
	write("bulk0.json", record{"Code": 1000, "Contacts": rows[:50]})
	write("bulk1.json", record{"Code": 1000, "Contacts": rows[50:]})
	var lease string
	check := func(want string) {
		t.Helper()
		r := completeSnapshot(t, call, args)
		next, ok := r["report_lease"].(string)
		if !ok || len(next) != 64 || next == lease || r["unchanged"] != nil {
			t.Fatal("snapshot did not issue a fresh lease")
		}
		lease = next
		items, ok := r["cards"].([]any)
		found := false
		for _, item := range items {
			if body, _ := item.(string); strings.Contains(body, "FN:"+want+"\r\n") {
				found = true
			}
		}
		if !ok || len(items) != 100 || !found {
			t.Fatal("wrong snapshot", want)
		}
	}
	check("Initial")
	first := lease
	// A batch arriving after the old lease must still avoid the provider.
	time.Sleep(5100 * time.Millisecond)
	args["report_lease"] = first
	if r := call("contact_snapshot", args); r["unchanged"] != true || r["report_lease"] != first || r["cards"] != nil || r["account_identity"] != args["account_identity"] {
		t.Fatal("current lease was not confirmed")
	}
	delete(args, "report_lease")
	// A single changed revision or absent revision must fetch the exact ID.
	index[0]["ModifyTime"] = 101
	list()
	write("contact.json", record{"Code": 1000, "Contact": card("entry0", "Changed")})
	check("Changed")
	// The first lease must no longer skip the provider index.
	args["report_lease"] = first
	delete(index[0], "ModifyTime")
	list()
	for _, name := range []string{"First", "Second"} {
		write("contact.json", record{"Code": 1000, "Contact": card("entry0", name)})
		check(name)
	}
	index[0]["ModifyTime"] = 102
	list()
	write("contact.json", record{"Code": 1000, "Contact": card("entry0", "Restored")})
	check("Restored")
	status := dir + "/index0.json.status"
	if err := os.WriteFile(status, []byte("429 1"), 0600); err != nil {
		t.Fatal(err)
	}
	delete(args, "report_lease")
	if r := call("contact_snapshot", args); r["http"] != float64(429) || r["retry_after"] != float64(1) || r["cards"] != nil {
		t.Fatal("throttle lost or stale body")
	}
	if err := os.Remove(status); err != nil {
		t.Fatal(err)
	}
	if r := call("contact_snapshot", args); r["http"] != float64(429) || r["cards"] != nil {
		t.Fatal("owner ignored rate limit after upstream recovered")
	}
	time.Sleep(1050 * time.Millisecond)
	// Identical revisions cannot resurrect pre-failure bodies.
	rows[0] = card("entry0", "Recovered")
	write("bulk0.json", record{"Code": 1000, "Contacts": rows[:50]})
	args["report_lease"] = lease
	check("Recovered")
	delete(args, "report_lease")
	index[1]["ID"] = index[0]["ID"]
	list()
	if r := call("contact_snapshot", args); snapshotReady(r) {
		t.Fatal("duplicate index accepted")
	}
	index[1]["ID"] = "entry1"
	list()
	write("bulk0.json", record{"Code": 1000, "Contacts": []record{card("unknown", "Unknown")}})
	if r := call("contact_snapshot", args); snapshotReady(r) {
		t.Fatal("reused stale records after incomplete scan")
	}
}

func TestDAVCreateThrottle(t *testing.T) {
	dir, write, call := startContactFixture(t, record{"contacts": true, "contact_write": true})
	write("contacts.json", record{"Code": 1000, "Total": 0, "Contacts": []record{}})
	write("contact_create.json", record{"Code": 999, "Error": "private"})
	if err := os.WriteFile(dir+"/contact_create.json.status", []byte("429 47"), 0600); err != nil {
		t.Fatal(err)
	}
	args := record{"address": "fixture@example.invalid", "account_identity": fmt.Sprintf("%x", sha256.Sum256([]byte(`["account","fixture-owner"]`))), "uid": "person", "expected": "", "content": "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:person\r\nFN:Example\r\nTEL:+01000\r\nEND:VCARD\r\n"}
	// Mock capture uses exclusive creation. A replay would return transport failure.
	if r := call("write_contact", args); r["http"] != float64(429) || r["retry_after"] != float64(47) || r["accepted"] != nil || strings.Contains(string(driveJSON(r)), "private") {
		t.Fatal("creation retried or wrong failure", r)
	}
}

// Exercise the real owner with a signed target and a three-page index.
// Export pages are counted across writes AND the following phone refresh.
func TestDAVLargeContactWrites(t *testing.T) {
	t.Setenv("VM_BULK", "1")
	t.Setenv("VM_BULK_CAPTURE", "1")
	dir, write, call := startContactFixture(t, record{"contacts": true, "contact_write": true, "contact_delete": true})
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	args := record{"address": "fixture@example.invalid", "account_identity": digest(`["account","fixture-owner"]`)}
	change := func(uid, expected, body string) record {
		return call("write_contact", record{"address": args["address"], "account_identity": args["account_identity"], "uid": uid, "expected": expected, "content": body})
	}
	read := func(name string) record {
		t.Helper()
		var v record
		if err := json.Unmarshal(fixture[[]byte](t)(os.ReadFile(dir+"/"+name)), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	original := read("contact.json")
	const count = 2979
	var index, rows []record
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("c%d", i+1)
		index = append(index, record{"ID": id, "ModifyTime": 1})
		data := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + id + "\r\nFN:Example\r\nEND:VCARD\r\n"
		rows = append(rows, record{"ID": id, "Cards": []record{{"Data": data, "Type": 0}}})
	}
	rows[0] = original["Contact"].(record)
	list := func() {
		for i := 0; i < len(index); i += 1000 {
			write(fmt.Sprintf("index%d.json", i/1000), record{"Code": 1000, "Total": len(index), "Contacts": index[i:min(i+1000, len(index))]})
		}
	}
	list()
	for i := 0; i < count; i += 50 {
		write(fmt.Sprintf("bulk%d.json", i/50), record{"Code": 1000, "Contacts": rows[i:min(i+50, count)]})
	}
	checkPages := func() {
		t.Helper()
		data := fixture[[]byte](t)(os.ReadFile(dir + "/bulk.pages"))
		if pages := len(strings.Fields(string(data))); pages != 60 {
			t.Fatalf("expected only the initial 60 export pages, got %d", pages)
		}
	}
	first := completeSnapshot(t, call, args)
	checkPages()
	body := first["cards"].([]any)[0].(string)
	edit := strings.Replace(body, "FN:Name c1", "FN:Edited", 1)
	const newCard = "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:new\r\nFN:New\r\nEND:VCARD\r\n"
	// Another client added this UID after preflight. Even a warm write
	// must read the final index page and resolve an unversioned row.
	index = append(index, record{"ID": "other"})
	list()
	write("other.json", record{"Code": 1000, "Contact": record{"ID": "other", "Cards": []record{{"Data": newCard, "Type": 0}}}})
	if r := change("new", "", newCard); r["error"] != "conflict" {
		t.Fatal("missed duplicate", r)
	}
	index = index[:count]
	list()
	// Renew the lease after the conflict so the successful create must retire it.
	lease := completeSnapshot(t, call, args)["report_lease"]
	if lease == nil {
		t.Fatal("missing lease")
	}
	write("contact_create.json", record{"Code": 1001, "Responses": []record{{"Response": record{"Code": 1000, "Contact": record{"ID": "new-id"}}}}})
	if r := change("new", "", newCard); r["accepted"] != true {
		t.Fatal("create", r)
	}
	index = append(index, record{"ID": "new-id", "UpdateTime": 1})
	list()
	write("new-id.json", record{"Code": 1000, "Contact": record{"ID": "new-id", "Cards": read("contact_create.request")["Contacts"].([]any)[0].(record)["Cards"]}})
	args["report_lease"] = lease
	if r := completeSnapshot(t, call, args); r["unchanged"] != nil || len(r["cards"].([]any)) != count+1 || !snapshotHas(r["cards"].([]any), "UID:new") {
		t.Fatal("stale lease after write")
	}
	delete(args, "report_lease")
	checkPages()

	// Same revision, different provider body. The live target must win.
	write("contact.json", record{"Code": 1000, "Contact": record{"ID": "c1", "Cards": []record{{"Type": 0, "Data": edit}}}})
	if r := change("c1", digest(body), edit); r["error"] != "conflict" {
		t.Fatal("stale edit", r)
	}
	write("contact.json", original)
	if r := change("c1", digest(body), edit); r["accepted"] != true {
		t.Fatal("edit", r)
	}
	// Simulate the provider applying the edit within the same timestamp.
	write("contact.json", record{"Code": 1000, "Contact": record{"ID": "c1", "Cards": read("contact_update.request")["Cards"]}})
	current := completeSnapshot(t, call, args)["cards"].([]any)[0].(string)
	if current != edit || current == body {
		t.Fatal("target carried across edit")
	}
	write("contact_delete.json", record{"Code": 1001, "Responses": []record{{"ID": "c1", "Response": record{"Code": 1000}}}})
	if r := change("c1", digest(current), ""); r["accepted"] != true {
		t.Fatal("delete", r)
	}
	index = index[1:]
	list()
	if r := completeSnapshot(t, call, args); len(r["cards"].([]any)) != count || snapshotHas(r["cards"].([]any), "UID:c1\r\n") {
		t.Fatal("stale membership")
	}
	checkPages()
	if err := os.WriteFile(dir+"/index2.json.status", []byte("429 47"), 0600); err != nil {
		t.Fatal(err)
	}
	if r := change("new", "", newCard); r["http"] != float64(429) || r["retry_after"] != float64(47) || r["accepted"] != nil {
		t.Fatal("ignored index throttle", r)
	}
}
