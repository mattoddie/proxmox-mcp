package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattoddie/proxmox-mcp/internal/js"
	"github.com/mattoddie/proxmox-mcp/internal/proxmox"
	"github.com/mattoddie/proxmox-mcp/internal/proxmox/proxmoxtest"
)

// Regression tests for arguments that delete data, leak secrets or make the node connect out,
// beyond what the tool's own access level suggests.

func TestSecurityDeleteGates(t *testing.T) {
	env := startEnv(t)
	noDelete := connect(t, env.client, toolOptions("write"))

	t.Run("raw tool refuses VM config updates with force without delete access", func(t *testing.T) {
		env.mock.Reset()
		for _, method := range []string{"POST", "PUT"} {
			args := js.O("method", method, "path", "/nodes/pve1/qemu/100/config", "params", js.O("delete", "scsi1", "force", 1))
			match(t, errorTextOf(t, callOn(t, noDelete, "proxmox_api_request", args)), `removes disks with force.*PROXMOX_ALLOW_DELETES`, method)
		}
		if n := len(env.mock.Writes()); n != 0 {
			t.Fatalf("%d writes reached the API", n)
		}
		// Without force the disk is only detached, which a write may do.
		callOn(t, noDelete, "proxmox_api_request", `{"method":"PUT","path":"/nodes/pve1/qemu/100/config","params":{"delete":"scsi1"}}`)
		eqStr(t, env.mock.LastWrite().Path, "/nodes/pve1/qemu/100/config")
		// With delete access it goes through.
		env.call(t, "proxmox_api_request", `{"method":"PUT","path":"/nodes/pve1/qemu/100/config","params":{"delete":"scsi1","force":1}}`)
		eqStr(t, at(env.mock.LastWrite().Body, "force"), "1")
	})

	t.Run("move tools refuse delete_source without delete access", func(t *testing.T) {
		env.mock.Reset()
		match(t, errorTextOf(t, callOn(t, noDelete, "proxmox_move_vm_disk", `{"vmid":100,"disk":"scsi0","storage":"ceph","delete_source":true}`)), `PROXMOX_ALLOW_DELETES`)
		match(t, errorTextOf(t, callOn(t, noDelete, "proxmox_move_container_volume", `{"vmid":200,"volume":"rootfs","storage":"ceph","delete_source":true}`)), `PROXMOX_ALLOW_DELETES`)
		if n := len(env.mock.Writes()); n != 0 {
			t.Fatalf("%d writes reached the API", n)
		}
		callOn(t, noDelete, "proxmox_move_vm_disk", `{"vmid":100,"disk":"scsi0","storage":"ceph","delete_source":false,"wait":false}`)
		eqStr(t, env.mock.LastWrite().Path, "/nodes/pve1/qemu/100/move_disk")
		env.call(t, "proxmox_move_container_volume", `{"vmid":200,"volume":"rootfs","storage":"ceph","delete_source":true,"wait":false}`)
		eqStr(t, at(env.mock.LastWrite().Body, "delete"), "1")
	})

	t.Run("backups don't prune without delete access", func(t *testing.T) {
		env.mock.Reset()
		env.mock.On("POST", `^/nodes/([^/]+)/vzdump$`, func(_ *Obj, m []string, _ proxmoxtest.Request) any { return env.mock.Upid(m[1], "vzdump", "") })
		for _, args := range []string{
			`{"vmids":[100],"retention":{"keep_last":1}}`,
			`{"vmids":[100],"remove_old":true}`,
		} {
			match(t, errorTextOf(t, callOn(t, noDelete, "proxmox_backup_guests", args)), `PROXMOX_ALLOW_DELETES`, args)
		}
		if n := len(env.mock.Writes()); n != 0 {
			t.Fatalf("%d writes reached the API", n)
		}
		callOn(t, noDelete, "proxmox_backup_guests", `{"vmids":[100]}`)
		eqStr(t, at(env.mock.LastWrite().Body, "remove"), "0")
		// With delete access Proxmox's default (prune) applies.
		env.call(t, "proxmox_backup_guests", `{"vmids":[100]}`)
		eqAt(t, env.mock.LastWrite().Body, "remove", js.Undef)
	})

	t.Run("backup jobs don't prune without delete access", func(t *testing.T) {
		env.mock.Reset()
		env.mock.Reply("GET", `^/cluster/backup$`, `[{"id":"nightly","storage":"local","schedule":"daily","vmid":"100"}]`)
		for _, args := range []string{
			`{"id":"nightly","retention":{"keep_last":1}}`,
			`{"id":"nightly","remove_old":true}`,
			`{"id":"nightly","delete":["remove"]}`,
			`{"id":"new","vmids":[100],"remove_old":true}`,
		} {
			match(t, errorTextOf(t, callOn(t, noDelete, "proxmox_save_backup_job", args)), `PROXMOX_ALLOW_DELETES`, args)
		}
		if n := len(env.mock.Writes()); n != 0 {
			t.Fatalf("%d writes reached the API", n)
		}
		// New jobs are created with remove=0; updates leave it alone.
		callOn(t, noDelete, "proxmox_save_backup_job", `{"id":"new","vmids":[100],"schedule":"daily"}`)
		eqStr(t, env.mock.LastWrite().Method, "POST")
		eqStr(t, at(env.mock.LastWrite().Body, "remove"), "0")
		callOn(t, noDelete, "proxmox_save_backup_job", `{"id":"nightly","schedule":"weekly"}`)
		eqStr(t, env.mock.LastWrite().Method, "PUT")
		eqAt(t, env.mock.LastWrite().Body, "remove", js.Undef)

		// Running a job overrides its retention.
		env.mock.Reply("GET", `^/cluster/backup/nightly$`, `{"id":"nightly","vmid":"100","storage":"local","prune-backups":"keep-last=1","remove":1}`)
		env.mock.On("POST", `^/nodes/([^/]+)/vzdump$`, func(_ *Obj, m []string, _ proxmoxtest.Request) any { return env.mock.Upid(m[1], "vzdump", "") })
		callOn(t, noDelete, "proxmox_run_backup_job", `{"id":"nightly"}`)
		body := env.mock.LastWrite().Body
		eqStr(t, at(body, "remove"), "0")
		eqAt(t, body, "prune-backups", js.Undef)
		env.call(t, "proxmox_run_backup_job", `{"id":"nightly"}`)
		eqStr(t, at(env.mock.LastWrite().Body, "prune-backups"), "keep-last=1")
	})

	t.Run("raw tool refuses pruning backups without delete access", func(t *testing.T) {
		env.mock.Reset()
		for _, tc := range []struct{ method, path, params string }{
			{"POST", "/nodes/pve1/vzdump", `{"vmid":"100"}`},
			{"POST", "/nodes/pve1/vzdump", `{"vmid":"100","remove":1}`},
			{"POST", "/nodes/pve1/vzdump", `{"vmid":"100","remove":0,"prune-backups":"keep-last=1"}`},
			{"POST", "/cluster/backup", `{"vmid":"100","schedule":"daily"}`},
			{"PUT", "/cluster/backup/nightly", `{"remove":1}`},
			{"PUT", "/cluster/backup/nightly", `{"delete":"remove"}`},
		} {
			args := js.O("method", tc.method, "path", tc.path, "params", js.MustParse(tc.params))
			match(t, errorTextOf(t, callOn(t, noDelete, "proxmox_api_request", args)), `PROXMOX_ALLOW_DELETES`, tc.path, tc.params)
		}
		if n := len(env.mock.Writes()); n != 0 {
			t.Fatalf("%d writes reached the API", n)
		}
		callOn(t, noDelete, "proxmox_api_request", `{"method":"POST","path":"/nodes/pve1/vzdump","params":{"vmid":"100","remove":0}}`)
		eqStr(t, env.mock.LastWrite().Path, "/nodes/pve1/vzdump")
		callOn(t, noDelete, "proxmox_api_request", `{"method":"PUT","path":"/cluster/backup/nightly","params":{"schedule":"weekly"}}`)
		eqStr(t, env.mock.LastWrite().Path, "/cluster/backup/nightly")
	})

	t.Run("realm sync removing vanished entries or ACLs needs delete access", func(t *testing.T) {
		env.mock.Reset()
		env.mock.Reply("POST", `^/access/domains/corp/sync$`, env.mock.Upid("pve1", "auth-realm-sync", "corp"))
		env.mock.Reply("GET", `^/access/domains/corp$`, `{"type":"ldap","sync-defaults-options":"scope=users,remove-vanished=acl;properties"}`)
		for _, args := range []string{
			`{"realm":"corp","remove_vanished":"entry"}`,
			`{"realm":"corp","remove_vanished":"properties;acl"}`,
			`{"realm":"corp"}`, // from the realm's defaults
		} {
			match(t, errorTextOf(t, callOn(t, noDelete, "proxmox_sync_realm", args)), `PROXMOX_ALLOW_DELETES`, args)
		}
		match(t, errorTextOf(t, callOn(t, noDelete, "proxmox_save_realm_sync_job", `{"id":"j","create":true,"realm":"corp","schedule":"daily","remove_vanished":"entry"}`)), `PROXMOX_ALLOW_DELETES`)
		for _, args := range []string{
			`{"method":"POST","path":"/access/domains/corp/sync","params":{"remove-vanished":"acl"}}`,
			`{"method":"PUT","path":"/cluster/jobs/realm-sync/j","params":{"remove-vanished":"entry;properties"}}`,
		} {
			match(t, errorTextOf(t, callOn(t, noDelete, "proxmox_api_request", args)), `PROXMOX_ALLOW_DELETES`, args)
		}
		if n := len(env.mock.Writes()); n != 0 {
			t.Fatalf("%d writes reached the API", n)
		}
		// A dry run, none or properties only are fine.
		callOn(t, noDelete, "proxmox_sync_realm", `{"realm":"corp","dry_run":true}`)
		callOn(t, noDelete, "proxmox_sync_realm", `{"realm":"corp","remove_vanished":"properties"}`)
		eq(t, env.mock.LastWrite().Body, `{"remove-vanished":"properties"}`)
		callOn(t, noDelete, "proxmox_api_request", `{"method":"POST","path":"/access/domains/corp/sync","params":{"remove-vanished":"entry","dry-run":1}}`)
		eqAt(t, env.call(t, "proxmox_sync_realm", `{"realm":"corp","remove_vanished":"entry"}`), "status", "ok")
	})
}

