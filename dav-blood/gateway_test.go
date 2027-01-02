// Standalone offline integration. Run go test dav-blood/gateway_test.go with PROTONSYNC_DAV_BLOOD_BIN set.
package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestPinnedGateway(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_DAV_BLOOD_BIN")
	if bin == "" {
		t.Skip("set PROTONSYNC_DAV_BLOOD_BIN")
	}
	if !filepath.IsAbs(bin) || os.Geteuid() == 0 {
		t.Fatal("requires absolute binary and unprivileged account")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.MkdirTemp("/tmp", "dav-check-")
	must(err)
	defer os.RemoveAll(dir)
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("guest:"+rand.Text()+rand.Text()))
	const alias = "calendar-2"
	account, base, other := digest("owner"), digest("base"), digest("other")
	key := digest("fixture")
	path := filepath.Join(dir, "socket")
	const card = "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:person\r\nFN:Fixture Contact\r\nEND:VCARD\r\n"
	const event = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:sample\r\nDTSTART:20261224T100000Z\r\nDTEND:20261224T110000Z\r\nSUMMARY:Meeting\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	type row = map[string]any
	grant := row{"authorization_sha256": digest(auth), "scope": "all", "calendar_identities": []string{other}}
	config := row{"uid": os.Geteuid(), "socket": path, "address": "mock@example.invalid", "token": key, "account_identity": account, "calendar_identity": base,
		"start": "20261224T000000Z", "end": "20261225T000000Z", "devices": []row{grant},
		"calendars": []row{{"alias": alias, "identity": other, "title": "Work & travel", "color": "123456"}}}
	save := func() {
		b, e := json.Marshal(config)
		must(e)
		must(os.WriteFile(filepath.Join(dir, "config.json"), b, 0600))
	}
	save()
	server, err := net.Listen("unix", path)
	must(err)
	var calVersion, eventReads atomic.Int64
	var revoked atomic.Bool
	var deleted, conflict, bulk, block, throttle atomic.Bool
	entered, release := make(chan struct{}), make(chan struct{})
	bulkEntered, bulkRelease := make(chan struct{}), make(chan struct{})
	var pauseBulk, restarting atomic.Bool
	restartReady := make(chan struct{})
	resume := sync.OnceFunc(func() { close(restartReady) })
	defer resume()
	var calls atomic.Int32
	answers := make(chan func(any, row) row, 2)
	done := make(chan struct{})
	defer func() { server.Close(); <-done }()
	go func() {
		defer close(done)
		for {
			conn, e := server.Accept()
			if e != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(2 * time.Second))
				calls.Add(1)
				var frame []any
				if json.NewDecoder(conn).Decode(&frame) != nil || len(frame) != 3 || frame[0] != key {
					t.Error("unexpected fixture request")
					return
				}
				if restarting.Load() {
					<-restartReady
				}
				a, ok := frame[2].(row)
				if !ok {
					t.Error("missing parameters")
					return
				}
				select {
				case reply := <-answers:
					json.NewEncoder(conn).Encode(reply(frame[1], a))
					return
				default:
				}
				resp := row{"account_identity": account}
				switch frame[1] {
				case "check_contact_account":
					resp["matches"] = a["address"] == "mock@example.invalid"
				case "contact_snapshot":
					if throttle.Load() {
						resp = row{"contact_error": "APIError", "http": 429, "retry_after": 53}
						break
					}
					resp["cards"] = []string{card}
					if conflict.Load() {
						resp["cards"] = []string{strings.Replace(card, "Fixture Contact", "Alternative", 1), card}
					}
					if deleted.Load() {
						resp["cards"] = []string{}
					}
					if bulk.Load() {
						cards := make([]string, 2969)
						for i := range cards {
							cards[i] = strings.Replace(card, "UID:person", fmt.Sprintf("UID:person-%d", i), 1)
						}
						resp["cards"] = cards
						if pauseBulk.CompareAndSwap(true, false) {
							close(bulkEntered)
							select {
							case <-bulkRelease:
							case <-time.After(3 * time.Second):
								t.Error("phone discovery stalled behind bulk export")
								return
							}
						}
					}
				case "list_calendars":
					resp["identities"] = row{"default": base, alias: other}
					resp["dav_generation"] = digest(fmt.Sprint(calVersion.Load()))
					if revoked.Load() {
						resp["identities"] = row{"default": base}
					}
				case "bound_calendar":
					if a["identity"] != other {
						t.Error("unapproved calendar identity")
						return
					}
					fields := a["fields"].(row)
					switch a["action"] {
					case "calendar":
						if block.CompareAndSwap(true, false) {
							close(entered)
							select {
							case <-release:
							case <-time.After(3 * time.Second):
								t.Error("slow calendar blocked unrelated requests")
								return
							}
						}
						if fields["calendar"] != alias {
							t.Error("wrong alias")
							return
						}
						resp["items"] = []row{{"event_id": "e"}}
						resp["more"] = false
					case "read_event":
						eventReads.Add(1)
						resp["path"] = "e"
						resp["content"] = event
						resp["etag"] = digest(event)
					default:
						t.Error("unexpected action")
						return
					}
				default:
					t.Error("unexpected operation")
					return
				}
				json.NewEncoder(conn).Encode(resp)
			}(conn)
		}
	}()
	var cmd *exec.Cmd
	manage := func(success bool, args ...string) string {
		t.Helper()
		tool := exec.Command(bin, args...)
		tool.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + dir}
		out, e := tool.CombinedOutput()
		if success != (e == nil) || strings.Contains(string(out), key) || strings.Contains(string(out), account) || strings.Contains(string(out), digest(auth)) {
			t.Fatal("unexpected management outcome", args)
		}
		return string(out)
	}
	candidate := filepath.Join(dir, "candidate.json")
	configPath := filepath.Join(dir, "config.json")
	config["devices"] = []row{}
	save()
	must(os.Rename(configPath, candidate))
	manage(true, "enroll")
	manage(false, "enroll")
	manage(true, "check")
	if !strings.Contains(manage(true, "--status"), `"running":false`) {
		t.Fatal("inactive gateway reported running")
	}
	if calls.Swap(0) != 2 {
		t.Fatal("unexpected owner operations during enrollment")
	}
	config["devices"] = []row{grant}
	save()
	stop := func() {
		if cmd != nil {
			cmd.Process.Kill()
			cmd.Wait()
			cmd = nil
		}
	}
	defer stop()
	origin := ""
	launch := func() {
		cmd = exec.Command(bin, "serve")
		cmd.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + dir}
		out, e := cmd.StdoutPipe()
		must(e)
		must(cmd.Start())
		line, e := bufio.NewReader(out).ReadString('\n')
		must(e)
		port, e := strconv.ParseUint(strings.TrimSpace(line), 10, 16)
		must(e)
		origin = fmt.Sprintf("http://127.0.0.1:%d", port)
	}
	launch()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	call := func(method, path, body string, status int) string {
		t.Helper()
		req, e := http.NewRequest(method, origin+path, strings.NewReader(body))
		must(e)
		req.Header.Set("Authorization", auth)
		req.Header.Set("Depth", "1")
		resp, e := client.Do(req)
		must(e)
		defer resp.Body.Close()
		got, e := io.ReadAll(resp.Body)
		must(e)
		if resp.StatusCode != status {
			t.Fatalf("%s %s got %d want %d", method, path, resp.StatusCode, status)
		}
		return string(got)
	}
	options := func(calendar bool) {
		t.Helper()
		req, e := http.NewRequest("OPTIONS", origin+"/", nil)
		must(e)
		req.Header.Set("Authorization", auth)
		resp, e := client.Do(req)
		must(e)
		defer resp.Body.Close()
		dav := resp.Header.Get("DAV")
		if resp.StatusCode != 200 || !strings.Contains(dav, "addressbook") || strings.Contains(dav, "calendar-access") != calendar || strings.Contains(resp.Header.Get("Allow"), "PUT") {
			t.Fatal("incorrect OPTIONS discovery", resp.Header)
		}
	}
	options(true)
	call("OPTIONS", "/protonsync/contacts/", "", 200)
	call("OPTIONS", "/protonsync/calendar-2/", "", 200)
	meta := call("PROPFIND", "/protonsync/", "", 207)
	if strings.Contains(meta, "/protonsync/default/") || !strings.Contains(meta, "Work &amp; travel") || !strings.Contains(meta, "#123456FF") {
		t.Fatal("incorrect scoped discovery")
	}
	call("PROPFIND", "/protonsync/default/", "", 403)
	if call("GET", "/protonsync/calendar-2/"+digest("sample")+".ics", "", 200) != event {
		t.Fatal("incorrect named calendar")
	}
	sync := func(collection, token string, want int) string {
		return call("REPORT", "/protonsync/"+collection+"/", `<sync-collection xmlns="DAV:"><sync-token>`+token+`</sync-token><sync-level>1</sync-level><prop><getetag/></prop></sync-collection>`, want)
	}
	// A warm calendar still validates membership and the owner generation.
	reads := eventReads.Load()
	if !strings.Contains(sync(alias, "", 207), ".ics") || eventReads.Load() != reads {
		t.Fatal("warm calendar reread events or lost a member")
	}
	calVersion.Add(1)
	sync(alias, "", 207)
	if eventReads.Load() != reads+1 {
		t.Fatal("calendar survived an owner mutation")
	}
	revoked.Store(true)
	if body := sync(alias, "", 503); strings.Contains(body, ".ics") {
		t.Fatal("served revoked events")
	}
	revoked.Store(false)
	sync(alias, "", 207)
	if eventReads.Load() != reads+2 {
		t.Fatal("reused a calendar after failed validation")
	}
	// Reuse is conditional on the owner confirming the exact request. Check
	// owner round trips directly so a stale local reply cannot pass on timing.
	const collection = "/protonsync/contacts/"
	const query = `<C:addressbook-query xmlns:C="urn:ietf:params:xml:ns:carddav" xmlns:D="DAV:"><D:prop><D:getetag/><C:address-data/></D:prop><C:filter/></C:addressbook-query>`
	grant["scope"] = "contacts-delete"
	delete(grant, "calendar_identities")
	save()
	lease := digest("test report")
	complete := row{"account_identity": account, "cards": []string{card}, "report_lease": lease}
	confirmed := row{"account_identity": account, "unchanged": true, "report_lease": lease}
	expectSnapshot := func(wantLease bool, reply row) {
		answers <- func(op any, args row) row {
			got, present := args["report_lease"]
			if op != "contact_snapshot" || args["account_identity"] != account || present != wantLease || present && got != lease {
				t.Error("wrong report lease or account")
			}
			return reply
		}
	}
	report := func(body string, wantLease bool, reply row, status int) string {
		t.Helper()
		before := calls.Load()
		expectSnapshot(wantLease, reply)
		got := call("REPORT", collection, body, status)
		if calls.Load() != before+1 || len(answers) != 0 || strings.Contains(got, lease) || status != 207 && strings.Contains(got, "Fixture Contact") {
			t.Fatal("report skipped owner validation, retried or disclosed private data")
		}
		return got
	}
	ledger := filepath.Join(dir, "sync-"+digest(`["`+account+`","/protonsync/contacts/",""]`)+".json")
	first := report(query, false, complete, 207)
	if !strings.Contains(first, "Fixture Contact") || report(query, true, confirmed, 207) != first {
		t.Fatal("warm report differs from cold inventory")
	}
	const get = `<C:addressbook-multiget xmlns:C="urn:ietf:params:xml:ns:carddav" xmlns:D="DAV:"><D:prop><C:address-data/></D:prop><D:href>`
	const endGet = `</D:href></C:addressbook-multiget>`
	found := report(get+collection+digest("person")+".vcf"+endGet, true, confirmed, 207)
	missing := report(get+collection+"absent.vcf"+endGet, true, confirmed, 207)
	if !strings.Contains(found, "Fixture Contact") || strings.Contains(missing, "Fixture Contact") || !strings.Contains(missing, "404 Not Found") {
		t.Fatal("multiget failed to render the current hrefs from the confirmed inventory")
	}
	// An unchanged collection can retain a valid checkpoint whose exact
	// bytes differ from a fresh encoding (e.g. a different source order).
	original, err := os.ReadFile(ledger)
	must(err)
	must(os.WriteFile(ledger, append(original, '\n'), 0600))
	report(query, true, complete, 207)
	if report(query, true, confirmed, 207) != first {
		t.Fatal("valid unchanged checkpoint was rejected")
	}
	// Owners may withdraw the lease by returning fresh data instead of an
	// acknowledgment. A legacy snapshot with no lease cannot be reused.
	changed := strings.Replace(card, "Fixture Contact", "New Contact", 1)
	replacement := report(query, true, row{"account_identity": account, "cards": []string{changed}}, 207)
	if !strings.Contains(replacement, "New Contact") || strings.Contains(replacement, "Fixture Contact") {
		t.Fatal("discarded a new owner snapshot")
	}
	report(query, false, complete, 207)
	if strings.Contains(report(strings.Replace(query, "<C:address-data/>", "", 1), false, complete, 207), "Fixture Contact") {
		t.Fatal("report reused a different projection")
	}
	report(query, false, complete, 207)
	report(query, true, row{"contact_error": "APIError", "http": 429, "retry_after": 53}, 429)
	report(query, false, complete, 207)
	report(query, true, row{"account_identity": other, "unchanged": true, "report_lease": lease}, 503)
	report(query, false, complete, 207)
	report(query, true, row{"account_identity": account, "unchanged": true, "report_lease": digest("different")}, 503)
	report(query, false, complete, 207)

	// A write always scans afresh. Do not carry a previously confirmed card
	// through a successful deletion or back into an empty owner snapshot.
	expectSnapshot(false, complete)
	answers <- func(op any, args row) row {
		if op != "write_contact" || args["uid"] != "person" || args["expected"] != digest(card) || args["content"] != "" {
			t.Error("wrong delete intent")
		}
		return row{"accepted": true}
	}
	del, err := http.NewRequest("DELETE", origin+collection+digest("person")+".vcf", nil)
	must(err)
	del.Header.Set("Authorization", auth)
	del.Header.Set("If-Match", `"`+digest(card)+`"`)
	delResp, err := client.Do(del)
	must(err)
	delResp.Body.Close()
	if delResp.StatusCode != 204 || len(answers) != 0 {
		t.Fatal("delete against warm report failed", delResp.StatusCode)
	}
	if strings.Contains(report(query, false, row{"account_identity": account, "cards": []string{}}, 207), "Fixture Contact") {
		t.Fatal("deleted card returned from warm report")
	}

	// Both the checkpoint and the device must still be valid when a delayed
	// owner acknowledgment arrives. Joiners must recheck authorization after publication.
	duringValidation := func(change func(), status int) {
		t.Helper()
		report(query, false, complete, 207)
		checking, resume := make(chan struct{}), make(chan struct{})
		answers <- func(op any, args row) row {
			if op != "contact_snapshot" || args["report_lease"] != lease {
				t.Error("expected a warm query")
			}
			close(checking)
			select {
			case <-resume:
			case <-time.After(3 * time.Second):
				t.Error("warm report blocked invalidation")
			}
			return confirmed
		}
		warm, err := http.NewRequest("REPORT", origin+collection, strings.NewReader(query))
		must(err)
		warm.Header.Set("Authorization", auth)
		warm.Header.Set("Depth", "1")
		revoked := make(chan bool, 1)
		go func() {
			r, e := client.Do(warm)
			if e != nil {
				revoked <- false
				return
			}
			defer r.Body.Close()
			body, e := io.ReadAll(r.Body)
			revoked <- e == nil && r.StatusCode == status && !strings.Contains(string(body), "Fixture Contact")
		}()
		select {
		case <-checking:
		case <-time.After(3 * time.Second):
			t.Fatal("warm report skipped owner")
		}
		joined := make(chan int, 1)
		go func() {
			again, _ := http.NewRequest("REPORT", origin+collection, strings.NewReader(query))
			again.Header = warm.Header.Clone()
			res, err := client.Do(again)
			if err != nil {
				joined <- 0
				return
			}
			defer res.Body.Close()
			joined <- res.StatusCode
		}()
		select {
		case <-joined:
			t.Fatal("concurrent contact read failed before invalidation")
		case <-time.After(100 * time.Millisecond):
		}
		change()
		close(resume)
		expected := status
		if status == 403 {
			expected = 401
		}
		if got := <-joined; got != expected {
			t.Fatal("queued read after invalidation", got, expected)
		}
		if !<-revoked {
			t.Fatal("warm response survived concurrent invalidation")
		}
	}
	checkpoint, err := os.ReadFile(ledger)
	must(err)
	duringValidation(func() { must(os.WriteFile(ledger, []byte("{}"), 0600)) }, 503)
	must(os.WriteFile(ledger, checkpoint, 0600))
	duringValidation(func() {
		config["devices"] = []row{}
		save()
	}, 403)
	call("REPORT", collection, query, 401)
	grant["scope"] = "all"
	grant["calendar_identities"] = []string{other}
	config["devices"] = []row{grant}
	save()
	calVersion.Add(1)
	block.Store(true)
	slow, err := http.NewRequest("GET", origin+"/protonsync/calendar-2/"+digest("sample")+".ics", nil)
	must(err)
	slow.Header.Set("Authorization", auth)
	finished := make(chan int, 1)
	go func() {
		result, err := client.Do(slow)
		if err != nil {
			finished <- 0
			return
		}
		result.Body.Close()
		finished <- result.StatusCode
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("calendar scan did not start")
	}
	call("PROPFIND", "/protonsync/", "", 207)
	call("GET", "/protonsync/calendar-2/"+digest("sample")+".ics", "", 503)
	// The real owner handles requests serially. Unlike the synthetic peer,
	// it cannot answer contact queries during a calendar scan.
	queued := calls.Load()
	phone, e := http.NewRequest("PROPFIND", origin+"/protonsync/contacts/", nil)
	must(e)
	phone.Header.Set("Authorization", auth)
	phone.Header.Set("Depth", "0")
	static, e := client.Do(phone)
	must(e)
	staticData, e := io.ReadAll(static.Body)
	static.Body.Close()
	must(e)
	if static.StatusCode != 207 || !strings.Contains(string(staticData), "Proton Contacts") || calls.Load() != queued {
		t.Fatal("discovery queued behind serialized owner")
	}
	body := sync("contacts", "", 207)
	close(release)
	if <-finished != 200 {
		t.Fatal("calendar scan did not recover")
	}
	_, token, ok := strings.Cut(body, "<D:sync-token>")
	if !ok {
		t.Fatal("missing token")
	}
	token, _, _ = strings.Cut(token, "</D:sync-token>")
	sync(alias, token, 403)
	conflict.Store(true)
	grant["scope"] = "contacts-delete"
	delete(grant, "calendar_identities")
	save()
	options(false)
	file := "/protonsync/contacts/" + digest("person") + ".vcf"
	if data := call("GET", file, "", 200); data != card {
		t.Fatal("lost committed record", data)
	}
	call("DELETE", file, "", 409)
	call("DELETE", file, "", 409)
	health, e := os.ReadFile(filepath.Join(dir, "health.json"))
	must(e)
	var metrics struct {
		Instance    string
		Collections map[string]struct {
			Phase                           string
			Failed, Blocked, Groups, Report int
		}
	}
	must(json.Unmarshal(health, &metrics))
	h := metrics.Collections["contacts"]
	if !strings.Contains(manage(true, "--status"), `"running":true`) || !strings.Contains(manage(true, "--health"), `"phase":"quarantine"`) {
		t.Fatal("health command")
	}
	manage(false, "--report-health", digest("wrong-marker"))
	manage(true, "--report-health", metrics.Instance)
	if h.Phase != "quarantine" || h.Failed != 1 || h.Blocked != 2 || h.Groups != 1 || h.Report == 0 || strings.Contains(string(health), "person") || strings.Contains(string(health), ".vcf") {
		t.Fatal("health boundary")
	}
	unauth, e := client.Get(origin + "/")
	must(e)
	unauth.Body.Close()
	if unauth.StatusCode != 401 || metrics.Instance == "" || unauth.Header.Get("X-ProtonSync-DAV") != metrics.Instance || unauth.Header.Get("WWW-Authenticate") == "" {
		t.Fatal("health marker")
	}
	conflict.Store(false)
	throttle.Store(true)
	start := calls.Load()
	req, e := http.NewRequest("GET", origin+file, nil)
	must(e)
	req.Header.Set("Authorization", auth)
	resp, e := client.Do(req)
	must(e)
	limited, e := io.ReadAll(resp.Body)
	resp.Body.Close()
	must(e)
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") != "53" || len(limited) != 0 || calls.Load() != start+1 {
		t.Fatal("throttled scan retried, lost delay or served prior data")
	}
	health, e = os.ReadFile(filepath.Join(dir, "health.json"))
	must(e)
	var throttled struct {
		Collections map[string]struct {
			Phase string
			Retry int64
		}
	}
	must(json.Unmarshal(health, &throttled))
	if status := throttled.Collections["contacts"]; status.Phase != "retrying" || status.Retry < time.Now().Unix()+45 {
		t.Fatal("scan retry missing from health")
	}
	throttle.Store(false)
	grant["scope"] = "all"
	grant["calendar_identities"] = []string{other}
	save()
	stop()
	files, e := filepath.Glob(filepath.Join(dir, "sync-*.json"))
	must(e)
	if len(files) != 2 {
		t.Fatal("expected two private checkpoints")
	}
	for _, file := range files {
		data, e := os.ReadFile(file)
		must(e)
		for _, secret := range []string{key, auth, "Fixture Contact", "Meeting", "BEGIN:VCARD", "person"} {
			if strings.Contains(string(data), secret) {
				t.Fatal("private data leaked to index")
			}
		}
	}
	deleted.Store(true)
	launch()
	delta := sync("contacts", token, 207)
	if !strings.Contains(delta, "404 Not Found") || !strings.Contains(delta, digest("person")) {
		t.Fatal("missing tombstone after restart")
	}
	bulk.Store(true)
	pauseBulk.Store(true)
	const contacts = "/protonsync/contacts/"
	inventory, e := http.NewRequest("REPORT", origin+contacts, strings.NewReader(`<sync-collection xmlns="DAV:"><sync-token/><sync-level>1</sync-level><prop><getetag/></prop></sync-collection>`))
	must(e)
	inventory.Header.Set("Authorization", auth)
	bulkResult := make(chan string, 1)
	go func() {
		res, err := client.Do(inventory)
		if err != nil {
			bulkResult <- ""
			return
		}
		defer res.Body.Close()
		content, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != 207 {
			bulkResult <- ""
			return
		}
		bulkResult <- string(content)
	}()
	select {
	case <-bulkEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("inventory never entered")
	}
	during := calls.Load()
	call("OPTIONS", contacts, "", 200)
	// A queued Depth 1 read must not block unrelated discovery.
	listed := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest("PROPFIND", origin+contacts, nil)
		req.Header.Set("Authorization", auth)
		req.Header.Set("Depth", "1")
		res, err := client.Do(req)
		if err != nil {
			listed <- 0
			return
		}
		defer res.Body.Close()
		_, _ = io.Copy(io.Discard, res.Body)
		listed <- res.StatusCode
	}()
	select {
	case <-listed:
		t.Fatal("parallel listing rejected")
	case <-time.After(100 * time.Millisecond):
	}
	props := `<D:propfind xmlns:D="DAV:" xmlns:S="http://calendarserver.org/ns/"><D:prop><D:displayname/><D:sync-token/><D:getetag/><S:getctag/></D:prop></D:propfind>`
	discovery, e := http.NewRequest("PROPFIND", origin+contacts, strings.NewReader(props))
	must(e)
	discovery.Header.Set("Authorization", auth)
	discovery.Header.Set("Depth", "0")
	response, e := client.Do(discovery)
	must(e)
	metadata, e := io.ReadAll(response.Body)
	response.Body.Close()
	must(e)
	if response.StatusCode != 207 || !strings.Contains(string(metadata), "Proton Contacts") || strings.Contains(string(metadata), "503 Service Unavailable") || !strings.Contains(string(metadata), "https://protonsync.invalid/sync/") || calls.Load() != during {
		t.Fatal("busy discovery must reuse the last verified contact token")
	}
	close(bulkRelease)
	if got := <-listed; got != 207 {
		t.Fatal("joined listing", got)
	}
	full := <-bulkResult
	if strings.Count(full, ".vcf</D:href>") != 2969 {
		t.Fatal("bulk inventory truncated")
	}
	var rows strings.Builder
	for i := 0; i < 1000; i++ {
		rows.WriteString("<D:href>" + contacts + digest(fmt.Sprintf("person-%d", i)) + ".vcf</D:href>")
	}
	hrefs := rows.String()
	multi := call("REPORT", contacts, `<C:addressbook-multiget xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:prop><D:getetag/><C:address-data/></D:prop>`+hrefs+"</C:addressbook-multiget>", 207)
	if len(hrefs) <= 65536 || strings.Count(multi, "BEGIN:VCARD") != 1000 {
		t.Fatal("phone multiget failed after delayed response")
	}
	prefix := `<C:addressbook-multiget xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:prop><D:getetag/></D:prop>`
	call("REPORT", contacts, prefix+hrefs+"<D:href>"+contacts+"extra.vcf</D:href></C:addressbook-multiget>", 400)
	call("REPORT", contacts, prefix+hrefs[:strings.LastIndex(hrefs, "<D:href>")]+"<D:href>/protonsync/default/event.ics</D:href></C:addressbook-multiget>", 403)
	bulk.Store(false)
	sync("contacts", "", 207)
	grant["calendar_identities"] = []string{base}
	save()
	before := calls.Load()
	call("PROPFIND", "/protonsync/calendar-2/", "", 403)
	if calls.Load() != before {
		t.Fatal("revoked grant reached owner")
	}
	issue := exec.Command(bin)
	issue.Env = []string{"PROTONSYNC_DAV_ISSUE_TICKET=1"}
	out, e := issue.Output()
	must(e)
	var invite row
	must(json.Unmarshal(out, &invite))
	ticket := invite["ticket"].(string)
	if len(ticket) != 43 || digest(ticket) != invite["ticket_sha256"] {
		t.Fatal("bad ticket")
	}
	delete(invite, "ticket")
	invite["username"] = "phone"
	invite["label"] = "phone"
	invite["origin"] = "https://dav.example.invalid"
	invite["scope"] = "contacts"
	config["devices"] = []row{invite}
	save()
	auth = ""
	url := "/pair/" + ticket + ".json"
	call("HEAD", url, "", 404)
	credentials := call("GET", url, "", 200)

	call("GET", url, "", 404)
	var profile struct {
		BaseRoot  string
		BasicAuth struct{ Username, Password string }
	}
	must(json.Unmarshal([]byte(credentials), &profile))
	if profile.BaseRoot != invite["origin"] || profile.BasicAuth.Username != "phone" || len(profile.BasicAuth.Password) != 43 {
		t.Fatal("bad profile")
	}
	auth = "Basic " + base64.StdEncoding.EncodeToString([]byte("phone:"+profile.BasicAuth.Password))
	call("PROPFIND", "/protonsync/", "", 207)
	call("GET", "/protonsync/default/", "", 403)
	stop()
	data, e := os.ReadFile(filepath.Join(dir, "device-"+digest(ticket)+".json"))
	must(e)
	if strings.Contains(string(data), profile.BasicAuth.Password) || strings.Contains(string(data), auth) || !strings.Contains(string(data), `"pending_until":0`) {
		t.Fatal("invalid pairing state")
	}
	// The new gateway can finish a background scan before the management
	// process starts. Hold the synthetic owner until we exercise the old
	// checkpoint against the new instance, then let normal scans proceed.
	restarting.Store(true)
	launch()
	manage(false, "--health")
	manage(false, "--report-health", metrics.Instance)
	resume()
	call("GET", url, "", 404)
	call("PROPFIND", "/protonsync/", "", 207)
	manage(true, "--device-calendars", "phone")
	if !strings.Contains(call("PROPFIND", "/protonsync/", "", 207), "/protonsync/default/") {
		t.Fatal("missing calendar access")
	}
	manage(true, "--device-contacts-only", "phone")
	call("PROPFIND", "/protonsync/default/", "", 403)
	if manage(true, "devices") != "phone contacts\n" {
		t.Fatal("device list")
	}
	manage(false, "revoke", "other")
	manage(true, "--revoke", "phone")
	manage(false, "revoke", "phone")
	call("PROPFIND", "/protonsync/", "", 401)
}

