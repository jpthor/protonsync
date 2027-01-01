//go:build vmfixture

package main

import (
	"maps"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestExpandedMail(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(map[bool]string{false: "stdio", true: "family"}[remote], func(t *testing.T) {
			grants := []string{"content", "send", "draft", "schedule"}
			f := startDeliveryFixture(t, grants...)
			mcp := featureClient(t, f.dir, record{"grants": grants, "services": []string{}, "senders": []string{testMailSender}}, remote)
			message := record{"sender": testMailSender, "recipients": []string{"to@example.invalid"}, "cc": []string{"copy@example.invalid"}, "bcc": []string{"blind@example.invalid"}, "body": "<b>hello</b>", "mime_type": "text/html", "subject": "Hello"}
			for _, change := range []record{{"cc": []string{"TO@example.invalid"}}, {"bcc": []string{"copy@example.invalid"}}, {"bcc": []string{"bad\r\nto@example.invalid"}}, {"mime_type": "text/html\nBcc: x"}, {"draft_id": "m1"}, {"attachment_names": record{"a": "b"}}} {
				bad := maps.Clone(message)
				maps.Copy(bad, change)
				mcp("send_email", bad, false)
			}
			noMailMutation(t, f.dir, "send", "draft")
			mcp("send_email", message, true)
			msg := mailRecord(t, f.dir, "draft.request")["Message"].(record)
			if msg["MIMEType"] != "text/html" || strings.Contains(msg["Body"].(string), "<b>hello") {
				t.Fatal("draft MIME or ciphertext")
			}
			pkg := mailRecord(t, f.dir, "send.request")["Packages"].([]any)[0].(record)
			if pkg["MIMEType"] != "text/html" || len(pkg["Addresses"].(record)) != 3 {
				t.Fatal("wrong package")
			}
			for key, want := range map[string]string{"ToList": "to@example.invalid", "CCList": "copy@example.invalid", "BCCList": "blind@example.invalid"} {
				list := msg[key].([]any)
				if len(list) != 1 || list[0].(record)["Address"] != want || pkg["Addresses"].(record)[want] == nil {
					t.Fatal("mixed envelope classes", key)
				}
			}
		})
	}
}

func TestExpandedSchedule(t *testing.T) {
	f := startDeliveryFixture(t, "send", "schedule")
	f.write("cancel.json", record{"Code": 1000})
	req := record{"sender": testMailSender, "recipients": []string{"to@example.invalid"}, "cc": []string{"copy@example.invalid"}, "bcc": []string{"blind@example.invalid"}, "body": "Hello", "subject": "Review", "send_at": "2039-07-02T05:00:00Z", "timezone": "UTC"}
	for _, change := range []record{{"bcc": []string{"other@example.invalid"}}, {"cc": []string{"other@example.invalid"}}, {"mime_type": "text/html"}} {
		preview := f.call("schedule_email", req)
		if !reflect.DeepEqual(preview["bcc"], []any{"blind@example.invalid"}) || !reflect.DeepEqual(preview["cc"], []any{"copy@example.invalid"}) {
			t.Fatal("missing copy recipients", preview)
		}
		altered := maps.Clone(req)
		maps.Copy(altered, change)
		altered["confirmation"] = preview["confirmation"]
		if f.call("schedule_email", altered) != nil {
			t.Fatal("changed approval accepted")
		}
	}
	noMailMutation(t, f.dir, "send", "draft")
	req["confirmation"] = f.call("schedule_email", req)["confirmation"]
	result := f.call("schedule_email", req)
	handle, ok := result["cancellation_handle"].(string)
	if !ok || len(handle) != 64 || strings.Contains(string(driveJSON(result)), "sent-1") {
		t.Fatal("receipt")
	}
	cancel := record{"sender": testMailSender, "cancellation_handle": handle}
	preview := f.call("cancel_scheduled_email", cancel)
	if preview["subject"] != "Review" || preview["action"] != "cancel" {
		t.Fatal("missing schedule")
	}
	noMailMutation(t, f.dir, "cancel")
	cancel["confirmation"] = preview["confirmation"]
	if f.call("cancel_scheduled_email", cancel)["cancellation_accepted"] != true || f.call("cancel_scheduled_email", cancel) != nil {
		t.Fatal("receipt replay")
	}
	delete(cancel, "confirmation")
	if f.call("cancel_scheduled_email", cancel) != nil {
		t.Fatal("receipt reused")
	}
}

