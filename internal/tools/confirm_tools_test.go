package tools

import (
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mattoddie/proxmox-mcp/internal/config"
	"github.com/mattoddie/proxmox-mcp/internal/js"
	"github.com/mattoddie/proxmox-mcp/internal/proxmox/proxmoxtest"
)

const confirmBackup = "local:backup/vzdump-qemu-101-2026_01_01-02_00_00.vma.zst"

// mockConfirmDetails adds the reads the questions take their details from.
func mockConfirmDetails(env *testEnv) {
	env.mock.Reply("GET", `^/nodes/pve2/qemu/101/pending$`, `[{"key":"name","value":"db"},{"key":"scsi0","value":"local-lvm:vm-101-disk-0,size=100G"},{"key":"unused0","value":"local-lvm:vm-101-disk-1"},{"key":"ide2","value":"local:iso/debian.iso,media=cdrom"},{"key":"scsi5","value":"/dev/disk/by-id/example,size=1T"},{"key":"digest","value":"aaa"}]`)
	env.mock.Reply("GET", `^/nodes/pve1/qemu/100/pending$`, `[{"key":"scsi0","value":"local-lvm:vm-100-disk-0,size=32G"}]`)
	env.mock.Reply("GET", `^/nodes/pve1/lxc/200/pending$`, `[{"key":"rootfs","value":"local-lvm:vm-200-disk-0,size=8G"}]`)
	env.mock.Reply("GET", `^/cluster/replication/100-0$`, `{"id":"100-0","type":"local","guest":100,"target":"pve2"}`)
	env.mock.Reply("GET", `/snapshot$`, `[{"name":"pre-upgrade","snaptime":1767261600,"description":"x"},{"name":"current","parent":"pre-upgrade","running":1}]`)
	env.mock.Reply("GET", `/content/`, `{"size":1073741824,"used":5,"format":"raw"}`)
	env.mock.Reply("GET", `/disks/list$`, `[{"devpath":"/dev/sdb","model":"Example SSD","serial":"S123","size":1099511627776,"used":"LVM"},{"devpath":"/dev/sdc","size":1024}]`)
	env.mock.Reply("GET", `/prunebackups$`, `[{"volid":"local:backup/b","mark":"remove"},{"volid":"local:backup/a","mark":"remove"},{"volid":"local:backup/c","mark":"keep"}]`)
}