// No provider or real browser. Simulate an owner-side approval file after
// checking the browser reference against the historical encoding.
func TestBrowserApproval(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_DAV_BLOOD_BIN")
	if bin == "" {
		t.Skip("set PROTONSYNC_DAV_BLOOD_BIN")
	}
	if !filepath.IsAbs(bin) || os.Geteuid() == 0 {
		t.Fatal("isolated non-root DAV fixture required")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.MkdirTemp("/tmp", "dav-browser-")
	must(err)
	defer os.RemoveAll(dir)
	digest := func(value string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(value))) }
	type row = map[string]any
	write := func(name string, data row) {
		t.Helper()
		b, err := json.Marshal(data)
		must(err)
		must(os.WriteFile(filepath.Join(dir, name), b, 0600))
	}
	const host = "setup.example.invalid"
	const origin = "https://" + host
	const dav = "https://dav.example.invalid"
	const socket = "/tmp/fixture"
	const address = "fixture@example.invalid"
	const start = "20261224T000000Z"
	const end = "20261225T000000Z"
	key, account, cal := digest("test-key"), digest("owner"), digest("default")
	write("config.json", row{"uid": os.Geteuid(), "socket": socket, "token": key, "address": address, "account_identity": account, "calendar_identity": cal,
		"start": start, "end": end, "devices": []row{}})
	write("browser.json", row{"auth": origin, "dav": dav})
	binding, err := json.Marshal([]string{socket, strconv.Itoa(os.Geteuid()), key, account, cal, address, start, end, "[]"})
	must(err)
	pinned := digest(digest(string(binding)) + "|" + origin + "|" + dav)
	cmd := exec.Command(bin, "serve")
	cmd.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + dir}
	out, err := cmd.StdoutPipe()
	must(err)
	must(cmd.Start())
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	line, err := bufio.NewReader(out).ReadString('\n')
	must(err)
	port, err := strconv.ParseUint(strings.TrimSpace(line), 10, 16)
	must(err)
	client := http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	token := ""
	invoke := func(method, path, from, body string, status int) string {
		t.Helper()
		req, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), strings.NewReader(body))
		must(err)
		req.Host = host
		req.Header.Set("Origin", from)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if token != "" {
			req.AddCookie(&http.Cookie{Name: "__Host-protonsync", Value: token})
		}
		response, err := client.Do(req)
		must(err)
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		must(err)
		if response.StatusCode != status || response.Header.Get("Cache-Control") != "no-store" || strings.Contains(string(data), key) {
			t.Fatalf("unexpected setup response %d, expected %d", response.StatusCode, status)
		}
		if status == 303 {
			cookies := response.Cookies()
			if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].MaxAge != 900 || len(cookies[0].Value) != 43 {
				t.Fatal("bad browser cookie")
			}
			token = cookies[0].Value
		}
		return string(data)
	}
	page := invoke("GET", "/", origin, "", 200)
	if !strings.Contains(page, `href=/setup.css`) || strings.Contains(page, "<style") || strings.Contains(page, "style=") {
		t.Fatal("phone setup page must use external CSS")
	}
	css := invoke("GET", "/setup.css", origin, "", 200)
	if !strings.Contains(css, "#6D4AFF") || strings.Contains(css, "<") {
		t.Fatal("missing Proton setup stylesheet")
	}
	invoke("POST", "/begin", dav, "", 403)
	invoke("GET", "/setup", origin, "", 403)
	invoke("GET", "/protonsync/", origin, "", 404)
	for _, phone := range []string{"pixel", "iphone"} {
		invoke("POST", "/begin", origin, "", 303)
		sum := sha256.Sum256([]byte(token))
		code := base32.StdEncoding.EncodeToString(sum[:10])
		waiting := invoke("GET", "/setup", origin, "", 200)
		if !strings.Contains(strings.ReplaceAll(waiting, " ", ""), code) || strings.Contains(waiting, token) {
			t.Fatal("invalid reference")
		}
		form := "phone=" + phone + "&label=" + phone + "&cal=default"
		invoke("POST", "/device", origin, form, 403)
		approve := func(pin string, expires int64) {
			write("approval-"+digest(code)+".json", row{"binding": pin, "expires": expires})
		}
		now := time.Now().Unix()
		approve("wrong", now+60)
		invoke("POST", "/device", origin, form, 403)
		approve(pinned, now-1)
		invoke("GET", "/setup", origin, "", 403)
		approve(pinned, now+60)
		if !strings.Contains(invoke("GET", "/setup", origin, "", 200), "Select services") {
			t.Fatal("missing choices")
		}
		invoke("POST", "/device", dav, form, 403)
		invoke("POST", "/device", origin, form+"&label=other", 403)
		invoke("POST", "/device", origin, form+"&cal=default", 403)
		invoke("POST", "/device", origin, form+"&cal=calendar-9", 403)
		result := invoke("POST", "/device", origin, form, 200)
		if phone == "pixel" {
			_, img, found := strings.Cut(result, "data:image/svg+xml;base64,")
			encoded, _, closed := strings.Cut(img, `"`)
			svg, err := base64.StdEncoding.DecodeString(encoded)
			if !found || !closed || err != nil || !strings.HasPrefix(string(svg), "<svg ") || !strings.HasSuffix(string(svg), "</svg>") || strings.Contains(string(svg), "/pair/") {
				t.Fatal("invalid private setup image")
			}
		}
		if phone == "pixel" && !strings.Contains(result, "davx5://setup?config="+dav+"/pair/") {
			t.Fatal("missing DAVx5 setup URI")
		}
		if phone == "iphone" && !strings.Contains(result, "Password</p><code>") {
			t.Fatal("missing setup instructions")
		}
		invoke("POST", "/device", origin, form, 403)
	}
}