func TestSecurityRedaction(t *testing.T) {
	env := startEnv(t)
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	opts := toolOptions("all")
	opts.AuditLog = path
	s := connect(t, env.client, opts)

	const pem = "-----BEGIN PRIVATE KEY-----\nMIIfake\n-----END PRIVATE KEY-----"
	res := parseResult(t, callOn(t, s, "proxmox_upload_node_certificate", js.O("node", "pve1", "certificates", "CERT", "key", pem, "dry_run", true)))
	eqAt(t, res, "would_send.params.key", proxmox.Redacted)
	eqAt(t, res, "would_send.params.certificates", "CERT")

	res = parseResult(t, callOn(t, s, "proxmox_save_acme_plugin", `{"id":"cf","create":true,"api":"cf","data":{"CF_Token":"tok3n"},"dry_run":true}`))
	eqAt(t, res, "would_send.params.data", proxmox.Redacted)

	env.mock.Reply("GET", `^/cluster/acme/plugins/cf$`, `{"plugin":"cf","type":"dns","api":"cf"}`)
	callOn(t, s, "proxmox_save_acme_plugin", `{"id":"cf","create":true,"api":"cf","data":{"CF_Token":"tok3n"}}`)

	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"MIIfake", "tok3n"} {
		if strings.Contains(string(text), secret) {
			t.Errorf("the audit log contains %q", secret)
		}
	}
	entries := readAudit(t, path)
	eqAt(t, entries[0], "arguments.key", proxmox.Redacted)
	eqAt(t, entries[2], "arguments.data", `{"CF_Token":"<redacted>"}`)

	// Underscored argument names match like Proxmox's hyphenated ones.
	for _, k := range []string{"client_key", "encryption_key", "client-key", "subscription_key"} {
		if !proxmox.IsSecretKey(k) {
			t.Errorf("%s is not treated as a secret", k)
		}
	}
	eqAt(t, proxmox.RedactSecrets(js.O("client_key", "abc")), "client_key", proxmox.Redacted)
}