// Every tool that destroys data asks, says what it destroys, and changes nothing on a no.
var confirmedCalls = []struct{ tool, args, question string }{
	{"proxmox_delete_vm", `{"vmid":101}`, `Permanently delete VM 101 "db" on node "pve2" and its 2 disks: scsi0 "local-lvm:vm-101-disk-0" (100G), unused0 "local-lvm:vm-101-disk-1"? This can't be undone.`},
	{"proxmox_delete_vm", `{"vmid":100,"stop":true,"purge":true}`, `Permanently delete VM 100 "web" on node "pve1" and its 1 disk: scsi0 "local-lvm:vm-100-disk-0" (32G)? It's running now and will be stopped. It's also removed from backup jobs, replication jobs and HA. This can't be undone.`},
	{"proxmox_delete_container", `{"vmid":200,"force":true}`, `Permanently delete container 200 "dns" on node "pve1" and its 1 disk: rootfs "local-lvm:vm-200-disk-0" (8G)? It's running now and will be stopped. This can't be undone.`},
	{"proxmox_unlink_vm_disk", `{"vmid":101,"disks":["scsi0"],"destroy":true}`, `Permanently delete 1 disk of VM 101 "db" on node "pve2": scsi0 "local-lvm:vm-101-disk-0" (100G)? This can't be undone.`},
	{"proxmox_unlink_vm_disk", `{"vmid":101,"disks":["scsi0","unused0"]}`, `Permanently delete 1 disk of VM 101 "db" on node "pve2": unused0 "local-lvm:vm-101-disk-1"? This can't be undone.`},
	{"proxmox_update_vm_config", `{"vmid":101,"cores":2,"delete":["scsi0","unused0"]}`, `Permanently delete 1 disk of VM 101 "db" on node "pve2": unused0 "local-lvm:vm-101-disk-1"? This can't be undone.`},
	{"proxmox_update_container_config", `{"vmid":200,"delete":["mp0;unused3"]}`, `Permanently delete 1 disk of container 200 "dns" on node "pve1": "unused3"? This can't be undone.`},
	{"proxmox_delete_snapshot", `{"vmid":101,"snapname":"pre-upgrade"}`, `Permanently delete snapshot "pre-upgrade" (taken 2026-01-01 10:00 UTC) of VM 101 "db" on node "pve2"? The guest itself isn't changed, but it can't be rolled back to this point any more.`},
	{"proxmox_rollback_snapshot", `{"vmid":100,"snapname":"pre-upgrade"}`, `Roll VM 100 "web" on node "pve1" back to snapshot "pre-upgrade" (taken 2026-01-01 10:00 UTC)? Everything since then is lost, on its disks and in its configuration. It's running now and will be stopped. This can't be undone.`},
	{"proxmox_delete_volume", `{"node":"pve1","volume":"local-lvm:vm-9-disk-0"}`, `Permanently delete the volume "local-lvm:vm-9-disk-0" (1 GiB) from storage "local-lvm" on node "pve1"? This can't be undone.`},
	{"proxmox_delete_backup", `{"volid":"` + confirmBackup + `","node":"pve1"}`, `Permanently delete the backup "` + confirmBackup + `" (1 GiB) from storage "local" on node "pve1"? This can't be undone.`},
	{"proxmox_prune_backups", `{"storage":"local","node":"pve1"}`, `Permanently delete 2 of the 3 backups on storage "local"? This can't be undone. To delete: "local:backup/a", "local:backup/b".`},
	{"proxmox_restore_backup", `{"volid":"` + confirmBackup + `","vmid":101,"force":true}`, `Restore the backup "` + confirmBackup + `" over VM 101 "db" on node "pve2"? This destroys the current guest and its 2 disks: scsi0 "local-lvm:vm-101-disk-0" (100G), unused0 "local-lvm:vm-101-disk-1". This can't be undone.`},
	{"proxmox_wipe_disk", `{"node":"pve1","disk":"/dev/sdb"}`, `Wipe a disk on node "pve1"? ALL DATA is erased on "/dev/sdb" ("Example SSD", serial "S123", 1 TiB, in use: "LVM"). This can't be undone.`},
	{"proxmox_init_disk_gpt", `{"node":"pve1","disk":"/dev/sdz"}`, `Write a new, empty partition table on node "pve1"? ALL DATA is erased on "/dev/sdz". This can't be undone.`},
	{"proxmox_create_disk_storage", `{"node":"pve1","kind":"zfs","name":"tank","devices":["/dev/sdb","/dev/sdc"],"raidlevel":"mirror"}`, `Create the ZFS pool "tank" on node "pve1"? ALL DATA is erased on "/dev/sdb" ("Example SSD", serial "S123", 1 TiB, in use: "LVM"), "/dev/sdc" (1 KiB). This can't be undone.`},
	{"proxmox_delete_disk_storage", `{"node":"pve1","kind":"lvmthin","name":"data","volume_group":"pve","cleanup_disks":true}`, `Destroy the LVM thin pool "data" in volume group "pve" on node "pve1"? ALL DATA on it is lost. The disks under it are wiped too. This can't be undone.`},
	{"proxmox_create_ceph_osd", `{"node":"pve1","dev":"/dev/sdb","db_dev":"/dev/sdc"}`, `Create a Ceph OSD on node "pve1"? ALL DATA is erased on "/dev/sdb" ("Example SSD", serial "S123", 1 TiB, in use: "LVM"). Its DB goes on "/dev/sdc" (1 KiB), which keeps any Ceph volumes or partitions already on it. This can't be undone.`},
	{"proxmox_delete_replication_job", `{"id":"100-0"}`, `Delete replication job "100-0" and the replicated copy of guest 100's disks on node "pve2"? The guest itself isn't changed. The copy can't be recovered, only replicated again from the guest.`},
	{"proxmox_delete_ceph_osd", `{"osdid":3,"node":"pve1","cleanup":true}`, `Destroy Ceph OSD 3 on node "pve1" and remove it from the cluster? Its disk is wiped too. This can't be undone.`},
	{"proxmox_delete_ceph_pool", `{"name":"rbd","force":true}`, `Destroy the Ceph pool "rbd" and ALL DATA in it, even if guest disks still use it? This can't be undone.`},
	{"proxmox_delete_ceph_fs", `{"name":"cephfs","node":"pve1","remove_pools":true}`, `Destroy the CephFS file system "cephfs"? Its pools and ALL DATA in them are deleted too. This can't be undone.`},
}

