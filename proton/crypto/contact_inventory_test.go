//go:build vmfixture

package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestBulkContacts(t *testing.T) {
	_, write, call := startDriveFixture(t, record{"contacts": true})
	pin := fmt.Sprintf("%x", sha256.Sum256([]byte("[\"account\",\"fixture-owner\"]")))
	args := record{"address": "fixture@example.invalid", "account_identity": pin}
	const count = 2969
	var index, export []record
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("c%04d", i)
		index = append(index, record{"ID": id})
		body := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + id + "\r\nFN:Example\r\nTEL:tel:+15550100\r\nEND:VCARD\r\n"
		row := record{"ID": id, "Cards": []record{{"Data": body, "Type": 0}}}
		if i == 0 {
			write("contact.json", record{"Code": 1000, "Contact": row})
		} else {
			export = append(export, row)
		}
	}
	for i := 0; i < count; i += 500 {
		write(fmt.Sprintf("index%d.json", i/500), record{"Code": 1000, "Total": count, "Contacts": index[i:min(i+500, count)]})
	}
	for i, j := 0, len(export)-1; i < j; i, j = i+1, j-1 {
		export[i], export[j] = export[j], export[i]
	}
	export = append(export, export[0])
	for i := 0; i < len(export); i += 50 {
		write(fmt.Sprintf("bulk%d.json", i/50), record{"Code": 1000, "Contacts": export[i:min(i+50, len(export))]})
	}
	result := completeSnapshot(t, call, args)
	items := result["cards"].([]any)
	if len(items) != count || !strings.Contains(items[0].(string), "UID:c0000") || !strings.Contains(items[count-1].(string), "UID:c2968") {
		t.Fatal("wrong inventory order")
	}
	write("bulk0.json", record{"Code": 1000, "Contacts": []record{export[0], {"ID": export[0]["ID"], "Cards": export[1]["Cards"]}}})
	if r := call("contact_snapshot", args); snapshotReady(r) {
		t.Fatal("accepted conflicting export")
	}
	write("index1.json", record{"Code": 1000, "Total": count + 1, "Contacts": index[500:1000]})
	if r := call("contact_snapshot", args); snapshotReady(r) {
		t.Fatal("accepted changing index")
	}
}

func TestContactScanResume(t *testing.T) {
	t.Setenv("VM_CONTACT_SCAN_NS", "500000000")
	t.Setenv("VM_EXPORT_DELAY_MS", "40")
	t.Setenv("VM_BULK_CAPTURE", "1")
	dir, write, call := startDriveFixture(t, record{"contacts": true})
	pin := fmt.Sprintf("%x", sha256.Sum256([]byte("[\"account\",\"fixture-owner\"]")))
	args := record{"address": "fixture@example.invalid", "account_identity": pin}
	const count = 1100
	var index, export []record
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("c%04d", i)
		index = append(index, record{"ID": id, "ModifyTime": 100})
		body := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + id + "\r\nFN:Example\r\nTEL:tel:+15550100\r\nEND:VCARD\r\n"
		export = append(export, record{"ID": id, "Cards": []record{{"Data": body, "Type": 0}}})
	}
	for i := 0; i < count; i += 500 {
		write(fmt.Sprintf("index%d.json", i/500), record{"Code": 1000, "Total": count, "Contacts": index[i:min(i+500, count)]})
	}
	for i := 0; i < len(export); i += 50 {
		write(fmt.Sprintf("bulk%d.json", i/50), record{"Code": 1000, "Contacts": export[i:min(i+50, len(export))]})
	}
	first := call("contact_snapshot", args)
	if first["complete"] != false && first["contact_error"] != "ReadTimeout" {
		t.Fatal("large export finished inside the simulated deadline", first)
	}
	page, _ := first["page"].(float64)
	pages, _ := first["pages"].(float64)
	if page < 1 || pages != 22 {
		t.Fatal("timeout omitted export page progress", first)
	}
	readPages := func() []int {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, "bulk.pages"))
		if err != nil {
			t.Fatal(err)
		}
		var out []int
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			n, err := strconv.Atoi(line)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, n)
		}
		return out
	}
	before := readPages()
	if len(before) == 0 || before[0] != 0 {
		t.Fatal("first scan did not start at export page 0", before)
	}
	var result record
	for attempt := 0; attempt < 20; attempt++ {
		result = call("contact_snapshot", args)
		if snapshotReady(result) {
			break
		}
		if result["complete"] != false && result["contact_error"] != "ReadTimeout" {
			t.Fatal("resume failed", result)
		}
	}
	items, _ := result["cards"].([]any)
	if !snapshotReady(result) || len(items) != count || !strings.Contains(items[0].(string), "UID:c0000") || !strings.Contains(items[count-1].(string), "UID:c1099") {
		t.Fatal("resumed inventory never reached a complete snapshot", result)
	}
	after := readPages()
	if len(after) <= len(before) {
		t.Fatal("retry did not continue the export", before, after)
	}
	if after[len(before)] == 0 {
		t.Fatal("retry restarted export from page 0", before, after)
	}
	if after[len(before)] != before[len(before)-1]+1 && after[len(before)] != before[len(before)-1] {
		t.Fatal("retry skipped or rewound export pages", before, after)
	}
}

