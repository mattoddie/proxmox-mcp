package tools

// The questions the tools that destroy data ask (see confirm.go), and the live details that
// go in them. Details are best effort: when one can't be read, the question names the thing
// without them rather than blocking the change.

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/mattoddie/proxmox-mcp/internal/js"
	"github.com/mattoddie/proxmox-mcp/internal/proxmox"
)

const cannotUndo = " This can't be undone."

// maxQuotedLen is how many characters of a name or volume ID a question shows, and
// maxListed how many items of a list.
const (
	maxQuotedLen = 150
	maxListed    = 10
)

// quoted is v in quotes, with line breaks escaped and cut short: the model can set names, so
// one must not pass for the question's own words or push the rest out of sight.
func quoted(v any) string {
	s := js.Str(v)
	if r := []rune(s); len(r) > maxQuotedLen {
		s = string(r[:maxQuotedLen]) + "…"
	}
	return fmt.Sprintf("%q", s)
}

// listed joins the first few items: "a, b and 3 more".
func listed(items []string) string {
	if extra := len(items) - maxListed; extra > 0 {
		return strings.Join(items[:maxListed], ", ") + fmt.Sprintf(" and %d more", extra)
	}
	return strings.Join(items, ", ")
}

// plural is "1 disk" or "2 disks".
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// guestLabel names a guest: VM 100 "web" on node "pve1".
func guestLabel(g proxmox.GuestRef) string {
	kind := "container"
	if g.Type == "qemu" {
		kind = "VM"
	}
	label := kind + " " + js.NumStr(g.VMID)
	if js.Truthy(g.Name) {
		label += " " + quoted(g.Name)
	}
	return label + " on node " + quoted(g.Node)
}

// guestConfig reads a guest's config for a question, or nil: each key with its running value
// and any pending change, because destroying a guest destroys the disks of both. It holds only
// settings, and a digest of them, so it's the same until someone changes the guest. Keyed by
// name, because Proxmox lists the entries in a different order each time.
func (c *Context) guestConfig(ctx context.Context, g proxmox.GuestRef) *Obj {
	entries, err := c.Client.GetList(ctx, c.Client.GuestPath(g)+"/pending", nil)
	if err != nil || len(entries) == 0 {
		return nil
	}
	config := js.NewObj()
	for _, e := range entries {
		config.Set(js.Str(e.Get("key")), e)
	}
	return config
}

var (
	guestVolumeKeyRe = regexp.MustCompile(`^(ide|sata|scsi|virtio|efidisk|tpmstate|unused|mp)\d+$|^rootfs$`)
	volumeSizeRe     = regexp.MustCompile(`(?:^|,)size=(\d+(?:\.\d+)?[KMGT]?)(?:,|$)`)
)

// guestVolume reads one disk setting of a guest: the volume, and a description such as
// scsi0 "local-lvm:vm-100-disk-0" (32G). Both are "" for what isn't the guest's own volume:
// ISOs, passed-through devices, bind mounts.
func guestVolume(key string, setting any) (volume, text string) {
	volume, options, _ := strings.Cut(js.Str(setting), ",")
	volume = strings.TrimPrefix(strings.TrimPrefix(volume, "file="), "volume=")
	if !guestVolumeKeyRe.MatchString(key) || !strings.Contains(volume, ":") || strings.HasPrefix(volume, "/") ||
		(strings.Contains(options, "media=cdrom") && !strings.Contains(volume, "cloudinit")) {
		return "", ""
	}
	text = key + " " + quoted(volume)
	if size := volumeSizeRe.FindStringSubmatch(options); size != nil {
		text += " (" + size[1] + ")"
	}
	return volume, text
}

// andItsDisks is ` and its 2 disks: scsi0 "…" (32G), …`, or " and all its disks" when the
// config couldn't be read. It names every disk, however many there are.
func andItsDisks(config *Obj) string {
	if config == nil {
		return " and all its disks"
	}
	keys := config.Keys()
	sort.Strings(keys)
	seen := map[string]bool{}
	var disks []string
	for _, k := range keys {
		for _, setting := range []any{config.ObjAt(k).Get("value"), config.ObjAt(k).Get("pending")} {
			// A pending change of a disk's options names the same volume again.
			if volume, text := guestVolume(k, setting); text != "" && !seen[volume] {
				seen[volume] = true
				disks = append(disks, text)
			}
		}
	}
	if len(disks) == 0 {
		return ", which has no disks"
	}
	return " and its " + plural(len(disks), "disk") + ": " + strings.Join(disks, ", ")
}

// deleteGuestQuestion asks to destroy a guest and its disks.
func (c *Context) deleteGuestQuestion(ctx context.Context, g proxmox.GuestRef, a *Obj) question {
	config := c.guestConfig(ctx, g)
	text := "Permanently delete " + guestLabel(g) + andItsDisks(config) + "?"
	if g.Status == "running" {
		text += " It's running now and will be stopped."
	}
	if a.Truthy("destroy_unreferenced_disks") {
		text += " Any other disks with this VMID are deleted too."
	}
	if a.Truthy("purge") {
		text += " It's also removed from backup jobs, replication jobs and HA."
	}
	return question{text + cannotUndo, config}
}