func TestExpandedDraft(t *testing.T) {
	grants := []string{"draft", "content"}
	folders := []string{"INBOX", "Drafts"}
	dir, write, _ := startDriveFixture(t, record{"calendar_id": "fixture-calendar", "grants": grants, "senders": []string{testMailSender}, "folders": folders}, func(dir string) { prepareOutgoing(t, dir) })
	message := mailRecord(t, dir, "message.json")["Message"].(record)
	message["LabelIDs"] = []string{"8"}
	message["Attachments"] = []record{}
	message["MIMEType"] = "text/plain"
	message["Unread"] = 0
	write("messages.json", record{"Code": 1000, "Messages": []record{message}})
	write("message.json", record{"Code": 1000, "Message": message})
	write("draft_update.json", record{"Code": 1000, "Message": record{"ID": "m1"}})
	call := featureClient(t, dir, record{"grants": grants, "services": []string{}, "senders": []string{testMailSender}, "folders": folders}, false)
	id := call("search_emails", record{"folder": "Drafts"}, true)["messages"].([]any)[0].(record)["message_id"]
	read := func() record { return call("read_email", record{"folder": "Drafts", "message_id": id}, true) }
	req := record{"sender": testMailSender, "recipients": []string{"reader@example.invalid"}, "subject": "Edited", "body": "Draft edit", "draft_id": id, "folder": "Drafts", "draft_etag": read()["draft_etag"]}
	message["Subject"] = "Stale"
	write("message.json", record{"Code": 1000, "Message": message})
	call("save_draft", req, false)
	req["draft_etag"] = read()["draft_etag"]
	noMailMutation(t, dir, "send", "draft", "draft_update")
	if call("save_draft", req, true)["updated"] != true {
		t.Fatal("draft not updated")
	}
	noMailMutation(t, dir, "send", "draft")
	if mailRecord(t, dir, "draft_update.request")["Message"].(record)["Subject"] != "Edited" {
		t.Fatal("wrong edit")
	}
}

func TestExpandedFolders(t *testing.T) {
	dir, write, call := startDriveFixture(t, record{"grants": []string{"folders", "content", "organize"}})
	root := record{"Name": "Root", "ID": "parent", "Type": 3}
	child := record{"Name": "Child", "ID": "child", "ParentID": "parent", "Type": 3, "Color": "#123456"}
	label := record{"Name": "Blue", "ID": "tag-id", "Type": 1}
	write("labels.json", record{"Code": 1000, "Labels": []record{label}})
	write("folders.json", record{"Code": 1000, "Labels": []record{root}})
	write("created_folders.json", record{"Code": 1000, "Labels": []record{child, root}})
	write("label_create.json", record{"Code": 1000})
	if call("save_folder", record{"name": "Folders/Root/Child", "color": "123456"}) == nil {
		t.Fatal("nested folder")
	}
	if request := mailRecord(t, dir, "label_create.request"); request["ParentID"] != "parent" || request["Color"] != "#123456" {
		t.Fatal("wrong parent/color")
	}
	if call("save_folder", record{"name": "Folders/Root/Child/Loop", "previous_name": "Folders/Root"}) != nil {
		t.Fatal("cycle")
	}
	noMailMutation(t, dir, "label_update")
	row := syntheticMessage(1)
	row["LabelIDs"] = []string{"0", "tag-id"}
	write("messages.json", record{"Code": 1000, "Messages": []record{row}})
	write("message.json", record{"Code": 1000, "Message": row})
	write("tag.json", record{"Code": 1000})
	id := call("mail", record{"folder": "INBOX", "limit": 1, "unread": false})["messages"].([]any)[0].(record)["message_id"]
	req := record{"folder": "INBOX", "message_id": id, "action": "remove_label", "destination": "Folders/Root"}
	if call("organize_email", req) != nil {
		t.Fatal("removed folder as label")
	}
	req["destination"] = "Labels/Blue"
	if call("organize_email", req)["accepted"] != true {
		t.Fatal("remove label")
	}
}

