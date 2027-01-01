//go:build vmfixture

package main

import (
	"bufio"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDAVFamily(t *testing.T) {
	bin := os.Getenv("PROTONSYNC_AUTH_MOCK_BIN")
	if bin == "" {
		t.Skip("requires isolated mock-linked receiver")
	}
	if !filepath.IsAbs(bin) || filepath.Base(bin) != "protonsync-auth-mock" {
		t.Fatal("fixture binary required")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const origin = "https://family.example.invalid"
	const sender = "owner@example.invalid"
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cfg := record{"origin": origin, "sender": sender, "public_key": fmt.Sprintf("%x", pub), "port": 0, "accounts": record{"known": "prior@example.invalid"}}
	if err := os.WriteFile(filepath.Join(dir, "family.json"), driveJSON(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	start := func() string {
		cmd := exec.Command(bin, "--family-join")
		cmd.Env = []string{"PROTONSYNC_DAV_FAMILY_DIR=" + dir}
		out := fixture[io.ReadCloser](t)(cmd.StdoutPipe())
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		line := fixture[string](t)(bufio.NewReader(out).ReadString('\n'))
		port := fixture[uint64](t)(strconv.ParseUint(strings.TrimSpace(line), 10, 16))
		return fmt.Sprintf("http://127.0.0.1:%d/family/join", port)
	}
	url := start()
	now := time.Now().Unix()
	sign := func(host, from, address string, stamp int64) string {
		data := driveJSON([]any{"protonsync-dav-join-v1", host, from, address, stamp})
		return fmt.Sprintf("%x.%x", data, ed25519.Sign(key, data))
	}
	client := http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	call := func(proof string) string {
		t.Helper()
		r := fixture[*http.Response](t)(client.Post(url, "application/octet-stream", strings.NewReader(proof)))
		defer r.Body.Close()
		data := fixture[[]byte](t)(io.ReadAll(r.Body))
		if r.StatusCode == 403 && len(data) == 0 {
			return ""
		}
		if r.StatusCode != 200 || len(data) == 0 || r.Header.Get("Cache-Control") != "no-store" {
			t.Fatal("unexpected registration response", r.StatusCode)
		}
		return string(data)
	}
	const recipient = "family@example.invalid"
	proof := sign(origin, sender, recipient, now)
	for _, bad := range []string{"abcd", proof + "00", sign(origin, "wrong@example.invalid", recipient, now), sign(origin, sender, recipient, now-86400), sign(origin, sender, recipient, now+3600), sign("https://wrong.invalid", sender, recipient, now)} {
		if call(bad) != "" {
			t.Fatal("malformed, untrusted or expired registration accepted")
		}
	}
	if call(sign(origin, sender, "prior@example.invalid", now)) != "known" {
		t.Fatal("static membership changed")
	}
	expected := fmt.Sprintf("family-%x", sha256.Sum256([]byte(recipient)))[:23]
	if call(proof) != expected || call(sign(origin, sender, strings.ToUpper(recipient), now)) != expected {
		t.Fatal("unstable pending label")
	}
	url = start()
	if call(proof) != expected {
		t.Fatal("membership missing after reopen")
	}
	for i := 0; i < 14; i++ {
		if call(sign(origin, sender, fmt.Sprintf("user-%d@example.invalid", i), now)) == "" {
			t.Fatal("early capacity refusal", i)
		}
	}
	if call(sign(origin, sender, "overflow@example.invalid", now)) != "" || call(proof) != expected {
		t.Fatal("membership cap")
	}
	if _, err := os.Lstat(filepath.Join(dir, expected)); !os.IsNotExist(err) {
		t.Fatal("pending account activated")
	}

	// A DAV proof is not an agent invitation. The independent receiver
	// lists only agent slots, never email addresses or pairing material.
	cfg["agents"] = true
	if err := os.WriteFile(filepath.Join(dir, "family.json"), driveJSON(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	url = start()
	if call(proof) != "" {
		t.Fatal("DAV proof created an agent")
	}
	data := driveJSON([]any{"protonsync-agent-join-v2", origin, sender, recipient, now})
	agentProof := fmt.Sprintf("%x.%x", data, ed25519.Sign(key, data))
	if _, err := os.Lstat(filepath.Join(dir, ".tickets")); !os.IsNotExist(err) {
		t.Fatal("DAV registration wrote a ticket trigger")
	}
	if call(agentProof) != expected || call(agentProof) != expected {
		t.Fatal("agent receipt or replay")
	}
	trigger, err := os.ReadFile(filepath.Join(dir, ".tickets"))
	if err != nil || len(strings.TrimSpace(string(trigger))) == 0 {
		t.Fatal("agent ticket did not signal reconcile", err)
	}
	info, err := os.Lstat(filepath.Join(dir, ".tickets"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("ticket trigger mode", err)
	}
	before := info.ModTime()
	time.Sleep(1100 * time.Millisecond)
	if call(agentProof) != expected {
		t.Fatal("replayed agent ticket")
	}
	replayed, err := os.Lstat(filepath.Join(dir, ".tickets"))
	if err != nil || !replayed.ModTime().After(before) {
		t.Fatal("reissued ticket did not refresh the trigger", err)
	}
	index := exec.Command(bin, "--family-agents")
	index.Env = []string{"PROTONSYNC_DAV_FAMILY_DIR=" + dir}
	if got := string(fixture[[]byte](t)(index.Output())); strings.TrimSpace(got) != fmt.Sprintf("[%q]", expected) {
		t.Fatal("unexpected slot index")
	}
	tickets := exec.Command(bin, "--family-tickets")
	tickets.Env = []string{"PROTONSYNC_DAV_FAMILY_DIR=" + dir}
	listed := strings.TrimSpace(string(fixture[[]byte](t)(tickets.Output())))
	if !strings.Contains(listed, expected+"|") {
		t.Fatal("ticket index missing registered slot", listed)
	}
	routes := exec.Command(bin, "--family-routes")
	routes.Env = []string{"PROTONSYNC_DAV_FAMILY_DIR=" + dir}
	routed := strings.TrimSpace(string(fixture[[]byte](t)(routes.Output())))
	if routed != fmt.Sprintf("[%q]", expected+"|"+recipient) {
		t.Fatal("unexpected DAV route index", routed)
	}
	afterList, err := os.Lstat(filepath.Join(dir, ".tickets"))
	if err != nil || !afterList.ModTime().Equal(replayed.ModTime()) {
		t.Fatal("listing tickets rewrote the trigger", err)
	}
	afterRoutes, err := os.Lstat(filepath.Join(dir, ".tickets"))
	if err != nil || !afterRoutes.ModTime().Equal(replayed.ModTime()) {
		t.Fatal("listing routes rewrote the trigger", err)
	}
}
