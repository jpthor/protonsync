//go:build vmfixture

package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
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
	for i := 0; i < count; i += 1000 {
		write(fmt.Sprintf("index%d.json", i/1000), record{"Code": 1000, "Total": count, "Contacts": index[i:min(i+1000, count)]})
	}
	for i, j := 0, len(export)-1; i < j; i, j = i+1, j-1 {
		export[i], export[j] = export[j], export[i]
	}
	export = append(export, export[0])
	for i := 0; i < len(export); i += 50 {
		write(fmt.Sprintf("bulk%d.json", i/50), record{"Code": 1000, "Contacts": export[i:min(i+50, len(export))]})
	}
	batches := 0
	result := completeSnapshot(t, func(op string, req record) record {
		batches++
		r := call(op, req)
		if batches < 3 && (r["complete"] != false || r["next"] != float64(batches*1000)) {
			t.Fatal("expected 1,000 contacts in each full local batch", batches, r["next"])
		}
		return r
	}, args)
	if batches != 3 {
		t.Fatal("unexpected number of local batches", batches)
	}
	items := result["cards"].([]any)
	if len(items) != count || !snapshotHas(items, "UID:c0000") || !snapshotHas(items, "UID:c2968") {
		t.Fatal("wrong inventory order")
	}
	write("bulk0.json", record{"Code": 1000, "Contacts": []record{export[0], {"ID": export[0]["ID"], "Cards": export[1]["Cards"]}}})
	if r := call("contact_snapshot", args); snapshotReady(r) {
		t.Fatal("accepted conflicting export")
	}
	write("index1.json", record{"Code": 1000, "Total": count + 1, "Contacts": index[1000:2000]})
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
	// Export order is independent of membership order, including the final page.
	for i, j := 0, len(export)-1; i < j; i, j = i+1, j-1 {
		export[i], export[j] = export[j], export[i]
	}
	for i := 0; i < count; i += 1000 {
		write(fmt.Sprintf("index%d.json", i/1000), record{"Code": 1000, "Total": count, "Contacts": index[i:min(i+1000, count)]})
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
	result := completeSnapshot(t, call, args)
	items, _ := result["cards"].([]any)
	if !snapshotReady(result) || len(items) != count || !snapshotHas(items, "UID:c0000") || !snapshotHas(items, "UID:c1099") {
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
		for i := 0; i < count; i += 1000 {
			write(fmt.Sprintf("index%d.json", i/1000), record{"Code": 1000, "Total": count, "Contacts": index[i:min(i+1000, count)]})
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
	result := completeSnapshot(t, call, args)
	items, _ := result["cards"].([]any)
	if !snapshotReady(result) || len(items) != count || !snapshotHas(items, "FN:Changed\r\n") {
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
	result := completeSnapshot(t, call, args)
	items, _ := result["cards"].([]any)
	if !snapshotReady(result) || len(items) != count || !snapshotHas(items, "UID:n00") {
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
	result := completeSnapshot(t, call, args)
	items, _ := result["cards"].([]any)
	if !snapshotReady(result) || len(items) != count || !snapshotHas(items, "FN:Changed\r\n") {
		t.Fatal("non-bulk retry kept a stale contact body", result)
	}
}

func snapshotReady(result record) bool {
	return result["cards"] != nil && result["complete"] != false
}

func snapshotHas(items []any, needle string) bool {
	for _, item := range items {
		body, _ := item.(string)
		if strings.Contains(body, needle) {
			return true
		}
	}
	return false
}

func snapshotUID(body string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, "UID:") {
			return strings.TrimPrefix(line, "UID:")
		}
	}
	return body
}

func completeSnapshot(t *testing.T, call func(string, record) record, args record) record {
	t.Helper()
	merged := map[string]string{}
	order := []string{}
	offset := 0
	req := record{}
	for key, value := range args {
		req[key] = value
	}
	var result record
	for attempt := 0; attempt < 2000; attempt++ {
		req["offset"] = offset
		result = call("contact_snapshot", req)
		if cards, ok := result["cards"].([]any); ok {
			for _, item := range cards {
				body, _ := item.(string)
				uid := snapshotUID(body)
				if _, seen := merged[uid]; !seen {
					order = append(order, uid)
				}
				merged[uid] = body
			}
		}
		if snapshotReady(result) {
			cards := make([]any, 0, len(order))
			for _, uid := range order {
				cards = append(cards, merged[uid])
			}
			result["cards"] = cards
			return result
		}
		if result["complete"] != false && result["contact_error"] != "ReadTimeout" {
			t.Fatal("snapshot failed", result)
		}
		if next, ok := result["next"].(float64); ok {
			offset = int(next)
		}
	}
	t.Fatal("snapshot never completed", result)
	return result
}

func TestLargeContactSnapshotBatches(t *testing.T) {
	_, write, call := startDriveFixture(t, record{"contacts": true})
	pin := fmt.Sprintf("%x", sha256.Sum256([]byte("[\"account\",\"fixture-owner\"]")))
	args := record{"address": "fixture@example.invalid", "account_identity": pin}
	const count = 3200
	pad := strings.Repeat("N", 1800)
	var index, export []record
	total := 0
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("c%04d", i)
		index = append(index, record{"ID": id, "ModifyTime": 100})
		body := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + id + "\r\nFN:Example\r\nNOTE:" + pad + "\r\nEND:VCARD\r\n"
		total += len(body)
		export = append(export, record{"ID": id, "Cards": []record{{"Data": body, "Type": 0}}})
	}
	if total <= 5*1024*1024 {
		t.Fatal("fixture did not exceed 5 MiB", total)
	}
	for i := 0; i < count; i += 1000 {
		write(fmt.Sprintf("index%d.json", i/1000), record{"Code": 1000, "Total": count, "Contacts": index[i:min(i+1000, count)]})
	}
	for i := 0; i < len(export); i += 50 {
		write(fmt.Sprintf("bulk%d.json", i/50), record{"Code": 1000, "Contacts": export[i:min(i+50, len(export))]})
	}
	first := call("contact_snapshot", record{"address": args["address"], "account_identity": pin, "offset": 0})
	cards, _ := first["cards"].([]any)
	size := 0
	for _, c := range cards {
		size += len(c.(string))
	}
	if first["complete"] != false || len(cards) <= 50 || len(cards) > 1000 || size > 1<<20 {
		t.Fatal("large snapshot did not return a bounded batch", len(cards), size)
	}
	delivery, ok := first["delivery"].(string)
	if !ok || len(delivery) != 64 {
		t.Fatal("complete sliced export missing delivery binding")
	}
	next := record{"address": args["address"], "account_identity": pin, "offset": first["next"], "delivery": delivery}
	if page := call("contact_snapshot", next); page["delivery"] != delivery || page["offset"] != first["next"] {
		t.Fatal("failed continuation")
	}
	result := completeSnapshot(t, call, args)
	if stale := call("contact_snapshot", next); stale["cards"] != nil {
		t.Fatal("prior delivery outlived refresh")
	}
	items := result["cards"].([]any)
	if len(items) != count || !snapshotHas(items, "UID:c0000") || !snapshotHas(items, "UID:c3199") {
		t.Fatal("large inventory never completed", len(items), result["complete"])
	}
	uids, _ := result["uids"].([]any)
	if len(uids) != count {
		t.Fatal("completion omitted contact uids", result["uids"])
	}
}

func TestContactSnapshotEmptyCard(t *testing.T) {
	_, write, call := startDriveFixture(t, record{"contacts": true})
	pin := fmt.Sprintf("%x", sha256.Sum256([]byte("[\"account\",\"fixture-owner\"]")))
	args := record{"address": "fixture@example.invalid", "account_identity": pin}
	write("index0.json", record{"Code": 1000, "Total": 3, "Contacts": []record{{"ID": "keep1"}, {"ID": "empty1"}, {"ID": "keep2"}}})
	write("keep1.json", record{"Code": 1000, "Contact": record{"ID": "keep1", "Cards": []record{{"Data": "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:keep1\r\nFN:Keep One\r\nEND:VCARD\r\n", "Type": 0}}}})
	write("empty1.json", record{"Code": 1000, "Contact": record{"ID": "empty1", "Cards": []record{{"Data": "", "Type": 0}}}})
	write("keep2.json", record{"Code": 1000, "Contact": record{"ID": "keep2", "Cards": []record{{"Data": "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:keep2\r\nFN:Keep Two\r\nEND:VCARD\r\n", "Type": 0}}}})
	result := completeSnapshot(t, call, args)
	items := result["cards"].([]any)
	if len(items) != 2 || !snapshotHas(items, "UID:keep1") || !snapshotHas(items, "UID:keep2") || snapshotHas(items, "UID:empty1") {
		t.Fatal("empty card aborted or leaked into the snapshot", result)
	}
}

func TestContactSnapshotCountLimit(t *testing.T) {
	_, write, call := startDriveFixture(t, record{"contacts": true})
	pin := fmt.Sprintf("%x", sha256.Sum256([]byte("[\"account\",\"fixture-owner\"]")))
	args := record{"address": "fixture@example.invalid", "account_identity": pin}
	write("index0.json", record{"Code": 1000, "Total": 20000, "Contacts": []record{{"ID": "c0000"}}})
	result := call("contact_snapshot", args)
	if result["contact_error"] != "count_limit" || result["cards"] != nil {
		t.Fatal("count limit was not reported", result)
	}
}

func TestContactSnapshotDeletionUIDs(t *testing.T) {
	_, write, call := startDriveFixture(t, record{"contacts": true})
	pin := fmt.Sprintf("%x", sha256.Sum256([]byte("[\"account\",\"fixture-owner\"]")))
	args := record{"address": "fixture@example.invalid", "account_identity": pin}
	card := func(id string) record {
		body := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + id + "\r\nFN:Example\r\nEND:VCARD\r\n"
		return record{"ID": id, "Cards": []record{{"Data": body, "Type": 0}}}
	}
	write("index0.json", record{"Code": 1000, "Total": 2, "Contacts": []record{{"ID": "keep"}, {"ID": "gone"}}})
	write("keep.json", record{"Code": 1000, "Contact": card("keep")})
	write("gone.json", record{"Code": 1000, "Contact": card("gone")})
	first := completeSnapshot(t, call, args)
	if len(first["cards"].([]any)) != 2 {
		t.Fatal("initial snapshot", first)
	}
	write("index0.json", record{"Code": 1000, "Total": 1, "Contacts": []record{{"ID": "keep"}}})
	second := completeSnapshot(t, call, args)
	items := second["cards"].([]any)
	uids, _ := second["uids"].([]any)
	if len(items) != 1 || !snapshotHas(items, "UID:keep") || snapshotHas(items, "UID:gone") {
		t.Fatal("deleted contact remained in the snapshot", second)
	}
	if len(uids) != 1 || uids[0] != "keep" {
		t.Fatal("completion uids did not drop the deleted contact", second["uids"])
	}
}

func TestContactIndexFailureKeepsExportCheckpoint(t *testing.T) {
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
	for i := 0; i < count; i += 1000 {
		write(fmt.Sprintf("index%d.json", i/1000), record{"Code": 1000, "Total": count, "Contacts": index[i:min(i+1000, count)]})
	}
	for i := 0; i < len(export); i += 50 {
		write(fmt.Sprintf("bulk%d.json", i/50), record{"Code": 1000, "Contacts": export[i:min(i+50, len(export))]})
	}
	first := call("contact_snapshot", args)
	if first["complete"] != false && first["contact_error"] != "ReadTimeout" {
		t.Fatal("large export finished inside the simulated deadline", first)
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
	if len(before) == 0 {
		t.Fatal("first scan exported no pages", first)
	}
	if err := os.WriteFile(filepath.Join(dir, "index1.json.status"), []byte("429 1"), 0600); err != nil {
		t.Fatal(err)
	}
	failed := call("contact_snapshot", args)
	if failed["http"] != float64(429) || failed["retry_after"] != float64(1) || failed["contact_error"] != "APIError" {
		t.Fatal("index failure lost the provider retry", failed)
	}
	if err := os.Remove(filepath.Join(dir, "index1.json.status")); err != nil {
		t.Fatal(err)
	}
	if r := call("contact_snapshot", args); r["http"] != float64(429) || len(readPages()) != len(before) {
		t.Fatal("retry reached provider during cooldown")
	}
	time.Sleep(1050 * time.Millisecond)
	_ = call("contact_snapshot", args)
	after := readPages()
	if len(after) <= len(before) {
		t.Fatal("retry did not continue the export", before, after)
	}
	if after[len(before)] == 0 {
		t.Fatal("interrupted index restarted export from page 0", before, after)
	}
}

func TestContactExportFailureKeepsProviderRetry(t *testing.T) {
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
	for i := 0; i < count; i += 1000 {
		write(fmt.Sprintf("index%d.json", i/1000), record{"Code": 1000, "Total": count, "Contacts": index[i:min(i+1000, count)]})
	}
	for i := 0; i < len(export); i += 50 {
		write(fmt.Sprintf("bulk%d.json", i/50), record{"Code": 1000, "Contacts": export[i:min(i+50, len(export))]})
	}
	first := call("contact_snapshot", args)
	if first["complete"] != false && first["contact_error"] != "ReadTimeout" {
		t.Fatal("large export finished inside the simulated deadline", first)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "bulk.pages"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	next, err := strconv.Atoi(lines[len(lines)-1])
	if err != nil {
		t.Fatal(err)
	}
	next++
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("bulk%d.json.status", next)), []byte("429 41"), 0600); err != nil {
		t.Fatal(err)
	}
	failed := call("contact_snapshot", args)
	if failed["http"] != float64(429) || failed["retry_after"] != float64(41) || failed["contact_error"] != "APIError" {
		t.Fatal("export failure was rewritten as a timeout", failed)
	}
}

func TestContactResumeKeepsCurrentExportBody(t *testing.T) {
	t.Setenv("VM_CONTACT_SCAN_NS", "500000000")
	t.Setenv("VM_EXPORT_DELAY_MS", "40")
	t.Setenv("VM_BULK_CAPTURE", "1")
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
		write(id+".json", record{"Code": 1000, "Contact": card(id, "Initial")})
	}
	list := func() {
		for i := 0; i < count; i += 1000 {
			write(fmt.Sprintf("index%d.json", i/1000), record{"Code": 1000, "Total": count, "Contacts": index[i:min(i+1000, count)]})
		}
	}
	list()
	for i := 0; i < len(export); i += 50 {
		write(fmt.Sprintf("bulk%d.json", i/50), record{"Code": 1000, "Contacts": export[i:min(i+50, len(export))]})
	}
	first := call("contact_snapshot", args)
	if first["complete"] != false && first["contact_error"] != "ReadTimeout" {
		t.Fatal("large export finished inside the simulated deadline", first)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "bulk.pages"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	exported, err := strconv.Atoi(lines[len(lines)-1])
	if err != nil {
		t.Fatal(err)
	}
	changed := (exported + 1) * 50
	if changed >= count {
		t.Fatal("first scan already exported the later contact", exported)
	}
	id := fmt.Sprintf("c%04d", changed)
	index[changed]["ModifyTime"] = 101
	list()
	export[changed] = card(id, "Changed")
	write(fmt.Sprintf("bulk%d.json", changed/50), record{"Code": 1000, "Contacts": export[(changed/50)*50 : min((changed/50)*50+50, len(export))]})
	if err := os.Remove(filepath.Join(dir, id+".json")); err != nil {
		t.Fatal(err)
	}
	result := completeSnapshot(t, call, args)
	items, _ := result["cards"].([]any)
	if !snapshotReady(result) || len(items) != count || !snapshotHas(items, "FN:Changed\r\n") {
		t.Fatal("resume discarded a body fetched during the current export", result)
	}
}

func TestContactExportYieldsToQueuedCalendar(t *testing.T) {
	t.Setenv("VM_EXPORT_DELAY_MS", "50")
	t.Setenv("VM_BULK_CAPTURE", "1")
	dir, write, call := startDriveFixture(t, record{"contacts": true, "calendar_id": "primary", "worker_calendar": true})
	write("calendars.json", record{"Code": 1000, "Calendars": []record{{"ID": "primary"}}})
	var index, cards []record
	for i := 0; i < 1000; i++ {
		id := fmt.Sprintf("c%04d", i)
		index = append(index, record{"ID": id, "ModifyTime": 1})
		body := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + id + "\r\nFN:Example\r\nEND:VCARD\r\n"
		cards = append(cards, record{"ID": id, "Cards": []record{{"Data": body, "Type": 0}}})
	}
	write("index0.json", record{"Code": 1000, "Total": len(index), "Contacts": index})
	for i := 0; i < len(cards); i += 50 {
		write(fmt.Sprintf("bulk%d.json", i/50), record{"Code": 1000, "Contacts": cards[i : i+50]})
	}
	pin := fmt.Sprintf("%x", sha256.Sum256([]byte(`["account","fixture-owner"]`)))
	args := record{"address": "fixture@example.invalid", "account_identity": pin, "offset": 0}
	conn := fixture[net.Conn](t)(net.DialTimeout("unix", filepath.Join(dir, "socket"), time.Second))
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(8 * time.Second))
	if err := json.NewEncoder(conn).Encode([]any{strings.Repeat("a", 64), "contact_snapshot", args}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "bulk.pages")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("export did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Drain the contact reply concurrently so the owner can accept the calendar socket.
	var first record
	decoded := make(chan error, 1)
	go func() { decoded <- json.NewDecoder(conn).Decode(&first) }()
	if call("list_calendars", record{"supports_pins": true}) == nil {
		t.Fatal("calendar failed while exporting contacts")
	}
	if err := <-decoded; err != nil {
		t.Fatal(err)
	}
	if first["complete"] != false || first["next"] == nil || first["uids"] != nil {
		t.Fatal("export did not yield safely")
	}
	args["offset"] = first["next"]
	last := call("contact_snapshot", args)
	if !snapshotReady(last) || len(last["uids"].([]any)) != 1000 || len(first["cards"].([]any))+len(last["cards"].([]any)) != 1000 {
		t.Fatal("incomplete resume")
	}
}
