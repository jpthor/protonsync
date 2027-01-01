//go:build vmfixture

package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Build the actual pre-#41 owner handoff, including its restrictive
// event_delete flag. Only synthetic profiles in the mock binary are used.
func TestFamilyAccess(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_AUTH_MOCK_BIN")
	if bin == "" || os.Getuid() == 0 {
		t.Skip("needs non-root mock")
	}
	root := fixture[string](t)(os.MkdirTemp("/tmp", "rw-"))
	defer os.RemoveAll(root)
	home, access := root+"/auth/", root+"/test/access/"
	for _, dir := range []string{home, access} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	hash := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	read := func(path string) string { return string(fixture[[]byte](t)(os.ReadFile(path))) }
	write := func(path, text string) {
		mode := os.FileMode(0600)
		if strings.HasPrefix(path, access) {
			mode = 0640
		}
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	run := func(ok bool, args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = []string{"PROTONSYNC_AUTH_DIR=" + strings.TrimSuffix(home, "/"), "PROTONSYNC_MOCK_DIR=" + root}
		out, err := cmd.CombinedOutput()
		if (err == nil) != ok {
			t.Fatalf("%s %s unexpected result %v %s", args[0], args[1], err, out)
		}
		return string(out)
	}
	input := fmt.Sprintf(`{"fingerprint":"%s","user_id":"fixture-owner","address":"fixture@example.invalid","worker_uid":%d,"mail":true,"blocked_senders":["@blocked.invalid"],"folders":["INBOX"],"grants":["content","send","draft"],"senders":["fixture@example.invalid"],"contacts":true,"contact_write":true,"contact_delete":true,"worker_contacts":true,"contact_grants":["contact_details","contact_create","contact_edit"],"drive_root":"/","drive_grants":["tree","download"],"calendar_id":"original","calendars":{"calendar-2":"shared"},"worker_calendar":true,"calendar_write":true,"calendar_delete":true,"worker_event_create":true,"worker_event_edit":true}`, strings.Repeat("F", 40), os.Getuid()+1)
	write(root+"/setup", input)
	run(true, "--init", root+"/setup")
	policy, worker := read(home+"policy.json"), read(home+"worker.json")
	var config struct{ Token string }
	if json.Unmarshal([]byte(policy), &config) != nil || len(config.Token) != 64 {
		t.Fatal("missing token")
	}
	policy = strings.Replace(policy, config.Token, strings.Repeat("a", 64), 1)
	worker = strings.Replace(worker, config.Token, strings.Repeat("a", 64), 1)
	write(home+"worker.json", worker)
	write(home+"policy.json", policy)
	if !strings.Contains(worker, `"event_delete":false`) {
		t.Fatal("old fixture missing restriction")
	}
	write(home+"config.json", "untouched")
	write(home+"sync-contacts.json", "checkpoint")
	bot := "vm1_" + strings.Repeat("b", 64)
	binding := hash("protonsync-agent-v1|test|auth.example.invalid|mcp.example.invalid|" + bot)
	until := time.Now().Unix() + 3600
	grant := fmt.Sprintf("v1|%d|%s|%s\n", until, hash(worker), binding)
	if !t.Run("unclaimed", func(t *testing.T) {
		// The link is synthetic. The upgraded invitation must still be
		// redeemable exactly once through the real socket handler.
		label := "family-" + hash(enrollmentUser)[:16]
		link := strings.Repeat("c", 64)
		nonce := hash("vm-join-v1|" + label + "|auth.example.invalid|mcp.example.invalid|" + link)
		pending := fmt.Sprintf("v1|%d|%s|%s", until, nonce, hash(worker))
		write(home+"pending-agent", pending)
		write(home+"pending-worker", worker)
		write(root+"/test/permit", hash("ticket")+"|1")
		const flag = "--family-access"
		run(false, flag, "preview-admin", enrollmentUser)
		var preview struct{ Pairing, Review string }
		output := run(true, flag, "preview", enrollmentUser)
		if json.Unmarshal([]byte(output), &preview) != nil || preview.Pairing != "unclaimed" || strings.Contains(output, nonce) {
			t.Fatal("bad pending preview")
		}
		key := preview.Review
		run(false, flag, "apply", enrollmentUser, key)
		write(home+"pending-agent", strings.Replace(pending, fmt.Sprint(until), "1", 1))
		run(false, flag, "apply-unclaimed", enrollmentUser, key)
		write(home+"pending-agent", pending)
		write(access+"current", grant)
		run(false, flag, "preview", enrollmentUser)
		if err := os.Remove(access + "current"); err != nil {
			t.Fatal(err)
		}
		run(true, flag, "apply-unclaimed", enrollmentUser, key)
		run(true, flag, "rollback", enrollmentUser, key)
		if read(home+"pending-agent") != pending || read(home+"pending-worker") != worker {
			t.Fatal("rollback changed link")
		}
		run(true, flag, "apply-unclaimed", enrollmentUser, key)
		next := read(home + "worker.json")
		if read(home+"pending-worker") != next || read(home+"pending-agent") != strings.Replace(pending, hash(worker), hash(next), 1) {
			t.Fatal("link or deadline changed")
		}
		socket := root + "/join.sock"
		listener := fixture[*net.UnixListener](t)(net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"}))
		defer listener.Close()
		pair := func(status int) {
			t.Helper()
			file := fixture[*os.File](t)(listener.File())
			defer file.Close()
			cmd := exec.Command(bin, "--web-join")
			cmd.ExtraFiles = []*os.File{file}
			cmd.Env = []string{"PROTONSYNC_AUTH_DIR=" + strings.TrimSuffix(home, "/"), "PROTONSYNC_MOCK_DIR=" + root,
				"PROTONSYNC_JOIN_FP=" + strings.Repeat("F", 40), "PROTONSYNC_REMOTE_LABEL=" + label,
				fmt.Sprintf("PROTONSYNC_JOIN_WORKER=%d", os.Getuid()+1), "PROTONSYNC_AUTH_HOST=auth.example.invalid",
				"PROTONSYNC_MCP_HOST=mcp.example.invalid", "PROTONSYNC_DAV_HOST=dav.example.invalid"}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { cmd.Process.Kill(); cmd.Wait() }()
			c := fixture[net.Conn](t)(net.Dial("unix", socket))
			defer c.Close()
			c.SetDeadline(time.Now().Add(5 * time.Second))
			data := driveJSON(record{"action": "pair", "digest": binding, "link": link})
			fmt.Fprintf(c, "POST /join/%s HTTP/1.1\r\nHost: auth.example.invalid\r\nOrigin: https://auth.example.invalid\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", label, len(data), data)
			resp := fixture[*http.Response](t)(http.ReadResponse(bufio.NewReader(c), nil))
			defer resp.Body.Close()
			if resp.StatusCode != status {
				t.Fatalf("pair status %d expected %d", resp.StatusCode, status)
			}
		}
		pair(403)
		run(true, flag, "commit", enrollmentUser, key)
		pair(200)
		pair(403)
		if read(access+"worker.json") != next {
			t.Fatal("paired at old scope")
		}
		checkFamilyCapabilities(t, root, bot, true)
		// Restore the separate already-paired scenario.
		write(home+"worker.json", worker)
		write(home+"policy.json", policy)
	}) {
		return
	}
	write(access+"worker.json", worker)
	write(access+"current", grant)
	const flag = "--family-access"
	preview := func() string {
		result := run(true, flag, "preview", enrollmentUser)
		var view struct {
			State, Review string
			Add           map[string]any
		}
		if json.Unmarshal([]byte(result), &view) != nil || view.State != "review" || len(view.Review) != 64 || len(view.Add) != 6 ||
			strings.Contains(result, binding) || strings.Contains(result, "fixture") || strings.Contains(result, "token") {
			t.Fatal("bad review", result)
		}
		return view.Review
	}
	unchanged := func() {
		t.Helper()
		if read(home+"policy.json") != policy || read(home+"worker.json") != worker || read(access+"worker.json") != worker || read(access+"current") != grant {
			t.Fatal("prior files changed")
		}
	}
	checkFamilyCapabilities(t, root, bot, false)
	key := preview()
	lock := fixture[*os.File](t)(os.OpenFile(home+"protonlite.lock", os.O_CREATE|os.O_RDWR, 0600))
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if preview() != key {
		t.Fatal("online preview changed")
	}
	run(false, flag, "apply", enrollmentUser, key)
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	run(false, flag, "preview", "other@example.invalid")
	run(false, flag, "apply", enrollmentUser, hash("wrong"))
	write(access+"current", strings.Replace(grant, binding, hash("different bot"), 1))
	run(false, flag, "apply", enrollmentUser, key)
	write(access+"current", strings.Replace(grant, fmt.Sprint(until), "1", 1))
	run(false, flag, "preview", enrollmentUser)
	write(access+"current", grant)
	write(access+"worker.json", worker+" ")
	run(false, flag, "preview", enrollmentUser)
	write(access+"worker.json", worker)
	unchanged()
	run(true, flag, "apply", enrollmentUser, key)
	next := read(home + "worker.json")
	if read(access+"worker.json") != next || read(access+"current") != strings.Replace(grant, hash(worker), hash(next), 1) {
		t.Fatal("pairing or deadline changed")
	}
	// Simulate a crash with the final two files still at the old version.
	write(access+"worker.json", worker)
	write(access+"current", grant)
	run(false, flag, "commit", enrollmentUser, key)
	interrupted := run(true, flag, "preview", enrollmentUser)
	if !strings.Contains(interrupted, key) || !strings.Contains(interrupted, `"state":"staged"`) {
		t.Fatal("missing interruption recovery")
	}
	write(access+"current", strings.Replace(grant, binding, hash("third version"), 1))
	run(false, flag, "rollback", enrollmentUser, key)
	write(access+"current", grant)
	run(true, flag, "rollback", enrollmentUser, key)
	unchanged()
	run(true, flag, "apply", enrollmentUser, key)
	run(true, flag, "commit", enrollmentUser, key)
	checkFamilyCapabilities(t, root, bot, true)
	if !strings.Contains(run(true, flag, "preview", enrollmentUser), `"state":"unchanged"`) {
		t.Fatal("not idempotent")
	}
	run(false, flag, "apply", enrollmentUser, key)
	for _, g := range []string{"Sent", "Drafts", "Trash", "Archive", "Spam", "organize", "folders", "attachments", "empty_trash", "empty_spam", "groups", "rsvp", "upload", "file_edit", "tree_write", "event_edit", "event_create", "send", "draft", "content"} {
		if !strings.Contains(next, `"`+g+`"`) {
			t.Fatal("missing", g)
		}
	}
	for _, g := range []string{"event_delete", "calendar_admin", "acl", "shares", "filters", "schedule"} {
		if strings.Contains(next, `"`+g+`"`) {
			t.Fatal("unexpected", g)
		}
	}
	for _, term := range []string{`"worker_event_delete":true`, `"worker_rsvp":true`, `"calendar-2":"shared"`, `"@blocked.invalid"`} {
		if !strings.Contains(read(home+"policy.json"), term) {
			t.Fatal("policy missing", term)
		}
	}
	adminPreview := func(paths ...string) string {
		result := run(true, append([]string{flag, "preview-admin", enrollmentUser}, paths...)...)
		var view struct {
			Review string
			Add    map[string]any
		}
		if json.Unmarshal([]byte(result), &view) != nil || len(view.Review) != 64 || view.Add["worker_calendar_admin"] != true {
			t.Fatal("admin preview", result)
		}
		return view.Review
	}
	run(false, flag, "preview-admin", enrollmentUser, "/", "team", "Shared")
	run(false, flag, "preview-admin", enrollmentUser, "Private", "team", "Private/Nested")
	withShare := adminPreview("Private", "team", "Shared")
	run(false, flag, "apply-admin", enrollmentUser, withShare, "Private", "team", "Different")
	run(true, flag, "apply-admin", enrollmentUser, withShare, "Private", "team", "Shared")
	if !strings.Contains(read(home+"worker.json"), `"acl"`) || !strings.Contains(read(home+"policy.json"), `"drive_root":"Private"`) {
		t.Fatal("share handoff")
	}
	run(true, flag, "rollback", enrollmentUser, withShare)
	if read(home+"worker.json") != next {
		t.Fatal("admin rollback")
	}
	adminKey := adminPreview()
	run(false, flag, "apply", enrollmentUser, adminKey)
	run(true, flag, "apply-admin", enrollmentUser, adminKey)
	run(true, flag, "commit", enrollmentUser, adminKey)
	for _, grantName := range []string{"filters", "schedule", "calendar_admin"} {
		if !strings.Contains(read(access+"worker.json"), `"`+grantName+`"`) {
			t.Fatal("missing admin", grantName)
		}
	}
	if !strings.Contains(read(home+"policy.json"), `"drive_root":"/"`) || !strings.Contains(run(true, flag, "preview-admin", enrollmentUser), `"state":"unchanged"`) {
		t.Fatal("unstable admin policy")
	}
	if read(home+"config.json") != "untouched" || read(home+"sync-contacts.json") != "checkpoint" {
		t.Fatal("DAV changed")
	}
}

// Exercise the real per-request worker against this same synthetic access
// directory. The worker accepts only its public test token under /tmp.
func checkFamilyCapabilities(t *testing.T, root, token string, full bool) {
	t.Helper()
	worker := os.Getenv("PROTONSYNC_BLOOD_BIN")
	if worker == "" {
		return
	}
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"capabilities","arguments":{}}}`
	cmd := exec.Command(worker)
	cmd.Env = []string{"PROTONSYNC_REMOTE_LABEL=test", "PROTONSYNC_REMOTE_FIXTURE=" + root, "PROTONSYNC_AUTH_HOST=auth.example.invalid", "PROTONSYNC_MCP_HOST=mcp.example.invalid", fmt.Sprintf("PROTONSYNC_REMOTE_UID=%d", os.Getuid())}
	cmd.Stdin = strings.NewReader(fmt.Sprintf("POST /mcp/test HTTP/1.1\r\nHost: mcp.example.invalid\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", token, len(body), body))
	out := string(fixture[[]byte](t)(cmd.Output()))
	if !strings.HasPrefix(out, "HTTP/1.1 200 ") || strings.Contains(out, token) {
		t.Fatal("bot lost authorization")
	}
	for _, key := range []string{"delete_event", "upload_file", "empty_trash", "save_contact_group", "rsvp_event"} {
		if strings.Contains(out, `"`+key+`"`) != full {
			t.Fatalf("unexpected %s access (want %v)", key, full)
		}
	}
}
