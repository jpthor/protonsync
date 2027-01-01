//go:build vmfixture

package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type phoneResponse struct {
	Href   string `xml:"href"`
	Status string `xml:"status"`
	Props  []struct {
		Status string `xml:"status"`
		Token  string `xml:"prop>sync-token"`
		Etag   string `xml:"prop>getetag"`
		Ctag   string `xml:"prop>getctag"`
		Card   string `xml:"prop>address-data"`
		Event  string `xml:"prop>calendar-data"`
	} `xml:"propstat"`
}
type phoneMulti struct {
	XMLName xml.Name        `xml:"DAV: multistatus"`
	Token   string          `xml:"sync-token"`
	Rows    []phoneResponse `xml:"response"`
}

// Exercise the complete owner IPC and socket-activated gateway behind an
// isolated HTTPS reverse proxy. Only the fixture transport can serve these IDs.
func TestFamilyPhoneSync(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_DAV_BLOOD_BIN")
	if bin == "" {
		t.Skip("requires offline DAV executable")
	}
	if !filepath.IsAbs(bin) || os.Geteuid() == 0 {
		t.Fatal("requires unprivileged fixture")
	}
	dir, write, _ := startDriveFixture(t, record{"contacts": true, "calendar_id": "phone1", "calendars": record{"calendar-2": "phone2"}})
	hash := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("offline:"+rand.Text()+rand.Text()))
	const n = 2978
	var index, export []record
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("contact%04d", i)
		index = append(index, record{"ID": id, "ModifyTime": 1})
		body := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + id + "\r\nFN:Offline " + id + "\r\nTEL:tel:+15550100\r\nEND:VCARD\r\n"
		export = append(export, record{"ID": id, "Cards": []record{{"Data": body, "Type": 0}}})
	}
	for i := 0; i < n; i += 1000 {
		write(fmt.Sprintf("index%d.json", i/1000), record{"Code": 1000, "Total": n, "Contacts": index[i:min(i+1000, n)]})
	}
	for i := 0; i < n; i += 50 {
		write(fmt.Sprintf("bulk%d.json", i/50), record{"Code": 1000, "Contacts": export[i:min(i+50, n)]})
	}
	write("calendars.json", record{"Code": 1000, "Calendars": []record{{"ID": "phone1"}, {"ID": "phone2"}}})
	var calendars []record
	var ids []string
	for i, count := range []int{1, 11} {
		id := fmt.Sprintf("phone%d", i+1)
		pin := hash(`["calendar","fixture-owner","` + id + `"]`)
		ids = append(ids, pin)
		calendars = append(calendars, record{"alias": []string{"default", "calendar-2"}[i], "title": "Calendar " + id, "identity": pin, "color": []string{"273EB2", "8080FF"}[i]})
		var events []record
		var keys []string
		for j := 1; j <= count; j++ {
			key := fmt.Sprintf("phone_event_%d", j)
			keys = append(keys, key)
			ics := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:" + id + key + "\r\nDTSTART:20261224T100000Z\r\nDTEND:20261224T110000Z\r\nSUMMARY:Example " + key + "\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
			event := record{"ID": key, "CalendarID": id, "StartTime": 1798106400, "EndTime": 1798110000, "SharedEvents": []record{{"Type": 0, "Data": ics}}}
			events = append(events, event)
			write(fmt.Sprintf("%s_event_%d.json", id, j), record{"Code": 1000, "Event": event})
		}
		write(id+"_count.json", record{"Code": 1000, "Total": count})
		write(id+"_ids.json", record{"Code": 1000, "IDs": keys})
		write(id+"_events.json", record{"Code": 1000, "Events": events})
	}
	write("config.json", record{"socket": dir + "/socket", "uid": os.Getuid(), "token": strings.Repeat("a", 64), "address": "fixture@example.invalid",
		"account_identity": hash(`["account","fixture-owner"]`), "calendar_identity": ids[0], "calendars": calendars, "start": "20221201T000000Z", "end": "20221231T000000Z",
		"devices": []record{{"authorization_sha256": hash(auth), "scope": "sync", "label": "iphone", "calendar_identities": ids}}})
	socket := dir + "/dav.sock"
	ln := fixture[net.Listener](t)(net.Listen("unix", socket))
	defer ln.Close()
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: "localhost"})
	proxy.Transport = &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}}
	server := httptest.NewTLSServer(proxy)
	defer server.Close()
	client := server.Client()
	client.Timeout = 10 * time.Second
	request := func(method, path, depth, body string) phoneMulti {
		t.Helper()
		req := fixture[*http.Request](t)(http.NewRequest(method, server.URL+path, strings.NewReader(body)))
		req.Header.Set("Authorization", auth)
		req.Header.Set("Depth", depth)
		req.Header.Set("Content-Type", "application/xml")
		res := fixture[*http.Response](t)(client.Do(req))
		defer res.Body.Close()
		var m phoneMulti
		if res.StatusCode != 207 {
			t.Fatalf("%s %s returned %d", method, path, res.StatusCode)
		}
		if err := xml.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&m); err != nil {
			t.Fatal(err)
		}
		for _, row := range m.Rows {
			if row.Status != "" {
				t.Fatalf("unexpected resource status %s", row.Status)
			}
			for _, p := range row.Props {
				if strings.Contains(p.Status, "503") {
					t.Fatalf("unavailable property on %s", row.Href)
				}
			}
		}
		return m
	}
	const root = "/protonsync/"
	const props = `<D:propfind xmlns:D="DAV:" xmlns:S="http://calendarserver.org/ns/"><D:prop><D:sync-token/><D:getetag/><S:getctag/></D:prop></D:propfind>`
	token := func(m phoneMulti, path string) string {
		t.Helper()
		for _, r := range m.Rows {
			if r.Href == path {
				for _, p := range r.Props {
					if strings.Contains(p.Status, "200") && p.Token != "" && p.Ctag == p.Token && p.Etag == `"`+p.Token+`"` {
						return p.Token
					}
				}
			}
		}
		t.Fatalf("missing or inconsistent discovery properties for %s", path)
		return ""
	}
	tokens := map[string]string{}
	instance := ""
	var saved []byte
	calFile := dir + "/sync-" + hash(string(driveJSON([]string{hash(`["account","fixture-owner"]`), "/protonsync/calendar-2/", ids[1]}))) + ".json"
	for pass := 0; pass < 4; pass++ {
		if pass == 2 {
			saved = fixture[[]byte](t)(os.ReadFile(calFile))
			// Inject a truncated inventory. Never delete entries not present here.
			write("phone2_ids.json", record{"Code": 1000, "IDs": []string{"phone_event_1"}})
		}
		fd := fixture[*os.File](t)(ln.(*net.UnixListener).File())
		cmd := exec.Command(bin)
		cmd.Env = []string{"PROTONSYNC_DAV_CONFIG_DIR=" + dir, "PROTONSYNC_DAV_ACTIVATED=1", "PROTONSYNC_DAV_FAMILY=1"}
		if pass == 3 {
			cmd.Env = cmd.Env[:2]
		}
		cmd.ExtraFiles = []*os.File{fd}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		fd.Close()
		stop := func() {
			if cmd.ProcessState == nil {
				cmd.Process.Kill()
				cmd.Wait()
			}
		}
		t.Cleanup(stop)
		deadline := time.Now().Add(15 * time.Second)
		for {
			data, _ := os.ReadFile(dir + "/health.json")
			var health struct {
				Instance    string
				Collections map[string]struct {
					Phase    string
					Records  int
					Error    string
					AllDates bool `json:"all_dates"`
				}
			}
			if json.Unmarshal(data, &health) == nil && health.Instance != "" && health.Instance != instance && len(health.Collections) == 3 {
				if pass >= 2 {
					h := health.Collections["calendar-2"]
					expected := map[int]string{2: "calendar_ids", 3: "calendar_scope"}[pass]
					if h.Phase == "retrying" && h.Error == expected {
						instance = health.Instance
						break
					}
				}
				ready := true
				for name, count := range map[string]int{"contacts": n, "default": 1, "calendar-2": 11} {
					h := health.Collections[name]
					if h.Phase != "ready" || h.Records != count || name != "contacts" && !h.AllDates {
						ready = false
					}
				}
				if ready {
					instance = health.Instance
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatal("gateway did not warm all three collections", string(data))
			}
			time.Sleep(20 * time.Millisecond)
		}
		if pass >= 2 {
			stop()
			if string(saved) != string(fixture[[]byte](t)(os.ReadFile(calFile))) {
				t.Fatal("calendar journal changed on a failed scan or scope downgrade")
			}
			continue
		}
		home := request("PROPFIND", root, "1", props)
		for _, group := range []struct {
			name  string
			count int
		}{{"default", 1}, {"calendar-2", 11}, {"contacts", n}} {
			path := root + group.name + "/"
			current := token(home, path)
			if token(request("PROPFIND", path, "0", props), path) != current {
				t.Fatal("home and collection disagree")
			}
			sync := func(since string) phoneMulti {
				return request("REPORT", path, "0", `<D:sync-collection xmlns:D="DAV:"><D:sync-token>`+since+`</D:sync-token><D:sync-level>1</D:sync-level><D:prop><D:getetag/></D:prop></D:sync-collection>`)
			}
			members := sync(tokens[path])
			expected := group.count
			if pass == 1 {
				expected = 0
			}
			if members.Token != current || len(members.Rows) != expected {
				t.Fatalf("pass %d, %s got %d members or stale token", pass, path, len(members.Rows))
			}
			tokens[path] = current
			seen := map[string]bool{}
			multi, ns, property := "calendar-multiget", "caldav", "calendar-data"
			if group.name == "contacts" {
				multi, ns, property = "addressbook-multiget", "carddav", "address-data"
			}
			for i := 0; i < len(members.Rows); i += 1000 {
				var body strings.Builder
				fmt.Fprintf(&body, `<X:%s xmlns:D="DAV:" xmlns:X="urn:ietf:params:xml:ns:%s"><D:prop><D:getetag/><X:%s/></D:prop>`, multi, ns, property)
				wanted := map[string]bool{}
				for _, r := range members.Rows[i:min(i+1000, len(members.Rows))] {
					if !strings.HasPrefix(r.Href, path) || seen[r.Href] {
						t.Fatal("wrong collection or duplicate")
					}
					seen[r.Href], wanted[r.Href] = true, true
					body.WriteString("<D:href>" + r.Href + "</D:href>")
				}
				body.WriteString("</X:" + multi + ">")
				data := request("REPORT", path, "0", body.String())
				for _, row := range data.Rows {
					if !wanted[row.Href] || len(row.Props) != 1 {
						t.Fatal("unexpected multiget row")
					}
					p := row.Props[0]
					if !strings.Contains(p.Status, "200") || p.Etag == "" || (group.name == "contacts" && !strings.Contains(p.Card, "BEGIN:VCARD")) || (group.name != "contacts" && !strings.Contains(p.Event, "BEGIN:VEVENT")) {
						t.Fatal("missing body or etag")
					}
					delete(wanted, row.Href)
				}
				if len(wanted) != 0 {
					t.Fatal("missing multiget results")
				}
			}
			if delta := sync(current); delta.Token != current || len(delta.Rows) != 0 {
				t.Fatal("unexpected delta", path)
			}
			t.Logf("pass %d %s verified %d downloads, no unexpected changes", pass, path, len(seen))
		}
		// All downloaded events are years beyond this slot's original
		// 30-day onboarding range. The journal survives the gateway restart.
		if id := os.Getenv("PROTONSYNC_TEST_IOS_ID"); id != "" && pass == 0 {
			probe := os.Getenv("PROTONSYNC_TEST_IOS_BIN")
			if !filepath.IsAbs(probe) {
				t.Fatal("requires compiled simulator probe")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			// Only generated, disposable fixture credentials and the public test certificate.
			out, err := exec.CommandContext(ctx, "xcrun", "simctl", "spawn", id, probe, server.URL, auth, base64.StdEncoding.EncodeToString(server.Certificate().Raw)).CombinedOutput()
			t.Log(string(out))
			if err != nil {
				t.Fatal(err)
			}
		}
		stop()
	}
}