func TestAddDevice(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_DAV_BLOOD_BIN")
	if bin == "" {
		t.Skip("set PROTONSYNC_DAV_BLOOD_BIN")
	}
	if !filepath.IsAbs(bin) || os.Geteuid() == 0 {
		t.Fatal("isolated non-root DAV fixture required")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.MkdirTemp("/tmp", "dav-add-")
	must(err)
	defer os.RemoveAll(dir)
	digest := func(value string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(value))) }
	iphoneAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("member@example.invalid:iphone-secret-value-32bytes!!"))
	journal := []byte(`{"keep":"journal"}`)
	must(os.WriteFile(filepath.Join(dir, "sync-contacts.json"), journal, 0600))
	config := map[string]any{
		"uid": os.Geteuid(), "socket": "/tmp/fixture", "token": digest("token"),
		"address": "member@example.invalid", "account_identity": digest("account"),
		"calendar_identity": digest("cal"), "start": "20261224T000000Z", "end": "20261225T000000Z",
		"devices": []map[string]any{{
			"label": "iphone", "authorization_sha256": digest(iphoneAuth), "scope": "contacts-delete",
		}},
	}
	raw, err := json.Marshal(config)
	must(err)
	must(os.WriteFile(filepath.Join(dir, "config.json"), raw, 0600))
	before := string(raw)

	run := func(tty bool, args ...string) (string, error) {
		t.Helper()
		if !tty {
			cmd := exec.Command(bin, args...)
			cmd.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + dir}
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			out, err := cmd.CombinedOutput()
			return string(out), err
		}
		script := `
import os, pty, sys, select
pid, fd = pty.fork()
if pid == 0:
    os.execve(sys.argv[1], [sys.argv[1]] + sys.argv[3:], {"PROTONSYNC_DAV_CONFIG_DIR": sys.argv[2]})
chunks = []
while True:
    ready, _, _ = select.select([fd], [], [], 5)
    if not ready:
        break
    try:
        data = os.read(fd, 4096)
    except OSError:
        break
    if not data:
        break
    chunks.append(data)
_, status = os.waitpid(pid, 0)
sys.stdout.buffer.write(b"".join(chunks))
sys.exit(os.WEXITSTATUS(status) if os.WIFEXITED(status) else 1)
`
		cmd := exec.Command("python3", "-c", script, bin, dir)
		cmd.Args = append(cmd.Args, args...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	if out, err := run(false, "add-device", "pixel", "--url", "https://dav.example.invalid", "--account", "member@example.invalid", "--android"); err == nil {
		t.Fatal("redirected add-device succeeded", out)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "config.json")); string(got) != before {
		t.Fatal("failed add-device changed config")
	}

	if _, err := run(true, "add-device", "pixel", "--url", "https://dav.example.invalid", "--account", "other@example.invalid", "--android"); err == nil {
		t.Fatal("cross-account add-device succeeded")
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "config.json")); string(got) != before {
		t.Fatal("cross-account attempt changed config")
	}

	out, err := run(true, "add-device", "pixel", "--url", "https://dav.example.invalid", "--account", "member@example.invalid", "--android")
	if err != nil {
		t.Fatal("add-device", err, out)
	}
	if !strings.Contains(out, "davx5://member%40example.invalid:") || !strings.Contains(out, "@dav.example.invalid/") {
		t.Fatal("missing DAVx5 login URI")
	}
	if !strings.Contains(out, "Username member@example.invalid") || !strings.Contains(out, "Password ") {
		t.Fatal("missing copy fields")
	}
	password := ""
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "Password ") {
			password = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "Password "))
		}
	}
	if len(password) != 64 {
		t.Fatal("unexpected device password length", len(password), out)
	}
	updated, err := os.ReadFile(filepath.Join(dir, "config.json"))
	must(err)
	if strings.Contains(string(updated), password) || strings.Contains(string(updated), "iphone-secret") {
		t.Fatal("secret persisted in config")
	}
	entries, err := os.ReadDir(dir)
	must(err)
	for _, entry := range entries {
		body, readErr := os.ReadFile(filepath.Join(dir, entry.Name()))
		if readErr != nil {
			continue
		}
		if strings.Contains(string(body), password) {
			t.Fatal("secret persisted in", entry.Name())
		}
	}
	if !strings.Contains(string(updated), digest(iphoneAuth)) || !strings.Contains(string(updated), `"label":"iphone"`) || !strings.Contains(string(updated), `"scope":"contacts-delete"`) {
		t.Fatal("existing iPhone grant changed")
	}
	header := "Basic " + base64.StdEncoding.EncodeToString([]byte("member@example.invalid:"+password))
	if !strings.Contains(string(updated), digest(header)) || !strings.Contains(string(updated), `"label":"pixel"`) {
		t.Fatal("new device grant missing")
	}
	kept, err := os.ReadFile(filepath.Join(dir, "sync-contacts.json"))
	must(err)
	if string(kept) != string(journal) {
		t.Fatal("sync journal changed")
	}

	if _, err := run(true, "add-device", "pixel", "--url", "https://dav.example.invalid", "--account", "member@example.invalid", "--android"); err == nil {
		t.Fatal("repeated label accepted")
	}
	again, err := os.ReadFile(filepath.Join(dir, "config.json"))
	must(err)
	if string(again) != string(updated) {
		t.Fatal("repeated label changed config")
	}

	iphoneOut, err := run(true, "add-device", "tablet", "--url", "https://dav.example.invalid", "--account", "member@example.invalid", "--iphone")
	if err != nil {
		t.Fatal("iphone add-device", err, iphoneOut)
	}
	if strings.Contains(iphoneOut, "davx5://") {
		t.Fatal("iPhone pairing printed an Android URI")
	}
	final, err := os.ReadFile(filepath.Join(dir, "config.json"))
	must(err)
	if !strings.Contains(string(final), digest(iphoneAuth)) || !strings.Contains(string(final), digest(header)) {
		t.Fatal("later device add dropped earlier credentials")
	}
}

func TestStandaloneDAV(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_DAV_BLOOD_BIN")
	if bin == "" {
		t.Skip("set PROTONSYNC_DAV_BLOOD_BIN")
	}
	if !filepath.IsAbs(bin) || os.Geteuid() == 0 {
		t.Fatal("requires isolated unprivileged user")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.MkdirTemp("/tmp", "dav-multi-")
	must(err)
	defer os.RemoveAll(dir)
	digest := func(value string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(value))) }
	type row = map[string]any
	reserve, err := net.Listen("tcp4", "127.0.0.1:0")
	must(err)
	port := reserve.Addr().(*net.TCPAddr).Port
	site := filepath.Join(dir, "server.toml")
	names := []string{"first", "second"}
	header := map[string]string{}
	configs := map[string]row{}
	save := func(name string) {
		b, e := json.Marshal(configs[name])
		must(e)
		must(os.WriteFile(filepath.Join(dir, name, "config.json"), b, 0600))
	}
	toml := fmt.Sprintf("origin = 'https://dav.example.invalid'\nmax_parallel = 1\nport = %d\n", port)
	toml += "[invitations]\nsender='owner@example.invalid'\npublic_key='" + digest("issuer") + "'\n"
	for _, name := range names {
		must(os.Mkdir(filepath.Join(dir, name), 0700))
		address := name + "@example.invalid"
		toml += fmt.Sprintf("[users.%s]\naddress='%s'\ncalendars=[{name='%s calendar',color='112233'}]\n", name, address, name)
		header[name] = "Basic " + base64.StdEncoding.EncodeToString([]byte("protonsync:"+rand.Text()+rand.Text()))
		cal := digest(name + "-default")
		configs[name] = row{"uid": os.Geteuid(), "socket": "/tmp/unavailable-" + name, "token": digest(name + "-token"), "address": address,
			"account_identity": digest(name), "calendar_identity": cal, "start": "20261224T000000Z", "end": "20261225T000000Z",
			"devices":   []row{{"label": "phone", "scope": "calendar", "authorization_sha256": digest(header[name])}},
			"calendars": []row{{"alias": "default", "title": name + " calendar", "identity": cal, "color": "112233"}}}
	}
	must(os.WriteFile(site, []byte(toml), 0600))
	command := func(args ...string) *exec.Cmd {
		cmd := exec.Command(bin, append([]string{"--config", site, "--state", dir}, args...)...)
		cmd.Env = []string{}
		return cmd
	}
	checked, err := command("check").Output()
	must(err)
	if !strings.Contains(string(checked), "Users = 2, max_parallel = 1.") {
		t.Fatal("missing standalone summary")
	}
	output, err := command("serve").CombinedOutput()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 3 || !strings.Contains(string(output), "no matching enrolled accounts") || strings.Contains(string(output), "@") {
		t.Fatal("expected safe enrollment diagnostic", err, string(output))
	}
	for _, name := range names {
		save(name)
	}
	must(reserve.Close())
	receiverPort := "5241"
	if port == 5241 {
		receiverPort = "5242"
	}
	must(command("export-invitations", receiverPort).Run())
	if command("export-invitations", receiverPort).Run() == nil {
		t.Fatal("overwrote receiver configuration")
	}
	encoded, err := os.ReadFile(filepath.Join(dir, "family.json"))
	must(err)
	var issuer row
	must(json.Unmarshal(encoded, &issuer))
	if issuer["public_key"] != digest("issuer") || issuer["accounts"].(row)["first"] != "first@example.invalid" {
		t.Fatal("receiver configuration lacks membership or public key")
	}
	cmd := command("serve")
	out, err := cmd.StdoutPipe()
	must(err)
	must(cmd.Start())
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	line, err := bufio.NewReader(out).ReadString('\n')
	must(err)
	if strings.TrimSpace(line) != strconv.Itoa(port) {
		t.Fatal("configured port")
	}
	client := http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{}}
	probe := func(name, host string, status int) string {
		t.Helper()
		req, e := http.NewRequest("PROPFIND", fmt.Sprintf("http://127.0.0.1:%d/protonsync/", port), nil)
		must(e)
		req.Header.Set("Authorization", header[name])
		req.Header.Set("Depth", "1")
		req.Host = host
		res, e := client.Do(req)
		must(e)
		defer res.Body.Close()
		body, e := io.ReadAll(res.Body)
		must(e)
		if res.StatusCode != status {
			t.Fatalf("account %s received %d, expected %d", name, res.StatusCode, status)
		}
		return string(body)
	}
	const host = "dav.example.invalid"
	for i, name := range names {
		xml := probe(name, host, 207)
		if !strings.Contains(xml, name+" calendar") || strings.Contains(xml, names[1-i]+" calendar") {
			t.Fatal("cross-account disclosure")
		}
	}
	probe("first", "other.example.invalid", 404)
	probe("", host, 401)
	statusOut, err := command("status", "first").Output()
	must(err)
	if strings.TrimSpace(string(statusOut)) != "{\"running\":true,\"devices\":1}" {
		t.Fatalf("unexpected account status: %s", statusOut)
	}
	healthPath := filepath.Join(dir, "first", "health.json")
	marker, err := os.ReadFile(filepath.Join(dir, "first", "instance.json"))
	must(err)
	healthDoc := func(instance string) []byte {
		return []byte(fmt.Sprintf("{\"instance\":%s,\"collections\":{\"contacts\":{\"phase\":\"retrying\",\"error\":\"private fixture detail\",\"records\":7,\"scan\":1,\"report\":0,\"write\":0,\"retry\":30,\"blocked\":0,\"groups\":0,\"failed\":1,\"step\":2,\"pages\":3}}}", instance))
	}
	must(os.WriteFile(healthPath, healthDoc(string(marker)), 0600))
	healthOut, err := command("health", "first").Output()
	must(err)
	var health struct {
		Collections map[string]struct {
			Phase   string
			Error   string
			Records int
			Retry   int
		}
	}
	must(json.Unmarshal(healthOut, &health))
	contacts := health.Collections["contacts"]
	if len(health.Collections) != 1 || contacts.Phase != "retrying" || contacts.Error != "inventory" || contacts.Records != 7 || contacts.Retry != 30 {
		t.Fatalf("unexpected account health: %s", healthOut)
	}
	// Wait for the other account's unavailable provider to publish its report.
	var otherHealth []byte
	healthDeadline := time.Now().Add(10 * time.Second)
	for {
		otherHealth, err = command("health", "second").Output()
		if err == nil || time.Now().After(healthDeadline) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	must(err)
	if bytes.Contains(otherHealth, []byte("\"records\":7")) {
		t.Fatal("health crossed accounts", string(otherHealth))
	}
	for _, secret := range []string{"first@example.invalid", "second@example.invalid", "private fixture detail", string(bytes.Trim(marker, "\"")), header["first"]} {
		if secret != "" && bytes.Contains(healthOut, []byte(secret)) {
			t.Fatal("health exposed private data")
		}
	}
	for _, args := range [][]string{{"health"}, {"status"}, {"health", "unknown"}, {"health", "../first"}, {"health", "first", "second"}, {"status", "first", "second"}} {
		bad, err := command(args...).CombinedOutput()
		if err == nil || len(bad) != 0 {
			t.Fatalf("accepted invalid diagnostic command %v: %s", args, bad)
		}
	}
	stale := strconv.Quote(digest("previous instance"))
	must(os.WriteFile(healthPath, healthDoc(stale), 0600))
	if out, err := command("health", "first").Output(); err == nil || len(out) != 0 {
		t.Fatal("reported stale health", string(out))
	}
	must(os.WriteFile(healthPath, healthDoc(string(marker)), 0600))

	configs["first"]["devices"] = configs["second"]["devices"]
	save("first")
	probe("second", host, 403)
	must(command("revoke", "first", "phone").Run())
	probe("first", host, 401)
	probe("second", host, 207)
	must(cmd.Process.Kill())
	_ = cmd.Wait()
	if out, err := command("health", "first").Output(); err == nil || len(out) != 0 {
		t.Fatal("reported health after server stopped", string(out))
	}
	stopped, err := command("status", "first").Output()
	must(err)
	if !bytes.Contains(stopped, []byte("\"running\":false")) {
		t.Fatal("status did not report stopped server", string(stopped))
	}
}