func TestContactScanRevisionResume(t *testing.T) {
	t.Setenv("VM_CONTACT_SCAN_NS", "500000000")
	t.Setenv("VM_EXPORT_DELAY_MS", "40")
	dir, write, call := startDriveFixture(t, record{"contacts": true})
	pin := fmt.Sprintf("%x", sha256.Sum256([]byte("[\"account\",\"fixture-owner\"]")))
	args := record{"address": "fixture@example.invalid", "account_identity": pin}
	const count = 1100
	card := func(id, name string) record {
		body := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + id + "\r\nFN:" + name + "\r\nEND:VCARD\r\n"
		return record{"ID": id, "Cards": []record{{"Data": body, "Type": 0}}}
	}
	var index, export []record
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("c%04d", i)
		index = append(index, record{"ID": id, "ModifyTime": 100})
		export = append(export, card(id, "Initial"))
	}
	list := func() {
		for i := 0; i < count; i += 500 {
			write(fmt.Sprintf("index%d.json", i/500), record{"Code": 1000, "Total": count, "Contacts": index[i:min(i+500, count)]})
		}
	}
	list()
	for i := 0; i < len(export); i += 50 {
		write(fmt.Sprintf("bulk%d.json", i/50), record{"Code": 1000, "Contacts": export[i:min(i+50, len(export))]})
	}
	write("c0000.json", record{"Code": 1000, "Contact": card("c0000", "Initial")})
	first := call("contact_snapshot", args)
	if first["complete"] != false && first["contact_error"] != "ReadTimeout" {
		t.Fatal("large export finished inside the simulated deadline", first)
	}
	index[0]["ModifyTime"] = 101
	list()
	export[0] = card("c0000", "Changed")
	write("bulk0.json", record{"Code": 1000, "Contacts": export[:50]})
	write("c0000.json", record{"Code": 1000, "Contact": card("c0000", "Changed")})
	var result record
	for attempt := 0; attempt < 20; attempt++ {
		result = call("contact_snapshot", args)
		if snapshotReady(result) {
			break
		}
		if result["complete"] != false && result["contact_error"] != "ReadTimeout" {
			t.Fatal("revision resume failed", result)
		}
	}
	items, _ := result["cards"].([]any)
	if !snapshotReady(result) || len(items) != count || !strings.Contains(items[0].(string), "FN:Changed\r\n") {
		t.Fatal("resumed snapshot kept a stale contact body", result)
	}
	_ = dir
}

