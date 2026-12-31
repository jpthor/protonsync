//go:build vmfixture

package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	srp "github.com/ProtonMail/go-srp"
	pgp "github.com/ProtonMail/gopenpgp/v2/crypto"
)

// Only the native mock owner accepts this public synthetic identity.
func TestWebJoin(t *testing.T) {
	t.Run("separate devices", func(t *testing.T) { webJoin(t, false, "both") })
	t.Run("select all", func(t *testing.T) { webJoin(t, true, "both") })
	t.Run("agent only", func(t *testing.T) { webJoin(t, true, "agent") })
	t.Run("contacts only", func(t *testing.T) { webJoin(t, true, "contacts") })
	t.Run("profile cannot go outside Proton", func(t *testing.T) { webJoin(t, true, "external") })
	t.Run("old browser no email consent", func(t *testing.T) { webJoin(t, true, "legacy") })
	t.Run("Android only", func(t *testing.T) { webJoin(t, false, "android") })
}
func webJoin(t *testing.T, all bool, mode string) {
	bin := os.Getenv("PROTONSYNC_AUTH_MOCK_BIN")
	if bin == "" || os.Getuid() == 0 {
		t.Skip("requires nonroot mock owner")
	}
	root := fixture[string](t)(os.MkdirTemp("/tmp", "join-"))
	defer os.RemoveAll(root)
	home := root + "/auth"
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	label := "family-" + digest(enrollmentUser)[:16]
	ticket := strings.Repeat("c", 64)
	if err := os.MkdirAll(root+"/test/access", 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(root+"/"+name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("test/permit", fmt.Sprintf("%s|%d", digest(ticket), time.Now().Unix()+3600))
	write("calendars.json", `{"Code":1000,"Calendars":[{"ID":"original","Members":[{"Email":"fixture@example.invalid","Name":"Mine","Color":"#273eb2"}]},{"ID":"shared","Members":[{"Name":"Someone else","AddressID":"other"},{"Name":"Shared","AddressID":"fixture-address","Color":"#8080FF"}]}]}`)
	ring, _, pub := mailFixture(t)
	write("keys.json", string(driveJSON(record{"Code": 1000, "RecipientType": 1, "Keys": []record{{"PublicKey": pub}}})))
	if mode == "external" {
		write("keys.json", `{"Code":1000,"RecipientType":2,"Keys":[]}`)
	}
	write("draft.json", `{"Code":1000,"Message":{"ID":"profile-draft"}}`)
	write("upload.json", `{"Code":1000,"Attachment":{"ID":"profile-file"}}`)
	write("send.json", `{"Code":1000,"Sent":{"ID":"profile-sent"}}`)
	socket := root + "/socket"
	listener := fixture[*net.UnixListener](t)(net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"}))
	defer listener.Close()
	serve := func() *exec.Cmd {
		file := fixture[*os.File](t)(listener.File())
		defer file.Close()
		cmd := exec.Command(bin, "--web-join")
		cmd.ExtraFiles = []*os.File{file}
		cmd.Env = []string{"PROTONSYNC_AUTH_DIR=" + home, "PROTONSYNC_MOCK_DIR=" + root, "VM_ENROLL_FIXTURE=1", "VM_MAIL_CAPTURE=1",
			"PROTONSYNC_JOIN_FP=" + strings.Repeat("F", 40), "PROTONSYNC_REMOTE_LABEL=" + label,
			fmt.Sprintf("PROTONSYNC_JOIN_WORKER=%d", os.Getuid()+1), "PROTONSYNC_AUTH_HOST=auth.example.invalid",
			"PROTONSYNC_MCP_HOST=mcp.example.invalid", "PROTONSYNC_DAV_HOST=dav.example.invalid"}
		if all {
			cmd.Env = append(cmd.Env, "VM_ENROLL_SEND=1")
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		return cmd
	}
	cmd := serve()
	nonce := ""
	var cookies []*http.Cookie
	call := func(action string, fields record, status int) record {
		t.Helper()
		c := fixture[net.Conn](t)(net.Dial("unix", socket))
		defer c.Close()
		c.SetDeadline(time.Now().Add(10 * time.Second))
		fields["action"] = action
		if action != "pair" && fields["ticket"] == nil {
			fields["ticket"] = ticket
		}
		if action != "pair" && nonce != "" {
			fields["nonce"] = nonce
		}
		data := driveJSON(fields)
		fmt.Fprintf(c, "POST /join/%s HTTP/1.1\r\nHost: auth.example.invalid\r\nOrigin: https://auth.example.invalid\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", label, len(data), data)
		resp := fixture[*http.Response](t)(http.ReadResponse(bufio.NewReader(c), nil))
		defer resp.Body.Close()
		if resp.StatusCode != status || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected %s response %d", action, resp.StatusCode)
		}
		if action == "approve" {
			cookies = resp.Cookies()
		}
		if status != 200 {
			return nil
		}
		out := fixture[[]byte](t)(io.ReadAll(resp.Body))
		if bytes.Contains(out, []byte("fixture-access")) || bytes.Contains(out, []byte("fixture-refresh")) || bytes.Contains(out, []byte("PrivateKey")) {
			t.Fatal("owner data in response")
		}
		var result record
		if err := json.Unmarshal(out, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	bearer := "vm1_" + strings.Repeat("a", 64)
	binding := digest("protonsync-agent-v1|" + label + "|auth.example.invalid|mcp.example.invalid|" + bearer)
	call("pair", record{"digest": binding}, 403)
	if wrong := call("begin", record{"address": "wrong@example.invalid"}, 200); wrong["step"] != "address" {
		t.Fatal("wrong address was not distinguished", wrong)
	}
	if stale := call("begin", record{"address": enrollmentUser, "ticket": strings.Repeat("1", 64)}, 200); stale["step"] != "invalid_link" {
		t.Fatal("superseded ticket was not distinguished", stale)
	}
	call("begin", record{"address": enrollmentUser, "password": "unexpected"}, 403)
	begin := call("begin", record{"address": enrollmentUser}, 200)
	nonce = begin["nonce"].(string)
	info := begin["info"].(map[string]any)
	auth := fixture[*srp.Auth](t)(srp.NewAuth(4, enrollmentUser, []byte(enrollmentPassword), info["Salt"].(string), info["Modulus"].(string), info["ServerEphemeral"].(string)))
	proofs := fixture[*srp.Proofs](t)(auth.GenerateProofs(2048))
	call("approve", record{"consent": true}, 403)
	challenge := call("proof", record{"client": proofs.ClientEphemeral, "proof": proofs.ClientProof}, 200)
	if challenge["proof"] != base64.StdEncoding.EncodeToString(proofs.ExpectedServerProof) || challenge["second"] != true {
		t.Fatal("server proof or factor missing")
	}
	unlock := call("confirm", record{"factor": "123456"}, 200)
	salt := fixture[[]byte](t)(base64.StdEncoding.DecodeString(unlock["salt"].(string)))
	derived := fixture[[]byte](t)(srp.MailboxPassword([]byte(enrollmentPassword), salt))
	if choice := call("unlock", record{"derived": string(derived[len(derived)-31:])}, 200); choice["step"] != "approve" || choice["send"] != all || !strings.Contains(fmt.Sprint(choice["calendars"]), "Shared") || strings.Contains(fmt.Sprint(choice["calendars"]), "Someone else") {
		t.Fatal("no consent prompt")
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("persisted before consent")
	}
	call("pair", record{"digest": binding}, 403)
	old := call("offer", record{}, 200)["link"].(string)
	link := call("offer", record{}, 200)["link"].(string)
	if len(link) != 64 || link == old || link == ticket || link == nonce {
		t.Fatal("offer not independent")
	}
	call("pair", record{"digest": binding, "link": old}, 403)
	call("pair", record{"digest": binding, "link": ticket}, 403)
	call("pair", record{"digest": bearer, "link": link}, 403)
	if call("status", record{}, 200)["step"] != "waiting" {
		t.Fatal("unexpected match")
	}
	pair := call("pair", record{"digest": binding, "link": link}, 200)
	if pair["receipt"] != nil || pair["code"] != nil || pair["expires"].(float64) > float64(time.Now().Unix()+300) {
		t.Fatal("unexpected pairing response")
	}
	call("pair", record{"digest": digest("other"), "link": link}, 403)
	receipt := call("status", record{}, 200)["receipt"].(string)
	if len(receipt) != 64 || receipt == link || receipt == ticket {
		t.Fatal("approval not bound to browser")
	}
	call("status", record{"ticket": link}, 403)
	rejected := call("approve", record{"consent": true, "permissions": record{"agent": true, "content": true}, "calendars": []string{}}, 200)
	if rejected["step"] != "approve" || rejected["retry"] != true {
		t.Fatal("granular permission keys were accepted", rejected)
	}
	if resume := call("resume", record{}, 200); resume["step"] != "approve" {
		t.Fatal("failed approval dropped the session", resume)
	}
	if call("approve", record{"consent": true, "receipt": link, "permissions": record{"mail": true}, "calendars": []string{}}, 200)["step"] != "expired" {
		t.Fatal("incorrect confirmation")
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("published before browser approval")
	}
	permissions := record{"mail": true, "iphone": true, "android": true, "phone_calendar": true}
	if all {
		for _, k := range []string{"drive", "calendar", "contacts", "mail_admin", "calendar_admin"} {
			permissions[k] = true
		}
	}
	calendars := []string{"original", "shared"}
	if mode != "both" {
		permissions = record{"iphone": mode != "android", "android": mode == "android"}
		calendars = []string{}
	}
	if all && mode != "legacy" {
		permissions["email_setup"] = true
		if mode == "agent" {
			permissions = record{"mail": true, "email_setup": true}
		}
		if mode == "both" || mode == "agent" {
			permissions["setup_link"] = true
		}
	}
	noMailMutation(t, root, "draft", "upload", "send")
	confirm := record{"consent": true, "permissions": permissions, "calendars": calendars}
	if mode == "both" && !all {
		confirm["receipt"] = receipt
	}
	done := call("approve", confirm, 200)
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	var mailed string
	if all && mode != "external" && mode != "legacy" {
		secrets := []string{ticket, nonce, bearer, link, receipt}
		if mode != "agent" {
			secrets = append(secrets, done["iphone"].(string), cookies[0].Value)
		}
		mailed = checkSetupMail(t, root, ring, label, mode, done, secrets)
	} else {
		noMailMutation(t, root, "draft", "upload", "send")
	}
	if permissions["setup_link"] == true {
		prefix := "https://auth.example.invalid/connect.txt#" + label + "."
		bot, ok := done["bot_link"].(string)
		until := int64(done["claim_until"].(float64))
		if !ok || !strings.HasPrefix(bot, prefix) || len(bot) != len(prefix)+64 || done["paired"] != nil || until < time.Now().Unix()+259180 || until > time.Now().Unix()+259200 {
			t.Fatal("missing pending link")
		}
		secret := strings.TrimPrefix(bot, prefix)
		pending := string(fixture[[]byte](t)(os.ReadFile(home + "/pending-agent")))
		if strings.Contains(pending, secret) {
			t.Fatal("unhashed link")
		}
		for _, name := range []string{"worker.json", "current"} {
			if _, err := os.Stat(root + "/test/access/" + name); !os.IsNotExist(err) {
				t.Fatal("access before redemption")
			}
		}
		// An expired invitation cannot start a login but must not shorten the independently authorized link.
		write("test/permit", digest(ticket)+"|1")
		claim := serve()
		if expired := call("begin", record{"address": enrollmentUser}, 200); expired["step"] != "invalid_link" {
			t.Fatal("expired invitation started login", expired)
		}
		call("pair", record{"digest": binding, "link": ticket}, 403)
		call("pair", record{"digest": binding, "link": secret, "extra": true}, 403)
		write("auth/pending-agent", strings.Replace(pending, fmt.Sprint(until), "1", 1))
		call("pair", record{"digest": binding, "link": secret}, 403)
		write("auth/pending-agent", pending)
		claimed := call("pair", record{"digest": binding, "link": secret}, 200)
		if err := claim.Wait(); err != nil || claimed["active"] != true || claimed["step"] != "pair" {
			t.Fatal("claim failed")
		}
		write("test/permit", fmt.Sprintf("%s|%d", digest(ticket), time.Now().Unix()+3600))
		reject := serve()
		call("pair", record{"digest": digest("another bot"), "link": secret}, 403)
		if !strings.Contains(string(fixture[[]byte](t)(os.ReadFile(root+"/test/access/current"))), binding) {
			t.Fatal("claim replaced")
		}
		if err := reject.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		reject.Wait()
		if mode == "agent" {
			if done["iphone"] != nil || done["android"] != nil || len(cookies) > 0 {
				t.Fatal("phone granted")
			}
			return
		}
	} else if done["bot_link"] != nil {
		t.Fatal("extra agent link")
	}
	if mode == "android" {
		if done["android"] == nil || done["iphone_profile"] != nil || len(cookies) != 0 {
			t.Fatal("unexpected Android handoff")
		}
		if _, err := os.Stat(home + "/iphone-profile"); !os.IsNotExist(err) {
			t.Fatal("unexpected profile")
		}
		if done["username"] != enrollmentUser {
			t.Fatal("android username", done["username"])
		}
		password := done["android"].(string)
		header := "Basic " + base64.StdEncoding.EncodeToString([]byte(enrollmentUser+":"+password))
		legacy := "Basic " + base64.StdEncoding.EncodeToString([]byte(label+":"+password))
		config := string(fixture[[]byte](t)(os.ReadFile(filepath.Join(home, "config.json"))))
		if !strings.Contains(config, digest(header)) || strings.Contains(config, digest(legacy)) || strings.Contains(config, password) {
			t.Fatal("DAV pairing")
		}
		return
	}
	if done["iphone_profile"] != true || len(cookies) != 1 {
		t.Fatal("missing profile handoff")
	}
	if done["signed"] != nil {
		t.Fatal("unsigned deployment claimed a signed profile")
	}
	cookie := cookies[0]
	if cookie.Name != "__Host-protonsync-"+label || cookie.Path != "/" || cookie.Domain != "" || !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.MaxAge != 900 || len(cookie.Value) != 64 || cookie.Value == ticket || cookie.Value == nonce {
		t.Fatal("invalid profile cookie")
	}
	download := func(value string, status int) string {
		t.Helper()
		c := fixture[net.Conn](t)(net.Dial("unix", socket))
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprintf(c, "GET /join/%s?iphone.mobileconfig HTTP/1.1\r\nHost: auth.example.invalid\r\nCookie: unrelated=1; %s=%s\r\n\r\n", label, cookie.Name, value)
		resp := fixture[*http.Response](t)(http.ReadResponse(bufio.NewReader(c), nil))
		defer resp.Body.Close()
		xml := string(fixture[[]byte](t)(io.ReadAll(resp.Body)))
		if resp.StatusCode != status || resp.Header.Get("Cache-Control") != "no-store" || status == 403 && xml != "" {
			t.Fatalf("profile response %d, expected %d", resp.StatusCode, status)
		}
		if status == 200 && (resp.Header.Get("Content-Type") != "application/x-apple-aspen-config" || !strings.Contains(resp.Header.Get("Content-Disposition"), "ProtonSync.mobileconfig")) {
			t.Fatal("incorrect profile headers")
		}
		return xml
	}
	getter := serve()
	download("", 403)
	download(ticket, 403)
	xml := download(cookie.Value, 200)
	if mailed != "" && xml != mailed {
		t.Fatal("emailed and downloaded profiles differ")
	}
	if err := getter.Wait(); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{cookie.Value, nonce, ticket, bearer, done["iphone"].(string), "Password"} {
		if strings.Contains(xml, secret) {
			t.Fatal("secret in profile")
		}
	}
	if done["username"] != enrollmentUser {
		t.Fatal("iphone username", done["username"])
	}
	if strings.Contains(xml, "com.apple.caldav.account") != (mode == "both") {
		t.Fatal("wrong calendar scope")
	}
	for _, kind := range []string{"CardDAV", "CalDAV"} {
		if kind == "CalDAV" && mode != "both" {
			continue
		}
		for _, field := range []string{"Username</key><string>" + enrollmentUser + "</string>", "UseSSL</key><true/>", "PrincipalURL</key><string>https://dav.example.invalid:443/protonsync/</string>", "Port</key><integer>443</integer>", "HostName</key><string>dav.example.invalid</string>"} {
			if !strings.Contains(xml, "<key>"+kind+field) {
				t.Fatal("profile missing", kind, field)
			}
		}
	}
	if mode != "both" {
		if strings.Contains(string(fixture[[]byte](t)(os.ReadFile(home+"/policy.json"))), `"send"`) {
			t.Fatal("persistent send grant")
		}
		write("auth/iphone-profile", digest(cookie.Value)+"|1|false")
		serve()
		download(cookie.Value, 403)
		return
	}
	if !all && done["paired"] != true || done["bearer"] != nil || done["step"] != "done" || done["iphone"] == done["android"] || done["username"] != enrollmentUser {
		t.Fatal("incomplete handoff")
	}
	worker := string(fixture[[]byte](t)(os.ReadFile(root + "/test/access/worker.json")))
	if strings.Contains(worker, "original") || strings.Contains(worker, `"services":[]`) == all {
		t.Fatal("phone grants leaked into agent")
	}
	if all {
		for _, g := range []string{"filters", "schedule", "calendar_admin", "send", "draft", "content", "organize", "folders", "attachments", "empty_trash", "empty_spam", "calendar", "contacts", "drive", "tree", "download", "upload", "file_edit", "tree_write", "event_edit", "event_create", "rsvp", "contact_create", "contact_edit", "contact_details", "groups"} {
			if !strings.Contains(worker, `"`+g+`"`) {
				t.Fatal("missing permission", g)
			}
		}
		policy := string(fixture[[]byte](t)(os.ReadFile(home + "/policy.json")))
		for _, g := range []string{`"worker_calendar":true`, `"worker_event_create":true`, `"worker_event_edit":true`, `"worker_event_delete":true`, `"worker_contacts":true`, `"contact_write":true`, `"contact_delete":true`, `"calendar_write":true`, `"calendar_delete":true`, `"drive_root":"/"`, `"Trash"`, `"groups"`} {
			if !strings.Contains(policy, g) {
				t.Fatal("missing policy grant", g)
			}
		}
	}
	grant := string(fixture[[]byte](t)(os.ReadFile(root + "/test/access/current")))
	if !strings.Contains(grant, binding) {
		t.Fatal("invalid bearer binding")
	}
	config := string(fixture[[]byte](t)(os.ReadFile(filepath.Join(home, "config.json"))))
	for _, want := range []string{"Mine", "Shared", "273EB2", "8080FF", "calendar-2"} {
		if !strings.Contains(config, want) {
			t.Fatal("missing calendar metadata", want)
		}
	}
	var phone struct {
		Devices []struct {
			Label, Scope string
			Pins         []string `json:"calendar_identities"`
		}
	}
	if json.Unmarshal([]byte(config), &phone) != nil || len(phone.Devices) != 2 {
		t.Fatal("missing phone grants")
	}
	for _, device := range []string{"iphone", "android"} {
		ok := false
		for _, d := range phone.Devices {
			if d.Label == device && d.Scope == "sync" && len(d.Pins) == 2 && d.Pins[0] != d.Pins[1] {
				ok = true
			}
		}
		if !ok {
			t.Fatal("missing two-way contact and calendar grant", device)
		}
		password := done[device].(string)
		header := "Basic " + base64.StdEncoding.EncodeToString([]byte(enrollmentUser+":"+password))
		legacy := "Basic " + base64.StdEncoding.EncodeToString([]byte(label+":"+password))
		if !strings.Contains(config, digest(header)) || strings.Contains(config, digest(legacy)) || strings.Contains(config, password) {
			t.Fatal("DAV pairing")
		}
	}
	// An upgrade must repair a pre-existing pair without replacing its devices,
	// changing its sync binding, or transferring a grant to another calendar.
	legacy := strings.NewReplacer(`"title":"Mine"`, `"title":"(unnamed)"`, `"title":"Shared"`, `"title":"(unnamed)"`).Replace(config)
	write("auth/config.json", legacy)
	if err := os.Mkdir(home+"/mock-adapter", 0711); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home+"/mock-adapter", 0711); err != nil {
		t.Fatal(err)
	}
	owner := exec.Command(bin, "--serve-agent")
	write("users.json", `{"Code":1000,"User":{"ID":"fixture-owner"}}`)
	write("addresses.json", `{"Code":1000,"Addresses":[{"ID":"fixture-address","Email":"fixture@example.invalid","Status":1,"Send":1,"Keys":[{"ID":"fixture-key","Primary":1,"PrivateKey":"fixture"}]}]}`)
	owner.Env = []string{"PROTONSYNC_AUTH_DIR=" + home, "PROTONSYNC_MOCK_DIR=" + root}
	if err := owner.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { owner.Process.Kill(); owner.Wait() }()
	var labels []byte
	for i := 0; i < 100; i++ {
		labels, _ = os.ReadFile(home + "/calendar-labels.json")
		if len(labels) > 0 {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	var resolved map[string]map[string]string
	if json.Unmarshal(labels, &resolved) != nil || len(resolved) != 2 {
		t.Fatal("missing legacy metadata")
	}
	for id, want := range map[string]string{"original": "Mine", "shared": "Shared"} {
		pin := digest(`["calendar","fixture-owner","` + id + `"]`)
		if resolved[pin]["title"] != want {
			t.Fatal("wrong legacy metadata")
		}
	}
	if got := string(fixture[[]byte](t)(os.ReadFile(home + "/config.json"))); got != legacy {
		t.Fatal("device or sync binding changed")
	}
	serve()
	call("pair", record{"digest": binding}, 403)
	if call("begin", record{"address": enrollmentUser}, 200)["step"] != "used" {
		t.Fatal("replay accepted")
	}
}

func TestWebJoinRecovery(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_AUTH_MOCK_BIN")
	if bin == "" || os.Getuid() == 0 {
		t.Skip("requires nonroot mock owner")
	}
	root := fixture[string](t)(os.MkdirTemp("/tmp", "join-recovery-"))
	defer os.RemoveAll(root)
	home := root + "/auth"
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	label := "family-" + digest(enrollmentUser)[:16]
	ticket := strings.Repeat("c", 64)
	if err := os.MkdirAll(root+"/test/access", 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(root+"/"+name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("test/permit", fmt.Sprintf("%s|%d", digest(ticket), time.Now().Unix()+3600))
	write("calendars.json", `{"Code":1000,"Calendars":[{"ID":"original","Members":[{"Email":"fixture@example.invalid","Name":"Mine","Color":"#273eb2"}]}]}`)
	socket := root + "/socket"
	listener := fixture[*net.UnixListener](t)(net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"}))
	defer listener.Close()
	file := fixture[*os.File](t)(listener.File())
	defer file.Close()
	cmd := exec.Command(bin, "--web-join")
	cmd.ExtraFiles = []*os.File{file}
	cmd.Env = []string{"PROTONSYNC_AUTH_DIR=" + home, "PROTONSYNC_MOCK_DIR=" + root, "VM_ENROLL_FIXTURE=1", "VM_MOCK_HV=pending",
		"PROTONSYNC_JOIN_FP=" + strings.Repeat("F", 40), "PROTONSYNC_REMOTE_LABEL=" + label,
		fmt.Sprintf("PROTONSYNC_JOIN_WORKER=%d", os.Getuid()+1), "PROTONSYNC_AUTH_HOST=auth.example.invalid",
		"PROTONSYNC_MCP_HOST=mcp.example.invalid", "PROTONSYNC_DAV_HOST=dav.example.invalid"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	nonce := ""
	call := func(action string, fields record, status int) record {
		t.Helper()
		c := fixture[net.Conn](t)(net.Dial("unix", socket))
		defer c.Close()
		c.SetDeadline(time.Now().Add(10 * time.Second))
		fields["action"] = action
		if fields["ticket"] == nil {
			fields["ticket"] = ticket
		}
		if nonce != "" {
			fields["nonce"] = nonce
		}
		data := driveJSON(fields)
		fmt.Fprintf(c, "POST /join/%s HTTP/1.1\r\nHost: auth.example.invalid\r\nOrigin: https://auth.example.invalid\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", label, len(data), data)
		resp := fixture[*http.Response](t)(http.ReadResponse(bufio.NewReader(c), nil))
		defer resp.Body.Close()
		if resp.StatusCode != status || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected %s response %d", action, resp.StatusCode)
		}
		if status != 200 {
			return nil
		}
		var result record
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	begin := call("begin", record{"address": enrollmentUser}, 200)
	nonce = begin["nonce"].(string)
	info := begin["info"].(map[string]any)
	auth := fixture[*srp.Auth](t)(srp.NewAuth(4, enrollmentUser, []byte(enrollmentPassword), info["Salt"].(string), info["Modulus"].(string), info["ServerEphemeral"].(string)))
	proofs := fixture[*srp.Proofs](t)(auth.GenerateProofs(2048))
	challenge := call("proof", record{"client": proofs.ClientEphemeral, "proof": proofs.ClientProof}, 200)
	if challenge["step"] != "verify" || challenge["url"] == nil {
		t.Fatal("expected verification challenge")
	}
	early := call("verify", record{}, 200)
	if early["step"] != "verify" || early["retry"] != true || early["url"] != challenge["url"] {
		t.Fatal("premature verification dropped the session", early)
	}
	resume := call("resume", record{}, 200)
	if resume["step"] != "verify" || resume["url"] != challenge["url"] {
		t.Fatal("refresh could not resume verification", resume)
	}
	write("hv.ready", "1")
	confirm := call("verify", record{}, 200)
	if confirm["step"] != "confirm" || confirm["second"] != true {
		t.Fatal("verification did not continue", confirm)
	}
	wrong := call("confirm", record{"factor": "000000"}, 200)
	if wrong["step"] != "confirm" || wrong["retry"] != true {
		t.Fatal("wrong authenticator code reset enrollment", wrong)
	}
	again := call("resume", record{}, 200)
	if again["step"] != "confirm" {
		t.Fatal("confirm step lost after retry", again)
	}
	unlock := call("confirm", record{"factor": "123456"}, 200)
	if unlock["step"] != "unlock" {
		t.Fatal("correct code rejected after retry", unlock)
	}
	salt := fixture[[]byte](t)(base64.StdEncoding.DecodeString(unlock["salt"].(string)))
	derived := fixture[[]byte](t)(srp.MailboxPassword([]byte(enrollmentPassword), salt))
	bad := call("unlock", record{"derived": strings.Repeat("x", 31)}, 200)
	if bad["step"] != "unlock" || bad["retry"] != true {
		t.Fatal("wrong mailbox password reset enrollment", bad)
	}
	if choice := call("unlock", record{"derived": string(derived[len(derived)-31:])}, 200); choice["step"] != "approve" {
		t.Fatal("mailbox unlock failed after retry")
	}
	if call("cancel", record{}, 200)["step"] != "cancelled" {
		t.Fatal("cancel failed")
	}
	if call("resume", record{}, 403) != nil {
		t.Fatal("cancelled session still resumed")
	}
}

func TestWebJoinVerify(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_AUTH_MOCK_BIN")
	if bin == "" || os.Getuid() == 0 {
		t.Skip("requires nonroot mock owner")
	}
	root := fixture[string](t)(os.MkdirTemp("/tmp", "join-verify-"))
	defer os.RemoveAll(root)
	home := root + "/auth"
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	label := "family-" + digest(enrollmentUser)[:16]
	ticket := strings.Repeat("c", 64)
	if err := os.MkdirAll(root+"/test/access", 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(root+"/"+name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("test/permit", fmt.Sprintf("%s|%d", digest(ticket), time.Now().Unix()+3600))
	write("calendars.json", `{"Code":1000,"Calendars":[{"ID":"original","Members":[{"Email":"fixture@example.invalid","Name":"Mine","Color":"#273eb2"}]}]}`)
	socket := root + "/socket"
	listener := fixture[*net.UnixListener](t)(net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"}))
	defer listener.Close()
	start := func() *exec.Cmd {
		file := fixture[*os.File](t)(listener.File())
		defer file.Close()
		cmd := exec.Command(bin, "--web-join")
		cmd.ExtraFiles = []*os.File{file}
		cmd.Env = []string{"PROTONSYNC_AUTH_DIR=" + home, "PROTONSYNC_MOCK_DIR=" + root, "VM_ENROLL_FIXTURE=1", "VM_MOCK_HV=pending",
			"PROTONSYNC_JOIN_FP=" + strings.Repeat("F", 40), "PROTONSYNC_REMOTE_LABEL=" + label,
			fmt.Sprintf("PROTONSYNC_JOIN_WORKER=%d", os.Getuid()+1), "PROTONSYNC_AUTH_HOST=auth.example.invalid",
			"PROTONSYNC_MCP_HOST=mcp.example.invalid", "PROTONSYNC_DAV_HOST=dav.example.invalid"}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		return cmd
	}
	nonce := ""
	call := func(action string, fields record, status int) record {
		t.Helper()
		c := fixture[net.Conn](t)(net.Dial("unix", socket))
		defer c.Close()
		c.SetDeadline(time.Now().Add(10 * time.Second))
		fields["action"] = action
		if fields["ticket"] == nil {
			fields["ticket"] = ticket
		}
		if nonce != "" && action != "begin" {
			fields["nonce"] = nonce
		}
		data := driveJSON(fields)
		fmt.Fprintf(c, "POST /join/%s HTTP/1.1\r\nHost: auth.example.invalid\r\nOrigin: https://auth.example.invalid\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", label, len(data), data)
		resp := fixture[*http.Response](t)(http.ReadResponse(bufio.NewReader(c), nil))
		defer resp.Body.Close()
		if resp.StatusCode != status || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected %s response %d", action, resp.StatusCode)
		}
		if status != 200 {
			return nil
		}
		var result record
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	prove := func() record {
		t.Helper()
		begin := call("begin", record{"address": enrollmentUser}, 200)
		nonce = begin["nonce"].(string)
		info := begin["info"].(map[string]any)
		auth := fixture[*srp.Auth](t)(srp.NewAuth(4, enrollmentUser, []byte(enrollmentPassword), info["Salt"].(string), info["Modulus"].(string), info["ServerEphemeral"].(string)))
		proofs := fixture[*srp.Proofs](t)(auth.GenerateProofs(2048))
		return call("proof", record{"client": proofs.ClientEphemeral, "proof": proofs.ClientProof}, 200)
	}

	cmd := start()
	challenge := prove()
	if challenge["step"] != "verify" || challenge["url"] == nil {
		t.Fatal("expected verification challenge", challenge)
	}
	write("hv.rotate", "1")
	rotated := call("verify", record{}, 200)
	if rotated["step"] != "verify" || rotated["url"] == challenge["url"] || !strings.Contains(fmt.Sprint(rotated["url"]), "fixture-rotated") {
		t.Fatal("rotated verification URL was discarded", rotated)
	}
	if err := os.Remove(root + "/hv.rotate"); err != nil {
		t.Fatal(err)
	}
	write("hv.ready", "1")
	confirm := call("verify", record{}, 200)
	if confirm["step"] != "confirm" {
		t.Fatal("rotated challenge could not continue", confirm)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()

	_ = os.Remove(root + "/hv.ready")
	nonce = ""
	start()
	challenge = prove()
	if challenge["step"] != "verify" {
		t.Fatal("expected verification challenge", challenge)
	}
	write("hv.fail", "1")
	failed := call("verify", record{}, 200)
	if failed["step"] != "begin" || failed["retry"] != true {
		t.Fatal("non-9001 verification error stayed on verify", failed)
	}
	if failed["reason"] != "verify" {
		t.Fatal("missing verification failure reason", failed)
	}
	if failed["http_status"] != float64(422) || failed["proton_code"] != float64(8002) {
		t.Fatal("missing numeric verification failure codes", failed)
	}
	nonce = ""
	again := call("begin", record{"address": enrollmentUser}, 200)
	if again["step"] != "proof" {
		t.Fatal("begin after verification failure failed", again)
	}
}

func TestWebJoinAuthCodes(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_AUTH_MOCK_BIN")
	if bin == "" || os.Getuid() == 0 {
		t.Skip("requires nonroot mock owner")
	}
	cases := []struct {
		name, fail         string
		httpStatus, proton float64
		direct             bool
	}{
		{"wrong password", "8002", 422, 8002, false},
		{"expired session", "10001", 422, 10001, false},
		{"consumed session", "2001", 422, 2001, false},
		{"verification token", "12087", 422, 12087, false},
		{"rate limited", "429", 429, 429, false},
		{"generic upstream", "5003", 500, 5003, false},
		{"direct proof", "", 422, 8002, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture[string](t)(os.MkdirTemp("/tmp", "join-codes-"))
			defer os.RemoveAll(root)
			home := root + "/auth"
			digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
			label := "family-" + digest(enrollmentUser)[:16]
			ticket := strings.Repeat("c", 64)
			if err := os.MkdirAll(root+"/test/access", 0700); err != nil {
				t.Fatal(err)
			}
			write := func(name, data string) {
				t.Helper()
				if err := os.WriteFile(root+"/"+name, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write("test/permit", fmt.Sprintf("%s|%d", digest(ticket), time.Now().Unix()+3600))
			write("calendars.json", `{"Code":1000,"Calendars":[{"ID":"original","Members":[{"Email":"fixture@example.invalid","Name":"Mine","Color":"#273eb2"}]}]}`)
			socket := root + "/socket"
			listener := fixture[*net.UnixListener](t)(net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"}))
			defer listener.Close()
			file := fixture[*os.File](t)(listener.File())
			defer file.Close()
			var stderr bytes.Buffer
			cmd := exec.Command(bin, "--web-join")
			cmd.ExtraFiles = []*os.File{file}
			cmd.Stderr = &stderr
			mode := "VM_MOCK_HV=pending"
			if tc.direct {
				mode = "VM_MOCK_HV=reject"
			}
			cmd.Env = []string{"PROTONSYNC_AUTH_DIR=" + home, "PROTONSYNC_MOCK_DIR=" + root, "VM_ENROLL_FIXTURE=1", mode,
				"PROTONSYNC_JOIN_FP=" + strings.Repeat("F", 40), "PROTONSYNC_REMOTE_LABEL=" + label,
				fmt.Sprintf("PROTONSYNC_JOIN_WORKER=%d", os.Getuid()+1), "PROTONSYNC_AUTH_HOST=auth.example.invalid",
				"PROTONSYNC_MCP_HOST=mcp.example.invalid", "PROTONSYNC_DAV_HOST=dav.example.invalid"}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
			nonce := ""
			call := func(action string, fields record) record {
				t.Helper()
				c := fixture[net.Conn](t)(net.Dial("unix", socket))
				defer c.Close()
				c.SetDeadline(time.Now().Add(10 * time.Second))
				fields["action"] = action
				fields["ticket"] = ticket
				if nonce != "" && action != "begin" {
					fields["nonce"] = nonce
				}
				data := driveJSON(fields)
				fmt.Fprintf(c, "POST /join/%s HTTP/1.1\r\nHost: auth.example.invalid\r\nOrigin: https://auth.example.invalid\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", label, len(data), data)
				resp := fixture[*http.Response](t)(http.ReadResponse(bufio.NewReader(c), nil))
				defer resp.Body.Close()
				if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-store" {
					t.Fatalf("unexpected %s response %d", action, resp.StatusCode)
				}
				var result record
				if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
					t.Fatal(err)
				}
				return result
			}
			begin := call("begin", record{"address": enrollmentUser})
			nonce = begin["nonce"].(string)
			info := begin["info"].(map[string]any)
			auth := fixture[*srp.Auth](t)(srp.NewAuth(4, enrollmentUser, []byte(enrollmentPassword), info["Salt"].(string), info["Modulus"].(string), info["ServerEphemeral"].(string)))
			proofs := fixture[*srp.Proofs](t)(auth.GenerateProofs(2048))
			var failed record
			if tc.direct {
				failed = call("proof", record{"client": proofs.ClientEphemeral, "proof": proofs.ClientProof})
			} else {
				challenge := call("proof", record{"client": proofs.ClientEphemeral, "proof": proofs.ClientProof})
				if challenge["step"] != "verify" {
					t.Fatal("expected verification challenge", challenge)
				}
				write("hv.fail", tc.fail)
				failed = call("verify", record{})
			}
			if failed["step"] != "begin" || failed["retry"] != true {
				t.Fatal("auth failure did not reset to begin", failed)
			}
			wantReason := "verify"
			if tc.direct {
				wantReason = "proof"
			}
			if failed["reason"] != wantReason || failed["http_status"] != tc.httpStatus || failed["proton_code"] != tc.proton {
				t.Fatal("missing numeric auth failure codes", failed)
			}
			raw, _ := json.Marshal(failed)
			for _, secret := range []string{enrollmentUser, enrollmentPassword, ticket, nonce, "PRIVATE", "fixture-access", "fixture-refresh"} {
				if bytes.Contains(raw, []byte(secret)) {
					t.Fatal("secret in retry response")
				}
			}
			if tc.proton == 8002 {
				nonce = ""
				again := call("begin", record{"address": enrollmentUser})
				if again["step"] != "proof" || again["nonce"] == nil {
					t.Fatal("bad password could not restart sign-in for the invited address", again)
				}
			}
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			cmd.Wait()
			diag := stderr.String()
			wantStep := "verify"
			if tc.direct {
				wantStep = "proof"
			}
			want := fmt.Sprintf("web-join upstream failure step=%s stage=proof http=%d code=%d", wantStep, int(tc.httpStatus), int(tc.proton))
			if !strings.Contains(diag, want) {
				t.Fatal("missing sanitized diagnostic", diag)
			}
			for _, secret := range []string{enrollmentUser, enrollmentPassword, ticket, "PRIVATE", "fixture-access", "synthetic-verification"} {
				if strings.Contains(diag, secret) {
					t.Fatal("secret in diagnostic", diag)
				}
			}
		})
	}
}

func TestWebJoinBegin(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_AUTH_MOCK_BIN")
	if bin == "" || os.Getuid() == 0 {
		t.Skip("requires nonroot mock owner")
	}
	root := fixture[string](t)(os.MkdirTemp("/tmp", "join-begin-"))
	defer os.RemoveAll(root)
	home := root + "/auth"
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	label := "family-" + digest(enrollmentUser)[:16]
	ticket := strings.Repeat("c", 64)
	if err := os.MkdirAll(root+"/test/access", 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(root+"/"+name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("test/permit", fmt.Sprintf("%s|%d", digest(ticket), time.Now().Unix()+3600))
	write("calendars.json", `{"Code":1000,"Calendars":[{"ID":"original","Members":[{"Email":"fixture@example.invalid","Name":"Mine","Color":"#273eb2"}]}]}`)
	socket := root + "/socket"
	listener := fixture[*net.UnixListener](t)(net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"}))
	defer listener.Close()
	serve := func() *exec.Cmd {
		file := fixture[*os.File](t)(listener.File())
		defer file.Close()
		cmd := exec.Command(bin, "--web-join")
		cmd.ExtraFiles = []*os.File{file}
		cmd.Env = []string{"PROTONSYNC_AUTH_DIR=" + home, "PROTONSYNC_MOCK_DIR=" + root, "VM_ENROLL_FIXTURE=1",
			"PROTONSYNC_JOIN_FP=" + strings.Repeat("F", 40), "PROTONSYNC_REMOTE_LABEL=" + label,
			fmt.Sprintf("PROTONSYNC_JOIN_WORKER=%d", os.Getuid()+1), "PROTONSYNC_AUTH_HOST=auth.example.invalid",
			"PROTONSYNC_MCP_HOST=mcp.example.invalid", "PROTONSYNC_DAV_HOST=dav.example.invalid"}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		return cmd
	}
	cmd := serve()
	post := func(body string, status int) (record, []byte) {
		t.Helper()
		c := fixture[net.Conn](t)(net.Dial("unix", socket))
		defer c.Close()
		c.SetDeadline(time.Now().Add(10 * time.Second))
		fmt.Fprintf(c, "POST /join/%s HTTP/1.1\r\nHost: auth.example.invalid\r\nOrigin: https://auth.example.invalid\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", label, len(body), body)
		resp := fixture[*http.Response](t)(http.ReadResponse(bufio.NewReader(c), nil))
		defer resp.Body.Close()
		raw := fixture[[]byte](t)(io.ReadAll(resp.Body))
		if resp.StatusCode != status || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected begin response %d %s", resp.StatusCode, raw)
		}
		if status != 200 {
			if len(raw) != 0 {
				t.Fatalf("rejected begin leaked a body %s", raw)
			}
			return nil, raw
		}
		var result record
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		return result, raw
	}
	beginBody := func(extra string) string {
		body := fmt.Sprintf(`{"action":"begin","ticket":"%s","address":"%s"%s}`, ticket, enrollmentUser, extra)
		return body
	}

	if _, raw := post(fmt.Sprintf(`{"action":"begin","ticket":"%s","address":"wrong@example.invalid"}`, ticket), 200); !bytes.Contains(raw, []byte(`"step":"address"`)) || bytes.Contains(raw, []byte(enrollmentUser)) {
		t.Fatal("address mismatch response", string(raw))
	}
	if stale, raw := post(fmt.Sprintf(`{"action":"begin","ticket":"%s","address":"%s"}`, strings.Repeat("1", 64), enrollmentUser), 200); stale["step"] != "invalid_link" || bytes.Contains(raw, []byte(ticket)) {
		t.Fatal("superseded ticket response", stale, string(raw))
	}
	post(beginBody(`,"nonce":null`), 403)
	post(beginBody(`,"nonce":"`+strings.Repeat("d", 64)+`"`), 403)

	first, _ := post(beginBody(""), 200)
	if first["step"] != "proof" || first["nonce"] == nil {
		t.Fatal("begin without nonce failed", first)
	}
	retry, _ := post(beginBody(""), 200)
	if retry["step"] != "proof" || retry["nonce"] == first["nonce"] {
		t.Fatal("post-recovery begin retry failed", retry)
	}
	if third, _ := post(beginBody(""), 200); third["step"] != "proof" {
		t.Fatal("third begin failed", third)
	}
	if fourth, _ := post(beginBody(""), 200); fourth["step"] != "proof" {
		t.Fatal("fourth begin failed", fourth)
	}
	limited, raw := post(beginBody(""), 200)
	if limited["step"] != "attempts" || bytes.Contains(raw, []byte(enrollmentUser)) {
		t.Fatal("attempt limit was not distinguished", limited, string(raw))
	}

	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	write("test/permit", digest(ticket)+"|1")
	serve()
	expired, raw := post(beginBody(""), 200)
	if expired["step"] != "invalid_link" || bytes.Contains(raw, []byte(ticket)) || bytes.Contains(raw, []byte(enrollmentUser)) {
		t.Fatal("expired invitation response", expired, string(raw))
	}
}

func checkSetupMail(t *testing.T, root string, ring *pgp.KeyRing, label, mode string, done record, secrets []string) string {
	t.Helper()
	draft := mailRecord(t, root, "draft.request")["Message"].(record)
	to := draft["ToList"].([]any)
	if len(to) != 1 || to[0].(record)["Address"] != enrollmentUser || draft["Sender"].(record)["Address"] != enrollmentUser || len(draft["CCList"].([]any)) != 0 || len(draft["BCCList"].([]any)) != 0 || draft["Subject"] != "Your ProtonSync setup" {
		t.Fatal("unexpected profile message")
	}
	packages := mailRecord(t, root, "send.request")["Packages"].([]any)
	pack := packages[0].(record)
	targets := pack["Addresses"].(record)
	if len(packages) != 1 || len(targets) != 1 || pack["Type"] != float64(1) || targets[enrollmentUser] == nil {
		t.Fatal("not an internal self-send")
	}
	target := targets[enrollmentUser].(record)
	decode := func(v any) []byte { return fixture[[]byte](t)(base64.StdEncoding.DecodeString(v.(string))) }
	open := func(packet any, data []byte) string {
		encrypted := pgp.NewPGPSplitMessage(decode(packet), data).GetPGPMessage()
		return string(fixture[*pgp.PlainMessage](t)(ring.Decrypt(encrypted, nil, pgp.GetUnixTime())).GetBinary())
	}

	body := strings.ReplaceAll(open(target["BodyKeyPacket"], decode(pack["Body"])), "\r\n", "\n")
	if link, ok := done["bot_link"].(string); ok {
		if !strings.Contains(body, "Connect me to ProtonSync\n"+link) || !strings.Contains(body, "72 hours") {
			t.Fatal("email and browser links differ")
		}
	} else if strings.Contains(body, "connect.txt") {
		t.Fatal("agent link without consent")
	}
	for _, secret := range secrets {
		if strings.Contains(body, secret) {
			t.Fatal("unexpected credential in email")
		}
	}
	if mode == "agent" {
		noMailMutation(t, root, "upload")
		if strings.Contains(body, "mobileconfig") {
			t.Fatal("unexpected profile")
		}
		return ""
	}
	calendars := mode == "both"
	raw := fixture[[]byte](t)(os.ReadFile(root + "/upload.request"))
	reader := multipart.NewReader(bytes.NewReader(raw), string(raw[2:62]))
	fields := map[string][]byte{}
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		fields[part.FormName()] = fixture[[]byte](t)(io.ReadAll(part))
	}
	if string(fields["Filename"]) != "ProtonSync.mobileconfig" || string(fields["MIMEType"]) != "application/x-apple-aspen-config" || string(fields["MessageID"]) != "profile-draft" {
		t.Fatal("wrong profile metadata")
	}
	xml := open(target["AttachmentKeyPackets"].(record)["profile-file"], fields["DataPacket"])
	if !strings.Contains(xml, "com.apple.carddav.account") || strings.Contains(xml, "com.apple.caldav.account") != calendars || !strings.Contains(xml, "Username</key><string>"+enrollmentUser+"</string>") || !strings.Contains(body, "ProtonSync.mobileconfig") || !strings.Contains(body, "dav.example.invalid") || !strings.Contains(body, "Phone username: "+enrollmentUser) {
		t.Fatal("wrong profile or instructions")
	}
	for _, secret := range secrets {
		if strings.Contains(xml+body, secret) {
			t.Fatal("secret in profile email")
		}
	}
	return xml
}

func generateProfileSignChain(t *testing.T, dir string) (cert, key, ca string) {
	t.Helper()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("openssl", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("openssl %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("ca.cnf", "[req]\ndistinguished_name=dn\nx509_extensions=v3_ca\nprompt=no\n[dn]\nCN=ProtonSync Profile Test CA\n[v3_ca]\nbasicConstraints=critical,CA:TRUE\nkeyUsage=critical,keyCertSign,cRLSign\n")
	write("int.cnf", "[req]\ndistinguished_name=dn\nprompt=no\n[dn]\nCN=ProtonSync Profile Intermediate\n[v3_int]\nbasicConstraints=critical,CA:TRUE,pathlen:0\nkeyUsage=critical,keyCertSign,cRLSign\n")
	write("leaf.cnf", "[req]\ndistinguished_name=dn\nprompt=no\n[dn]\nCN=auth.example.invalid\n[v3_leaf]\nbasicConstraints=CA:FALSE\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=emailProtection\n")
	run("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "2", "-config", "ca.cnf", "-keyout", "ca.key", "-out", "ca.crt")
	run("req", "-newkey", "rsa:2048", "-nodes", "-config", "int.cnf", "-keyout", "intermediate.key", "-out", "intermediate.csr")
	run("x509", "-req", "-in", "intermediate.csr", "-CA", "ca.crt", "-CAkey", "ca.key", "-CAcreateserial", "-days", "2", "-extfile", "int.cnf", "-extensions", "v3_int", "-out", "intermediate.crt")
	run("req", "-newkey", "rsa:2048", "-nodes", "-config", "leaf.cnf", "-keyout", "leaf.key", "-out", "leaf.csr")
	run("x509", "-req", "-in", "leaf.csr", "-CA", "intermediate.crt", "-CAkey", "intermediate.key", "-CAcreateserial", "-days", "2", "-extfile", "leaf.cnf", "-extensions", "v3_leaf", "-out", "leaf.crt")
	leaf := fixture[[]byte](t)(os.ReadFile(filepath.Join(dir, "leaf.crt")))
	intermediate := fixture[[]byte](t)(os.ReadFile(filepath.Join(dir, "intermediate.crt")))
	chain := append(append([]byte{}, leaf...), intermediate...)
	if err := os.WriteFile(filepath.Join(dir, "chain.crt"), chain, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "chain.crt.extra"), intermediate, 0600); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "chain.crt"), filepath.Join(dir, "leaf.key"), filepath.Join(dir, "ca.crt")
}

func TestWebJoinSignedProfile(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_AUTH_MOCK_BIN")
	if bin == "" || os.Getuid() == 0 {
		t.Skip("requires nonroot mock owner")
	}
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("requires openssl")
	}
	root := fixture[string](t)(os.MkdirTemp("/tmp", "join-signed-"))
	defer os.RemoveAll(root)
	home := root + "/auth"
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	label := "family-" + digest(enrollmentUser)[:16]
	ticket := strings.Repeat("c", 64)
	if err := os.MkdirAll(root+"/test/access", 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(root+"/"+name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("test/permit", fmt.Sprintf("%s|%d", digest(ticket), time.Now().Unix()+3600))
	write("calendars.json", `{"Code":1000,"Calendars":[{"ID":"original","Members":[{"Email":"fixture@example.invalid","Name":"Mine","Color":"#273eb2"}]}]}`)
	_, _, pub := mailFixture(t)
	write("keys.json", string(driveJSON(record{"Code": 1000, "RecipientType": 1, "Keys": []record{{"PublicKey": pub}}})))
	cert, key, ca := generateProfileSignChain(t, root)
	socket := root + "/socket"
	listener := fixture[*net.UnixListener](t)(net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"}))
	defer listener.Close()
	serve := func(sign bool) *exec.Cmd {
		file := fixture[*os.File](t)(listener.File())
		defer file.Close()
		cmd := exec.Command(bin, "--web-join")
		cmd.ExtraFiles = []*os.File{file}
		cmd.Env = []string{"PROTONSYNC_AUTH_DIR=" + home, "PROTONSYNC_MOCK_DIR=" + root, "VM_ENROLL_FIXTURE=1",
			"PROTONSYNC_JOIN_FP=" + strings.Repeat("F", 40), "PROTONSYNC_REMOTE_LABEL=" + label,
			fmt.Sprintf("PROTONSYNC_JOIN_WORKER=%d", os.Getuid()+1), "PROTONSYNC_AUTH_HOST=auth.example.invalid",
			"PROTONSYNC_MCP_HOST=mcp.example.invalid", "PROTONSYNC_DAV_HOST=dav.example.invalid"}
		if sign {
			cmd.Env = append(cmd.Env, "PROTONSYNC_PROFILE_SIGN_CERT="+cert, "PROTONSYNC_PROFILE_SIGN_KEY="+key)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		return cmd
	}
	nonce := ""
	var cookies []*http.Cookie
	call := func(action string, fields record) record {
		t.Helper()
		c := fixture[net.Conn](t)(net.Dial("unix", socket))
		defer c.Close()
		c.SetDeadline(time.Now().Add(10 * time.Second))
		fields["action"] = action
		fields["ticket"] = ticket
		if action != "begin" && nonce != "" {
			fields["nonce"] = nonce
		}
		data := driveJSON(fields)
		fmt.Fprintf(c, "POST /join/%s HTTP/1.1\r\nHost: auth.example.invalid\r\nOrigin: https://auth.example.invalid\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", label, len(data), data)
		resp := fixture[*http.Response](t)(http.ReadResponse(bufio.NewReader(c), nil))
		defer resp.Body.Close()
		if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected %s response %d", action, resp.StatusCode)
		}
		if action == "approve" {
			cookies = resp.Cookies()
		}
		var result record
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	finish := func(sign bool) (record, []byte) {
		t.Helper()
		cmd := serve(sign)
		begin := call("begin", record{"address": enrollmentUser})
		nonce = begin["nonce"].(string)
		info := begin["info"].(map[string]any)
		auth := fixture[*srp.Auth](t)(srp.NewAuth(4, enrollmentUser, []byte(enrollmentPassword), info["Salt"].(string), info["Modulus"].(string), info["ServerEphemeral"].(string)))
		proofs := fixture[*srp.Proofs](t)(auth.GenerateProofs(2048))
		challenge := call("proof", record{"client": proofs.ClientEphemeral, "proof": proofs.ClientProof})
		if challenge["second"] != true {
			t.Fatal("missing factor", challenge)
		}
		unlock := call("confirm", record{"factor": "123456"})
		salt := fixture[[]byte](t)(base64.StdEncoding.DecodeString(unlock["salt"].(string)))
		derived := fixture[[]byte](t)(srp.MailboxPassword([]byte(enrollmentPassword), salt))
		if choice := call("unlock", record{"derived": string(derived[len(derived)-31:])}); choice["step"] != "approve" {
			t.Fatal("no consent prompt", choice)
		}
		done := call("approve", record{"consent": true, "permissions": record{"iphone": true}, "calendars": []string{}})
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		if done["iphone_profile"] != true || len(cookies) != 1 {
			t.Fatal("missing profile handoff", done)
		}
		getter := serve(sign)
		c := fixture[net.Conn](t)(net.Dial("unix", socket))
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprintf(c, "GET /join/%s?iphone.mobileconfig HTTP/1.1\r\nHost: auth.example.invalid\r\nCookie: %s=%s\r\n\r\n", label, cookies[0].Name, cookies[0].Value)
		resp := fixture[*http.Response](t)(http.ReadResponse(bufio.NewReader(c), nil))
		defer resp.Body.Close()
		body := fixture[[]byte](t)(io.ReadAll(resp.Body))
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/x-apple-aspen-config" {
			t.Fatalf("profile response %d", resp.StatusCode)
		}
		if err := getter.Wait(); err != nil {
			t.Fatal(err)
		}
		return done, body
	}

	done, signed := finish(true)
	if done["signed"] != true {
		t.Fatal("approval omitted signed profile flag", done)
	}
	if bytes.HasPrefix(signed, []byte("<?xml ")) {
		t.Fatal("signed profile was served as raw XML")
	}
	signedPath := filepath.Join(root, "signed.der")
	xmlPath := filepath.Join(root, "verified.xml")
	if err := os.WriteFile(signedPath, signed, 0600); err != nil {
		t.Fatal(err)
	}
	verify := exec.Command("openssl", "cms", "-verify", "-inform", "DER", "-in", signedPath, "-CAfile", ca, "-purpose", "any", "-out", xmlPath)
	if out, err := verify.CombinedOutput(); err != nil {
		t.Fatalf("CMS verify failed: %v\n%s", err, out)
	}
	xml := string(fixture[[]byte](t)(os.ReadFile(xmlPath)))
	if !strings.HasPrefix(xml, "<?xml ") || !strings.Contains(xml, "com.apple.carddav.account") || !strings.Contains(xml, "Username</key><string>"+enrollmentUser+"</string>") {
		t.Fatal("verified CMS payload is not the mobileconfig XML", xml)
	}
	if strings.Contains(xml, enrollmentPassword) {
		t.Fatal("secret in signed profile")
	}

	if err := os.RemoveAll(home); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root+"/test/access", 0700); err != nil {
		t.Fatal(err)
	}
	write("test/permit", fmt.Sprintf("%s|%d", digest(ticket), time.Now().Unix()+3600))
	nonce = ""
	cookies = nil
	unsignedDone, unsigned := finish(false)
	if unsignedDone["signed"] != nil {
		t.Fatal("unsigned fallback claimed a signature", unsignedDone)
	}
	if !bytes.HasPrefix(unsigned, []byte("<?xml ")) || !strings.Contains(string(unsigned), "com.apple.carddav.account") {
		t.Fatal("unsigned fallback did not return XML")
	}
}

func TestWebJoinAuthDir(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_AUTH_MOCK_BIN")
	if bin == "" || os.Getuid() == 0 {
		t.Skip("requires nonroot mock owner")
	}
	t.Run("leftover adapter identity", func(t *testing.T) {
		webJoinAuthDir(t, "identity")
	})
	t.Run("empty existing directory", func(t *testing.T) {
		webJoinAuthDir(t, "empty")
	})
	t.Run("unexpected leftover file", func(t *testing.T) {
		webJoinAuthDir(t, "blocked")
	})
	t.Run("interrupted replacement", func(t *testing.T) {
		webJoinAuthDir(t, "interrupted")
	})
}

func webJoinAuthDir(t *testing.T, mode string) {
	t.Helper()
	bin := os.Getenv("PROTONSYNC_AUTH_MOCK_BIN")
	root := fixture[string](t)(os.MkdirTemp("/tmp", "join-authdir-"))
	defer os.RemoveAll(root)
	home := root + "/auth"
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	label := "family-" + digest(enrollmentUser)[:16]
	ticket := strings.Repeat("c", 64)
	if err := os.MkdirAll(root+"/test/access", 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(root+"/"+name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("test/permit", fmt.Sprintf("%s|%d", digest(ticket), time.Now().Unix()+3600))
	write("calendars.json", `{"Code":1000,"Calendars":[{"ID":"original","Members":[{"Email":"fixture@example.invalid","Name":"Mine","Color":"#273eb2"}]}]}`)
	_, _, pub := mailFixture(t)
	write("keys.json", string(driveJSON(record{"Code": 1000, "RecipientType": 1, "Keys": []record{{"PublicKey": pub}}})))
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	identity := "leftover-adapter-identity"
	switch mode {
	case "identity":
		if err := os.WriteFile(home+"/adapter.identity", []byte(identity), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(home+"/protonlite.lock", []byte("lock"), 0600); err != nil {
			t.Fatal(err)
		}
	case "blocked":
		if err := os.WriteFile(home+"/adapter.identity", []byte(identity), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(home+"/notes.txt", []byte("unexpected"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(root+"/.join.blood-tmp-stale", 0700); err != nil {
			t.Fatal(err)
		}
	case "interrupted":
		if err := os.WriteFile(home+"/adapter.identity", []byte(identity), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(home, root+"/.join.blood-prev"); err != nil {
			t.Fatal(err)
		}
	}
	socket := root + "/socket"
	listener := fixture[*net.UnixListener](t)(net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"}))
	defer listener.Close()
	file := fixture[*os.File](t)(listener.File())
	defer file.Close()
	var stderr bytes.Buffer
	cmd := exec.Command(bin, "--web-join")
	cmd.ExtraFiles = []*os.File{file}
	cmd.Stderr = &stderr
	cmd.Env = []string{"PROTONSYNC_AUTH_DIR=" + home, "PROTONSYNC_MOCK_DIR=" + root, "VM_ENROLL_FIXTURE=1",
		"PROTONSYNC_JOIN_FP=" + strings.Repeat("F", 40), "PROTONSYNC_REMOTE_LABEL=" + label,
		fmt.Sprintf("PROTONSYNC_JOIN_WORKER=%d", os.Getuid()+1), "PROTONSYNC_AUTH_HOST=auth.example.invalid",
		"PROTONSYNC_MCP_HOST=mcp.example.invalid", "PROTONSYNC_DAV_HOST=dav.example.invalid"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	nonce := ""
	call := func(action string, fields record) record {
		t.Helper()
		c := fixture[net.Conn](t)(net.Dial("unix", socket))
		defer c.Close()
		c.SetDeadline(time.Now().Add(10 * time.Second))
		fields["action"] = action
		fields["ticket"] = ticket
		if action != "begin" && nonce != "" {
			fields["nonce"] = nonce
		}
		data := driveJSON(fields)
		fmt.Fprintf(c, "POST /join/%s HTTP/1.1\r\nHost: auth.example.invalid\r\nOrigin: https://auth.example.invalid\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", label, len(data), data)
		resp := fixture[*http.Response](t)(http.ReadResponse(bufio.NewReader(c), nil))
		defer resp.Body.Close()
		if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected %s response %d", action, resp.StatusCode)
		}
		var result record
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	begin := call("begin", record{"address": enrollmentUser})
	nonce = begin["nonce"].(string)
	info := begin["info"].(map[string]any)
	auth := fixture[*srp.Auth](t)(srp.NewAuth(4, enrollmentUser, []byte(enrollmentPassword), info["Salt"].(string), info["Modulus"].(string), info["ServerEphemeral"].(string)))
	proofs := fixture[*srp.Proofs](t)(auth.GenerateProofs(2048))
	if challenge := call("proof", record{"client": proofs.ClientEphemeral, "proof": proofs.ClientProof}); challenge["second"] != true {
		t.Fatal("missing factor", challenge)
	}
	unlock := call("confirm", record{"factor": "123456"})
	salt := fixture[[]byte](t)(base64.StdEncoding.DecodeString(unlock["salt"].(string)))
	derived := fixture[[]byte](t)(srp.MailboxPassword([]byte(enrollmentPassword), salt))
	if choice := call("unlock", record{"derived": string(derived[len(derived)-31:])}); choice["step"] != "approve" {
		t.Fatal("no consent prompt", choice)
	}
	done := call("approve", record{"consent": true, "permissions": record{"iphone": true}, "calendars": []string{}})
	orphans := func() []string {
		t.Helper()
		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".join.") {
				names = append(names, entry.Name())
			}
		}
		return names
	}
	if mode == "blocked" {
		if done["step"] != "approve" || done["retry"] != true || done["reason"] != "publish" {
			t.Fatal("blocked auth dir did not return a visible approve error", done)
		}
		if _, err := os.Stat(home + "/policy.json"); !os.IsNotExist(err) {
			t.Fatal("blocked approve published enrollment")
		}
		if got, err := os.ReadFile(home + "/adapter.identity"); err != nil || string(got) != identity {
			t.Fatal("blocked approve dropped adapter.identity")
		}
		if names := orphans(); len(names) != 0 {
			t.Fatal("orphaned staging directories", names)
		}
		if err := os.Remove(home + "/notes.txt"); err != nil {
			t.Fatal(err)
		}
		done = call("approve", record{"consent": true, "permissions": record{"iphone": true}, "calendars": []string{}})
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err, stderr.String())
	}
	if mode == "blocked" && !strings.Contains(stderr.String(), "web-join publish failure") {
		t.Fatal("missing publish failure log", stderr.String())
	}
	if done["step"] != "done" || done["iphone_profile"] != true {
		t.Fatal("enrollment did not finish", done)
	}
	if _, err := os.Stat(home + "/policy.json"); err != nil {
		t.Fatal("missing published policy", err)
	}
	if names := orphans(); len(names) != 0 {
		t.Fatal("orphaned staging directories", names)
	}
	if mode == "identity" || mode == "blocked" || mode == "interrupted" {
		got, err := os.ReadFile(home + "/adapter.identity")
		if err != nil || string(got) != identity {
			t.Fatal("adapter.identity was not preserved", err, string(got))
		}
	}
}