func TestContactScanTimeoutHealth(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_DAV_BLOOD_BIN")
	if bin == "" {
		t.Skip("set PROTONSYNC_DAV_BLOOD_BIN")
	}
	if !filepath.IsAbs(bin) || os.Geteuid() == 0 {
		t.Fatal("requires absolute binary and unprivileged account")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.MkdirTemp("/tmp", "dav-scan-")
	must(err)
	defer os.RemoveAll(dir)
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("guest:"+rand.Text()+rand.Text()))
	account, base := digest("owner"), digest("base")
	key := digest("fixture")
	path := filepath.Join(dir, "socket")
	const card = "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:person\r\nFN:Fixture Contact\r\nEND:VCARD\r\n"
	config := map[string]any{
		"uid": os.Geteuid(), "socket": path, "address": "mock@example.invalid", "token": key,
		"account_identity": account, "calendar_identity": base,
		"start": "20261224T000000Z", "end": "20261225T000000Z",
		"devices": []map[string]any{{"authorization_sha256": digest(auth), "scope": "contacts"}},
	}
	raw, err := json.Marshal(config)
	must(err)
	must(os.WriteFile(filepath.Join(dir, "config.json"), raw, 0600))
	server, err := net.Listen("unix", path)
	must(err)
	defer server.Close()
	var ready atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, e := server.Accept()
			if e != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(2 * time.Second))
				var frame []any
				if json.NewDecoder(conn).Decode(&frame) != nil || len(frame) != 3 || frame[0] != key {
					t.Error("unexpected fixture request")
					return
				}
				resp := map[string]any{"account_identity": account}
				switch frame[1] {
				case "check_contact_account":
					resp["matches"] = true
				case "contact_snapshot":
					if !ready.Load() {
						resp = map[string]any{"contact_error": "ReadTimeout", "page": 9, "pages": 23}
						break
					}
					resp["cards"] = []string{card}
				case "list_calendars":
					resp["identities"] = map[string]any{"default": base}
				default:
					resp = nil
				}
				json.NewEncoder(conn).Encode(resp)
			}(conn)
		}
	}()
	cmd := exec.Command(bin, "serve")
	cmd.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + dir}
	out, err := cmd.StdoutPipe()
	must(err)
	must(cmd.Start())
	defer func() { cmd.Process.Kill(); cmd.Wait(); server.Close(); <-done }()
	line, err := bufio.NewReader(out).ReadString('\n')
	must(err)
	port, err := strconv.ParseUint(strings.TrimSpace(line), 10, 16)
	must(err)
	origin := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	syncContacts := func(status int) {
		t.Helper()
		req, e := http.NewRequest("REPORT", origin+"/protonsync/contacts/", strings.NewReader(`<sync-collection xmlns="DAV:"><sync-token/><sync-level>1</sync-level><prop><getetag/></prop></sync-collection>`))
		must(e)
		req.Header.Set("Authorization", auth)
		resp, e := client.Do(req)
		must(e)
		resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatalf("contacts sync got %d want %d", resp.StatusCode, status)
		}
	}
	syncContacts(503)
	health, err := os.ReadFile(filepath.Join(dir, "health.json"))
	must(err)
	var metrics struct {
		Collections map[string]struct {
			Phase, Error string
			Step         int
			Records      int
		}
	}
	must(json.Unmarshal(health, &metrics))
	status := metrics.Collections["contacts"]
	if status.Phase != "retrying" || status.Error != "timeout" || status.Step != 9 || status.Records != 0 {
		t.Fatal("timeout progress missing from health", string(health))
	}
	ready.Store(true)
	syncContacts(207)
	health, err = os.ReadFile(filepath.Join(dir, "health.json"))
	must(err)
	must(json.Unmarshal(health, &metrics))
	status = metrics.Collections["contacts"]
	if status.Phase != "ready" || status.Records != 1 || status.Error != "" {
		t.Fatal("contacts never reached ready after resume", string(health))
	}
}

func TestProgressiveDAVSync(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_DAV_BLOOD_BIN")
	if bin == "" {
		t.Skip("set PROTONSYNC_DAV_BLOOD_BIN")
	}
	if !filepath.IsAbs(bin) || os.Geteuid() == 0 {
		t.Fatal("requires absolute binary and unprivileged account")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.MkdirTemp("/tmp", "dav-progress-")
	must(err)
	defer os.RemoveAll(dir)
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("guest:"+rand.Text()+rand.Text()))
	account, base := digest("owner"), digest("base")
	key := digest("fixture")
	path := filepath.Join(dir, "socket")
	card := func(uid string) string {
		return "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + uid + "\r\nFN:" + uid + "\r\nEND:VCARD\r\n"
	}
	const event = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:sample\r\nDTSTART:20261224T100000Z\r\nDTEND:20261224T110000Z\r\nSUMMARY:Meeting\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	config := map[string]any{
		"uid": os.Geteuid(), "socket": path, "address": "mock@example.invalid", "token": key,
		"account_identity": account, "calendar_identity": base,
		"start": "20261224T000000Z", "end": "20261225T000000Z",
		"devices": []map[string]any{{"authorization_sha256": digest(auth), "scope": "all", "calendar_identities": []string{base}}},
	}
	raw, err := json.Marshal(config)
	must(err)
	must(os.WriteFile(filepath.Join(dir, "config.json"), raw, 0600))
	server, err := net.Listen("unix", path)
	must(err)
	defer server.Close()
	var mu sync.Mutex
	var contactCalls atomic.Int32
	var holdContacts atomic.Bool
	var allowSecond atomic.Bool
	holdContacts.Store(true)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, e := server.Accept()
			if e != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(3 * time.Second))
				var frame []any
				if json.NewDecoder(conn).Decode(&frame) != nil || len(frame) != 3 || frame[0] != key {
					t.Error("unexpected fixture request")
					return
				}
				resp := map[string]any{"account_identity": account}
				switch frame[1] {
				case "check_contact_account":
					resp["matches"] = true
				case "list_calendars":
					resp["identities"] = map[string]any{"default": base}
				case "bound_calendar":
					args := frame[2].(map[string]any)
					if args["action"] == "calendar" {
						resp["items"] = []map[string]any{{"event_id": "e"}}
						resp["more"] = false
					} else {
						resp["path"] = "e"
						resp["content"] = event
						resp["etag"] = digest(event)
					}
				case "contact_snapshot":
					n := contactCalls.Add(1)
					if n > 1 {
						for !allowSecond.Load() {
							time.Sleep(20 * time.Millisecond)
						}
					}
					if holdContacts.Load() {
						time.Sleep(400 * time.Millisecond)
					}
					mu.Lock()
					defer mu.Unlock()
					switch {
					case n == 1:
						resp["cards"] = []string{card("one"), card("two")}
						resp["complete"] = false
						resp["page"] = 1
						resp["pages"] = 3
					case n == 2:
						resp["cards"] = []string{card("one"), card("two"), card("three")}
						resp["complete"] = false
						resp["page"] = 2
						resp["pages"] = 3
					default:
						resp["cards"] = []string{card("one"), card("two"), card("three"), card("four")}
					}
				default:
					resp = nil
				}
				json.NewEncoder(conn).Encode(resp)
			}(conn)
		}
	}()
	cmd := exec.Command(bin, "serve")
	cmd.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + dir}
	out, err := cmd.StdoutPipe()
	must(err)
	must(cmd.Start())
	defer func() { cmd.Process.Kill(); cmd.Wait(); server.Close(); <-done }()
	line, err := bufio.NewReader(out).ReadString('\n')
	must(err)
	port, err := strconv.ParseUint(strings.TrimSpace(line), 10, 16)
	must(err)
	origin := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	call := func(method, path, body string) (int, string, http.Header) {
		t.Helper()
		req, e := http.NewRequest(method, origin+path, strings.NewReader(body))
		must(e)
		req.Header.Set("Authorization", auth)
		req.Header.Set("Depth", "1")
		resp, e := client.Do(req)
		must(e)
		defer resp.Body.Close()
		data, e := io.ReadAll(resp.Body)
		must(e)
		return resp.StatusCode, string(data), resp.Header
	}
	deadline := time.Now().Add(2 * time.Second)
	var calendarStatus int
	var calendarBody string
	for time.Now().Before(deadline) {
		calendarStatus, calendarBody, _ = call("PROPFIND", "/protonsync/default/", `<D:propfind xmlns:D="DAV:"><D:prop><D:getetag/></D:prop></D:propfind>`)
		if calendarStatus == 207 && strings.Contains(calendarBody, digest("sample")+".ics") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if calendarStatus != 207 || !strings.Contains(calendarBody, digest("sample")+".ics") {
		t.Fatal("calendar stayed blocked behind contact scan", calendarStatus, calendarBody)
	}
	health, err := os.ReadFile(filepath.Join(dir, "health.json"))
	must(err)
	var metrics struct {
		Collections map[string]struct {
			Phase, Error string
			Step, Pages  int
			Records      int
		}
	}
	must(json.Unmarshal(health, &metrics))
	if metrics.Collections["default"].Phase != "ready" {
		t.Fatal("calendar not ready while contacts still scanning", string(health))
	}
	syncBody := `<sync-collection xmlns="DAV:"><sync-token/><sync-level>1</sync-level><prop><getetag/></prop></sync-collection>`
	var first string
	var firstToken string
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		status, body, _ := call("REPORT", "/protonsync/contacts/", syncBody)
		if status == 207 && strings.Contains(body, digest("one")+".vcf") {
			first = body
			_, token, _ := strings.Cut(body, "<D:sync-token>")
			firstToken, _, _ = strings.Cut(token, "</D:sync-token>")
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if first == "" || strings.Contains(first, digest("three")+".vcf") || strings.Contains(first, digest("four")+".vcf") || strings.Contains(first, "404 Not Found") {
		t.Fatal("first progressive batch missing or already complete", first)
	}
	allowSecond.Store(true)
	started := time.Now()
	var second, secondToken string
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		status, body, _ := call("REPORT", "/protonsync/contacts/", syncBody)
		if status == 207 && strings.Contains(body, digest("three")+".vcf") {
			second = body
			_, token, _ := strings.Cut(body, "<D:sync-token>")
			secondToken, _, _ = strings.Cut(token, "</D:sync-token>")
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if second == "" || secondToken == "" || secondToken == firstToken || strings.Contains(second, "404 Not Found") {
		t.Fatal("progressive sync token did not advance without deletions", firstToken, second)
	}
	if time.Since(started) > 5*time.Second {
		t.Fatal("progressive resume waited on a 30s backoff")
	}
	var full string
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		status, body, _ := call("REPORT", "/protonsync/contacts/", syncBody)
		if status == 207 && strings.Contains(body, digest("four")+".vcf") {
			full = body
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if full == "" || strings.Count(full, ".vcf</D:href>") < 4 || strings.Contains(full, "404 Not Found") {
		t.Fatal("progressive scan never converged", full)
	}
	deltaStatus, delta, _ := call("REPORT", "/protonsync/contacts/", `<sync-collection xmlns="DAV:"><sync-token>`+firstToken+`</sync-token><sync-level>1</sync-level><prop><getetag/></prop></sync-collection>`)
	if deltaStatus != 207 || strings.Contains(delta, "404 Not Found") || !strings.Contains(delta, digest("four")+".vcf") {
		t.Fatal("incremental sync deleted unscanned contacts", delta)
	}
	health, err = os.ReadFile(filepath.Join(dir, "health.json"))
	must(err)
	must(json.Unmarshal(health, &metrics))
	contacts := metrics.Collections["contacts"]
	if contacts.Records < 4 || (contacts.Phase != "ready" && contacts.Phase != "syncing") {
		t.Fatal("health omitted progressive contact records", string(health))
	}
	holdContacts.Store(false)
}

func TestLargeProgressiveContactSync(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_DAV_BLOOD_BIN")
	if bin == "" {
		t.Skip("set PROTONSYNC_DAV_BLOOD_BIN")
	}
	if !filepath.IsAbs(bin) || os.Geteuid() == 0 {
		t.Fatal("requires absolute binary and unprivileged account")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.MkdirTemp("/tmp", "dav-large-")
	must(err)
	defer os.RemoveAll(dir)
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("guest:"+rand.Text()+rand.Text()))
	account, base := digest("owner"), digest("base")
	key := digest("fixture")
	path := filepath.Join(dir, "socket")
	const count = 3200
	pad := strings.Repeat("N", 1800)
	card := func(i int) string {
		return fmt.Sprintf("BEGIN:VCARD\r\nVERSION:4.0\r\nUID:person-%d\r\nFN:Fixture Contact\r\nNOTE:%s\r\nEND:VCARD\r\n", i, pad)
	}
	total := 0
	for i := 0; i < count; i++ {
		total += len(card(i))
	}
	if total <= 5*1024*1024 {
		t.Fatal("fixture did not exceed 5 MiB", total)
	}
	config := map[string]any{
		"uid": os.Geteuid(), "socket": path, "address": "mock@example.invalid", "token": key,
		"account_identity": account, "calendar_identity": base,
		"start": "20261224T000000Z", "end": "20261225T000000Z",
		"devices": []map[string]any{{"authorization_sha256": digest(auth), "scope": "contacts"}},
	}
	raw, err := json.Marshal(config)
	must(err)
	must(os.WriteFile(filepath.Join(dir, "config.json"), raw, 0600))
	server, err := net.Listen("unix", path)
	must(err)
	defer server.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, e := server.Accept()
			if e != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(5 * time.Second))
				var frame []any
				if json.NewDecoder(conn).Decode(&frame) != nil || len(frame) != 3 || frame[0] != key {
					t.Error("unexpected fixture request")
					return
				}
				resp := map[string]any{"account_identity": account}
				switch frame[1] {
				case "check_contact_account":
					resp["matches"] = true
				case "contact_snapshot":
					args, _ := frame[2].(map[string]any)
					offset := 0
					if n, ok := args["offset"].(float64); ok {
						offset = int(n)
					}
					end := offset + 50
					if end > count {
						end = count
					}
					cards := make([]string, 0, end-offset)
					for i := offset; i < end; i++ {
						cards = append(cards, card(i))
					}
					resp["cards"] = cards
					resp["offset"] = offset
					resp["next"] = end
					resp["page"] = end/50 + 1
					resp["pages"] = (count + 49) / 50
					if end < count {
						resp["complete"] = false
					} else {
						resp["complete"] = true
						uids := make([]string, count)
						for i := 0; i < count; i++ {
							uids[i] = fmt.Sprintf("person-%d", i)
						}
						resp["uids"] = uids
					}
				case "list_calendars":
					resp["identities"] = map[string]any{"default": base}
				case "bound_calendar":
					args := frame[2].(map[string]any)
					if args["action"] == "calendar" {
						resp["items"] = []any{}
						resp["more"] = false
					} else {
						resp = nil
					}
				default:
					resp = nil
				}
				json.NewEncoder(conn).Encode(resp)
			}(conn)
		}
	}()
	cmd := exec.Command(bin, "serve")
	cmd.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + dir}
	out, err := cmd.StdoutPipe()
	must(err)
	must(cmd.Start())
	defer func() { cmd.Process.Kill(); cmd.Wait(); server.Close(); <-done }()
	line, err := bufio.NewReader(out).ReadString('\n')
	must(err)
	port, err := strconv.ParseUint(strings.TrimSpace(line), 10, 16)
	must(err)
	origin := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{Proxy: nil}}
	syncBody := `<sync-collection xmlns="DAV:"><sync-token/><sync-level>1</sync-level><prop><getetag/></prop></sync-collection>`
	deadline := time.Now().Add(40 * time.Second)
	var lastHealth string
	for time.Now().Before(deadline) {
		health, e := os.ReadFile(filepath.Join(dir, "health.json"))
		if e == nil {
			lastHealth = string(health)
			var metrics struct {
				Collections map[string]struct {
					Phase, Error string
					Records      int
				}
			}
			if json.Unmarshal(health, &metrics) == nil {
				status := metrics.Collections["contacts"]
				if status.Phase == "ready" && status.Records == count && status.Error == "" {
					req, e := http.NewRequest("REPORT", origin+"/protonsync/contacts/", strings.NewReader(syncBody))
					must(e)
					req.Header.Set("Authorization", auth)
					resp, e := client.Do(req)
					must(e)
					body, e := io.ReadAll(resp.Body)
					resp.Body.Close()
					must(e)
					if resp.StatusCode != 207 || strings.Count(string(body), ".vcf</D:href>") != count {
						t.Fatal("ready snapshot omitted contacts", resp.StatusCode, strings.Count(string(body), ".vcf</D:href>"))
					}
					return
				}
				if status.Error == "inventory" || status.Error == "size_limit" || status.Error == "payload_limit" {
					t.Fatal("large address book hit a snapshot cap", lastHealth)
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("large progressive sync never reached ready", lastHealth)
}

func TestContactDeletionReconciliation(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_DAV_BLOOD_BIN")
	if bin == "" {
		t.Skip("set PROTONSYNC_DAV_BLOOD_BIN")
	}
	if !filepath.IsAbs(bin) || os.Geteuid() == 0 {
		t.Fatal("requires absolute binary and unprivileged account")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.MkdirTemp("/tmp", "dav-delete-")
	must(err)
	defer os.RemoveAll(dir)
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("guest:"+rand.Text()+rand.Text()))
	account, base := digest("owner"), digest("base")
	key := digest("fixture")
	path := filepath.Join(dir, "socket")
	card := func(uid string) string {
		return "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + uid + "\r\nFN:Fixture Contact\r\nEND:VCARD\r\n"
	}
	config := map[string]any{
		"uid": os.Geteuid(), "socket": path, "address": "mock@example.invalid", "token": key,
		"account_identity": account, "calendar_identity": base,
		"start": "20261224T000000Z", "end": "20261225T000000Z",
		"devices": []map[string]any{{"authorization_sha256": digest(auth), "scope": "contacts"}},
	}
	raw, err := json.Marshal(config)
	must(err)
	must(os.WriteFile(filepath.Join(dir, "config.json"), raw, 0600))
	server, err := net.Listen("unix", path)
	must(err)
	defer server.Close()
	var removed atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, e := server.Accept()
			if e != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(3 * time.Second))
				var frame []any
				if json.NewDecoder(conn).Decode(&frame) != nil || len(frame) != 3 || frame[0] != key {
					t.Error("unexpected fixture request")
					return
				}
				resp := map[string]any{"account_identity": account}
				switch frame[1] {
				case "check_contact_account":
					resp["matches"] = true
				case "list_calendars":
					resp["identities"] = map[string]any{"default": base}
				case "bound_calendar":
					args := frame[2].(map[string]any)
					if args["action"] == "calendar" {
						resp["items"] = []any{}
						resp["more"] = false
					} else {
						resp = nil
					}
				case "contact_snapshot":
					args, _ := frame[2].(map[string]any)
					offset := 0
					if n, ok := args["offset"].(float64); ok {
						offset = int(n)
					}
					if !removed.Load() {
						if offset == 0 {
							resp["cards"] = []string{card("keep"), card("gone")}
							resp["complete"] = false
							resp["next"] = 2
						} else {
							resp["cards"] = []string{}
							resp["complete"] = true
							resp["next"] = 2
							resp["uids"] = []string{"keep", "gone"}
						}
					} else {
						resp["cards"] = []string{}
						resp["complete"] = true
						resp["next"] = 0
						resp["uids"] = []string{"keep"}
					}
				default:
					resp = nil
				}
				json.NewEncoder(conn).Encode(resp)
			}(conn)
		}
	}()
	cmd := exec.Command(bin, "serve")
	cmd.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + dir}
	out, err := cmd.StdoutPipe()
	must(err)
	must(cmd.Start())
	defer func() { cmd.Process.Kill(); cmd.Wait(); server.Close(); <-done }()
	line, err := bufio.NewReader(out).ReadString('\n')
	must(err)
	port, err := strconv.ParseUint(strings.TrimSpace(line), 10, 16)
	must(err)
	origin := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	syncBody := `<sync-collection xmlns="DAV:"><sync-token/><sync-level>1</sync-level><prop><getetag/></prop></sync-collection>`
	waitReady := func(wantRecords int) {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		var last string
		for time.Now().Before(deadline) {
			health, e := os.ReadFile(filepath.Join(dir, "health.json"))
			if e == nil {
				last = string(health)
				var metrics struct {
					Collections map[string]struct {
						Phase   string
						Records int
					}
				}
				if json.Unmarshal(health, &metrics) == nil && metrics.Collections["contacts"].Phase == "ready" && metrics.Collections["contacts"].Records == wantRecords {
					return
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("contacts never reached the expected membership", last)
	}
	waitReady(2)
	req, err := http.NewRequest("REPORT", origin+"/protonsync/contacts/", strings.NewReader(syncBody))
	must(err)
	req.Header.Set("Authorization", auth)
	resp, err := client.Do(req)
	must(err)
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	must(err)
	if resp.StatusCode != 207 || !strings.Contains(string(body), digest("keep")+".vcf") || !strings.Contains(string(body), digest("gone")+".vcf") {
		t.Fatal("initial snapshot missing contacts", string(body))
	}
	removed.Store(true)
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		req, e := http.NewRequest("REPORT", origin+"/protonsync/contacts/", strings.NewReader(syncBody))
		must(e)
		req.Header.Set("Authorization", auth)
		resp, e := client.Do(req)
		must(e)
		data, e := io.ReadAll(resp.Body)
		resp.Body.Close()
		must(e)
		if resp.StatusCode == 207 && strings.Contains(string(data), digest("keep")+".vcf") && !strings.Contains(string(data), digest("gone")+".vcf") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("deleted contact was not pruned after completion")
}

func TestContactSnapshotDiagnosticHealth(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_DAV_BLOOD_BIN")
	if bin == "" {
		t.Skip("set PROTONSYNC_DAV_BLOOD_BIN")
	}
	if !filepath.IsAbs(bin) || os.Geteuid() == 0 {
		t.Fatal("requires absolute binary and unprivileged account")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.MkdirTemp("/tmp", "dav-fault-")
	must(err)
	defer os.RemoveAll(dir)
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("guest:"+rand.Text()+rand.Text()))
	account, base := digest("owner"), digest("base")
	key := digest("fixture")
	path := filepath.Join(dir, "socket")
	config := map[string]any{
		"uid": os.Geteuid(), "socket": path, "address": "mock@example.invalid", "token": key,
		"account_identity": account, "calendar_identity": base,
		"start": "20261224T000000Z", "end": "20261225T000000Z",
		"devices": []map[string]any{{"authorization_sha256": digest(auth), "scope": "contacts"}},
	}
	raw, err := json.Marshal(config)
	must(err)
	must(os.WriteFile(filepath.Join(dir, "config.json"), raw, 0600))
	server, err := net.Listen("unix", path)
	must(err)
	defer server.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, e := server.Accept()
			if e != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(2 * time.Second))
				var frame []any
				if json.NewDecoder(conn).Decode(&frame) != nil || len(frame) != 3 || frame[0] != key {
					t.Error("unexpected fixture request")
					return
				}
				resp := map[string]any{"account_identity": account}
				switch frame[1] {
				case "check_contact_account":
					resp["matches"] = true
				case "contact_snapshot":
					resp = map[string]any{"contact_error": "size_limit"}
				default:
					resp = nil
				}
				json.NewEncoder(conn).Encode(resp)
			}(conn)
		}
	}()
	cmd := exec.Command(bin, "serve")
	cmd.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + dir}
	out, err := cmd.StdoutPipe()
	must(err)
	must(cmd.Start())
	defer func() { cmd.Process.Kill(); cmd.Wait(); server.Close(); <-done }()
	line, err := bufio.NewReader(out).ReadString('\n')
	must(err)
	port, err := strconv.ParseUint(strings.TrimSpace(line), 10, 16)
	must(err)
	req, err := http.NewRequest("REPORT", fmt.Sprintf("http://127.0.0.1:%d/protonsync/contacts/", port), strings.NewReader(`<sync-collection xmlns="DAV:"><sync-token/><sync-level>1</sync-level><prop><getetag/></prop></sync-collection>`))
	must(err)
	req.Header.Set("Authorization", auth)
	resp, err := http.DefaultClient.Do(req)
	must(err)
	resp.Body.Close()
	if resp.StatusCode != 503 {
		t.Fatal("diagnostic fault did not fail the scan", resp.StatusCode)
	}
	health, err := os.ReadFile(filepath.Join(dir, "health.json"))
	must(err)
	var metrics struct {
		Collections map[string]struct {
			Phase, Error string
		}
	}
	must(json.Unmarshal(health, &metrics))
	status := metrics.Collections["contacts"]
	if status.Phase != "retrying" || status.Error != "size_limit" {
		t.Fatal("health hid the exact inventory fault", string(health))
	}
}

