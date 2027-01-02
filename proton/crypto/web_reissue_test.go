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
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	srp "github.com/ProtonMail/go-srp"
)

func TestWebJoinReissue(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_AUTH_MOCK_BIN")
	if bin == "" || os.Getuid() == 0 {
		t.Skip("requires nonroot mock owner")
	}
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("requires openssl")
	}
	root := fixture[string](t)(os.MkdirTemp("/tmp", "join-reissue-"))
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
	var logs bytes.Buffer
	var current *exec.Cmd
	serve := func() *exec.Cmd {
		if current != nil && current.Process != nil {
			current.Process.Kill()
			current.Wait()
		}
		file := fixture[*os.File](t)(listener.File())
		defer file.Close()
		cmd := exec.Command(bin, "--web-join")
		cmd.ExtraFiles = []*os.File{file}
		cmd.Env = []string{"PROTONSYNC_AUTH_DIR=" + home, "PROTONSYNC_MOCK_DIR=" + root, "VM_ENROLL_FIXTURE=1",
			"PROTONSYNC_JOIN_FP=" + strings.Repeat("F", 40), "PROTONSYNC_REMOTE_LABEL=" + label,
			fmt.Sprintf("PROTONSYNC_JOIN_WORKER=%d", os.Getuid()+1), "PROTONSYNC_AUTH_HOST=auth.example.invalid",
			"PROTONSYNC_MCP_HOST=mcp.example.invalid", "PROTONSYNC_DAV_HOST=dav.example.invalid",
			"PROTONSYNC_PROFILE_SIGN_CERT=" + cert, "PROTONSYNC_PROFILE_SIGN_KEY=" + key}
		cmd.Stderr = &logs
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		current = cmd
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		return cmd
	}
	nonce := ""
	activeTicket := ticket
	var cookies []*http.Cookie
	call := func(action string, fields record, status int) record {
		t.Helper()
		c := fixture[net.Conn](t)(net.Dial("unix", socket))
		defer c.Close()
		c.SetDeadline(time.Now().Add(10 * time.Second))
		fields["action"] = action
		if fields["ticket"] == nil {
			fields["ticket"] = activeTicket
		}
		if action != "begin" && nonce != "" {
			fields["nonce"] = nonce
		}
		data := driveJSON(fields)
		fmt.Fprintf(c, "POST /join/%s HTTP/1.1\r\nHost: auth.example.invalid\r\nOrigin: https://auth.example.invalid\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", label, len(data), data)
		resp := fixture[*http.Response](t)(http.ReadResponse(bufio.NewReader(c), nil))
		defer resp.Body.Close()
		if resp.StatusCode != status || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected %s response %d", action, resp.StatusCode)
		}
		if action == "approve" || action == "reissue" {
			cookies = resp.Cookies()
		}
		if status != 200 {
			return nil
		}
		out := fixture[[]byte](t)(io.ReadAll(resp.Body))
		var result record
		if err := json.Unmarshal(out, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	signIn := func() {
		t.Helper()
		begin := call("begin", record{"address": enrollmentUser}, 200)
		if begin["step"] != "proof" {
			t.Fatal("sign-in did not start", begin)
		}
		nonce = begin["nonce"].(string)
		info := begin["info"].(map[string]any)
		auth := fixture[*srp.Auth](t)(srp.NewAuth(4, enrollmentUser, []byte(enrollmentPassword), info["Salt"].(string), info["Modulus"].(string), info["ServerEphemeral"].(string)))
		proofs := fixture[*srp.Proofs](t)(auth.GenerateProofs(2048))
		if challenge := call("proof", record{"client": proofs.ClientEphemeral, "proof": proofs.ClientProof}, 200); challenge["second"] != true {
			t.Fatal("missing factor", challenge)
		}
		unlock := call("confirm", record{"factor": "123456"}, 200)
		salt := fixture[[]byte](t)(base64.StdEncoding.DecodeString(unlock["salt"].(string)))
		derived := fixture[[]byte](t)(srp.MailboxPassword([]byte(enrollmentPassword), salt))
		if next := call("unlock", record{"derived": string(derived[len(derived)-31:])}, 200); next["step"] != "approve" && next["step"] != "reissue" {
			t.Fatal("unlock failed", next)
		}
	}
	cmd := serve()
	signIn()
	done := call("approve", record{"consent": true, "permissions": record{"iphone": true, "android": true, "phone_calendar": true}, "calendars": []string{"original"}}, 200)
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if done["iphone"] == nil || done["android"] == nil || done["signed"] != true {
		t.Fatal("enrollment missing phone credentials", done)
	}
	oldIPhone, oldAndroid := done["iphone"].(string), done["android"].(string)
	iphoneHash := digest("Basic " + base64.StdEncoding.EncodeToString([]byte(enrollmentUser+":"+oldIPhone)))
	androidHash := digest("Basic " + base64.StdEncoding.EncodeToString([]byte(enrollmentUser+":"+oldAndroid)))
	config := string(fixture[[]byte](t)(os.ReadFile(home + "/config.json")))
	if !strings.Contains(config, iphoneHash) || !strings.Contains(config, androidHash) {
		t.Fatal("enrollment hashes missing")
	}
	policy := string(fixture[[]byte](t)(os.ReadFile(home + "/policy.json")))
	journal := `{"sync":"keep"}`
	if err := os.WriteFile(home+"/sync-contacts.json", []byte(journal), 0600); err != nil {
		t.Fatal(err)
	}

	serve()
	if used := call("begin", record{"address": enrollmentUser}, 200); used["step"] != "used" {
		t.Fatal("consumed invitation started recovery", used)
	}
	if used := call("reissue", record{"confirm": true}, 200); used["step"] != "used" || used["iphone"] != nil {
		t.Fatal("unauthenticated invite rotated credentials", used)
	}

	issue := func() string {
		t.Helper()
		cli := exec.Command(bin, "--family-reissue", enrollmentUser, "iphone")
		cli.Env = []string{"PROTONSYNC_AUTH_DIR=" + home, "PROTONSYNC_MOCK_DIR=" + root, "VM_ENROLL_FIXTURE=1",
			"PROTONSYNC_AUTH_HOST=auth.example.invalid"}
		out, err := cli.CombinedOutput()
		if err != nil {
			t.Fatalf("reissue cli: %v %s", err, out)
		}
		text := string(out)
		if strings.Contains(text, oldIPhone) || strings.Contains(text, oldAndroid) || strings.Contains(text, enrollmentPassword) {
			t.Fatal("cli leaked a secret")
		}
		const marker = ".reissue."
		i := strings.Index(text, marker)
		if i < 0 {
			t.Fatal("missing reissue url", text)
		}
		token := strings.TrimSpace(text[i+len(marker):])
		if n := strings.IndexByte(token, '\n'); n >= 0 {
			token = token[:n]
		}
		if len(token) != 64 {
			t.Fatal("bad reissue token", text)
		}
		return token
	}

	token := issue()
	activeTicket = token
	nonce = ""
	serve()
	call("reissue", record{"confirm": true, "ticket": token}, 403)
	signIn()
	if ready := call("resume", record{}, 200); ready["step"] != "reissue" || ready["device"] != "iphone" {
		t.Fatal("missing confirmation step", ready)
	}
	call("reissue", record{}, 403)
	replaced := call("reissue", record{"confirm": true}, 200)
	if replaced["step"] != "done" || replaced["iphone"] == nil || replaced["android"] != nil || replaced["iphone_profile"] != true || replaced["signed"] != true || replaced["phone_calendar"] != true {
		t.Fatal("reissue did not return a signed iPhone handoff", replaced)
	}
	newIPhone := replaced["iphone"].(string)
	if newIPhone == "" || newIPhone == oldIPhone || newIPhone == oldAndroid {
		t.Fatal("iphone password was not rotated")
	}
	if len(cookies) != 1 {
		t.Fatal("missing profile cookie")
	}
	cookie := cookies[0]
	download := func(value string, status int) []byte {
		t.Helper()
		c := fixture[net.Conn](t)(net.Dial("unix", socket))
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprintf(c, "GET /join/%s?iphone.mobileconfig HTTP/1.1\r\nHost: auth.example.invalid\r\nCookie: %s=%s\r\n\r\n", label, cookie.Name, value)
		resp := fixture[*http.Response](t)(http.ReadResponse(bufio.NewReader(c), nil))
		defer resp.Body.Close()
		body := fixture[[]byte](t)(io.ReadAll(resp.Body))
		if resp.StatusCode != status {
			t.Fatalf("profile response %d, expected %d", resp.StatusCode, status)
		}
		return body
	}
	serve()
	signed := download(cookie.Value, 200)
	if bytes.HasPrefix(signed, []byte("<?xml ")) {
		t.Fatal("reissued profile was served as raw XML")
	}
	signedPath := filepath.Join(root, "reissue.der")
	xmlPath := filepath.Join(root, "reissue.xml")
	if err := os.WriteFile(signedPath, signed, 0600); err != nil {
		t.Fatal(err)
	}
	verify := exec.Command("openssl", "cms", "-verify", "-inform", "DER", "-in", signedPath, "-CAfile", ca, "-purpose", "any", "-out", xmlPath)
	if out, err := verify.CombinedOutput(); err != nil {
		t.Fatalf("CMS verify failed: %v\n%s", err, out)
	}
	xml := string(fixture[[]byte](t)(os.ReadFile(xmlPath)))
	if !strings.Contains(xml, "com.apple.carddav.account") || !strings.Contains(xml, "Username</key><string>"+enrollmentUser+"</string>") {
		t.Fatal("verified CMS payload is not the mobileconfig XML", xml)
	}
	if strings.Contains(xml, newIPhone) || strings.Contains(xml, oldIPhone) {
		t.Fatal("secret in reissued profile")
	}

	updated := string(fixture[[]byte](t)(os.ReadFile(home + "/config.json")))
	newHash := digest("Basic " + base64.StdEncoding.EncodeToString([]byte(enrollmentUser+":"+newIPhone)))
	if strings.Contains(updated, iphoneHash) || !strings.Contains(updated, newHash) || !strings.Contains(updated, androidHash) {
		t.Fatal("rotation did not replace only the iPhone credential")
	}
	if string(fixture[[]byte](t)(os.ReadFile(home+"/policy.json"))) != policy {
		t.Fatal("policy changed")
	}
	if string(fixture[[]byte](t)(os.ReadFile(home+"/sync-contacts.json"))) != journal {
		t.Fatal("sync journal changed")
	}
	if strings.Contains(updated, newIPhone) || strings.Contains(updated, oldIPhone) || strings.Contains(updated, oldAndroid) {
		t.Fatal("plaintext password stored")
	}

	nonce = ""
	activeTicket = ticket
	serve()
	if used := call("begin", record{"address": enrollmentUser}, 200); used["step"] != "used" {
		t.Fatal("consumed invitation recovered credentials", used)
	}
	activeTicket = token
	nonce = ""
	serve()
	if replay := call("begin", record{"address": enrollmentUser, "ticket": token}, 200); replay["step"] == "proof" || replay["iphone"] != nil {
		t.Fatal("replayed reissue succeeded", replay)
	}

	expired := issue()
	raw := string(fixture[[]byte](t)(os.ReadFile(home + "/reissue")))
	parts := strings.Split(raw, "|")
	if len(parts) != 4 {
		t.Fatal("reissue record", raw)
	}
	write("auth/reissue", fmt.Sprintf("v1|%s|1|iphone", parts[1]))
	activeTicket = expired
	nonce = ""
	serve()
	if got := call("begin", record{"address": enrollmentUser, "ticket": expired}, 200); got["step"] == "proof" {
		t.Fatal("expired reissue accepted", got)
	}

	other := fixture[string](t)(os.MkdirTemp("/tmp", "join-reissue-other-"))
	defer os.RemoveAll(other)
	if err := os.MkdirAll(other+"/auth", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(other+"/test/access", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other+"/test/permit", []byte(fmt.Sprintf("%s|%d", digest(ticket), time.Now().Unix()+3600)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other+"/auth/policy.json", []byte(policy), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other+"/auth/config.json", []byte(updated), 0600); err != nil {
		t.Fatal(err)
	}
	live := issue()
	if current != nil && current.Process != nil {
		current.Process.Kill()
		current.Wait()
		current = nil
	}
	cross := exec.Command(bin, "--web-join")
	crossFile := fixture[*os.File](t)(listener.File())
	defer crossFile.Close()
	cross.ExtraFiles = []*os.File{crossFile}
	cross.Env = []string{"PROTONSYNC_AUTH_DIR=" + other + "/auth", "PROTONSYNC_MOCK_DIR=" + other, "VM_ENROLL_FIXTURE=1",
		"PROTONSYNC_JOIN_FP=" + strings.Repeat("F", 40), "PROTONSYNC_REMOTE_LABEL=" + label,
		fmt.Sprintf("PROTONSYNC_JOIN_WORKER=%d", os.Getuid()+1), "PROTONSYNC_AUTH_HOST=auth.example.invalid",
		"PROTONSYNC_MCP_HOST=mcp.example.invalid", "PROTONSYNC_DAV_HOST=dav.example.invalid"}
	if err := cross.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cross.Process.Kill(); cross.Wait() })
	activeTicket = live
	nonce = ""
	if got := call("begin", record{"address": enrollmentUser, "ticket": live}, 200); got["step"] == "proof" {
		t.Fatal("cross-account reissue accepted", got)
	}
	cross.Process.Kill()
	cross.Wait()
	current = nil

	before := string(fixture[[]byte](t)(os.ReadFile(home + "/config.json")))
	if err := os.WriteFile(home+"/config.json.next", []byte(before), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(home+"/reissue.journal", []byte("v1|iphone|"+digest(before)+"|"+digest(before+"x")), 0600); err != nil {
		t.Fatal(err)
	}
	serve()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(home + "/reissue.journal"); os.IsNotExist(err) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if string(fixture[[]byte](t)(os.ReadFile(home+"/config.json"))) != before {
		t.Fatal("interrupted write replaced the live credential")
	}
	if _, err := os.Stat(home + "/reissue.journal"); !os.IsNotExist(err) {
		t.Fatal("rollback left a journal")
	}
	if _, err := os.Stat(home + "/config.json.next"); !os.IsNotExist(err) {
		t.Fatal("rollback left a staged configuration")
	}
	next := strings.Replace(before, iphoneHash, digest("interrupted-next"), 1)
	if next == before {
		next = strings.Replace(before, newHash, digest("interrupted-next"), 1)
	}
	if err := os.WriteFile(home+"/config.json.next", []byte(next), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(home+"/reissue.journal", []byte("v1|iphone|"+digest(before)+"|"+digest(next)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(home+"/config.json.next", home+"/config.json"); err != nil {
		t.Fatal(err)
	}
	serve()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(home + "/reissue.journal"); os.IsNotExist(err) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if string(fixture[[]byte](t)(os.ReadFile(home+"/config.json"))) != next {
		t.Fatal("completed rotation was rolled back")
	}
	if _, err := os.Stat(home + "/reissue.journal"); !os.IsNotExist(err) {
		t.Fatal("completed rotation left a journal")
	}
	if err := os.WriteFile(home+"/config.json", []byte(before), 0600); err != nil {
		t.Fatal(err)
	}

	live = issue()
	var wg sync.WaitGroup
	results := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cli := exec.Command(bin, "--family-reissue", enrollmentUser, "iphone")
			cli.Env = []string{"PROTONSYNC_AUTH_DIR=" + home, "PROTONSYNC_MOCK_DIR=" + root, "VM_ENROLL_FIXTURE=1",
				"PROTONSYNC_AUTH_HOST=auth.example.invalid"}
			results[i] = cli.Run()
		}(i)
	}
	wg.Wait()
	if results[0] != nil && results[1] != nil {
		t.Fatal("concurrent reissue left no capability")
	}
	if _, err := os.Stat(home + "/reissue"); err != nil {
		t.Fatal("concurrent reissue removed the capability")
	}

	logText := logs.String()
	for _, secret := range []string{oldIPhone, oldAndroid, newIPhone, ticket, token, live, enrollmentPassword, cookie.Value} {
		if secret != "" && strings.Contains(logText, secret) {
			t.Fatal("secret leaked into logs")
		}
	}
	if strings.Contains(updated, "Password") {
		t.Fatal("password label stored")
	}
}