func TestToolsAskBeforeDestroyingData(t *testing.T) {
	env := startEnv(t)
	mockConfirmDetails(env)
	var asked []string
	s := connectAnswering(t, env.client, toolOptions("all"), func(q string) *mcp.ElicitResult {
		asked = append(asked, q)
		return &mcp.ElicitResult{Action: "decline"}
	})
	covered := map[string]bool{}
	for _, tc := range confirmedCalls {
		covered[tc.tool] = true
		t.Run(tc.tool, func(t *testing.T) {
			asked = nil
			res := parseResult(t, callOn(t, s, tc.tool, tc.args))
			eqAt(t, res, "user_answer", "decline")
			if len(asked) != 1 || asked[0] != tc.question {
				t.Fatalf("asked %q\nwant  %q", asked, tc.question)
			}
			// Dry runs never ask.
			callOn(t, s, tc.tool, strings.TrimSuffix(tc.args, "}")+`,"dry_run":true}`)
			if len(asked) != 1 {
				t.Fatal("a dry run asked")
			}
			if w := env.mock.Writes(); len(w) != 0 {
				t.Fatalf("sent %s %s without a yes", w[0].Method, w[0].Path)
			}
		})
	}
	registered := map[string]Info{}
	NewServer(env.client, config.AllTools(), registered)
	for name, info := range registered {
		if info.Confirms != covered[name] {
			t.Errorf("%s: asks %v, covered by this test %v", name, info.Confirms, covered[name])
		}
	}
}

// configDeletes are the delete tools that only remove configuration, which can be set up
// again. A new delete tool must either ask (Def.Confirm) or be added here on purpose.
var configDeletes = strings.Fields(`metric_server node_network_interface node_subscription node_certificate acme_account
	acme_plugin storage backup_job user group role api_token realm tfa realm_sync_job firewall_rule firewall_alias
	firewall_ipset ipset_entry firewall_group ha_resource ha_group ha_rule sdn_object sdn_vnet_ip ceph_service pool
	notification_endpoint notification_matcher resource_mapping custom_cpu_model`)

func TestDeleteToolsAskOrOnlyRemoveConfig(t *testing.T) {
	env := startEnv(t)
	registered := map[string]Info{}
	NewServer(env.client, config.AllTools(), registered)
	config := map[string]bool{}
	for _, n := range configDeletes {
		config["proxmox_delete_"+n] = true
		if registered["proxmox_delete_"+n].Gate != Delete {
			t.Errorf("configDeletes lists %s, which isn't a delete tool", n)
		}
	}
	for name, info := range registered {
		if info.Gate == Delete && info.Confirms == config[name] {
			t.Errorf("%s: a delete tool must ask the user, or be listed in configDeletes, and not both", name)
		}
	}
}

func TestNoQuestionWhenNothingIsDestroyed(t *testing.T) {
	env := startEnv(t)
	mockConfirmDetails(env)
	env.mock.Reply("GET", `/prunebackups$`, `[{"volid":"local:backup/c","mark":"keep"}]`)
	s := connectAnswering(t, env.client, toolOptions("all"), func(q string) *mcp.ElicitResult {
		t.Errorf("asked %q", q)
		return accept(true)
	})
	for _, tc := range []struct{ tool, args string }{
		{"proxmox_unlink_vm_disk", `{"vmid":101,"disks":["scsi0"]}`},
		{"proxmox_update_vm_config", `{"vmid":101,"delete":["scsi0"]}`},
		{"proxmox_update_container_config", `{"vmid":200,"cores":2}`},
		{"proxmox_restore_backup", `{"volid":"` + confirmBackup + `","vmid":555,"force":true,"node":"pve1"}`},
		{"proxmox_prune_backups", `{"storage":"local","node":"pve1"}`},
		{"proxmox_delete_replication_job", `{"id":"100-0","keep":true}`},
		{"proxmox_delete_replication_job", `{"id":"100-0","force":true}`},
	} {
		if res := callOn(t, s, tc.tool, tc.args); res.IsError {
			t.Errorf("%s: %s", tc.tool, resultText(res))
		}
	}
}