func TestSecurityOutboundRequests(t *testing.T) {
	env := startEnv(t)
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	opts := toolOptions("write")
	opts.AuditLog = path
	s := connect(t, env.client, opts)
	env.mock.On("GET", `^/nodes/pve1/scan/(\w+)$`, func(_ *Obj, m []string, _ proxmoxtest.Request) any { return []any{js.O("kind", m[1])} })

	t.Run("dry runs don't make the node connect out", func(t *testing.T) {
		for _, tc := range []struct{ tool, args, path string }{
			{"proxmox_query_url_metadata", `{"node":"pve1","url":"http://192.0.2.10/x.iso","dry_run":true}`, "/nodes/pve1/query-url-metadata"},
			{"proxmox_scan_storage", `{"node":"pve1","type":"nfs","server":"192.0.2.10","dry_run":true}`, "/nodes/pve1/scan/nfs"},
			{"proxmox_list_acme_directories", `{"directory":"http://192.0.2.10/","dry_run":true}`, "/cluster/acme/meta"},
			{"proxmox_api_request", `{"path":"/nodes/pve1/scan/nfs","params":{"server":"192.0.2.10"},"dry_run":true}`, "/nodes/pve1/scan/nfs"},
		} {
			env.mock.Reply("GET", `^/cluster/acme/directories$`, `[]`)
			before := len(env.mock.RequestsTo(tc.path, "GET"))
			res := parseResult(t, callOn(t, s, tc.tool, tc.args))
			eqAt(t, res, "would_send.method", "GET", tc.tool)
			eqAt(t, res, "would_send.path", tc.path, tc.tool)
			if n := len(env.mock.RequestsTo(tc.path, "GET")); n != before {
				t.Errorf("%s: the request was sent in a dry run", tc.tool)
			}
		}
		// Local scans have nothing to stop.
		res := parseResult(t, callOn(t, s, "proxmox_scan_storage", `{"node":"pve1","type":"zfs","dry_run":true}`))
		eqAt(t, res, "would_send", nil)
		eqAt(t, res, "result.count", 1)
	})

	t.Run("outbound requests are audited, local reads aren't", func(t *testing.T) {
		_ = os.Remove(path)
		callOn(t, s, "proxmox_scan_storage", `{"node":"pve1","type":"zfs"}`)
		callOn(t, s, "proxmox_api_request", `{"path":"/nodes/pve1/scan/zfs"}`)
		if _, err := os.Stat(path); err == nil {
			t.Fatalf("local scans were audited: %v", readAudit(t, path))
		}
		callOn(t, s, "proxmox_scan_storage", `{"node":"pve1","type":"nfs","server":"192.0.2.10"}`)
		callOn(t, s, "proxmox_api_request", `{"path":"/nodes/pve1/scan/nfs","params":{"server":"192.0.2.10"}}`)
		entries := readAudit(t, path)
		if len(entries) != 2 {
			t.Fatalf("%d entries: %v", len(entries), entries)
		}
		for _, e := range entries {
			eqAt(t, e, "requests.0", `{"method":"GET","path":"/nodes/pve1/scan/nfs","status":200}`)
		}
	})
}