func TestContactScanNonBulkResume(t *testing.T) {
	t.Setenv("VM_CONTACT_SCAN_NS", "500000000")
	t.Setenv("VM_EXPORT_DELAY_MS", "40")
	dir, write, call := startDriveFixture(t, record{"contacts": true})
	pin := fmt.Sprintf("%x", sha256.Sum256([]byte("[\"account\",\"fixture-owner\"]")))
	args := record{"address": "fixture@example.invalid", "account_identity": pin}
	const count = 40
	var index []record
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("n%02d", i)
		index = append(index, record{"ID": id, "ModifyTime": 100})
		body := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + id + "\r\nFN:Example\r\nEND:VCARD\r\n"
		write(id+".json", record{"Code": 1000, "Contact": record{"ID": id, "Cards": []record{{"Data": body, "Type": 0}}}})
	}
	write("index0.json", record{"Code": 1000, "Total": count, "Contacts": index})
	first := call("contact_snapshot", args)
	if first["complete"] != false && first["contact_error"] != "ReadTimeout" {
		t.Fatal("non-bulk scan finished inside the simulated deadline", first)
	}
	var result record
	for attempt := 0; attempt < 20; attempt++ {
		result = call("contact_snapshot", args)
		if snapshotReady(result) {
			break
		}
		if result["complete"] != false && result["contact_error"] != "ReadTimeout" {
			t.Fatal("non-bulk resume failed", result)
		}
	}
	items, _ := result["cards"].([]any)
	if !snapshotReady(result) || len(items) != count || !strings.Contains(items[0].(string), "UID:n00") {
		t.Fatal("non-bulk inventory never reached a complete snapshot", result)
	}
	_ = dir
}

func TestContactScanNonBulkRevisionResume(t *testing.T) {
	t.Setenv("VM_CONTACT_SCAN_NS", "500000000")
	t.Setenv("VM_EXPORT_DELAY_MS", "40")
	_, write, call := startDriveFixture(t, record{"contacts": true})
	pin := fmt.Sprintf("%x", sha256.Sum256([]byte("[\"account\",\"fixture-owner\"]")))
	args := record{"address": "fixture@example.invalid", "account_identity": pin}
	const count = 40
	var index []record
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("n%02d", i)
		index = append(index, record{"ID": id, "ModifyTime": 100})
		body := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + id + "\r\nFN:Initial\r\nEND:VCARD\r\n"
		write(id+".json", record{"Code": 1000, "Contact": record{"ID": id, "Cards": []record{{"Data": body, "Type": 0}}}})
	}
	write("index0.json", record{"Code": 1000, "Total": count, "Contacts": index})
	first := call("contact_snapshot", args)
	if first["complete"] != false && first["contact_error"] != "ReadTimeout" {
		t.Fatal("non-bulk scan finished inside the simulated deadline", first)
	}
	index[0]["ModifyTime"] = 101
	write("index0.json", record{"Code": 1000, "Total": count, "Contacts": index})
	changed := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:n00\r\nFN:Changed\r\nEND:VCARD\r\n"
	write("n00.json", record{"Code": 1000, "Contact": record{"ID": "n00", "Cards": []record{{"Data": changed, "Type": 0}}}})
	var result record
	for attempt := 0; attempt < 20; attempt++ {
		result = call("contact_snapshot", args)
		if snapshotReady(result) {
			break
		}
		if result["complete"] != false && result["contact_error"] != "ReadTimeout" {
			t.Fatal("non-bulk revision resume failed", result)
		}
	}
	items, _ := result["cards"].([]any)
	if !snapshotReady(result) || len(items) != count || !strings.Contains(items[0].(string), "FN:Changed\r\n") {
		t.Fatal("non-bulk retry kept a stale contact body", result)
	}
}

func snapshotReady(result record) bool {
	return result["cards"] != nil && result["complete"] != false
}

func completeSnapshot(t *testing.T, call func(string, record) record, args record) record {
	t.Helper()
	var result record
	for attempt := 0; attempt < 80; attempt++ {
		result = call("contact_snapshot", args)
		if snapshotReady(result) {
			return result
		}
		if result["complete"] != false && result["contact_error"] != "ReadTimeout" {
			t.Fatal("snapshot failed", result)
		}
	}
	t.Fatal("snapshot never completed", result)
	return result
}