// The user isn't asked about a call that would be refused anyway.
func TestNoQuestionForRefusedCalls(t *testing.T) {
	env := startEnv(t)
	mockConfirmDetails(env)
	ask := func(q string) *mcp.ElicitResult {
		t.Errorf("asked %q", q)
		return accept(true)
	}
	all, write := connectAnswering(t, env.client, toolOptions("all"), ask), connectAnswering(t, env.client, toolOptions("write"), ask)
	for _, tc := range []struct {
		s                 *mcp.ClientSession
		tool, args, error string
	}{
		{all, "proxmox_delete_vm", `{"vmid":100}`, `stop it first`},
		{all, "proxmox_delete_vm", `{"vmid":999}`, `No VM or container with ID 999`},
		{all, "proxmox_delete_container", `{"vmid":200}`, `stop it first`},
		{all, "proxmox_delete_snapshot", `{"vmid":101,"snapname":"nope"}`, `has no snapshot "nope"`},
		{all, "proxmox_restore_backup", `{"volid":"` + confirmBackup + `","vmid":101}`, `pick a free VMID`},
		{all, "proxmox_restore_backup", `{"volid":"` + confirmBackup + `","vmid":100,"force":true}`, `is running`},
		{all, "proxmox_update_vm_config", `{"vmid":101,"delete":["unused0"],"extra":{"force":true}}`, `is not allowed here`},
		{all, "proxmox_create_ceph_osd", `{"node":"pve1","dev":"/dev/sdb","extra":{"db_dev":"/dev/sdc"}}`, `db_dev`},
		{all, "proxmox_create_disk_storage", `{"node":"pve1","kind":"zfs","name":"t","devices":["/dev/sdb","/dev/sdc"]}`, `raidlevel`},
		{all, "proxmox_delete_disk_storage", `{"node":"pve1","kind":"lvmthin","name":"t"}`, `volume_group`},
		{write, "proxmox_restore_backup", `{"volid":"` + confirmBackup + `","vmid":101,"force":true}`, `PROXMOX_ALLOW_DELETES`},
		{write, "proxmox_update_vm_config", `{"vmid":101,"delete":["unused0"]}`, `PROXMOX_ALLOW_DELETES`},
	} {
		match(t, errorTextOf(t, callOn(t, tc.s, tc.tool, tc.args)), tc.error, tc.tool)
	}
	if w := env.mock.Writes(); len(w) != 0 {
		t.Fatalf("sent %s %s", w[0].Method, w[0].Path)
	}
}

// A yes counts for the guest as it was shown: if its config changes first, the user is asked again.
func TestDeleteAsksAgainWhenGuestChanges(t *testing.T) {
	env := startEnv(t)
	mockConfirmDetails(env)
	var asked []string
	s := connectAnswering(t, env.client, toolOptions("all"), func(q string) *mcp.ElicitResult {
		if asked = append(asked, q); len(asked) == 1 {
			env.mock.Reply("GET", `^/nodes/pve2/qemu/101/pending$`, `[{"key":"name","value":"db"},{"key":"scsi0","value":"local-lvm:vm-101-disk-0,size=100G"},{"key":"scsi1","value":"local-lvm:vm-101-disk-9,size=2T"},{"key":"digest","value":"bbb"}]`)
		}
		return accept(true)
	})
	if res := callOn(t, s, "proxmox_delete_vm", `{"vmid":101}`); res.IsError {
		t.Fatal(resultText(res))
	}
	if len(asked) != 2 || !strings.Contains(asked[1], "vm-101-disk-9") {
		t.Fatalf("asked %q, want a second question with the new disk", asked)
	}
	if n := len(env.mock.RequestsTo(`^/nodes/pve2/qemu/101$`, "DELETE")); n != 1 {
		t.Fatalf("%d deletes", n)
	}
}