// Saved settings and parameters that make Proxmox delete something later need delete access
// like the tools that delete it directly.
func TestSecurityDeferredDeletes(t *testing.T) {
	env := startEnv(t)
	env.mock.Reply("GET", `^/storage$`, `[{"storage":"local","type":"dir"}]`)
	env.mock.Reply("GET", `^/cluster/replication$`, `[{"id":"100-0","type":"local","guest":100,"target":"pve2"}]`)
	env.mock.Reply("GET", `^/access/domains/corp$`, `{"type":"ldap","sync-defaults-options":"scope=both,remove-vanished=acl;entry"}`)
	env.mock.Reply("GET", `^/access/domains/old$`, `{"type":"ldap","sync-defaults-options":"scope=both,purge=1"}`)
	env.mock.Reply("GET", `^/access/domains/full$`, `{"type":"ldap","sync-defaults-options":"scope=both,full=1"}`)
	env.mock.Reply("GET", `^/access/domains/safe$`, `{"type":"ldap","sync-defaults-options":"scope=both"}`)
	env.mock.Reply("GET", `^/cluster/jobs/realm-sync/`, `{"schedule":"daily"}`)
	noDelete := connect(t, env.client, toolOptions("write"))
	raw := func(method, path, params string) string {
		return `{"method":"` + method + `","path":"` + path + `","params":` + params + `}`
	}

	for _, tc := range []struct{ tool, args string }{
		{"proxmox_api_request", raw("PUT", "/cluster/replication/100-0", `{"remove_job":"full"}`)},
		{"proxmox_api_request", raw("POST", "/cluster/replication", `{"id":"100-1","type":"local","target":"pve2","remove_job":"local"}`)},
		{"proxmox_save_storage", `{"storage":"local","prune_backups":{"keep_last":1}}`},
		{"proxmox_save_storage", `{"storage":"local","prune_backups":{"keep_all":false,"keep_daily":7}}`},
		{"proxmox_save_storage", `{"storage":"local","extra":{"maxfiles":1}}`},
		{"proxmox_save_storage", `{"storage":"local","delete":["prune-backups"]}`},
		{"proxmox_save_storage", `{"storage":"new","type":"dir","path":"/srv","prune_backups":{"keep_last":1}}`},
		{"proxmox_api_request", raw("PUT", "/storage/local", `{"prune-backups":"keep-last=1"}`)},
		{"proxmox_api_request", raw("PUT", "/storage/local", `{"delete":"content,prune-backups"}`)},
		{"proxmox_api_request", raw("POST", "/storage", `{"storage":"new","type":"dir","path":"/srv","prune-backups":"keep-last=1"}`)},
		{"proxmox_save_realm", `{"realm":"corp","sync_defaults_options":"scope=both,remove-vanished=acl;entry"}`},
		{"proxmox_save_realm", `{"realm":"corp","sync_defaults_options":"scope=both,purge=1"}`},
		{"proxmox_save_realm", `{"realm":"corp","sync_defaults_options":"scope=both,full=1"}`},
		{"proxmox_api_request", raw("PUT", "/access/domains/corp", `{"sync-defaults-options":"scope=both,full=1"}`)},
		{"proxmox_sync_realm", `{"realm":"full"}`},
		{"proxmox_save_realm_sync_job", `{"id":"j","create":true,"realm":"full","schedule":"daily"}`},
		// An empty list isn't sent, so Proxmox goes by its default.
		{"proxmox_api_request", raw("POST", "/access/domains/corp/sync", `{"remove-vanished":[]}`)},
		{"proxmox_api_request", raw("POST", "/cluster/jobs/realm-sync/j", `{"realm":"corp","schedule":"daily","remove-vanished":[]}`)},
		{"proxmox_api_request", raw("POST", "/nodes/pve1/vzdump", `{"vmid":"100","remove":[]}`)},
		{"proxmox_api_request", raw("POST", "/cluster/backup", `{"vmid":"100","schedule":"daily","remove":[]}`)},
		{"proxmox_save_realm", `{"realm":"new","create":true,"type":"ldap","sync_defaults_options":"remove-vanished=entry"}`},
		{"proxmox_api_request", raw("PUT", "/access/domains/corp", `{"sync-defaults-options":"scope=both,remove-vanished=acl"}`)},
		{"proxmox_save_realm_sync_job", `{"id":"j","create":true,"realm":"corp","schedule":"daily"}`},
		{"proxmox_save_realm_sync_job", `{"id":"j","create":true,"realm":"old","schedule":"daily"}`},
		{"proxmox_save_realm_sync_job", `{"id":"j","delete":["remove-vanished"]}`},
		{"proxmox_api_request", raw("POST", "/access/domains/corp/sync", `{}`)},
		{"proxmox_api_request", raw("POST", "/cluster/jobs/realm-sync/j", `{"realm":"corp","schedule":"daily"}`)},
		{"proxmox_api_request", raw("PUT", "/cluster/jobs/realm-sync/j", `{"schedule":"daily","delete":"remove-vanished"}`)},
	} {
		if res := callOn(t, noDelete, tc.tool, tc.args); !res.IsError || !strings.Contains(resultText(res), "PROXMOX_ALLOW_DELETES") {
			t.Errorf("%s %s wasn't refused: %s", tc.tool, tc.args, resultText(res))
		}
	}
	// The curated tool points at the one that asks first, whatever the access level.
	for _, args := range []string{`{"id":"100-0","extra":{"remove_job":"full"}}`, `{"guest":100,"target":"pve2","extra":{"remove_job":"local"}}`} {
		if res := callOn(t, env.mcp, "proxmox_save_replication_job", args); !res.IsError || !strings.Contains(resultText(res), "proxmox_delete_replication_job") {
			t.Errorf("remove_job wasn't refused: %s", resultText(res))
		}
	}
	if w := env.mock.Writes(); len(w) != 0 {
		t.Fatalf("%d writes reached the API, first %s %s", len(w), w[0].Method, w[0].Path)
	}

	// What deletes nothing still works without delete access.
	for _, tc := range []struct{ tool, args string }{
		{"proxmox_save_replication_job", `{"id":"100-0","schedule":"*/30"}`},
		{"proxmox_save_storage", `{"storage":"local","content":["backup"]}`},
		{"proxmox_save_storage", `{"storage":"local","prune_backups":{"keep_all":true}}`},
		{"proxmox_api_request", raw("PUT", "/storage/local", `{"prune-backups":"keep-all=1"}`)},
		{"proxmox_save_realm", `{"realm":"corp","comment":"x"}`},
		{"proxmox_save_realm", `{"realm":"corp","sync_defaults_options":"scope=both,remove-vanished=properties"}`},
		{"proxmox_save_realm_sync_job", `{"id":"j","create":true,"realm":"safe","schedule":"daily"}`},
		{"proxmox_save_realm_sync_job", `{"id":"j","create":true,"realm":"corp","schedule":"daily","remove_vanished":"none"}`},
		{"proxmox_save_realm_sync_job", `{"id":"j","enabled":false}`},
		{"proxmox_api_request", raw("POST", "/access/domains/corp/sync", `{"remove-vanished":"none"}`)},
		{"proxmox_api_request", raw("POST", "/access/domains/corp/sync", `{"dry-run":1}`)},
		{"proxmox_api_request", raw("PUT", "/cluster/jobs/realm-sync/j", `{"schedule":"weekly"}`)},
	} {
		if res := callOn(t, noDelete, tc.tool, tc.args); res.IsError {
			t.Errorf("%s %s: %s", tc.tool, tc.args, resultText(res))
		}
	}
	// A token that may create the job but not read the realm is told how to go on.
	env.mock.On("GET", `^/access/domains/hidden$`, func(*Obj, []string, proxmoxtest.Request) any {
		return proxmoxtest.Error(403, "Permission check failed")
	})
	match(t, errorTextOf(t, callOn(t, noDelete, "proxmox_save_realm_sync_job", `{"id":"j","create":true,"realm":"hidden","schedule":"daily"}`)), `(?s)remove_vanished='none'.*Permission check failed`)
	// And with delete access, so does the rest.
	env.call(t, "proxmox_save_storage", `{"storage":"local","prune_backups":{"keep_last":3}}`)
	eqStr(t, at(env.mock.LastWrite().Body, "prune-backups"), "keep-last=3")
}