func TestExpandedReplyTo(t *testing.T) {
	f := startDeliveryFixture(t, "content", "send")
	req := record{"sender": testMailSender, "folder": "INBOX", "message_id": f.handle(t), "body": "Reviewed reply"}
	for _, props := range []record{
		{"ParsedHeaders": record{"reply-to": []string{"reply@example.invalid"}}},
		{"ReplyTos": []record{{"Address": "reply@example.invalid"}}},
		{"ReplyTo": record{"Address": "reply@example.invalid"}},
		{"Header": "Reply-To: Fixture\r\n <reply@example.invalid>\r\n\r\nReply-To: other@example.invalid"},
	} {
		msg := maps.Clone(f.message)
		maps.Copy(msg, props)
		f.write("message.json", record{"Code": 1000, "Message": msg})
		if !reflect.DeepEqual(f.call("reply_all", req)["to"], []any{"reply@example.invalid", "reader@example.invalid"}) {
			t.Fatal("Reply-To missing", props)
		}
		msg["Header"] = "Reply-To: other@example.invalid\r\nReply-To: third@example.invalid"
		f.write("message.json", record{"Code": 1000, "Message": msg})
		if f.call("reply_all", req) != nil {
			t.Fatal("ambiguous reply allowed")
		}
	}
}

func TestExpandedScheduledFile(t *testing.T) {
	grants := []string{"send", "schedule"}
	dir, write, _ := startDriveFixture(t, record{"grants": grants, "senders": []string{testMailSender}, "drive_root": "/", "drive_grants": []string{"download", "tree"}})
	write("draft.json", record{"Code": 1000, "Message": record{"ID": "draft-1"}})
	write("send.json", record{"Code": 1000, "Sent": record{"ID": "sent-1"}})
	write("upload.json", record{"Code": 1000, "Attachment": record{"ID": "file-1"}})
	write("keys.json", record{"Code": 1000, "RecipientType": 2, "Keys": []record{}})
	call := featureClient(t, dir, record{"grants": append(grants, "tree", "download"), "services": []string{"drive"}, "senders": []string{testMailSender}}, false)
	file := call("download_file", record{"path": "sample.txt"}, true)
	req := record{"sender": testMailSender, "recipients": []string{"to@example.invalid"}, "body": "Hello", "subject": "With file", "send_at": "2039-07-02T05:00:00Z", "timezone": "UTC", "files": record{"sample.txt": file["sha256"]}, "attachment_names": record{"sample.txt": "Reviewed.txt"}}
	preview := call("schedule_email", req, true)
	req["confirmation"] = preview["confirmation"]
	req["attachment_names"] = record{"sample.txt": "other.txt"}
	call("schedule_email", req, false)
	delete(req, "confirmation")
	req["attachment_names"] = record{"sample.txt": "../unsafe.txt"}
	call("schedule_email", req, false)
	req["attachment_names"] = record{"sample.txt": "Reviewed.txt"}
	req["confirmation"] = call("schedule_email", req, true)["confirmation"]
	noMailMutation(t, dir, "draft", "send", "upload")
	if call("schedule_email", req, true)["scheduled"] != true {
		t.Fatal("schedule attachment failed")
	}
	data := string(fixture[[]byte](t)(os.ReadFile(dir + "/upload.request")))
	if !strings.Contains(data, "Reviewed.txt") || !strings.Contains(data, "text/plain") {
		t.Fatal("attachment metadata dropped")
	}
}