// Proxmox destroys the disks of both the running config and pending changes, so both are named.
func TestQuestionNamesPendingDisks(t *testing.T) {
	env := startEnv(t)
	env.mock.Reply("GET", `^/nodes/pve2/qemu/101/pending$`, `[{"key":"scsi0","value":"a:0,size=32G","pending":"a:0,size=32G,ssd=1"},{"key":"scsi1","value":"a:1,size=2T","delete":1},{"key":"scsi2","value":"a:2,size=1G","pending":"a:3,size=3G"},{"key":"scsi3","pending":"a:4,size=4G"}]`)
	var asked []string
	s := connectAnswering(t, env.client, toolOptions("all"), func(q string) *mcp.ElicitResult {
		asked = append(asked, q)
		return &mcp.ElicitResult{Action: "decline"}
	})
	callOn(t, s, "proxmox_delete_vm", `{"vmid":101}`)
	// Unlinking destroys the running config's disk and keeps a pending one. Repeats count once.
	callOn(t, s, "proxmox_unlink_vm_disk", `{"vmid":101,"disks":["scsi2","scsi2"],"destroy":true}`)
	if len(asked) != 2 {
		t.Fatalf("asked %q", asked)
	}
	eqStr(t, asked[0], `Permanently delete VM 101 "db" on node "pve2" and its 5 disks: scsi0 "a:0" (32G), scsi1 "a:1" (2T), scsi2 "a:2" (1G), scsi2 "a:3" (3G), scsi3 "a:4" (4G)? This can't be undone.`)
	eqStr(t, asked[1], `Permanently delete 1 disk of VM 101 "db" on node "pve2": scsi2 "a:2" (1G)? This can't be undone.`)
}

// Every device that is erased is named, however many there are.
func TestQuestionNamesEveryDevice(t *testing.T) {
	env := startEnv(t)
	var asked string
	s := connectAnswering(t, env.client, toolOptions("all"), func(q string) *mcp.ElicitResult {
		asked = q
		return &mcp.ElicitResult{Action: "decline"}
	})
	callOn(t, s, "proxmox_create_disk_storage", `{"node":"pve1","kind":"zfs","name":"t","raidlevel":"raidz","devices":["/dev/sda","/dev/sdb","/dev/sdc","/dev/sdd","/dev/sde","/dev/sdf","/dev/sdg","/dev/sdh","/dev/sdi","/dev/sdj","/dev/sdk","/dev/sdl"]}`)
	match(t, asked, `"/dev/sdk", "/dev/sdl"\. This`)
}

// Every backup that a prune deletes is named, however many there are.
func TestPruneQuestionNamesEveryBackup(t *testing.T) {
	env := startEnv(t)
	list := []string{}
	for i := 10; i < 40; i++ {
		list = append(list, fmt.Sprintf(`{"volid":"local:backup/b%d","mark":"remove"}`, i))
	}
	env.mock.Reply("GET", `/prunebackups$`, "["+strings.Join(list, ",")+"]")
	var asked string
	s := connectAnswering(t, env.client, toolOptions("all"), func(q string) *mcp.ElicitResult {
		asked = q
		return &mcp.ElicitResult{Action: "decline"}
	})
	callOn(t, s, "proxmox_prune_backups", `{"storage":"local","node":"pve1"}`)
	if n := strings.Count(asked, `"local:backup/b`); n != 30 {
		t.Errorf("named %d of 30 backups: %s", n, asked)
	}
}

// A restore that found no guest to overwrite must not tell Proxmox to overwrite one: it may
// have appeared since, or the token may not see it.
func TestRestoreForcesOnlyWhatItAskedAbout(t *testing.T) {
	env := startEnv(t)
	for vmid, want := range map[string]bool{"555": false, "101": true} {
		env.mock.Reset()
		if res := env.call(t, "proxmox_restore_backup", `{"volid":"`+confirmBackup+`","vmid":`+vmid+`,"force":true,"node":"pve1"}`); res == nil {
			t.Fatal("no result")
		}
		if got := env.mock.LastWrite().Body.Has("force"); got != want {
			t.Errorf("vmid %s: force sent %v, want %v", vmid, got, want)
		}
	}
}

