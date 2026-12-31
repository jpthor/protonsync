//go:build vmfixture

package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDriveFeatureContracts(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(map[bool]string{true: "family", false: "stdio"}[remote], func(t *testing.T) {
			grants := []string{"tree", "upload", "download", "file_edit", "tree_write"}
			dir, write, _ := startDriveFixture(t, record{"drive_root": "/", "drive_grants": grants})
			client := featureClient(t, dir, record{"services": []string{"drive"}, "grants": grants}, remote)
			key := func(route string) string { return fmt.Sprintf("drive-%x", sha256.Sum256([]byte(route))) }
			read := func(route string) record {
				t.Helper()
				var result record
				if err := json.Unmarshal(readPrivate(filepath.Join(dir, key(route))), &result); err != nil {
					t.Fatal(err)
				}
				return result
			}
			const root = "GET /drive/shares/S/folders/R/children?Page=0&PageSize=100"
			const rev = "GET /drive/shares/S/files/D/revisions/V?FromBlockIndex="
			const listing = "GET /drive/volumes/vol/trash?Page=0&PageSize=10"
			const revive = "PUT /drive/v2/volumes/vol/trash/restore_multiple"
			const leaf = "sample.txt"
			const share = "GET /drive/shares/S"
			info := read(share)
			info["VolumeID"] = "vol"
			write(key(share), info)
			meta := read(root)
			rows := meta["Links"].([]any)
			file, folder := rows[0].(record), rows[1].(record)
			file["Size"] = 12 << 20
			file["ModifyTime"] = 100
			write(key(root), meta)

			client("stat_drive_item", record{"path": "../sample.txt"}, false)
			stat := client("stat_drive_item", record{"path": leaf}, true)
			if stat["modified_epoch"] != float64(100) || stat["mime_type"] != "text/plain" || stat["bytes"] != float64(12<<20) {
				t.Fatal("stat")
			}
			search := client("search_files", record{"mime_type": "TEXT/PLAIN", "modified_since": 99, "min_bytes": 1, "max_folders": 1}, true)
			if len(search["items"].([]any)) != 1 || search["folders_truncated"] != true || search["more"] != false {
				t.Fatal("filtered search", search)
			}
			page := client("search_files", record{"query": "e", "limit": 1}, true)
			if page["more"] != true || page["next_offset"] != float64(1) {
				t.Fatal("missing next page", page)
			}
			next := client("search_files", record{"query": "e", "offset": page["next_offset"], "limit": 1}, true)
			if next["items"].([]any)[0].(record)["path"] == page["items"].([]any)[0].(record)["path"] {
				t.Fatal("repeated page")
			}
			client("search_files", record{"kind": "bogus"}, false)
			client("download_file", record{"path": leaf}, false)
			first := client("download_file_block", record{"path": leaf}, true)
			if first["revision"] != stat["revision"] || first["next_block"] != float64(2) || first["base64"] != base64.StdEncoding.EncodeToString([]byte("first ")) {
				t.Fatal("first block")
			}
			client("download_file_block", record{"path": leaf, "block": 2}, false)
			client("download_file_block", record{"path": leaf, "block": 2, "revision": stat["etag"]}, false)
			client("download_file_block", record{"path": leaf, "block": 0}, false)
			blocks := read(rev + "1&PageSize=50")["Revision"].(record)["Blocks"].([]any)
			write(key(rev+"2&PageSize=50"), record{"Code": 1000, "Blocks": blocks[:1]})
			second := client("download_file_block", record{"path": leaf, "block": 2, "revision": first["revision"]}, true)
			if second["next_block"] != float64(0) || second["sha256"] != fmt.Sprintf("%x", sha256.Sum256([]byte("second!"))) {
				t.Fatal("last block")
			}
			blocks[0].(record)["Hash"] = "tampered"
			write(key(rev+"2&PageSize=50"), record{"Code": 1000, "Blocks": blocks[:1]})
			client("download_file_block", record{"path": leaf, "block": 2, "revision": first["revision"]}, false)
			rename := "PUT /drive/shares/S/links/D/rename"
			write(key(rename), record{"Code": 1000})
			client("rename_file", record{"path": leaf, "file_id": stat["etag"], "new_name": leaf}, false)
			client("rename_file", record{"path": leaf, "file_id": stat["etag"], "new_name": "SAMPLE.txt"}, true)
			client("upload_file", record{"path": "blocked", "content": "a", "mime_type": "text/plain\nBad:"}, false)
			write(key("GET /drive/shares/S/folders/F/children?Page=0&PageSize=100"), record{"Code": 1000, "Links": []any{}})
			folderInfo := client("stat_drive_item", record{"path": "Folder"}, true)
			args := record{"path": "Folder", "destination": "Copy", "etag": folderInfo["etag"]}
			plan := client("preview_directory_copy", args, true)
			if plan["entries"] != float64(1) || plan["directories"] != float64(1) {
				t.Fatal("plan")
			}
			args["plan"] = stat["etag"]
			client("copy_directory", args, false)
			create := "POST /drive/shares/S/folders"
			if _, err := os.Stat(dir + "/" + key(create) + ".request"); !os.IsNotExist(err) {
				t.Fatal("preview or stale plan wrote")
			}
			args["plan"] = plan["plan"]
			write(key(create), record{"Code": 1000, "Folder": record{"ID": "Created"}})
			client("copy_directory", args, true)
			write(key(listing), record{"Code": 1000, "Trash": []record{{"ShareID": "S", "LinkIDs": []string{"D"}}, {"ShareID": "Elsewhere", "LinkIDs": []string{"hidden"}}}})
			file["ParentLinkID"] = "R"
			file["Trashed"] = 12345
			write(key("GET /drive/shares/S/links/D"), record{"Code": 1000, "Link": file})
			trashed := client("list_proton_trash", record{}, true)
			trashItems := trashed["items"].([]any)
			if len(trashItems) != 1 || trashItems[0].(record)["path"] != leaf || strings.Contains(fmt.Sprint(trashed), "NodeKey") {
				t.Fatal("trash projection")
			}
			client("restore_proton_trash", record{"path": leaf, "etag": stat["etag"]}, false)
			restore := record{"path": leaf, "etag": trashItems[0].(record)["etag"]}
			client("restore_proton_trash", restore, false)
			if _, err := os.Stat(dir + "/" + key(revive) + ".request"); !os.IsNotExist(err) {
				t.Fatal("restore over existing name")
			}
			write(key(root), record{"Code": 1000, "Links": []record{folder}})
			write(key(revive), record{"Code": 1001, "Responses": []record{{"LinkID": "D", "Response": record{"Code": 1000}}}})
			if client("restore_proton_trash", restore, true)["restored"] != leaf {
				t.Fatal("missing restore")
			}
			if got := string(readPrivate(dir + "/" + key(revive) + ".request")); got != "{\"LinkIDs\":[\"D\"]}" {
				t.Fatal("wrong restore target")
			}
			limited := featureClient(t, dir, record{"services": []string{"drive"}, "grants": []string{"tree"}}, remote)
			limited("list_proton_trash", record{}, false)
			limited("download_file_block", record{"path": leaf}, false)
			limited("preview_directory_copy", args, false)
		})
	}
}