func TestRestartIncompleteInventoryKeepsCheckpoint(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_DAV_BLOOD_BIN")
	if bin == "" {
		t.Skip("set PROTONSYNC_DAV_BLOOD_BIN")
	}
	if !filepath.IsAbs(bin) || os.Geteuid() == 0 {
		t.Fatal("requires absolute binary and unprivileged account")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.MkdirTemp("/tmp", "dav-restart-")
	must(err)
	defer os.RemoveAll(dir)
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("guest:"+rand.Text()+rand.Text()))
	account, base := digest("owner"), digest("base")
	key := digest("fixture")
	path := filepath.Join(dir, "socket")
	card := func(uid string) string {
		return "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + uid + "\r\nFN:Fixture Contact\r\nEND:VCARD\r\n"
	}
	const count = 2439
	cards, uids := make([]string, count), make([]string, count)
	for i := range cards {
		uids[i] = fmt.Sprintf("person-%d", i)
		cards[i] = card(uids[i])
	}
	config := map[string]any{
		"uid": os.Geteuid(), "socket": path, "address": "mock@example.invalid", "token": key,
		"account_identity": account, "calendar_identity": base,
		"start": "20261224T000000Z", "end": "20261225T000000Z",
		"devices": []map[string]any{{"authorization_sha256": digest(auth), "scope": "contacts"}},
	}
	raw, err := json.Marshal(config)
	must(err)
	must(os.WriteFile(filepath.Join(dir, "config.json"), raw, 0600))
	server, err := net.Listen("unix", path)
	must(err)
	defer server.Close()
	var incomplete, finish, shrink atomic.Bool
	reached := make(chan struct{})
	var once sync.Once
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, e := server.Accept()
			if e != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(3 * time.Second))
				var frame []any
				if json.NewDecoder(conn).Decode(&frame) != nil || len(frame) != 3 || frame[0] != key {
					t.Error("unexpected fixture request")
					return
				}
				resp := map[string]any{"account_identity": account}
				switch frame[1] {
				case "check_contact_account":
					resp["matches"] = true
				case "list_calendars":
					resp["identities"] = map[string]any{"default": base}
				case "bound_calendar":
					args := frame[2].(map[string]any)
					if args["action"] == "calendar" {
						resp["items"] = []any{}
						resp["more"] = false
					} else {
						resp = nil
					}
				case "contact_snapshot":
					offset, end := 0, count
					if shrink.Load() {
						// Reproduce the committed state of the old gateway after
						// it mistook a 550-row partial scan for a complete result.
						resp["cards"] = cards[:550]
						resp["complete"] = true
						resp["uids"] = uids[:550]
						break
					}
					if incomplete.Load() {
						offset = int(frame[2].(map[string]any)["offset"].(float64))
						if offset < 0 || offset > count {
							t.Error("bad resume offset", offset)
							return
						}
						end = min(offset+50, count)
						if offset >= 550 && !finish.Load() {
							once.Do(func() { close(reached) })
							end = offset
						}
					}
					resp["cards"] = cards[offset:end]
					resp["complete"] = end == count
					resp["offset"] = offset
					resp["next"] = end
					resp["page"] = end/50 + 1
					resp["pages"] = (count + 49) / 50
					if end == count {
						resp["uids"] = uids
					}
				default:
					resp = nil
				}
				json.NewEncoder(conn).Encode(resp)
			}(conn)
		}
	}()
	start := func() (*exec.Cmd, string) {
		t.Helper()
		cmd := exec.Command(bin, "serve")
		cmd.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + dir}
		out, e := cmd.StdoutPipe()
		must(e)
		must(cmd.Start())
		line, e := bufio.NewReader(out).ReadString('\n')
		must(e)
		port, e := strconv.ParseUint(strings.TrimSpace(line), 10, 16)
		must(e)
		return cmd, fmt.Sprintf("http://127.0.0.1:%d", port)
	}
	syncBody := `<sync-collection xmlns="DAV:"><sync-token/><sync-level>1</sync-level><prop><getetag/></prop></sync-collection>`
	report := func(origin string, token string) (int, string, string) {
		t.Helper()
		req, e := http.NewRequest("REPORT", origin+"/protonsync/contacts/", strings.NewReader(strings.Replace(syncBody, "<sync-token/>", "<sync-token>"+token+"</sync-token>", 1)))
		must(e)
		req.Header.Set("Authorization", auth)
		resp, e := http.DefaultClient.Do(req)
		must(e)
		defer resp.Body.Close()
		body, e := io.ReadAll(resp.Body)
		must(e)
		return resp.StatusCode, string(body), resp.Header.Get("Retry-After")
	}
	tokenOf := func(body string) string {
		t.Helper()
		_, rest, ok := strings.Cut(body, "<D:sync-token>")
		if !ok {
			t.Fatal("missing sync token")
		}
		token, _, _ := strings.Cut(rest, "</D:sync-token>")
		return token
	}
	waitReady := func() {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		var last string
		for time.Now().Before(deadline) {
			health, e := os.ReadFile(filepath.Join(dir, "health.json"))
			if e == nil {
				last = string(health)
				var metrics struct {
					Collections map[string]struct {
						Phase   string
						Records int
					}
				}
				if json.Unmarshal(health, &metrics) == nil && metrics.Collections["contacts"].Phase == "ready" && metrics.Collections["contacts"].Records == count {
					return
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("contacts never reached the saved membership", last)
	}
	cmd, origin := start()
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	waitReady()
	status, body, _ := report(origin, "")
	if status != 207 || strings.Count(body, ".vcf</D:href>") != count || strings.Contains(body, "404 Not Found") {
		t.Fatal("initial snapshot missing contacts", status, strings.Count(body, ".vcf</D:href>"))
	}
	original := tokenOf(body)
	shrink.Store(true)
	status, body, _ = report(origin, original)
	if status != 207 || strings.Count(body, "404 Not Found") != 1889 {
		t.Fatal("failed to seed small checkpoint", status)
	}
	shrunken := tokenOf(body)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	shrink.Store(false)
	incomplete.Store(true)
	cmd, origin = start()
	deadline := time.Now().Add(3 * time.Second)
	var lastStatus int
	var lastBody, lastRetry string
	for time.Now().Before(deadline) {
		lastStatus, lastBody, lastRetry = report(origin, original)
		if lastStatus == 503 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if lastStatus != 503 || lastRetry != "1" || strings.Contains(lastBody, "404 Not Found") {
		t.Fatal("restart published an incomplete inventory over the saved checkpoint", lastStatus, lastRetry, strings.Count(lastBody, "404 Not Found"))
	}
	status, body, _ = report(origin, "")
	if status != 503 || strings.Contains(body, "404 Not Found") {
		t.Fatal("incomplete restart emitted a deletion", body)
	}
	// Crossing the previously committed row count must not publish old tombstones.
	select {
	case <-reached:
	case <-time.After(4 * time.Second):
		t.Fatal("resume cursor did not reach previous checkpoint")
	}
	status, body, _ = report(origin, original)
	if status != 503 || strings.Contains(body, "404 Not Found") {
		t.Fatal("replayed old deletion before authoritative scan", status)
	}
	finish.Store(true)
	waitReady()
	status, body, _ = report(origin, shrunken)
	if status != 207 || strings.Count(body, ".vcf</D:href>") != 1889 || strings.Contains(body, "404 Not Found") {
		t.Fatal("expected all missing contacts to be added back", status, strings.Count(body, ".vcf</D:href>"))
	}
	// A client whose token predates the incident must see no deletions.
	status, body, _ = report(origin, original)
	if status != 207 || strings.Contains(body, "404 Not Found") {
		t.Fatal("replayed old deletion after recovery", status)
	}
	status, body, _ = report(origin, "")
	if status != 207 || strings.Count(body, ".vcf</D:href>") != count || strings.Contains(body, "404 Not Found") {
		t.Fatal("recovered snapshot missing contacts", status, strings.Count(body, ".vcf</D:href>"))
	}
}

func TestInventoryRetryHeaders(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_DAV_BLOOD_BIN")
	if bin == "" {
		t.Skip("set PROTONSYNC_DAV_BLOOD_BIN")
	}
	if !filepath.IsAbs(bin) || os.Geteuid() == 0 {
		t.Fatal("requires absolute binary and unprivileged account")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.MkdirTemp("/tmp", "dav-retry-")
	must(err)
	defer os.RemoveAll(dir)
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("guest:"+rand.Text()+rand.Text()))
	account, base := digest("owner"), digest("base")
	key := digest("fixture")
	path := filepath.Join(dir, "socket")
	config := map[string]any{
		"uid": os.Geteuid(), "socket": path, "address": "mock@example.invalid", "token": key,
		"account_identity": account, "calendar_identity": base,
		"start": "20261224T000000Z", "end": "20261225T000000Z",
		"devices": []map[string]any{{"authorization_sha256": digest(auth), "scope": "contacts"}},
	}
	raw, err := json.Marshal(config)
	must(err)
	must(os.WriteFile(filepath.Join(dir, "config.json"), raw, 0600))
	server, err := net.Listen("unix", path)
	must(err)
	defer server.Close()
	var mode atomic.Value
	mode.Store("timeout")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, e := server.Accept()
			if e != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(2 * time.Second))
				var frame []any
				if json.NewDecoder(conn).Decode(&frame) != nil || len(frame) != 3 || frame[0] != key {
					t.Error("unexpected fixture request")
					return
				}
				resp := map[string]any{"account_identity": account}
				switch frame[1] {
				case "check_contact_account":
					resp["matches"] = true
				case "contact_snapshot":
					switch mode.Load().(string) {
					case "timeout":
						resp = map[string]any{"contact_error": "ReadTimeout", "page": 1, "pages": 2}
					case "limited":
						resp = map[string]any{"contact_error": "APIError", "http": 429, "retry_after": 53}
					default:
						resp = map[string]any{"cards": []any{}}
					}
				default:
					resp = nil
				}
				json.NewEncoder(conn).Encode(resp)
			}(conn)
		}
	}()
	cmd := exec.Command(bin, "serve")
	cmd.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + dir}
	out, err := cmd.StdoutPipe()
	must(err)
	must(cmd.Start())
	defer func() { cmd.Process.Kill(); cmd.Wait(); server.Close(); <-done }()
	line, err := bufio.NewReader(out).ReadString('\n')
	must(err)
	port, err := strconv.ParseUint(strings.TrimSpace(line), 10, 16)
	must(err)
	call := func() (int, string) {
		t.Helper()
		req, e := http.NewRequest("REPORT", fmt.Sprintf("http://127.0.0.1:%d/protonsync/contacts/", port), strings.NewReader(`<sync-collection xmlns="DAV:"><sync-token/><sync-level>1</sync-level><prop><getetag/></prop></sync-collection>`))
		must(e)
		req.Header.Set("Authorization", auth)
		resp, e := http.DefaultClient.Do(req)
		must(e)
		resp.Body.Close()
		return resp.StatusCode, resp.Header.Get("Retry-After")
	}
	wait := func(wantStatus int, wantRetry string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		var status int
		var retry string
		for time.Now().Before(deadline) {
			status, retry = call()
			if status == wantStatus && retry == wantRetry {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("inventory retry headers were %d %q, want %d %q", status, retry, wantStatus, wantRetry)
	}
	wait(503, "1")
	mode.Store("limited")
	wait(429, "53")
}

func TestActivatedFamilyDAV(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_DAV_BLOOD_BIN")
	if bin == "" {
		t.Skip("set PROTONSYNC_DAV_BLOOD_BIN")
	}
	if !filepath.IsAbs(bin) || os.Geteuid() == 0 {
		t.Fatal("requires absolute binary and unprivileged account")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	startActivated := func(dir string) (*exec.Cmd, string, *bytes.Buffer) {
		t.Helper()
		sock := filepath.Join(t.TempDir(), "dav.sock")
		ln, err := net.Listen("unix", sock)
		must(err)
		file, err := ln.(*net.UnixListener).File()
		must(err)
		var stderr bytes.Buffer
		cmd := exec.Command(bin)
		cmd.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + dir, "PROTONSYNC_DAV_ACTIVATED=1"}
		cmd.ExtraFiles = []*os.File{file}
		cmd.Stderr = &stderr
		must(cmd.Start())
		file.Close()
		t.Cleanup(func() {
			ln.Close()
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
				_, _ = cmd.Process.Wait()
			}
		})
		return cmd, sock, &stderr
	}
	unixClient := func(sock string) *http.Client {
		return &http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		}}
	}
	propfind := func(client *http.Client, auth string) *http.Response {
		t.Helper()
		req, err := http.NewRequest("PROPFIND", "http://localhost/protonsync/", nil)
		must(err)
		req.Header.Set("Depth", "0")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		res, err := client.Do(req)
		must(err)
		return res
	}

	t.Run("DAVx5 parallel ten-card batches", func(t *testing.T) {
		dir, err := os.MkdirTemp("/tmp", "dav-batch-")
		must(err)
		defer os.RemoveAll(dir)
		path := filepath.Join(dir, "owner.sock")
		owner, err := net.Listen("unix", path)
		must(err)
		defer owner.Close()
		account, calendar, lease := digest("test"), digest("default"), digest("batch")
		auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("guest:"+rand.Text()+rand.Text()))
		type row = map[string]any
		cfg := row{"uid": os.Geteuid(), "socket": path, "address": "mock@example.invalid", "token": digest("key"),
			"account_identity": account, "calendar_identity": calendar, "start": "20261224T000000Z", "end": "20261225T000000Z",
			"devices": []row{{"authorization_sha256": digest(auth), "scope": "all"}}}
		data, err := json.Marshal(cfg)
		must(err)
		must(os.WriteFile(filepath.Join(dir, "config.json"), data, 0600))
		const total = 2979
		var cards, ids []string
		for i := 0; i < total; i++ {
			id := fmt.Sprintf("card-%04d", i)
			ids = append(ids, id)
			cards = append(cards, "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:"+id+"\r\nFN:"+id+"\r\nTEL:0400000000\r\nEND:VCARD\r\n")
		}
		// Mirror a restored address book with valid history across revisions.
		const collection = "/protonsync/contacts/"
		key := digest(`["` + account + `","/protonsync/contacts/",""]`)
		var rows, changes []row
		for i, id := range ids {
			rows = append(rows, row{"href": collection + digest(id) + ".vcf", "etag": `"` + digest(cards[i]) + `"`})
		}
		for i := 0; i < 6037; i++ {
			changes = append(changes, row{"revision": 2 + i/total, "href": rows[i%total]["href"], "prior": ""})
		}
		checkpoint, err := json.Marshal(row{"binding": key, "epoch": 99, "version": 4, "rows": rows, "changes": changes, "names": []row{}})
		must(err)
		ledger := filepath.Join(dir, "sync-"+key+".json")
		must(os.WriteFile(ledger, checkpoint, 0600))
		var full, checks atomic.Int32
		go func() {
			for {
				c, err := owner.Accept()
				if err != nil {
					return
				}
				c.SetDeadline(time.Now().Add(10 * time.Second))
				var frame []any
				if json.NewDecoder(c).Decode(&frame) != nil || len(frame) != 3 {
					c.Close()
					return
				}
				result := row{"account_identity": account}
				switch frame[1] {
				case "list_calendars":
					result["identities"] = map[string]string{"default": calendar}
				case "bound_calendar":
					result["items"] = []any{}
					result["more"] = false
				case "contact_snapshot":
					args := frame[2].(row)
					if args["report_lease"] == lease {
						if checks.Add(1) == 1 {
							time.Sleep(300 * time.Millisecond)
						}
						result["unchanged"] = true
						result["report_lease"] = lease
					} else {
						start := int(args["offset"].(float64))
						if start != 0 && args["delivery"] != digest("slices") {
							t.Error("unbound continuation")
						}
						end := min(start+1000, total)
						if start == 0 {
							full.Add(1)
						}
						result["cards"] = cards[start:end]
						result["next"] = end
						result["offset"] = start
						result["complete"] = end == total
						if end < total {
							result["delivery"] = digest("slices")
						}
						if end == total {
							result["report_lease"] = lease
							result["uids"] = ids
						}
					}
				default:
					result = nil
				}
				json.NewEncoder(c).Encode(result)
				c.Close()
			}
		}()
		_, sock, _ := startActivated(dir)
		client := unixClient(sock)
		client.Timeout = 20 * time.Second
		deadline := time.Now().Add(15 * time.Second)
		for {
			h, _ := os.ReadFile(filepath.Join(dir, "health.json"))
			if bytes.Contains(h, []byte(`"contacts":{"phase":"ready","records":2979`)) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("warmup", string(h))
			}
			time.Sleep(25 * time.Millisecond)
		}
		batch := func(i int) error {
			var b strings.Builder
			b.WriteString(`<C:addressbook-multiget xmlns:C="urn:ietf:params:xml:ns:carddav" xmlns:D="DAV:"><D:prop><D:getetag/><C:address-data/></D:prop>`)
			end := min(i+10, total)
			for _, id := range ids[i:end] {
				fmt.Fprintf(&b, "<D:href>%s%s.vcf</D:href>", collection, digest(id))
			}
			b.WriteString("</C:addressbook-multiget>")
			req, err := http.NewRequest("REPORT", "http://localhost"+collection, strings.NewReader(b.String()))
			if err != nil {
				return err
			}
			req.Header.Set("Authorization", auth)
			req.Header.Set("Depth", "1")
			req.Header.Set("User-Agent", "DAVx5/4.5.24.1 private-test")
			resp, err := client.Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			buf, err := io.ReadAll(resp.Body)
			if err != nil {
				return err
			}
			if resp.StatusCode != 207 || bytes.Count(buf, []byte("BEGIN:VCARD")) != end-i || bytes.Contains(buf, []byte("404 Not Found")) {
				return fmt.Errorf("batch %d status %d cards %d", i, resp.StatusCode, bytes.Count(buf, []byte("BEGIN:VCARD")))
			}
			for _, id := range ids[i:end] {
				if !bytes.Contains(buf, []byte("UID:"+id)) {
					return fmt.Errorf("wrong projection %d", i)
				}
			}
			return nil
		}
		// Cross the previous five-second lease, then burst on eight clients.
		time.Sleep(5100 * time.Millisecond)
		started := time.Now()
		var wg sync.WaitGroup
		var failures atomic.Int32
		for n := 0; n < 8; n++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := n * 10; i < total; i += 80 {
					if err := batch(i); err != nil && failures.Add(1) == 1 {
						t.Error(err)
					}
				}
			}()
		}
		wg.Wait()
		t.Logf("298 batches at concurrency 8 in %s, failed %d, inventories %d, owner confirmations %d", time.Since(started), failures.Load(), full.Load(), checks.Load())
		after, err := os.ReadFile(ledger)
		must(err)
		if !bytes.Equal(after, checkpoint) {
			t.Error("batch sync changed existing ledger")
		}
		if full.Load() != 1 || checks.Load() != 298 {
			t.Error("expected one inventory, one confirmation per batch")
		}
	})

	calendarOverlap := func(t *testing.T, fail bool) {
		dir, err := os.MkdirTemp("/tmp", "dav-slow-")
		must(err)
		defer os.RemoveAll(dir)
		path := filepath.Join(dir, "owner.sock")
		owner, err := net.Listen("unix", path)
		must(err)
		defer owner.Close()
		account, base, other := digest("owner"), digest("default"), digest("other")
		auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("guest:"+rand.Text()+rand.Text()))
		type row = map[string]any
		cfg := row{"uid": os.Geteuid(), "socket": path, "address": "mock@example.invalid",
			"token": digest("key"), "account_identity": account, "calendar_identity": base,
			"start": "20261224T000000Z", "end": "20261225T000000Z",
			"calendars": []row{{"alias": "default", "identity": base, "title": "Primary", "color": "123456"}, {"alias": "calendar-2", "identity": other, "title": "Secondary", "color": "654321"}},
			"devices":   []row{{"authorization_sha256": digest(auth), "scope": "all", "calendar_identities": []string{base, other}}}}
		data, err := json.Marshal(cfg)
		must(err)
		must(os.WriteFile(filepath.Join(dir, "config.json"), data, 0600))
		entered, release := make(chan struct{}), make(chan struct{})
		var unblock sync.Once
		resume := func() { unblock.Do(func() { close(release) }) }
		defer resume()
		var inventories, reads atomic.Int32
		go func() {
			for {
				c, e := owner.Accept()
				if e != nil {
					return
				}
				c.SetDeadline(time.Now().Add(20 * time.Second))
				var frame []any
				if json.NewDecoder(c).Decode(&frame) != nil || len(frame) != 3 {
					c.Close()
					return
				}
				result := row{"account_identity": account}
				switch frame[1] {
				case "list_calendars":
					result["identities"] = row{"default": base, "calendar-2": other}
					result["dav_generation"] = digest("one")
				case "bound_calendar":
					a := frame[2].(row)
					if a["identity"] == base {
						result["items"], result["more"] = []row{}, false
					} else if a["action"] == "calendar" {
						if inventories.Add(1) == 1 {
							close(entered)
							<-release
						}
						if fail {
							result = nil
							break
						}
						var items []row
						for i := 0; i < 11; i++ {
							items = append(items, row{"event_id": fmt.Sprintf("event%d", i)})
						}
						result["items"], result["more"] = items, false
					} else {
						reads.Add(1)
						id := a["fields"].(row)["path"].(string)
						event := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:" + id + "\r\nDTSTART:20261224T100000Z\r\nDTEND:20261224T110000Z\r\nSUMMARY:Offline\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
						result["path"], result["content"], result["etag"] = id, event, digest(event)
					}
				case "contact_snapshot":
					result["cards"], result["complete"] = []string{}, true
				default:
					result = nil
				}
				json.NewEncoder(c).Encode(result)
				c.Close()
			}
		}()
		_, sock, _ := startActivated(dir)
		select {
		case <-entered:
		case <-time.After(4 * time.Second):
			t.Fatal("no second calendar warmup")
		}
		client := unixClient(sock)
		client.Timeout = 20 * time.Second
		const query = `<C:calendar-query xmlns:C="urn:ietf:params:xml:ns:caldav" xmlns:D="DAV:"><D:prop><C:calendar-data/></D:prop><C:filter><C:comp-filter name="VCALENDAR"><C:comp-filter name="VEVENT"/></C:comp-filter></C:filter></C:calendar-query>`
		const initial = `<sync-collection xmlns="DAV:"><sync-token/><sync-level>1</sync-level><prop><getetag/></prop></sync-collection>`
		out := make(chan string, 2)
		start := time.Now()
		for _, body := range []string{query, initial} {
			q, e := http.NewRequest("REPORT", "http://localhost/protonsync/calendar-2/", strings.NewReader(body))
			must(e)
			q.Header.Set("Authorization", auth)
			go func() {
				res, e := client.Do(q)
				if e != nil {
					out <- e.Error()
					return
				}
				defer res.Body.Close()
				data, e := io.ReadAll(res.Body)
				if fail {
					retry, _ := strconv.Atoi(res.Header.Get("Retry-After"))
					if e == nil && res.StatusCode == 503 && retry >= 25 && len(data) == 0 {
						out <- ""
						return
					}
				} else if e == nil && res.StatusCode == 207 && bytes.Count(data, []byte(".ics</D:href>")) == 11 &&
					((body == query && bytes.Count(data, []byte("BEGIN:VEVENT")) == 11) ||
						(body == initial && bytes.Contains(data, []byte("<D:sync-token>")))) {
					out <- ""
					return
				}
				out <- fmt.Sprintf("status %d, retry %q, bytes %d after %s", res.StatusCode, res.Header.Get("Retry-After"), len(data), time.Since(start))
			}()
		}
		// Match the observed cold inventory latency. Both reports must
		// survive the previous two-second limit without client retries.
		delay := 11 * time.Second
		if fail {
			delay = 2300 * time.Millisecond
		}
		time.Sleep(delay)
		fast := unixClient(sock)
		fast.Timeout = time.Second
		res := propfind(fast, auth)
		res.Body.Close()
		if res.StatusCode != 207 {
			t.Fatal("discovery stalled", res.StatusCode)
		}
		// A third waiter must not consume the entire listener pool.
		extra, e := http.NewRequest("REPORT", "http://localhost/protonsync/calendar-2/", strings.NewReader(initial))
		must(e)
		extra.Header.Set("Authorization", auth)
		over, e := fast.Do(extra)
		must(e)
		over.Body.Close()
		if over.StatusCode != 503 || over.Header.Get("Retry-After") != "1" {
			t.Fatal("expected bounded admission", over.StatusCode)
		}
		resume()
		for range 2 {
			if problem := <-out; problem != "" {
				t.Error(problem)
			}
		}
		wantReads := int32(11)
		if fail {
			wantReads = 0
		}
		if inventories.Load() != 1 || reads.Load() != wantReads {
			t.Fatal("duplicated or missing calendar reads", inventories.Load(), reads.Load())
		}
	}
	t.Run("calendar reports share slow background inventory", func(t *testing.T) { calendarOverlap(t, false) })
	t.Run("calendar reports honor failed inventory cooldown", func(t *testing.T) { calendarOverlap(t, true) })

	t.Run("discovery during blocked contact report", func(t *testing.T) {
		dir, e := os.MkdirTemp("/tmp", "dav-load-")
		must(e)
		defer os.RemoveAll(dir)
		path := filepath.Join(dir, "owner.sock")
		owner, e := net.Listen("unix", path)
		must(e)
		defer owner.Close()
		account, calendar := digest("owner"), digest("calendar")
		auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("guest:"+rand.Text()+rand.Text()))
		cfg := map[string]any{
			"uid": os.Geteuid(), "socket": path, "address": "mock@example.invalid",
			"token": digest("key"), "account_identity": account, "calendar_identity": calendar,
			"start": "20261224T000000Z", "end": "20261225T000000Z",
			"devices": []map[string]any{{"authorization_sha256": digest(auth), "scope": "all"}},
		}
		data, e := json.Marshal(cfg)
		must(e)
		must(os.WriteFile(filepath.Join(dir, "config.json"), data, 0600))
		entered, release := make(chan struct{}), make(chan struct{})
		var unblock sync.Once
		resume := func() { unblock.Do(func() { close(release) }) }
		defer resume()
		var failList atomic.Bool
		go func() {
			snapshots := 0
			for {
				c, err := owner.Accept()
				if err != nil {
					return
				}
				c.SetDeadline(time.Now().Add(5 * time.Second))
				var frame []any
				if json.NewDecoder(c).Decode(&frame) != nil || len(frame) != 3 {
					c.Close()
					return
				}
				result := map[string]any{"account_identity": account}
				switch frame[1] {
				case "list_calendars":
					result["identities"] = map[string]string{"default": calendar}
				case "bound_calendar":
					if failList.Load() {
						result = nil
						break
					}
					result["items"] = []any{}
					result["more"] = false
				case "contact_snapshot":
					snapshots++
					if snapshots == 2 {
						close(entered)
						<-release
					}
					result["cards"] = []string{}
					result["complete"] = true
				default:
					result = nil
				}
				json.NewEncoder(c).Encode(result)
				c.Close()
			}
		}()
		_, sock, _ := startActivated(dir)
		client := unixClient(sock)
		deadline := time.Now().Add(4 * time.Second)
		for {
			health, _ := os.ReadFile(filepath.Join(dir, "health.json"))
			if bytes.Contains(health, []byte(`"contacts":{"phase":"ready"`)) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("warmup failed", string(health))
			}
			time.Sleep(25 * time.Millisecond)
		}
		req, e := http.NewRequest("REPORT", "http://localhost/protonsync/contacts/", strings.NewReader(`<sync-collection xmlns="DAV:"><sync-token/><sync-level>1</sync-level><prop><getetag/></prop></sync-collection>`))
		must(e)
		req.Header.Set("Authorization", auth)
		go func() {
			res, err := client.Do(req)
			if err == nil {
				res.Body.Close()
			}
		}()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("REPORT never entered owner")
		}
		fast := unixClient(sock)
		fast.Timeout = time.Second
		for _, probe := range []struct {
			method, path string
			status       int
		}{
			{"OPTIONS", "/protonsync/", 200}, {"PROPFIND", "/protonsync/", 207}, {"PROPFIND", "/protonsync/default/", 207},
		} {
			path := probe.path
			q, e := http.NewRequest(probe.method, "http://localhost"+path, nil)
			must(e)
			q.Header.Set("Authorization", auth)
			q.Header.Set("Depth", "0")
			if path == "/protonsync/" && probe.method == "PROPFIND" {
				q.Header.Set("Depth", "1")
			}
			start := time.Now()
			res, e := fast.Do(q)
			if e != nil {
				t.Fatal("discovery blocked behind contacts", path, e)
			}
			xml, err := io.ReadAll(res.Body)
			res.Body.Close()
			must(err)
			if probe.method == "PROPFIND" {
				want := 1
				if path == "/protonsync/" {
					want = 2
				}
				if bytes.Contains(xml, []byte("503 Service Unavailable")) {
					t.Fatal("warm discovery returned an unavailable property")
				}
				for _, prop := range []string{"<D:sync-token>", "<D:getetag>", "<CS:getctag>"} {
					if bytes.Count(xml, []byte(prop)) != want {
						t.Fatal("wrong warm token count", path, prop, string(xml))
					}
				}
			}
			if res.StatusCode != probe.status {
				t.Fatal("discovery status", path, res.StatusCode)
			}
			t.Log(probe.method, path, time.Since(start))
		}
		resume()
		failList.Store(true)
		q, e := http.NewRequest("PROPFIND", "http://localhost/protonsync/default/", nil)
		must(e)
		q.Header.Set("Authorization", auth)
		q.Header.Set("Depth", "1")
		res, e := client.Do(q)
		must(e)
		res.Body.Close()
		health, e := os.ReadFile(filepath.Join(dir, "health.json"))
		must(e)
		if res.StatusCode != 503 || !bytes.Contains(health, []byte(`"error":"calendar_list"`)) {
			t.Fatal("calendar inventory failure not attributed to listing", res.StatusCode, string(health))
		}
	})

	missing := filepath.Join(t.TempDir(), "absent")
	cmd, sock, stderr := startActivated(missing)
	client := unixClient(sock)
	if _, err := os.Stat(sock); err != nil {
		t.Fatal("pending activation removed the socket path", err)
	}
	for i := 0; i < 16; i++ {
		res := propfind(client, "Basic dGVzdDpwZW5kaW5n")
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 401 || res.Header.Get("WWW-Authenticate") != `Basic realm="ProtonSync"` || len(body) != 0 {
			t.Fatal("pending activation exposed data or skipped the challenge", res.StatusCode, string(body), stderr.String())
		}
	}
	abort, err := net.Dial("unix", sock)
	must(err)
	abort.Close()
	res := propfind(client, "Basic dGVzdDpwZW5kaW5n")
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 401 || res.Header.Get("WWW-Authenticate") != `Basic realm="ProtonSync"` {
		t.Fatal("aborted pending client retired the listener", res.StatusCode, string(body), stderr.String())
	}
	if cmd.ProcessState != nil || cmd.Process == nil {
		t.Fatal("pending activation exited before enrollment", stderr.String())
	}
	if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatal("pending activation process is gone", err, stderr.String())
	}
	if _, err := os.Stat(sock); err != nil {
		t.Fatal("pending activation lost the socket path", err)
	}
	if strings.Count(stderr.String(), "dav-startup: enrollment=pending") != 1 || strings.Contains(stderr.String(), "absent") {
		t.Fatal("pending diagnostic was missing or repeated", stderr.String())
	}

	openDir, err := os.MkdirTemp("/tmp", "dav-open-")
	must(err)
	t.Cleanup(func() { os.RemoveAll(openDir) })
	must(os.Chmod(openDir, 0755))
	cmd, sock, stderr = startActivated(openDir)
	client = unixClient(sock)
	res = propfind(client, "Basic dGVzdDpwZW5kaW5n")
	body, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 401 || res.Header.Get("WWW-Authenticate") != `Basic realm="ProtonSync"` {
		t.Fatal("pending directory without config.json did not challenge", res.StatusCode, string(body), stderr.String())
	}

	dir, err := os.MkdirTemp("/tmp", "dav-pending-")
	must(err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	must(os.Chmod(dir, 0700))
	cmd, sock, stderr = startActivated(dir)
	client = unixClient(sock)
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("guest:"+rand.Text()+rand.Text()))
	for i := 0; i < 16; i++ {
		res := propfind(client, auth)
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 401 || strings.Contains(string(body), "protonsync") {
			t.Fatal("pending directory served collection data", res.StatusCode, string(body))
		}
	}
	config := map[string]any{
		"uid": os.Geteuid(), "socket": filepath.Join(dir, "owner.sock"), "address": "mock@example.invalid",
		"token": digest("fixture"), "account_identity": digest("owner"), "calendar_identity": digest("base"),
		"start": "20261224T000000Z", "end": "20261225T000000Z",
		"devices": []map[string]any{{"authorization_sha256": digest(auth), "scope": "contacts"}},
	}
	raw, err := json.Marshal(config)
	must(err)
	must(os.WriteFile(filepath.Join(dir, "config.json"), raw, 0600))
	deadline := time.Now().Add(5 * time.Second)
	promoted := false
	for time.Now().Before(deadline) {
		res := propfind(client, auth)
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if res.StatusCode == 207 {
			promoted = true
			break
		}
		if res.StatusCode != 401 {
			t.Fatal("unexpected status while waiting for enrollment", res.StatusCode)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !promoted {
		t.Fatal("authenticated DAV did not start after enrollment", stderr.String())
	}
	res = propfind(client, "")
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	if res.StatusCode != 401 {
		t.Fatal("enrolled gateway skipped authentication", res.StatusCode)
	}

	unsafeDir, err := os.MkdirTemp("/tmp", "dav-unsafe-")
	must(err)
	t.Cleanup(func() { os.RemoveAll(unsafeDir) })
	must(os.Chmod(unsafeDir, 0700))
	must(os.WriteFile(filepath.Join(unsafeDir, "config.json"), []byte("{"), 0600))
	bad := exec.Command(bin)
	bad.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + unsafeDir, "PROTONSYNC_DAV_ACTIVATED=1"}
	ln, err := net.Listen("unix", filepath.Join(unsafeDir, "dav.sock"))
	must(err)
	file, err := ln.(*net.UnixListener).File()
	must(err)
	bad.ExtraFiles = []*os.File{file}
	out, err := bad.CombinedOutput()
	file.Close()
	ln.Close()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 3 || !strings.Contains(string(out), "dav-startup: invalid-config") || strings.Contains(string(out), "{") {
		t.Fatal("malformed configuration did not fail closed", err, string(out))
	}

	linkDir, err := os.MkdirTemp("/tmp", "dav-link-")
	must(err)
	t.Cleanup(func() { os.RemoveAll(linkDir) })
	must(os.Chmod(linkDir, 0700))
	must(os.WriteFile(filepath.Join(linkDir, "real.json"), raw, 0600))
	must(os.Symlink("real.json", filepath.Join(linkDir, "config.json")))
	linked := exec.Command(bin)
	linked.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + linkDir, "PROTONSYNC_DAV_ACTIVATED=1"}
	ln, err = net.Listen("unix", filepath.Join(linkDir, "dav.sock"))
	must(err)
	file, err = ln.(*net.UnixListener).File()
	must(err)
	linked.ExtraFiles = []*os.File{file}
	out, err = linked.CombinedOutput()
	file.Close()
	ln.Close()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 3 || !strings.Contains(string(out), "dav-startup: unsafe-config") || strings.Contains(string(out), digest("fixture")) {
		t.Fatal("symlinked configuration did not fail closed", err, string(out))
	}

	plain := exec.Command(bin, "serve")
	plain.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + dir + "-missing"}
	out, err = plain.CombinedOutput()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 3 {
		t.Fatal("non-activated missing configuration started", err, string(out))
	}
}