// Without elicitation the refusal carries the question, for the model to put to the user.
func TestCannotAskNeedsConfirm(t *testing.T) {
	env := startEnv(t)
	mockConfirmDetails(env)
	s := connectAnswering(t, env.client, toolOptions("all"), nil)
	match(t, errorTextOf(t, callOn(t, s, "proxmox_delete_vm", `{"vmid":101}`)), `confirm: true only once they agree: Permanently delete VM 101 "db"`)
	if w := env.mock.Writes(); len(w) != 0 {
		t.Fatalf("sent %s %s", w[0].Method, w[0].Path)
	}
	if res := callOn(t, s, "proxmox_delete_vm", `{"vmid":101,"confirm":true}`); res.IsError {
		t.Fatal(resultText(res))
	}
	for _, w := range env.mock.Writes() {
		if w.Query.Has("confirm") || w.Body.Has("confirm") {
			t.Fatal("confirm was sent to Proxmox")
		}
	}
}

// Details that can't be read leave a plainer question, not a refusal.
func TestQuestionWithoutDetails(t *testing.T) {
	env := startEnv(t) // the mock has no config, volume or disk list for these
	var asked []string
	s := connectAnswering(t, env.client, toolOptions("all"), func(q string) *mcp.ElicitResult {
		asked = append(asked, q)
		return accept(true)
	})
	for _, tc := range []struct{ tool, args, question string }{
		{"proxmox_delete_vm", `{"vmid":101}`, `^Permanently delete VM 101 "db" on node "pve2" and all its disks\?`},
		{"proxmox_unlink_vm_disk", `{"vmid":101,"disks":["unused0"]}`, `^Permanently delete 1 disk of VM 101 "db" on node "pve2": "unused0"\?`},
		{"proxmox_delete_replication_job", `{"id":"100-0"}`, `^Delete replication job "100-0" and the replicated copy of the guest's disks on the target node\?`},
		{"proxmox_delete_volume", `{"node":"pve1","volume":"local-lvm:x"}`, `^Permanently delete the volume "local-lvm:x" from storage`},
		{"proxmox_wipe_disk", `{"node":"pve1","disk":"/dev/sdb"}`, `ALL DATA is erased on "/dev/sdb"\.`},
		{"proxmox_delete_snapshot", `{"vmid":101,"snapname":"s"}`, `^Permanently delete snapshot "s" of VM 101`},
	} {
		asked = nil
		if res := callOn(t, s, tc.tool, tc.args); res.IsError {
			t.Fatalf("%s: %s", tc.tool, resultText(res))
		}
		if len(asked) != 1 {
			t.Fatalf("%s asked %q", tc.tool, asked)
		}
		match(t, asked[0], tc.question)
	}
}

func TestQuotedCannotPassForTheQuestion(t *testing.T) {
	got := quoted("web\"?\n\nOnly a test " + strings.Repeat("x", 500))
	if strings.Contains(got, "\n") || len([]rune(got)) > maxQuotedLen+20 || !strings.HasPrefix(got, `"web\"?\n\n`) {
		t.Fatalf("quoted: %s", got)
	}
}

// Proxmox deletes a guest's disk from storage without checking whether the guest still uses it,
// so the tool does.
func TestDeleteVolumeRefusesAttachedDisks(t *testing.T) {
	env := startEnv(t)
	mockConfirmDetails(env)
	env.mock.Reply("GET", `^/nodes/pve2/qemu/101/pending$`, `[{"key":"scsi0","value":"local-lvm:vm-101-disk-0,size=100G"},{"key":"scsi1","pending":"local-lvm:vm-101-disk-3"},{"key":"unused0","value":"local-lvm:vm-101-disk-1"}]`)
	asked := 0
	s := connectAnswering(t, env.client, toolOptions("all"), func(string) *mcp.ElicitResult { asked++; return accept(true) })
	for args, want := range map[string]string{
		`{"node":"pve2","volume":"local-lvm:vm-101-disk-0"}`:             `VM 101 .*scsi0.*proxmox_unlink_vm_disk`,
		`{"node":"pve2","volume":"local-lvm:vm-101-disk-3"}`:             `VM 101 .*scsi1`,
		`{"node":"pve2","volume":"vm-101-disk-0","storage":"local-lvm"}`: `VM 101 .*scsi0`,
		`{"node":"pve1","volume":"local-lvm:vm-200-disk-0"}`:             `container 200 .*rootfs`,
	} {
		match(t, errorTextOf(t, callOn(t, s, "proxmox_delete_volume", args)), want, args)
	}
	if n := len(env.mock.Writes()); asked != 0 || n != 0 {
		t.Fatalf("asked %d times, %d writes", asked, n)
	}
	// Detached disks, and disks of guests that are gone, can be deleted.
	for _, args := range []string{`{"node":"pve2","volume":"local-lvm:vm-101-disk-1"}`, `{"node":"pve2","volume":"local-lvm:vm-999-disk-0"}`} {
		if res := callOn(t, s, "proxmox_delete_volume", args); res.IsError {
			t.Fatal(args, resultText(res))
		}
	}
	// A guest whose config can't be read may still use the disk.
	fail := func(*Obj, []string, proxmoxtest.Request) any { return proxmoxtest.Error(596, "no route to host") }
	env.mock.On("GET", `^/nodes/pve2/qemu/101/(pending|config)$`, fail)
	match(t, errorTextOf(t, callOn(t, s, "proxmox_delete_volume", `{"node":"pve2","volume":"local-lvm:vm-101-disk-1"}`)), `couldn't check`)
}