// Secrets inside other values (property strings, encoded webhook headers) stay out of the audit
// log and dry runs.
func TestSecurityEmbeddedSecrets(t *testing.T) {
	env := startEnv(t)
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	opts := toolOptions("all")
	opts.AuditLog = path
	s := connect(t, env.client, opts)
	env.mock.Reply("GET", `^/access/domains/corp$`, `{"type":"ldap","tfa":"type=yubico,id=42,key=s3krit"}`)
	env.mock.Reply("GET", `^/storage$`, `[{"storage":"local","type":"cifs"}]`)
	b64 := notificationsB64("Bearer s3krit")

	for _, tc := range []struct{ tool, args string }{
		{"proxmox_save_notification_endpoint", `{"type":"webhook","name":"w","headers":{"Authorization":"Bearer s3krit"},"secrets":{"a":"s3krit"}}`},
		{"proxmox_save_realm", `{"realm":"corp","tfa":"type=yubico,id=43,key=s3krit"}`},
		{"proxmox_save_storage", `{"storage":"local","options":"username=a,password=s3krit"}`},
		{"proxmox_save_storage", `{"storage":"local","options":"pass=s3krit,vers=3"}`},
		{"proxmox_api_request", `{"method":"POST","path":"/nodes/pve1/qemu/100/remote_migrate","params":{"target-endpoint":"apitoken=PVEAPIToken=root@pam!x=s3krit,host=192.0.2.1"}}`},
		{"proxmox_api_request", `{"method":"POST","path":"/cluster/notifications/endpoints/webhook","params":{"name":"w","header":["name=Authorization,value=` + b64 + `"]}}`},
		{"proxmox_api_request", `{"method":"POST","path":"/cluster/acme/plugins","params":{"id":"x","data":"` + b64 + `"}}`},
		{"proxmox_api_request", `{"method":"PUT","path":"/api2/json/cluster/acme/plugins/x","params":{"data":"` + b64 + `"}}`},
		{"proxmox_api_request", `{"method":"PUT","path":"/cluster/acme%2Fplugins/x","params":{"data":"` + b64 + `"}}`},
		{"proxmox_api_request", `{"method":"POST","path":"cluster/acme/plugins","params":{"data":"` + b64 + `"}}`}, // refused, but logged
		{"proxmox_api_request", `{"method":"POST","path":"/cluster/notifications/endpoints/webhook","params":{"name":"w","header":["value=` + b64 + `,name=Authorization"]}}`},
		{"proxmox_api_request", `{"method":"POST","path":"/nodes/pve1/certificates/custom","params":{"certificates":"CERT","key":"s3krit"}}`},
		{"proxmox_api_request", `{"method":"PUT","path":"/nodes/pve1/subscription","params":{"key":"s3krit"}}`},
		{"proxmox_api_request", `{"method":"POST","path":"/cluster/sdn/dns","params":{"dns":"p","type":"powerdns","key":"s3krit"}}`},
		{"proxmox_api_request", `{"method":"POST","path":"/access/tfa/a@pam","params":{"type":"totp","totp":"otpauth://totp/x?secret=s3krit"}}`},
	} {
		for _, args := range []string{strings.TrimSuffix(tc.args, "}") + `,"dry_run":true}`, tc.args} {
			text := resultText(callOn(t, s, tc.tool, args))
			if strings.Contains(text, "s3krit") || strings.Contains(text, b64) {
				t.Errorf("%s returned the secret: %s", tc.tool, text)
			}
		}
	}
	entries := readAudit(t, path)
	for _, e := range entries {
		if line := js.Stringify(e, ""); strings.Contains(line, "s3krit") || strings.Contains(line, b64) {
			t.Errorf("logged: %s", line)
		}
	}
	// What isn't secret stays readable.
	eqAt(t, entries[0], "arguments.headers", `{"Authorization":"<redacted>"}`)
	eqStr(t, at(entries[2], "arguments.tfa"), "type=yubico,id=43,key=<redacted>")
	eqStr(t, at(entries[6], "arguments.options"), "pass=<redacted>,vers=3")
	eqStr(t, at(entries[8], "arguments.params.target-endpoint"), "apitoken=<redacted>,host=192.0.2.1")
}

