// Offline memory regression. Run with gateway_test.go and PROTONSYNC_DAV_BLOOD_BIN.
package gateway

import (
	"bufio"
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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLargeAddressBookMemory(t *testing.T) {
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
	rssKB := func(pid int) int {
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
		if err != nil {
			return 0
		}
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "VmRSS:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					n, _ := strconv.Atoi(fields[1])
					return n
				}
			}
		}
		return 0
	}

	startAccount := func(t *testing.T, label string, interrupt bool) (origin, auth, otherAuth, dir string, cmd *exec.Cmd, snaps *atomic.Int32) {
		t.Helper()
		dir, err := os.MkdirTemp("/tmp", "dav-mem-"+label+"-")
		must(err)
		must(os.Chmod(dir, 0700))
		t.Cleanup(func() { os.RemoveAll(dir) })
		auth = "Basic " + base64.StdEncoding.EncodeToString([]byte(label+":"+strings.Repeat("a", 48)))
		otherAuth = "Basic " + base64.StdEncoding.EncodeToString([]byte(label+"-b:"+strings.Repeat("b", 48)))
		account, calendar, key := digest(label+"-owner"), digest(label+"-cal"), digest(label+"-token")
		path := filepath.Join(dir, "socket")
		config := map[string]any{
			"uid": os.Geteuid(), "socket": path, "address": label + "@example.invalid", "token": key,
			"account_identity": account, "calendar_identity": calendar,
			"start": "20261224T000000Z", "end": "20261225T000000Z",
			"devices": []map[string]any{
				{"authorization_sha256": digest(auth), "scope": "contacts"},
				{"authorization_sha256": digest(otherAuth), "scope": "calendar"},
			},
		}
		raw, err := json.Marshal(config)
		must(err)
		must(os.WriteFile(filepath.Join(dir, "config.json"), raw, 0600))
		server, err := net.Listen("unix", path)
		must(err)
		t.Cleanup(func() { server.Close() })
		const count = 3000
		pad := strings.Repeat("N", 400)
		card := func(i int) string {
			return fmt.Sprintf("BEGIN:VCARD\r\nVERSION:4.0\r\nUID:%s-%d\r\nFN:Fixture %s\r\nNOTE:%s\r\nEND:VCARD\r\n", label, i, label, pad)
		}
		snaps = &atomic.Int32{}
		var interrupted, warmed atomic.Bool
		go func() {
			for {
				conn, e := server.Accept()
				if e != nil {
					return
				}
				go func(conn net.Conn) {
					defer conn.Close()
					conn.SetDeadline(time.Now().Add(8 * time.Second))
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
						resp["dav_generation"] = digest(label + "-gen")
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
						args, _ := frame[2].(map[string]any)
						if lease, ok := args["report_lease"].(string); ok && lease != "" {
							resp["unchanged"] = true
							resp["report_lease"] = lease
							break
						}
						offset := 0
						if n, ok := args["offset"].(float64); ok {
							offset = int(n)
						}
						end := offset + 50
						if warmed.Load() && offset == 0 {
							end = count
						}
						if end > count {
							end = count
						}
						if interrupt && interrupted.CompareAndSwap(false, true) {
							cards := make([]string, 0, 50)
							for i := 0; i < 50; i++ {
								cards = append(cards, card(i))
							}
							resp["cards"] = cards
							resp["offset"] = 0
							resp["next"] = 50
							resp["page"] = 1
							resp["pages"] = (count + 49) / 50
							resp["complete"] = false
							break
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
						resp["complete"] = end >= count
						if end >= count {
							uids := make([]string, count)
							for i := 0; i < count; i++ {
								uids[i] = fmt.Sprintf("%s-%d", label, i)
							}
							resp["uids"] = uids
							resp["report_lease"] = digest(label + "-lease")
							warmed.Store(true)
						}
					default:
						resp = nil
					}
					json.NewEncoder(conn).Encode(resp)
				}(conn)
			}
		}()
		cmd = exec.Command(bin, "serve")
		cmd.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + dir}
		out, err := cmd.StdoutPipe()
		must(err)
		must(cmd.Start())
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		line, err := bufio.NewReader(out).ReadString('\n')
		must(err)
		port, err := strconv.ParseUint(strings.TrimSpace(line), 10, 16)
		must(err)
		origin = fmt.Sprintf("http://127.0.0.1:%d", port)
		return origin, auth, otherAuth, dir, cmd, snaps
	}

	waitReady := func(t *testing.T, dir string, records int) {
		t.Helper()
		deadline := time.Now().Add(45 * time.Second)
		var last string
		for time.Now().Before(deadline) {
			health, err := os.ReadFile(filepath.Join(dir, "health.json"))
			if err == nil {
				last = string(health)
				var metrics struct {
					Collections map[string]struct {
						Phase, Error string
						Records      int
					}
				}
				if json.Unmarshal(health, &metrics) == nil {
					st := metrics.Collections["contacts"]
					if st.Phase == "ready" && st.Records == records && st.Error == "" {
						return
					}
				}
			}
			time.Sleep(40 * time.Millisecond)
		}
		t.Fatal("contacts never reached ready", last)
	}

	client := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{Proxy: nil}}
	call := func(t *testing.T, origin, auth, method, path, body string, status int) string {
		t.Helper()
		req, err := http.NewRequest(method, origin+path, strings.NewReader(body))
		must(err)
		req.Header.Set("Authorization", auth)
		req.Header.Set("Depth", "1")
		resp, err := client.Do(req)
		must(err)
		defer resp.Body.Close()
		got, err := io.ReadAll(resp.Body)
		must(err)
		if resp.StatusCode != status {
			t.Fatalf("%s %s got %d want %d", method, path, resp.StatusCode, status)
		}
		return string(got)
	}

	origin, auth, calendarAuth, dir, cmd, snaps := startAccount(t, "alpha", true)
	waitReady(t, dir, 3000)
	if snaps.Load() < 2 {
		t.Fatal("interrupted scan did not resume", snaps.Load())
	}
	syncBody := `<sync-collection xmlns="DAV:"><sync-token/><sync-level>1</sync-level><prop><getetag/></prop></sync-collection>`
	first := call(t, origin, auth, "REPORT", "/protonsync/contacts/", syncBody, 207)
	if strings.Count(first, ".vcf</D:href>") != 3000 {
		t.Fatal("ready snapshot omitted contacts", strings.Count(first, ".vcf</D:href>"))
	}
	second := call(t, origin, auth, "REPORT", "/protonsync/contacts/", syncBody, 207)
	if strings.Count(second, ".vcf</D:href>") != 3000 {
		t.Fatal("repeated scan omitted contacts")
	}

	var hrefs strings.Builder
	hrefs.WriteString(`<C:addressbook-multiget xmlns:C="urn:ietf:params:xml:ns:carddav" xmlns:D="DAV:"><D:prop><D:getetag/><C:address-data/></D:prop>`)
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&hrefs, "<D:href>/protonsync/contacts/%s.vcf</D:href>", digest(fmt.Sprintf("alpha-%d", i)))
	}
	hrefs.WriteString("</C:addressbook-multiget>")
	multi := call(t, origin, auth, "REPORT", "/protonsync/contacts/", hrefs.String(), 207)
	if strings.Count(multi, "Fixture alpha") != 40 {
		t.Fatal("batch multiget missed requested cards", strings.Count(multi, "Fixture alpha"))
	}

	query := `<C:addressbook-query xmlns:C="urn:ietf:params:xml:ns:carddav" xmlns:D="DAV:"><D:prop><D:getetag/><C:address-data/></D:prop><C:filter/></C:addressbook-query>`
	queried := call(t, origin, auth, "REPORT", "/protonsync/contacts/", query, 207)
	if strings.Count(queried, "BEGIN:VCARD") != 3000 {
		t.Fatal("addressbook-query omitted cards")
	}
	afterQuery := rssKB(cmd.Process.Pid)
	var health []byte
	var err error
	var metrics struct {
		Collections map[string]struct {
			Phase       string
			CacheBytes  int `json:"cache_bytes"`
			ReportBytes int `json:"report_bytes"`
		}
	}
	deadlineReady := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadlineReady) {
		health, err = os.ReadFile(filepath.Join(dir, "health.json"))
		if err == nil && json.Unmarshal(health, &metrics) == nil && metrics.Collections["contacts"].ReportBytes > 0 && metrics.Collections["contacts"].CacheBytes > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	must(err)
	if metrics.Collections["contacts"].ReportBytes == 0 || metrics.Collections["contacts"].CacheBytes == 0 {
		t.Fatal("expected retained cache diagnostics", string(health))
	}
	if strings.Contains(string(health), "BEGIN:VCARD") || strings.Contains(string(health), "Fixture alpha") {
		t.Fatal("health stored contact bodies")
	}

	deadline := time.Now().Add(8 * time.Second)
	released := false
	for time.Now().Before(deadline) {
		health, err = os.ReadFile(filepath.Join(dir, "health.json"))
		if err == nil && json.Unmarshal(health, &metrics) == nil && metrics.Collections["contacts"].ReportBytes == 0 {
			released = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !released {
		t.Fatal("expired CardDAV reply remained allocated", string(health))
	}
	afterIdle := rssKB(cmd.Process.Pid)
	t.Logf("memory rss_kb after_query=%d after_idle=%d report_bytes_released=true", afterQuery, afterIdle)
	if afterIdle > afterQuery {
		t.Fatal("idle expiry increased resident memory", afterQuery, afterIdle)
	}
	if again := call(t, origin, auth, "REPORT", "/protonsync/contacts/", query, 207); strings.Count(again, "BEGIN:VCARD") != 3000 {
		t.Fatal("query after idle expiry omitted cards")
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, err := http.NewRequest("REPORT", origin+"/protonsync/contacts/", strings.NewReader(hrefs.String()))
			if err != nil {
				errCh <- err
				return
			}
			req.Header.Set("Authorization", auth)
			resp, err := client.Do(req)
			if err != nil {
				errCh <- err
				return
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				errCh <- err
				return
			}
			if resp.StatusCode != 207 && resp.StatusCode != 503 {
				errCh <- fmt.Errorf("concurrent multiget status %d", resp.StatusCode)
				return
			}
			if resp.StatusCode == 207 && strings.Count(string(body), "Fixture alpha") != 40 {
				errCh <- fmt.Errorf("concurrent multiget omitted cards")
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	if body := call(t, origin, calendarAuth, "PROPFIND", "/protonsync/contacts/", "", 403); strings.Contains(body, "alpha-") {
		t.Fatal("calendar device saw contacts")
	}
	if body := call(t, origin, auth, "PROPFIND", "/protonsync/default/", "", 403); strings.Contains(body, ".ics") {
		t.Fatal("contacts device saw calendar")
	}

	otherOrigin, otherAuth, _, otherDir, _, _ := startAccount(t, "beta", false)
	waitReady(t, otherDir, 3000)
	other := call(t, otherOrigin, otherAuth, "REPORT", "/protonsync/contacts/", syncBody, 207)
	if strings.Contains(other, "alpha-") || !strings.Contains(other, digest("beta-0")) {
		t.Fatal("account isolation failed")
	}
	crossed := call(t, origin, otherAuth, "PROPFIND", "/protonsync/", "", 401)
	if strings.Contains(crossed, "alpha") || strings.Contains(crossed, "beta-0") {
		t.Fatal("foreign device credential was accepted")
	}
}