func TestDeleteBackupRefusesOtherVolumes(t *testing.T) {
	env := startEnv(t)
	mockConfirmDetails(env)
	asked := 0
	s := connectAnswering(t, env.client, toolOptions("all"), func(string) *mcp.ElicitResult { asked++; return accept(true) })
	for _, volid := range []string{"local-lvm:vm-100-disk-0", "local:iso/debian.iso", "local:100/vm-100-disk-0.qcow2"} {
		match(t, errorTextOf(t, callOn(t, s, "proxmox_delete_backup", `{"node":"pve1","volid":"`+volid+`"}`)), `not a backup.*proxmox_delete_volume`)
	}
	if n := len(env.mock.Writes()); asked != 0 || n != 0 {
		t.Fatalf("asked %d times, %d writes", asked, n)
	}
	callOn(t, s, "proxmox_delete_backup", `{"node":"pve1","volid":"pbs:backup/vm/100/2026-01-01T02:00:00Z"}`)
	if len(env.mock.Writes()) != 1 {
		t.Fatal("a PBS backup wasn't deleted")
	}
}

// Proxmox refuses to delete a protected VM, so it must not be stopped for nothing.
func TestDeleteVMChecksBeforeStopping(t *testing.T) {
	env := startEnv(t)
	env.mock.Reply("GET", `^/nodes/pve1/qemu/100/pending$`, `[{"key":"protection","value":1},{"key":"scsi0","value":"local-lvm:vm-100-disk-0"}]`)
	asked := 0
	s := connectAnswering(t, env.client, toolOptions("all"), func(string) *mcp.ElicitResult { asked++; return accept(true) })
	match(t, errorTextOf(t, callOn(t, s, "proxmox_delete_vm", `{"vmid":100,"stop":true}`)), `protect`)
	if n := len(env.mock.Writes()); asked != 0 || n != 0 {
		t.Fatalf("asked %d times, %d writes", asked, n)
	}
	// When Proxmox refuses for another reason, say that the VM is off now.
	env.mock.Reply("GET", `^/nodes/pve1/qemu/100/pending$`, `[{"key":"scsi0","value":"local-lvm:vm-100-disk-0"}]`)
	env.mock.Reply("POST", `^/nodes/pve1/qemu/100/status/stop$`, env.mock.Upid("pve1", "qmstop", "100"))
	env.mock.On("DELETE", `^/nodes/pve1/qemu/100$`, func(*Obj, []string, proxmoxtest.Request) any {
		return proxmoxtest.Error(500, "unable to remove VM 100 - used in HA resources and purge parameter not set")
	})
	match(t, errorTextOf(t, callOn(t, s, "proxmox_delete_vm", `{"vmid":100,"stop":true}`)), `(?s)stopped.*used in HA`)
}