// Redaction leaves ordinary text and headers alone.
func TestSecurityRedactionKeepsOrdinaryValues(t *testing.T) {
	env := startEnv(t)
	eqAt(t, proxmox.RedactSecrets(js.O("description", "key=rack 4, shelf 2")), "description", "key=rack 4, shelf 2")
	eqAt(t, proxmox.RedactSecrets(js.O("comment", "see http://u:pw@192.0.2.1/")), "comment", "see http://u:<redacted>@192.0.2.1/")
	eqAt(t, env.call(t, "proxmox_update_vm_config", `{"vmid":100,"description":"key=rack 4","dry_run":true}`), "changes.description.to", "key=rack 4")

	env.mock.Reply("GET", `/endpoints/webhook/w$`, `{"name":"w","header":["name=Content-Type,value=anNvbg==","name=Authorization,value=czNrcml0"]}`)
	res := env.call(t, "proxmox_get_notification_endpoint", `{"name":"w","type":"webhook","raw":true}`)
	eqStr(t, at(res, "header.0"), "name=Content-Type,value=anNvbg==")
	eqStr(t, at(res, "header.1"), "name=Authorization,value="+notificationsRedacted)

	env.mock.Reply("GET", `^/cluster/sdn/dns$`, `[{"dns":"p","key":"s3krit"}]`)
	if text := resultText(callOn(t, env.mcp, "proxmox_api_request", `{"path":"/cluster/sdn/dns"}`)); strings.Contains(text, "s3krit") {
		t.Error("the raw tool returned the PowerDNS key")
	}
}
