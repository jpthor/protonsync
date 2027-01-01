//go:build vmfixture

package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

// Exercise the same worker in both transports. Only the synthetic owner
// and the public test token are used. No production credentials or sockets.
func featureClient(t *testing.T, dir string, scope record, remote bool) func(string, record, bool) record {
	t.Helper()
	worker := os.Getenv("PROTONSYNC_BLOOD_BIN")
	if worker == "" {
		t.Skip("build the native worker")
	}
	hash := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	token := "vm1_" + strings.Repeat("c", 64)
	scope["token"] = strings.Repeat("a", 64)
	scope["uid"] = os.Getuid()
	cfg := record{"backend": "protonlite", "protonlite": scope}
	if scope["test_aliases"] == true {
		delete(scope, "test_aliases")
		cfg["simplelogin"] = record{"token": strings.Repeat("b", 64), "write": true, "forwarding": true, "delete": true}
	}
	config := driveJSON(cfg)
	save := func(path string, data []byte) {
		if err := os.WriteFile(dir+path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if remote {
		for _, name := range []string{"/test/access", "/test/adapter"} {
			if err := os.MkdirAll(dir+name, 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(dir+"/socket", dir+"/test/adapter/adapter.sock"); err != nil && !os.IsExist(err) {
			t.Fatal(err)
		}
		save("/test/access/worker.json", config)
		grant := fmt.Sprintf("v1|%d|%s|%s\n", time.Now().Unix()+600, hash(string(config)), hash("protonsync-agent-v1|test|auth.example.invalid|mcp.example.invalid|"+token))
		save("/test/access/current", []byte(grant))
	} else {
		save("/config.json", config)
	}
	return func(name string, args record, ok bool) record {
		t.Helper()
		method, params := "tools/call", record{"name": name, "arguments": args}
		if name == "tools/list" {
			method = name
			params = record{}
		}
		body := driveJSON(record{"jsonrpc": "2.0", "id": 2, "method": method, "params": params})
		cmd := exec.Command(worker)
		var r *bufio.Reader
		if remote {
			cmd.Env = []string{"PROTONSYNC_REMOTE_LABEL=test", "PROTONSYNC_REMOTE_FIXTURE=" + dir, "PROTONSYNC_AUTH_HOST=auth.example.invalid", "PROTONSYNC_MCP_HOST=mcp.example.invalid", fmt.Sprintf("PROTONSYNC_REMOTE_UID=%d", os.Getuid())}
			cmd.Stdin = strings.NewReader(fmt.Sprintf("POST /mcp/test HTTP/1.1\r\nHost: mcp.example.invalid\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", token, len(body), body))
			resp := fixture[*http.Response](t)(http.ReadResponse(bufio.NewReader(bytes.NewReader(fixture[[]byte](t)(cmd.Output()))), nil))
			defer resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatal(name, resp.StatusCode)
			}
			r = bufio.NewReader(resp.Body)
		} else {
			cmd.Env = []string{"CREDENTIALS_DIRECTORY=" + dir, "PROTONSYNC_TEST_SOCKET=" + dir + "/socket", "PROTONSYNC_TEST_SL_SOCKET=" + dir + "/sl_socket"}
			cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
` + string(body) + "\n")
			r = bufio.NewReader(bytes.NewReader(fixture[[]byte](t)(cmd.Output())))
			if _, err := r.ReadString('\n'); err != nil {
				t.Fatal(err)
			}
		}
		var reply struct{ Result record }
		if err := json.NewDecoder(r).Decode(&reply); err != nil {
			t.Fatal(name, err)
		}
		for _, secret := range []string{"secret-sentinel", "fixture-access", "fixture-refresh", token, strings.Repeat("a", 64)} {
			if bytes.Contains(driveJSON(reply.Result), []byte(secret)) {
				t.Fatal(name, "leaked private field")
			}
		}
		if name == "tools/list" {
			return reply.Result
		}
		data, _ := reply.Result["structuredContent"].(record)
		if (data != nil) != ok {
			t.Fatalf("%s expected success=%v, got %.170s", name, ok, driveJSON(reply.Result))
		}
		if ok && data["warning"] == nil {
			t.Fatal(name, "missing untrusted notice")
		}
		return data
	}
}

func TestFeatureContracts(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(map[bool]string{true: "family", false: "stdio"}[remote], func(t *testing.T) {
			mail := []string{"content", "attachments", "organize", "send", "draft", "folders", "empty_trash", "empty_spam"}
			drive := []string{"tree", "upload", "download", "file_edit", "tree_write"}
			contacts := []string{"contact_details", "contact_create", "contact_edit", "groups"}
			folders := []string{"INBOX", "Sent", "Drafts", "Archive", "Spam", "Trash"}
			senders := []string{"fixture@example.invalid"}
			dir, write, _ := startDriveFixture(t, record{"grants": mail, "senders": senders, "folders": folders, "drive_root": "/", "drive_grants": drive,
				"worker_contacts": true, "contacts": true, "contact_grants": contacts, "worker_calendar": true, "worker_event_edit": true, "worker_event_create": true, "worker_event_delete": true, "worker_rsvp": true,
				"calendar_id": "primary", "calendars": record{"calendar-2": "other"}})
			write("calendars.json", record{"Code": 1000, "Calendars": []record{{"ID": "other", "Name": "Shared", "Color": "#8080FF"}, {"ID": "hidden", "Name": "secret-sentinel"}, {"ID": "primary", "Name": "Personal", "Color": "#273EB2"}}})
			write("emails.json", record{"Code": 1000, "ContactEmails": []record{}, "Total": 0})
			write("index0.json", record{"Code": 1000, "Contacts": []record{{"ID": "phone_only", "ModifyTime": 42}}, "Total": 1})
			write("counts.json", record{"Code": 1000, "Counts": []record{{"LabelID": "0", "Total": 1, "Unread": 1}}})
			message := record{"ID": "m1", "Subject": "Invoice", "Sender": record{"Address": "sender@example.invalid", "Name": "Sender"}, "Time": 1735689600, "Unread": 1, "LabelIDs": []string{"0"}}
			write("messages.json", record{"Code": 1000, "Messages": []record{message}})
			message["Body"] = "secret-sentinel"
			message["BCCList"] = []record{{"Address": "secret-sentinel@example.invalid"}}
			message["Flags"] = uint64(1<<33 | 1<<26 | 1<<30)
			message["Attachments"] = []record{{"Name": "plan.pdf", "MIMEType": "application/pdf", "Disposition": "attachment", "Size": 144, "KeyPackets": "secret-sentinel", "ID": "file"}}
			message["ParsedHeaders"] = record{"AUTHENTICATION-RESULTS": []string{"mx; spf=pass smtp.mailfrom=a.test; dkim=fail; dmarc=fail", "other; dkim=neutral"}, "dkim-signature": "v=1; d=example.invalid; b=secret-sentinel", "Return-Path": "<bounce@example.invalid>", "Received": []string{"via one", "via two"}, "X-Private": "secret-sentinel"}
			message["Header"] = "Message-ID: <invoice@test>\r\nReply-To: Accounting\r\n <reply@example.invalid>\r\nBcc: secret-sentinel\r\n\r\nReceived: secret-sentinel"
			write("message.json", record{"Code": 1000, "Message": message})
			grants := append(append(append(mail, drive...), contacts...), "event_edit", "event_create", "rsvp")
			call := featureClient(t, dir, record{"grants": grants, "folders": folders, "senders": senders, "services": []string{"contacts", "drive", "calendar"}}, remote)
			tools := call("tools/list", nil, true)["tools"].([]any)
			t.Logf("family preset advertises %d tools", len(tools))
			caps := call("capabilities", record{"check_services": true}, true)
			for _, service := range []string{"mail", "contacts", "calendar", "drive"} {
				if caps["status"].(record)[service] != "connected" {
					t.Fatalf("%s probe failed", service)
				}
			}
			hits := call("search_emails", record{}, true)["messages"].([]any)
			id := hits[0].(record)["message_id"]
			a := record{"message_id": id}
			fields := call("read_email_headers", a, true)
			flags := fields["provider_flags"].(record)
			if fields["subject"] != "Invoice" || fields["in_spam_folder"] != false || fields["untrusted"] != true || flags["suspicious"] != true || flags["phishing_auto"] != true || flags["dmarc_fail"] != true ||
				len(fields["received"].([]any)) != 2 || !strings.Contains(fmt.Sprint(fields["reply_to"]), "reply@example.invalid") ||
				fields["dkim_domains"].([]any)[0] != "example.invalid" || len(fields["authentication_results"].([]any)[0].(record)["reported"].([]any)) != 3 {
				t.Fatal("missing header evidence")
			}
			item := call("list_attachments", a, true)["attachments"].([]any)[0].(record)
			if item["bytes"] != float64(144) || item["mime_type"] != "application/pdf" || item["number"] != float64(1) {
				t.Fatal("attachment metadata")
			}
			call("read_attachment", record{"message_id": id, "number": 1}, false)
			call("read_email_headers", record{"folder": "Sent", "message_id": id}, false)
			call("read_email_headers", record{"message_id": "m1"}, false)
			delete(message, "Flags")
			delete(message, "ParsedHeaders")
			message["Header"] = "Authentication-Results: mx (comment; dkim=pass injected)\r\n" + strings.Repeat("Received: via synthetic\r\n", 19) + "Message-ID: <from-raw@test>\r\n"
			write("message.json", record{"Code": 1000, "Message": message})
			limited := call("read_email_headers", a, true)
			if len(limited["authentication_results"].([]any)[0].(record)["reported"].([]any)) != 0 || limited["provider_flags"] != nil || limited["truncated"] != true || len(limited["received"].([]any)) != 12 || len(limited["message_id_headers"].([]any)) != 1 {
				t.Fatal("header bounds")
			}
			key := func(route string) string { return fmt.Sprintf("drive-%x", sha256.Sum256([]byte(route))) }
			const base = "/drive/shares/S"
			root := key("GET " + base + "/folders/R/children?Page=0&PageSize=100")
			var listing record
			if err := json.Unmarshal(readPrivate(dir+"/"+root), &listing); err != nil {
				t.Fatal(err)
			}
			links := listing["Links"].([]any)
			file, folder := links[0].(record), links[1].(record)
			file["Hash"] = "file-hash"
			file["MIMEType"] = "text/plain"
			file["CreateTime"] = 100
			file["ModifyTime"] = 200
			folder["Hash"] = "folder-hash"
			write(root, listing)
			write(key("GET "+base+"/folders/F/children?Page=0&PageSize=100"), record{"Code": 1000, "Links": []record{}})
			write(key("POST "+base+"/folders"), record{"Code": 1000, "Folder": record{"ID": "Created"}})
			for _, endpoint := range []string{"/links/F/rename", "/links/D/rename", "/links/D/move"} {
				write(key("PUT "+base+endpoint), record{"Code": 1000})
			}
			files := call("list_files", record{}, true)["items"].([]any)
			if len(files) < 2 {
				t.Fatal("Drive inventory")
			}
			search := call("search_files", record{"query": "sample", "max_folders": 1}, true)["items"].([]any)[0].(record)
			if search["name"] != "sample.txt" || search["path"] != "sample.txt" || search["bytes"] == nil || search["etag"] == nil {
				t.Fatal("Drive search lost edit metadata")
			}
			if search["modified_epoch"] != float64(200) || search["created_epoch"] != float64(100) || search["mime_type"] != "text/plain" {
				t.Fatal("missing file properties")
			}
			folderTag := any(nil)
			for _, entry := range files {
				if row := entry.(record); row["name"] == "Folder" {
					folderTag = row["etag"]
				}
			}
			if folderTag == nil {
				t.Fatal("no writable folder")
			}
			call("rename_file", record{"path": "sample.txt", "file_id": folderTag, "new_name": "Other.txt"}, false)
			if call("rename_file", record{"path": "sample.txt", "file_id": search["file_id"], "new_name": "Other.txt"}, true)["renamed"] != true {
				t.Fatal("rename file")
			}
			for _, op := range []string{"move_directory", "copy_directory"} {
				call(op, record{"path": "Folder", "destination": "Changed", "etag": folderTag}, true)
			}
			if err := os.Remove(dir + "/" + key("POST "+base+"/folders") + ".request"); err != nil {
				t.Fatal(err)
			}
			call("create_directory", record{"path": "New"}, true)
			call("move_file", record{"path": "sample.txt", "destination": "Folder/moved.txt", "etag": search["etag"]}, true)
			call("download_file", record{"path": "sample.txt"}, true)
			call("move_directory", record{"path": "Folder", "destination": "Folder/child", "etag": folderTag}, false)
			cals := call("list_calendars", record{}, true)
			if len(cals["details"].([]any)) != 2 || !strings.Contains(fmt.Sprint(cals["details"]), "Shared") {
				t.Fatal("calendar metadata")
			}
			if len(call("list_contacts", record{}, true)["items"].([]any)) != 0 {
				t.Fatal("empty email index")
			}
			if call("list_contact_records", record{}, true)["total"] != float64(1) {
				t.Fatal("missing phone contact")
			}
			write("emails.json", record{"Code": 1000, "Total": 4, "ContactEmails": []record{
				{"ContactID": "one", "Email": "first@example.invalid"}, {"ContactID": "two", "Email": "first@example.invalid"},
				{"ContactID": "three", "Email": "second@example.invalid"}, {"ContactID": "four", "Email": "second@example.invalid"},
			}})
			for offset, want := range []string{"first@example.invalid", "second@example.invalid"} {
				page := call("find_duplicate_contacts", record{"offset": offset, "limit": 1}, true)
				if page["more"] != (offset == 0) || page["items"].([]any)[0].(record)["email"] != want {
					t.Fatal("unreachable duplicate group")
				}
			}
			restricted := featureClient(t, dir, record{"grants": []string{"attachments"}, "services": []string{}}, remote)
			restricted("read_email_headers", a, false)
			restricted("list_attachments", a, true)
			restricted("read_email", a, false)
			restricted("download_file", record{"path": "sample.txt"}, false)
			restricted("list_contact_records", record{}, false)
			restricted("list_calendars", record{}, false)
		})
	}
}

// Compare runtime discovery rather than scraping descriptions. Removing each
// grant in turn also captures dependencies such as download for file copies.
func TestFeatureInventory(t *testing.T) {
	dir := fixture[string](t)(os.MkdirTemp("/tmp", "ps-tools-"))
	t.Cleanup(func() { os.RemoveAll(dir) })
	family := strings.Fields("send draft attachments content organize folders empty_trash empty_spam event_create event_edit rsvp contact_create contact_edit contact_details groups tree tree_write download upload file_edit")
	full := append(family[:len(family):len(family)], "schedule", "filters", "calendar_admin", "acl", "shares")
	discover := func(grants []string, remote, aliases bool) map[string]record {
		scope := record{"grants": grants, "folders": []string{"INBOX", "Sent", "Drafts", "Archive", "Trash", "Spam"}, "services": []string{"contacts", "calendar", "drive"}, "senders": []string{"fixture@example.invalid"}}
		if aliases {
			scope["test_aliases"] = true
		}
		tools := featureClient(t, dir, scope, remote)("tools/list", nil, true)
		result := map[string]record{}
		for _, v := range tools["tools"].([]any) {
			tool := v.(record)
			name := tool["name"].(string)
			if result[name] != nil {
				t.Fatal("duplicate", name)
			}
			result[name] = tool
		}
		return result
	}
	all, native, fam := discover(full, false, true), discover(full, false, false), discover(family, true, false)
	t.Logf("all %d native %d family %d", len(all), len(native), len(fam))
	admin := discover(append(family[:len(family):len(family)], "filters", "schedule", "calendar_admin"), true, false)
	scoped := discover(full, true, false)
	if len(all) != 116 || len(native) != 103 || len(fam) != 84 || len(admin) != 97 || len(scoped) != len(native) {
		t.Logf("admin %d scoped %d", len(admin), len(scoped))
		t.Fatal("review changes in tool coverage")
	}
	for name := range native {
		if scoped[name] == nil {
			t.Fatal("missing scoped family operation", name)
		}
	}
	for name := range fam {
		if native[name] == nil {
			t.Fatal("family-only operation", name)
		}
	}
	deps := map[string][]string{}
	for i, g := range full {
		reduced := discover(append(full[:i:i], full[i+1:]...), false, false)
		for name := range native {
			if reduced[name] == nil {
				deps[name] = append(deps[name], g)
			}
		}
	}
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	w.Write([]string{"MCP tool", "Native four services", "Family standard", "Family admin", "Family admin with isolated Drive sharing", "Requires optional SimpleLogin", "Read-only hint", "Required arguments", "Optional arguments and defaults", "Discovery depends on grants", "Description"})
	for _, name := range slices.Sorted(maps.Keys(all)) {
		op := all[name]
		schema := op["inputSchema"].(record)
		required, optional := []string{}, []string{}
		for _, k := range slices.Sorted(maps.Keys(schema["properties"].(record))) {
			if list, ok := schema["required"].([]any); ok && slices.Contains(list, any(k)) {
				required = append(required, k)
				continue
			}
			prop := schema["properties"].(record)[k].(record)
			if def, ok := prop["default"]; ok {
				k += "=" + string(driveJSON(def))
			}
			optional = append(optional, k)
		}
		yn := func(v bool) string {
			if v {
				return "yes"
			}
			return "no"
		}
		w.Write([]string{name, yn(native[name] != nil), yn(fam[name] != nil), yn(admin[name] != nil), yn(scoped[name] != nil), yn(native[name] == nil), fmt.Sprint(op["annotations"].(record)["readOnlyHint"]), strings.Join(required, ", "), strings.Join(optional, ", "), strings.Join(deps[name], ", "), op["description"].(string)})
	}
	w.Flush()
	if w.Error() != nil {
		t.Fatal(w.Error())
	}
	path := "../../native/FEATURES.csv"
	if os.Getenv("PROTONSYNC_UPDATE_FEATURES") == "1" {
		if err := os.WriteFile(path, buf.Bytes(), 0644); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, buf.Bytes()) {
		t.Fatal("discovery changed, regenerate native/FEATURES.csv with PROTONSYNC_UPDATE_FEATURES=1 and review")
	}
}

func TestRecordLookupMCP(t *testing.T) {
	for _, remote := range []bool{true, false} {
		dir, _, _ := startContactFixture(t, record{"contacts": true, "worker_contacts": true, "contact_grants": []string{"contact_details"}})
		search := featureClient(t, dir, record{"services": []string{"contacts"}, "grants": []string{"contact_details"}}, remote)
		page := search("search_contact_records", record{"query": "name", "limit": 1}, true)
		if page["more"] != true || page["unreadable"] != float64(0) {
			t.Fatal("first page", page)
		}
		next := search("search_contact_records", record{"query": "name", "limit": 1, "snapshot": page["snapshot"], "offset": page["next_offset"]}, true)
		if next["more"] != false || len(next["items"].([]any)) != 1 {
			t.Fatal("second page")
		}
		if search("search_contact_records", record{"query": "changed", "offset": 1, "snapshot": page["snapshot"]}, true)["stale"] != true {
			t.Fatal("reused cursor")
		}
		phone := search("search_contact_records", record{"query": "000-0011", "field": "phone"}, true)["items"].([]any)
		if len(phone) != 1 {
			t.Fatal("missing phone")
		}
		result := search("get_contact", record{"contact_id": phone[0].(record)["contact_id"]}, true)
		if result["phones"].([]any)[0] != "+1 (555) 000-0011" {
			t.Fatal("changed phone")
		}
		restricted := featureClient(t, dir, record{"services": []string{"contacts"}, "grants": []string{}}, remote)
		restricted("search_contact_records", record{"query": "name"}, false)
	}
}

func TestPhoneOnlyTypedCreate(t *testing.T) {
	for _, remote := range []bool{false, true} {
		dir, write, _ := startContactFixture(t, record{"contacts": true, "worker_contacts": true, "contact_grants": []string{"contact_create"}})
		write("contact_bulk.json", record{"Code": 1001, "Responses": []record{{"Response": record{"Code": 1000, "Contact": record{"ID": "new"}}}}})
		call := featureClient(t, dir, record{"services": []string{"contacts"}, "grants": []string{"contact_create"}}, remote)
		call("create_contact", record{"name": "Missing number"}, false)
		if call("create_contact", record{"name": "Test", "phone": "04 123 456"}, true)["created"] != true {
			t.Fatal("phone-only create failed")
		}
		raw := fixture[[]byte](t)(os.ReadFile(dir + "/contact_bulk.request"))
		if bytes.Contains(raw, []byte("EMAIL:")) || bytes.Contains(raw, []byte("04 123 456")) {
			t.Fatal("invented email or public telephone")
		}
	}
}

func TestCalendarCopyReview(t *testing.T) {
	dir, write, _ := startDriveFixture(t, record{"calendar_id": "primary", "calendars": record{"calendar-2": "other"}, "worker_calendar": true, "worker_event_create": true, "worker_event_edit": true})
	write("calendars.json", record{"Code": 1000, "Calendars": []record{{"ID": "primary"}, {"ID": "other"}}})
	const eventBody = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:original\r\nDTSTAMP:20261224T080000Z\r\nDTSTART:20261224T100000Z\r\nDTEND:20261224T110000Z\r\nSUMMARY:Planning\r\nLOCATION:Room\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	event := record{"ID": "instance", "UID": "original", "CalendarID": "other", "StartTime": 1798106400, "EndTime": 1798110000, "SharedEvents": []record{{"Type": 0, "Data": eventBody}}}
	write("event.json", record{"Code": 1000, "Event": event})
	write("events.json", record{"Code": 1000, "Events": []record{event}})
	call := featureClient(t, dir, record{"services": []string{"calendar"}, "grants": []string{"event_create", "event_edit"}}, true)
	pins := call("list_calendars", record{}, true)["identities"].(record)
	page := call("search_events", record{"calendar": "calendar-2", "field": "location", "query": "room", "start": "20261224T100000Z", "end": "20261224T110000Z"}, true)
	id := page["items"].([]any)[0].(record)["event_id"]
	snapshot := call("get_event", record{"event_id": id}, true)["snapshot"]
	args := record{"destination": "default", "destination_identity": pins["calendar-2"], "event_id": id, "snapshot": snapshot}
	call("prepare_event_copy", args, false)
	args["destination_identity"] = pins["default"]
	out := call("prepare_event_copy", args, true)
	ics := out["save_event"].(record)["icalendar"].(string)
	if strings.Contains(ics, "UID:original") || !strings.Contains(ics, "SUMMARY:Planning") || out["source_calendar"] != "calendar-2" {
		t.Fatal("copy identity")
	}
}