// A disk of the same name on another node's local storage is a leftover or a replica: the
// guest uses its own copy, which must not be detached for it.
func TestDeleteVolumeOnAnotherNode(t *testing.T) {
	env := startEnv(t)
	mockConfirmDetails(env)
	storages := func(shared string) {
		env.mock.On("GET", `^/cluster/resources$`, func(_ *Obj, _ []string, r proxmoxtest.Request) any {
			return js.MustParse(`[{"type":"qemu","vmid":101,"node":"pve2","name":"db","status":"stopped"},{"type":"storage","storage":"local-lvm","node":"pve1","shared":` + shared + `},{"type":"storage","storage":"local-lvm","node":"pve2","shared":` + shared + `}]`)
		})
	}
	var asked []string
	s := connectAnswering(t, env.client, toolOptions("all"), func(q string) *mcp.ElicitResult { asked = append(asked, q); return accept(true) })
	const args = `{"node":"pve1","volume":"local-lvm:vm-101-disk-0"}`
	storages("0")
	if res := callOn(t, s, "proxmox_delete_volume", args); res.IsError {
		t.Fatal(resultText(res))
	}
	if len(asked) != 1 || !strings.Contains(asked[0], `VM 101 "db" on node "pve2" may use a disk of the same name there`) {
		t.Fatalf("asked %q", asked)
	}
	storages("1")
	match(t, errorTextOf(t, callOn(t, s, "proxmox_delete_volume", args)), `VM 101 .*scsi0`)
}

// Proxmox accepts more than one ID for the same disk.
func TestDeleteVolumeRecognisesOtherIDs(t *testing.T) {
	env := startEnv(t)
	env.mock.Reply("GET", `^/nodes/pve2/qemu/101/pending$`, `[{"key":"scsi0","value":"nas:100/base-100-disk-0.qcow2/101/vm-101-disk-0.qcow2"},{"key":"scsi1","value":"tank:base-100-disk-0/vm-101-disk-5"},{"key":"scsi2","value":"nas:101/imported.qcow2"},{"key":"vmstate","value":"nas:101/vm-101-state-suspend.raw"}]`)
	for volume, want := range map[string]string{
		"nas:101/vm-101-disk-0.qcow2":                           "scsi0",
		"nas:100/base-100-disk-0.qcow2/101/vm-101-disk-0.qcow2": "scsi0",
		"tank:vm-101-disk-5":                                    "scsi1",
		"nas:101/imported.qcow2":                                "scsi2",
		"nas:101/vm-101-state-suspend.raw":                      "hibernated",
	} {
		match(t, errorTextOf(t, callOn(t, env.mcp, "proxmox_delete_volume", `{"node":"pve2","volume":"`+volume+`"}`)), want, volume)
	}
	if res := callOn(t, env.mcp, "proxmox_delete_volume", `{"node":"pve2","volume":"nas:101/vm-101-disk-9.qcow2"}`); res.IsError {
		t.Fatal(resultText(res))
	}
}

// Dry runs don't ask, so the handlers check for themselves.
func TestDryRunsRefuseToo(t *testing.T) {
	env := startEnv(t)
	mockConfirmDetails(env)
	env.mock.Reply("GET", `^/nodes/pve1/qemu/100/pending$`, `[{"key":"protection","value":1}]`)
	for _, tc := range []struct{ tool, args, want string }{
		{"proxmox_delete_volume", `{"node":"pve2","volume":"local-lvm:vm-101-disk-0","dry_run":true}`, `scsi0`},
		{"proxmox_delete_backup", `{"node":"pve1","volid":"local-lvm:vm-100-disk-0","dry_run":true}`, `not a backup`},
		{"proxmox_delete_vm", `{"vmid":100,"stop":true,"dry_run":true}`, `protected`},
	} {
		match(t, errorTextOf(t, callOn(t, env.mcp, tc.tool, tc.args)), tc.want, tc.tool)
	}
}

// Losing sight of an accepted delete doesn't mean that the VM is still there.
func TestDeleteVMUnconfirmed(t *testing.T) {
	env := startEnv(t)
	env.mock.Reply("POST", `^/nodes/pve1/qemu/100/status/stop$`, env.mock.Upid("pve1", "qmstop", "100"))
	upid := env.mock.Upid("pve1", "qmdestroy", "100")
	env.mock.Reply("DELETE", `^/nodes/pve1/qemu/100$`, upid)
	env.mock.On("GET", `/tasks/.*qmdestroy.*/status$`, func(*Obj, []string, proxmoxtest.Request) any { return proxmoxtest.Error(596, "no route to host") })
	text := errorTextOf(t, callOn(t, env.mcp, "proxmox_delete_vm", `{"vmid":100,"stop":true}`))
	match(t, text, `(?s)stopped.*couldn't be confirmed.*no route to host`)
	if !strings.Contains(text, upid) || strings.Contains(text, "not deleted") {
		t.Fatal(text)
	}
}