// guestDisksQuestion asks to destroy some of a guest's disks, by config key.
func (c *Context) guestDisksQuestion(ctx context.Context, g proxmox.GuestRef, keys []string) question {
	config := c.guestConfig(ctx, g)
	seen := map[string]bool{}
	var disks []string
	for _, k := range keys {
		if seen[k] {
			continue
		}
		seen[k] = true
		text := quoted(k)
		if config != nil && config.Has(k) {
			// Proxmox destroys the running config's volume, and keeps a pending one as unusedN.
			entry := config.ObjAt(k)
			if _, disk := guestVolume(k, or(entry.Get("value"), entry.Get("pending"))); disk != "" {
				text = disk
			}
		}
		disks = append(disks, text)
	}
	return question{"Permanently delete " + plural(len(disks), "disk") + " of " + guestLabel(g) + ": " + strings.Join(disks, ", ") + "?" + cannotUndo, config}
}

// unusedVolumesQuestion asks when a config update's `delete` list has unusedN entries, whose
// volumes Proxmox destroys. Any other key only detaches, so it isn't asked about.
func (c *Context) unusedVolumesQuestion(ctx context.Context, a *Obj, resolve func(context.Context, *Obj) (proxmox.GuestRef, error)) (question, error) {
	var unused []string
	for _, k := range configKeys(a.Get("delete")) {
		if unusedKeyRe.MatchString(k) {
			unused = append(unused, k)
		}
	}
	if len(unused) == 0 || !c.AllowDeletes { // without deletes the handler refuses
		return question{}, nil
	}
	g, err := resolve(ctx, a)
	if err != nil {
		return question{}, err
	}
	return c.guestDisksQuestion(ctx, g, unused), nil
}

// snapshotQuestion describes a snapshot of a guest, with when it was taken: ask makes the
// question's text from it.
func (c *Context) snapshotQuestion(ctx context.Context, g proxmox.GuestRef, name string, ask func(snapshot string) string) (question, error) {
	label := "snapshot " + quoted(name)
	list, err := c.Client.GetList(ctx, c.Client.GuestPath(g)+"/snapshot", nil)
	if err != nil {
		return question{ask(label), nil}, nil
	}
	for _, s := range list {
		if s.Get("name") == name {
			if taken := minuteUTC(s.Get("snaptime")); taken != "" {
				label += " (taken " + taken + ")"
			}
			return question{ask(label), s}, nil
		}
	}
	return question{}, fmt.Errorf("%s has no snapshot %s (see proxmox_list_snapshots)", guestLabel(g), quoted(name))
}

// minuteUTC is an epoch time as "2026-12-01 10:00 UTC", or "".
func minuteUTC(epoch any) string {
	iso, isTime := proxmox.IsoTime(epoch).(string)
	if !isTime || len(iso) < 16 {
		return ""
	}
	return strings.Replace(iso[:16], "T", " ", 1) + " UTC"
}

// deleteVolumeQuestion asks to delete a volume (a backup, disk image, ISO…) from storage.
func (c *Context) deleteVolumeQuestion(ctx context.Context, kind, node, storage string, volume any) question {
	var record *Obj
	size := ""
	if v, err := c.Client.GetObj(ctx, "/nodes/"+enc(node)+"/storage/"+enc(storage)+"/content/"+enc(volume), nil); err == nil && v != nil {
		// Not `used`, which grows while a thin disk is in use.
		record = js.O("size", v.Get("size"), "format", v.Get("format"), "notes", v.Get("notes"))
		if s, isText := proxmox.FormatBytes(v.Get("size")).(string); isText {
			size = " (" + s + ")"
		}
	}
	return question{"Permanently delete the " + kind + " " + quoted(volume) + size + " from storage " + quoted(storage) + " on node " + quoted(node) + "?" + cannotUndo, record}
}

// describeDevices names block devices of a node with what identifies them (model, serial,
// size, current use), every one of them, and returns those details as the question's record.
func (c *Context) describeDevices(ctx context.Context, node string, devices []string) (string, any) {
	disks, _ := c.Client.GetList(ctx, "/nodes/"+enc(node)+"/disks/list", js.O("include-partitions", true, "skipsmart", true))
	texts := make([]string, len(devices))
	records := []any{}
	for i, dev := range devices {
		texts[i] = quoted(dev)
		for _, d := range disks {
			if d.Get("devpath") != dev && d.Get("by_id_link") != dev {
				continue
			}
			var details []string
			if d.Truthy("model") {
				details = append(details, quoted(d.Get("model")))
			}
			if d.Truthy("serial") {
				details = append(details, "serial "+quoted(d.Get("serial")))
			}
			if s, isText := proxmox.FormatBytes(d.Get("size")).(string); isText {
				details = append(details, s)
			}
			if d.Truthy("used") {
				details = append(details, "in use: "+quoted(d.Get("used")))
			}
			if len(details) > 0 {
				texts[i] += " (" + strings.Join(details, ", ") + ")"
			}
			records = append(records, js.O("devpath", d.Get("devpath"), "model", d.Get("model"), "serial", d.Get("serial"), "size", d.Get("size"), "used", d.Get("used")))
			break
		}
	}
	return strings.Join(texts, ", "), records
}

// eraseDevicesQuestion asks to do something that erases block devices.
func (c *Context) eraseDevicesQuestion(ctx context.Context, action, node string, devices []string) question {
	text, record := c.describeDevices(ctx, node, devices)
	return question{action + " on node " + quoted(node) + "? ALL DATA is erased on " + text + "." + cannotUndo, record}
}