func TestActivatedIdleHoldsDuringInitialSync(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_DAV_BLOOD_BIN")
	if bin == "" {
		t.Skip("set PROTONSYNC_DAV_BLOOD_BIN")
	}
	if !filepath.IsAbs(bin) || os.Geteuid() == 0 {
		t.Fatal("requires absolute binary and unprivileged account")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.MkdirTemp("/tmp", "dav-idle-")
	must(err)
	defer os.RemoveAll(dir)
	must(os.Chmod(dir, 0700))
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	account, calendar, key := digest("owner"), digest("calendar"), digest("fixture")
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("guest:"+rand.Text()+rand.Text()))
	path := filepath.Join(dir, "owner.sock")
	cfg := map[string]any{
		"uid": os.Geteuid(), "socket": path, "address": "mock@example.invalid", "token": key,
		"account_identity": account, "calendar_identity": calendar,
		"start": "20261224T000000Z", "end": "20261225T000000Z",
		"devices": []map[string]any{{"authorization_sha256": digest(auth), "scope": "all"}},
	}
	raw, err := json.Marshal(cfg)
	must(err)
	must(os.WriteFile(filepath.Join(dir, "config.json"), raw, 0600))
	owner, err := net.Listen("unix", path)
	must(err)
	defer owner.Close()
	const pages = 12
	const pageSize = 50
	var snaps atomic.Int32
	go func() {
		for {
			conn, e := owner.Accept()
			if e != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(5 * time.Second))
				var frame []any
				if json.NewDecoder(conn).Decode(&frame) != nil || len(frame) != 3 || frame[0] != key {
					return
				}
				resp := map[string]any{"account_identity": account}
				switch frame[1] {
				case "check_contact_account":
					resp["matches"] = true
				case "list_calendars":
					resp["identities"] = map[string]any{"default": calendar}
					resp["dav_generation"] = digest("one")
				case "bound_calendar":
					args, _ := frame[2].(map[string]any)
					if args["action"] == "calendar" {
						resp["items"] = []any{}
						resp["more"] = false
					} else {
						resp = nil
					}
				case "contact_snapshot":
					snaps.Add(1)
					time.Sleep(250 * time.Millisecond)
					args, _ := frame[2].(map[string]any)
					offset := 0
					if n, ok := args["offset"].(float64); ok {
						offset = int(n)
					}
					total := pages * pageSize
					end := offset + pageSize
					if end > total {
						end = total
					}
					cards := make([]string, 0, end-offset)
					for i := offset; i < end; i++ {
						cards = append(cards, fmt.Sprintf("BEGIN:VCARD\r\nVERSION:4.0\r\nUID:person-%d\r\nFN:Fixture Contact\r\nEND:VCARD\r\n", i))
					}
					resp["cards"] = cards
					resp["offset"] = offset
					resp["next"] = end
					resp["page"] = end/pageSize + 1
					if end >= total {
						resp["page"] = pages
					}
					resp["pages"] = pages
					resp["complete"] = end >= total
					if end >= total {
						uids := make([]string, total)
						for i := 0; i < total; i++ {
							uids[i] = fmt.Sprintf("person-%d", i)
						}
						resp["uids"] = uids
					}
				default:
					resp = nil
				}
				json.NewEncoder(conn).Encode(resp)
			}(conn)
		}
	}()
	sock := filepath.Join(t.TempDir(), "dav.sock")
	ln, err := net.Listen("unix", sock)
	must(err)
	file, err := ln.(*net.UnixListener).File()
	must(err)
	cmd := exec.Command(bin)
	cmd.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + dir, "PROTONSYNC_DAV_ACTIVATED=1", "PROTONSYNC_DAV_IDLE_MS=700"}
	cmd.ExtraFiles = []*os.File{file}
	must(cmd.Start())
	file.Close()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	defer func() {
		ln.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		select {
		case <-exited:
		case <-time.After(2 * time.Second):
		}
	}()
	deadline := time.Now().Add(12 * time.Second)
	var lastHealth string
	ready := false
	for time.Now().Before(deadline) {
		select {
		case err := <-exited:
			health, _ := os.ReadFile(filepath.Join(dir, "health.json"))
			t.Fatalf("activated service idle-exited during initial sync: %v snaps=%d health=%s", err, snaps.Load(), health)
		default:
		}
		health, e := os.ReadFile(filepath.Join(dir, "health.json"))
		if e == nil {
			lastHealth = string(health)
			var metrics struct {
				Collections map[string]struct {
					Phase   string
					Records int
				}
			}
			if json.Unmarshal(health, &metrics) == nil {
				contacts := metrics.Collections["contacts"]
				if contacts.Phase == "ready" && contacts.Records == pages*pageSize {
					ready = true
					break
				}
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	if !ready {
		t.Fatal("initial contacts sync never reached ready", lastHealth)
	}
	select {
	case err := <-exited:
		t.Fatal("activated service exited as soon as collections became ready", err)
	case <-time.After(200 * time.Millisecond):
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Fatal("idle exit after ready was not clean", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("idle countdown did not start after collections became ready")
	}
}

func TestActivatedIdleHoldsWhileContactsRetry(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_DAV_BLOOD_BIN")
	if bin == "" {
		t.Skip("set PROTONSYNC_DAV_BLOOD_BIN")
	}
	if !filepath.IsAbs(bin) || os.Geteuid() == 0 {
		t.Fatal("requires absolute binary and unprivileged account")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.MkdirTemp("/tmp", "dav-idle-retry-")
	must(err)
	defer os.RemoveAll(dir)
	must(os.Chmod(dir, 0700))
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	account, calendar, key := digest("owner"), digest("calendar"), digest("fixture")
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("guest:"+rand.Text()+rand.Text()))
	path := filepath.Join(dir, "owner.sock")
	cfg := map[string]any{
		"uid": os.Geteuid(), "socket": path, "address": "mock@example.invalid", "token": key,
		"account_identity": account, "calendar_identity": calendar,
		"start": "20261224T000000Z", "end": "20261225T000000Z",
		"devices": []map[string]any{{"authorization_sha256": digest(auth), "scope": "all"}},
	}
	raw, err := json.Marshal(cfg)
	must(err)
	must(os.WriteFile(filepath.Join(dir, "config.json"), raw, 0600))
	owner, err := net.Listen("unix", path)
	must(err)
	defer owner.Close()
	go func() {
		for {
			conn, e := owner.Accept()
			if e != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(5 * time.Second))
				var frame []any
				if json.NewDecoder(conn).Decode(&frame) != nil || len(frame) != 3 || frame[0] != key {
					return
				}
				resp := map[string]any{"account_identity": account}
				switch frame[1] {
				case "check_contact_account":
					resp["matches"] = true
				case "list_calendars":
					resp["identities"] = map[string]any{"default": calendar}
					resp["dav_generation"] = digest("one")
				case "bound_calendar":
					args, _ := frame[2].(map[string]any)
					if args["action"] == "calendar" {
						resp["items"] = []any{}
						resp["more"] = false
					} else {
						resp = nil
					}
				case "contact_snapshot":
					resp["cards"] = []string{"BEGIN:VCARD\r\nVERSION:4.0\r\nUID:person-0\r\nFN:Fixture Contact\r\nEND:VCARD\r\n"}
					resp["complete"] = false
					resp["page"] = 1
					resp["pages"] = 60
					resp["offset"] = 0
					resp["next"] = 1
				default:
					resp = nil
				}
				json.NewEncoder(conn).Encode(resp)
			}(conn)
		}
	}()
	sock := filepath.Join(t.TempDir(), "dav.sock")
	ln, err := net.Listen("unix", sock)
	must(err)
	file, err := ln.(*net.UnixListener).File()
	must(err)
	cmd := exec.Command(bin)
	cmd.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + dir, "PROTONSYNC_DAV_ACTIVATED=1", "PROTONSYNC_DAV_IDLE_MS=1500"}
	cmd.ExtraFiles = []*os.File{file}
	must(cmd.Start())
	file.Close()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	defer func() {
		ln.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		select {
		case <-exited:
		case <-time.After(2 * time.Second):
		}
	}()
	deadline := time.Now().Add(3 * time.Second)
	sawPending := false
	for time.Now().Before(deadline) {
		health, e := os.ReadFile(filepath.Join(dir, "health.json"))
		if e == nil && (bytes.Contains(health, []byte(`"phase":"syncing"`)) || bytes.Contains(health, []byte(`"phase":"retrying"`))) {
			sawPending = true
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if !sawPending {
		health, _ := os.ReadFile(filepath.Join(dir, "health.json"))
		t.Fatal("contacts never entered syncing or retrying", string(health))
	}
	select {
	case err := <-exited:
		health, _ := os.ReadFile(filepath.Join(dir, "health.json"))
		t.Fatalf("activated service idle-exited while contacts were still pending: %v health=%s", err, health)
	case <-time.After(2 * time.Second):
	}
	health, err := os.ReadFile(filepath.Join(dir, "health.json"))
	must(err)
	if bytes.Contains(health, []byte(`"contacts":{"phase":"ready"`)) {
		t.Fatal("stalled contacts unexpectedly became ready", string(health))
	}
}

func TestLargeContactWritesDrainVerifiedSlices(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_DAV_BLOOD_BIN")
	if bin == "" {
		t.Skip("set PROTONSYNC_DAV_BLOOD_BIN")
	}
	if !filepath.IsAbs(bin) || os.Geteuid() == 0 {
		t.Fatal("requires absolute binary and unprivileged account")
	}
	for _, scenario := range []string{"ready", "cold", "changed delivery", "missing membership", "configuration changed", "provider incomplete", "provider failure"} {
		t.Run(scenario, func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
			dir, err := os.MkdirTemp("/tmp", "dav-write-")
			must(err)
			defer os.RemoveAll(dir)
			owner, err := net.Listen("unix", filepath.Join(dir, "owner.sock"))
			must(err)
			defer owner.Close()
			type row = map[string]any
			account := digest("owner")
			auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("guest:"+rand.Text()+rand.Text()))
			cfg := row{"uid": os.Geteuid(), "socket": filepath.Join(dir, "owner.sock"), "address": "mock@example.invalid",
				"token": digest("key"), "account_identity": account, "calendar_identity": digest("default"),
				"start": "20261224T000000Z", "end": "20261225T000000Z",
				"calendars": []row{},
				"devices":   []row{{"authorization_sha256": digest(auth), "scope": "contacts-delete"}}}
			data, err := json.Marshal(cfg)
			must(err)
			configPath := filepath.Join(dir, "config.json")
			must(os.WriteFile(configPath, data, 0600))

			var mu sync.Mutex
			var cards, ids []string
			for i := 0; i < 2979; i++ {
				id := fmt.Sprintf("card-%04d", i)
				ids = append(ids, id)
				cards = append(cards, "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:"+id+"\r\nFN:"+id+"\r\nEND:VCARD\r\n")
			}
			mode := ""
			if scenario == "cold" {
				mode = "cold"
			}
			writes := 0
			finalPartial := false
			go func() {
				for {
					c, err := owner.Accept()
					if err != nil {
						return
					}
					func() {
						defer c.Close()
						c.SetDeadline(time.Now().Add(10 * time.Second))
						var frame []any
						if json.NewDecoder(c).Decode(&frame) != nil || len(frame) != 3 {
							return
						}
						mu.Lock()
						defer mu.Unlock()
						result := row{"account_identity": account}
						args, _ := frame[2].(row)
						switch frame[1] {
						case "check_contact_account":
							result["matches"] = true
						case "list_calendars":
							result["identities"] = map[string]string{"default": digest("default")}
						case "contact_snapshot":
							start := int(args["offset"].(float64))
							if mode == "provider incomplete" {
								result["cards"] = cards[:1000]
								result["offset"] = 0
								result["next"] = 1000
								result["complete"] = false
								break
							}
							if start > 0 && args["delivery"] != digest("slices") {
								t.Error("unbound continuation")
							}
							if start > 0 {
								switch mode {
								case "provider failure":
									json.NewEncoder(c).Encode(row{"contact_error": "ReadTimeout", "page": 1, "pages": 3})
									return
								case "configuration changed":
									changed := append([]byte(nil), data...)
									changed = append(changed, '\n')
									_ = os.WriteFile(configPath, changed, 0600)
								case "changed delivery":
									result = row{}
									json.NewEncoder(c).Encode(row{"account_identity": account, "cards": cards[start:min(start+1000, len(cards))],
										"offset": start, "next": min(start+1000, len(cards)), "complete": false, "delivery": digest("other")})
									return
								}
							}
							end := min(start+1000, len(cards))
							result["cards"] = cards[start:end]
							result["offset"] = start
							result["next"] = end
							result["complete"] = end == len(cards)
							if end < len(cards) {
								result["delivery"] = digest("slices")
							} else if mode == "missing membership" {
								finalPartial = true
							} else {
								result["uids"] = ids
							}
						case "write_contact":
							writes++
							uid, _ := args["uid"].(string)
							content, _ := args["content"].(string)
							index := -1
							for i, id := range ids {
								if id == uid {
									index = i
								}
							}
							expected := ""
							if index >= 0 {
								expected = digest(cards[index])
							}
							if args["expected"] != expected {
								t.Error("write used an incorrect previous contact")
							}
							switch {
							case index < 0:
								ids = append(ids, uid)
								cards = append(cards, content)
							case content == "":
								ids = append(ids[:index], ids[index+1:]...)
								cards = append(cards[:index], cards[index+1:]...)
							default:
								cards[index] = content
							}
							result = row{"accepted": true}
						default:
							json.NewEncoder(c).Encode(nil)
							return
						}
						json.NewEncoder(c).Encode(result)
					}()
				}
			}()

			ln, err := net.Listen("unix", filepath.Join(dir, "dav.sock"))
			must(err)
			defer ln.Close()
			file, err := ln.(*net.UnixListener).File()
			must(err)
			cmd := exec.Command(bin)
			cmd.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + dir, "PROTONSYNC_DAV_ACTIVATED=1"}
			cmd.ExtraFiles = []*os.File{file}
			must(cmd.Start())
			file.Close()
			defer func() {
				_ = cmd.Process.Kill()
				_, _ = cmd.Process.Wait()
			}()
			client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
				Proxy: nil,
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", ln.Addr().String())
				},
			}}
			defer client.CloseIdleConnections()
			if scenario != "cold" {
				deadline := time.Now().Add(15 * time.Second)
				for {
					h, _ := os.ReadFile(filepath.Join(dir, "health.json"))
					var health struct {
						Collections map[string]struct {
							Phase   string
							Records int
						}
					}
					_ = json.Unmarshal(h, &health)
					c := health.Collections["contacts"]
					if c.Phase == "ready" && c.Records == 2979 {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("warmup", string(h))
					}
					time.Sleep(25 * time.Millisecond)
				}
			}
			send := func(method, id, body, header, value string) int {
				t.Helper()
				req, err := http.NewRequest(method, "http://localhost/protonsync/contacts/"+digest(id)+".vcf", strings.NewReader(body))
				must(err)
				req.Header.Set("Authorization", auth)
				if body != "" {
					req.Header.Set("Content-Type", "text/vcard")
				}
				if header != "" {
					req.Header.Set(header, value)
				}
				resp, err := client.Do(req)
				must(err)
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				return resp.StatusCode
			}
			mu.Lock()
			mode = scenario
			last := cards[len(cards)-1]
			mu.Unlock()
			created := "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:new-card\r\nFN:New Contact\r\nEND:VCARD\r\n"
			if scenario != "ready" && scenario != "cold" {
				status := send("PUT", "new-card", created, "If-None-Match", "*")
				mu.Lock()
				defer mu.Unlock()
				if status == 201 || status == 204 || writes != 0 {
					t.Fatalf("unsafe write: status %d, writes %d, final partial %v", status, writes, finalPartial)
				}
				return
			}
			if status := send("PUT", "new-card", created, "If-None-Match", "*"); status != 201 {
				t.Fatalf("create: got %d, want 201", status)
			}
			// A successful write retires the cache; subsequent writes must
			// again assemble the complete address book.
			if status := send("PUT", "card-2978", created, "If-None-Match", "*"); status != 409 && status != 412 {
				t.Fatalf("duplicate create: got %d", status)
			}
			updated := strings.Replace(last, "FN:card-2978", "FN:Updated Contact", 1)
			// Allow background warmup to finish before the next mutation.
			waitIdle := func() {
				deadline := time.Now().Add(15 * time.Second)
				for time.Now().Before(deadline) {
					h, _ := os.ReadFile(filepath.Join(dir, "health.json"))
					if bytes.Contains(h, []byte("\"contacts\":{\"phase\":\"ready\"")) {
						time.Sleep(200 * time.Millisecond)
						return
					}
					time.Sleep(25 * time.Millisecond)
				}
			}
			waitIdle()
			if status := send("PUT", "card-2978", updated, "If-Match", "\"stale\""); status != 412 {
				t.Fatalf("stale update: got %d, want 412", status)
			}
			if status := send("PUT", "card-2978", updated, "If-Match", "\""+digest(last)+"\""); status != 204 {
				t.Fatalf("update in final slice: got %d, want 204", status)
			}
			waitIdle()
			if status := send("DELETE", "card-2978", "", "If-Match", "\""+digest(updated)+"\""); status != 204 {
				t.Fatalf("delete in final slice: got %d, want 204", status)
			}
			mu.Lock()
			defer mu.Unlock()
			if writes != 3 || len(cards) != 2979 {
				t.Fatalf("writes %d, cards %d", writes, len(cards))
			}
		})
	}
}
