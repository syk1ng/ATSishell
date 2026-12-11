package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// atsiSample is a manifest with two companies, one device without a
// port, user or note.
const atsiSample = `{
  "version": 1,
  "companies": [
    {"name": "大连瑞昇达", "hosts": [
      {"name": "1 号机", "host": "192.168.1.11", "port": 22, "user": "syk", "note": "line 1"},
      {"name": "2 号机", "host": "192.168.1.12", "port": 2222}
    ]},
    {"name": "Acme", "hosts": [
      {"name": "gate", "host": "gw.acme.example", "pid": "AT_0000_ACE1"}
    ]}
  ]
}`

// A manifest parses with its defaults: port 22 when missing, trimmed
// names, and companies of the same name joined.
func TestParseATSiManifest(t *testing.T) {
	m, err := ParseATSiManifest([]byte(atsiSample))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Companies) != 2 || m.Companies[0].Name != "大连瑞昇达" || len(m.Companies[0].Hosts) != 2 {
		t.Fatalf("companies %+v", m.Companies)
	}
	gate := m.Companies[1].Hosts[0]
	if gate.Port != 22 || gate.User != "" || gate.Note != "" {
		t.Fatalf("defaults %+v", gate)
	}
	if p := m.Companies[0].Hosts[1].Port; p != 2222 {
		t.Fatalf("port %d", p)
	}

	joined, err := ParseATSiManifest([]byte(`{"version":1,"companies":[
		{"name":" A ","hosts":[{"name":"x","host":"10.0.0.1"}]},
		{"name":"A","hosts":[{"name":" y ","host":" 10.0.0.2 "}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(joined.Companies) != 1 || len(joined.Companies[0].Hosts) != 2 || joined.Companies[0].Hosts[1] != (ATSiDevice{Name: "y", Host: "10.0.0.2", Port: 22}) {
		t.Fatalf("joined %+v", joined.Companies)
	}

	empty, err := ParseATSiManifest([]byte(`{"version":1,"devices":[]}`))
	if err != nil || len(empty.Companies) != 0 {
		t.Fatalf("empty %+v, %v", empty, err)
	}
}

// The flat list of the PM platform's devices groups by customer, else the
// customer in the remark, else 未分配; a PID listed twice is the entry
// online; the PID names a device without a name, and is its identity.
func TestParseATSiDevices(t *testing.T) {
	m, err := ParseATSiManifest([]byte(`{"version": 1,
	  "companies": [{"name": "大连瑞昇达", "hosts": [{"name": "1 号机", "host": "192.168.1.11"}]}],
	  "devices": [
	    {"pid": "AT_3590_040B", "customer": "", "name": "", "host": "203.0.113.5", "port": 50022, "user": "syk",
	     "online": false, "remark": "AT_3590_040B-湖南合创"},
	    {"pid": "at_3590_040b", "host": "203.0.113.5", "port": 50023, "online": true, "remark": "AT_3590_040B-湖南合创"},
	    {"pid": "AT_3570_0406", "customer": "大连瑞昇达", "name": "炉前", "host": "203.0.113.5", "port": 50030, "online": false},
	    {"remark": "AT_1111_2222", "proxyHost": "203.0.113.6", "proxyPort": 50040},
	    {"pid": "AT_9999_0000", "host": "203.0.113.5", "port": 50050, "enabled": false}
	  ]}`))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, co := range m.Companies {
		for _, d := range co.Hosts {
			online := "?"
			if d.Online != nil {
				online = fmt.Sprint(*d.Online)
			}
			got = append(got, fmt.Sprintf("%s/%s %s %s:%d %s", co.Name, d.Name, d.PID, d.Host, d.Port, online))
		}
	}
	want := []string{
		"大连瑞昇达/1 号机  192.168.1.11:22 ?",
		"大连瑞昇达/炉前 AT_3570_0406 203.0.113.5:50030 false",
		"湖南合创/AT_3590_040B AT_3590_040B 203.0.113.5:50023 true",
		ATSiUnassigned + "/AT_1111_2222 AT_1111_2222 203.0.113.6:50040 ?",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("devices\n%q\nwant\n%q", got, want)
	}
	if len(m.Devices) != 0 {
		t.Fatalf("devices left %+v", m.Devices)
	}

	// Two tunnels of one PID, neither online: the first.
	m, err = ParseATSiManifest([]byte(`{"version":1,"devices":[
		{"pid":"AT_3590_040B","host":"h","port":1},{"pid":"AT_3590_040B","host":"h","port":2}]}`))
	if err != nil || m.Companies[0].Hosts[0].Port != 1 || len(m.Companies[0].Hosts) != 1 {
		t.Fatalf("%+v, %v", m, err)
	}
}

// A device with a PID keeps its ID as it moves to another customer or
// tunnel, so its sessions and saved password stay; one without keeps it
// by its company, address and port, and devices behind one NPS server,
// which share its address, have IDs of their own.
func TestATSiHostID(t *testing.T) {
	a := ATSiHostID("湖南合创", ATSiDevice{PID: "AT_3590_040B", Host: "203.0.113.5", Port: 50022})
	b := ATSiHostID(ATSiUnassigned, ATSiDevice{PID: "at_3590_040b", Host: "203.0.113.9", Port: 50099})
	if a != b || !IsATSiHost(a) {
		t.Fatalf("%q != %q", a, b)
	}
	if hostID("A", "203.0.113.5", 50022) == hostID("A", "203.0.113.5", 50023) {
		t.Fatal("two ports, one ID")
	}
	if hostID("A", "Gw.Example", 0) != hostID("A", "gw.example", 22) {
		t.Fatal("case or default port changes the ID")
	}
}

// What is not a valid manifest is an error, never a partial one.
func TestParseATSiManifestErrors(t *testing.T) {
	for name, data := range map[string]string{
		"not JSON":        `{"version": 1, "companies": [`,
		"empty":           ``,
		"HTML":            `<html>502 Bad Gateway</html>`,
		"trailing data":   `{"version":1,"companies":[]} {"version":1}`,
		"no version":      `{"companies":[]}`,
		"newer version":   `{"version":2,"companies":[]}`,
		"company name":    `{"version":1,"companies":[{"name":"  ","hosts":[]}]}`,
		"host name":       `{"version":1,"companies":[{"name":"A","hosts":[{"host":"10.0.0.1"}]}]}`,
		"host address":    `{"version":1,"companies":[{"name":"A","hosts":[{"name":"x","host":""}]}]}`,
		"port too large":  `{"version":1,"companies":[{"name":"A","hosts":[{"name":"x","host":"h","port":70000}]}]}`,
		"negative port":   `{"version":1,"companies":[{"name":"A","hosts":[{"name":"x","host":"h","port":-1}]}]}`,
		"port as text":    `{"version":1,"companies":[{"name":"A","hosts":[{"name":"x","host":"h","port":"22"}]}]}`,
		"duplicate host":  `{"version":1,"companies":[{"name":"A","hosts":[{"name":"x","host":"h"},{"name":"y","host":"H","port":22}]}]}`,
		"devices type":    `{"version":1,"devices":{"pid":"AT_3590_040B"}}`,
		"no lists":        `{"version":1}`,
		"null lists":      `{"version":1,"companies":null,"devices":null}`,
		"lists renamed":   `{"version":1,"company":[],"device":[]}`,
		"company control": `{"version":1,"companies":[{"name":"A\u0000B","hosts":[]}]}`,
		"id control":      `{"version":1,"companies":[{"name":"A","hosts":[{"name":"x","host":"h","id":"a\u000022"}]}]}`,
		"id empty":        `{"version":1,"companies":[{"name":"A","hosts":[{"name":"x","host":"h","id":"  "}]}]}`,
		"id object":       `{"version":1,"companies":[{"name":"A","hosts":[{"name":"x","host":"h","id":{}}]}]}`,
	} {
		if m, err := ParseATSiManifest([]byte(data)); err == nil {
			t.Errorf("%s: parsed %+v", name, m)
		}
	}
}

// hostID is what the ID of the host of the company's device at
// host:port, one without a PID, starts with (ATSiHostID).
func hostID(company, host string, port int) string {
	return ATSiHostID(company, ATSiDevice{Host: host, Port: port})
}

// hostOf is the host, not deleted, of the company's device at host:port,
// one without a PID.
func hostOf(s *Store, company, host string, port int) *Host {
	return s.ATSiHostFor(company, ATSiDevice{Host: host, Port: port})
}

// gateID is the ID of the host of the sample's gate, known by its PID.
var gateID = ATSiHostID("", ATSiDevice{PID: "AT_0000_ACE1"})

// atsiNames are the folders shown at the top, and in each, as paths.
func atsiNames(s *Store) []string {
	var out []string
	var walk func(parent, prefix string)
	walk = func(parent, prefix string) {
		for _, f := range s.Subfolders(parent) {
			out = append(out, prefix+f.Name+"/")
			walk(f.ID, prefix+f.Name+"/")
		}
		for _, h := range s.HostsIn(parent) {
			out = append(out, prefix+h.Title())
		}
	}
	walk("", "")
	return out
}

// The directory goes first, with its companies and their hosts in the
// manifest's order; the user's hosts and folders stay as they were.
func TestMergeATSi(t *testing.T) {
	s := NewStore()
	mine := s.AddFolder("Mine", "")
	s.Add(&Host{ID: "h1", Name: "home", Addr: "10.9.9.9", User: "me", Folder: mine.ID})
	s.Add(&Host{ID: "h2", Name: "vps", Addr: "vps.example.com", User: "root"})
	m, err := ParseATSiManifest([]byte(atsiSample))
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	changed, removed := s.MergeATSi(m, t0)
	if !changed || len(removed) != 0 {
		t.Fatalf("changed %v, removed %q", changed, removed)
	}
	want := []string{"ATSi/", "ATSi/大连瑞昇达/", "ATSi/大连瑞昇达/1 号机", "ATSi/大连瑞昇达/2 号机", "ATSi/Acme/", "ATSi/Acme/gate", "Mine/", "Mine/home", "vps"}
	if got := atsiNames(s); !slices.Equal(got, want) {
		t.Fatalf("tree %q, want %q", got, want)
	}
	h := hostOf(s, "大连瑞昇达", "192.168.1.11", 22)
	if h == nil || h.User != "syk" || h.Notes != "line 1" || h.PortOr22() != 22 || h.Auth != AuthPassword || !h.CreatedAt.Equal(t0) {
		t.Fatalf("host %+v", h)
	}
	if h2 := hostOf(s, "大连瑞昇达", "192.168.1.12", 2222); h2.PortOr22() != 2222 || h2.User != ATSiDefaultUser {
		t.Fatalf("host %+v", h2)
	}
	if !IsATSiHost(h.ID) || !IsATSiFolder(h.Folder) || IsATSiHost("h1") || IsATSiFolder(mine.ID) {
		t.Fatal("IDs not told apart")
	}

	// The same manifest again changes nothing.
	if changed, _ := s.MergeATSi(m, t0.Add(time.Hour)); changed {
		t.Fatal("changed by the same manifest")
	}
}

// A sync updates a host in place, keeping what the user set on it and
// its ID, which its sessions and saved password go by; a host gone from
// the manifest is deleted, hidden from every list, and the user's own
// hosts are never touched.
func TestMergeATSiIncremental(t *testing.T) {
	s := NewStore()
	s.Add(&Host{ID: "h2", Name: "vps", Addr: "vps.example.com", User: "root"})
	m, _ := ParseATSiManifest([]byte(atsiSample))
	s.MergeATSi(m, time.Now())
	h := hostOf(s, "大连瑞昇达", "192.168.1.11", 22)
	id := h.ID
	connected := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	h.Auth, h.KeyPath, h.LastConnectedAt = AuthKey, "~/.ssh/id_ed25519", connected
	h.Tunnels = []Tunnel{{Kind: TunnelLocal, ListenPort: 8080, TargetHost: "127.0.0.1", TargetPort: 80}}
	gate := gateID
	two := hostOf(s, "大连瑞昇达", "192.168.1.12", 2222)
	two.User = "admin" // set in the editor, as the manifest names none

	// Renamed and re-noted, one host dropped, a company added.
	if _, purged := s.MergeATSi(m, time.Now()); len(purged) != 0 || two.User != "admin" || two.Deleted() {
		t.Fatalf("user %q, purged %q", two.User, purged)
	}
	next, err := ParseATSiManifest([]byte(`{"version":1,"companies":[
		{"name":"大连瑞昇达","hosts":[{"name":"一号机","host":"192.168.1.11","user":"ops","note":"moved"}]},
		{"name":"New Co","hosts":[{"name":"n1","host":"172.16.0.1","port":2200}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	changed, purged := s.MergeATSi(next, time.Now())
	if !changed || len(purged) != 0 {
		t.Fatalf("changed %v, purged %q", changed, purged)
	}
	for _, id := range []string{two.ID, gate} {
		if h := s.Host(id); h == nil || !h.Deleted() {
			t.Fatalf("%s: %+v, want it deleted", id, h)
		}
	}
	if len(s.Deleted()) != 0 {
		t.Fatalf("listed as deleted: %v", s.Deleted())
	}
	if s.Host(id) != h {
		t.Fatal("the host was replaced, not updated")
	}
	if h.Name != "一号机" || h.User != "ops" || h.Notes != "moved" || h.Auth != AuthKey || h.KeyPath == "" ||
		!h.LastConnectedAt.Equal(connected) || len(h.Tunnels) != 1 {
		t.Fatalf("host %+v", h)
	}
	if s.Folder(ATSiFolderID("Acme")) != nil {
		t.Fatal("Acme kept")
	}
	want := []string{"ATSi/", "ATSi/大连瑞昇达/", "ATSi/大连瑞昇达/一号机", "ATSi/New Co/", "ATSi/New Co/n1", "vps"}
	if got := atsiNames(s); !slices.Equal(got, want) {
		t.Fatalf("tree %q, want %q", got, want)
	}
	if v := s.Host("h2"); v == nil || v.Name != "vps" || v.Folder != "" {
		t.Fatalf("user's host %+v", v)
	}

	// An empty manifest leaves the root, and the user's host.
	s.MergeATSi(&ATSiManifest{Version: 1}, time.Now())
	if got := atsiNames(s); !slices.Equal(got, []string{"ATSi/", "vps"}) {
		t.Fatalf("tree %q", got)
	}
}

// A user's host or folder found in a company's folder that goes moves to
// the top level, rather than going with it; and the root is first of the
// folders whatever order they were in.
func TestMergeATSiKeepsUsersItems(t *testing.T) {
	s := NewStore()
	s.AddFolder("Mine", "")
	m, _ := ParseATSiManifest([]byte(atsiSample))
	s.MergeATSi(m, time.Now())
	acme := ATSiFolderID("Acme")
	s.Add(&Host{ID: "stray", Name: "stray", Addr: "10.1.1.1", Folder: acme})
	sub := s.AddFolder("Sub", acme)
	// The order a cloud sync could leave: the user's folder first.
	slices.Reverse(s.Folders)
	s.MergeATSi(&ATSiManifest{Version: 1}, time.Now())
	if s.Folders[0].ID != ATSiRootID {
		t.Fatalf("first folder %q", s.Folders[0].ID)
	}
	if h := s.Host("stray"); h == nil || h.Folder != "" {
		t.Fatalf("stray %+v", h)
	}
	if f := s.Folder(sub.ID); f == nil || f.Parent != "" {
		t.Fatalf("sub %+v", f)
	}
}

// RemoveATSi takes the directory away, and nothing of the user's; its
// hosts are deleted, to come back as they were when it is turned on.
func TestRemoveATSi(t *testing.T) {
	s := NewStore()
	s.Add(&Host{ID: "h2", Name: "vps", Addr: "vps.example.com"})
	m, _ := ParseATSiManifest([]byte(atsiSample))
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	s.MergeATSi(m, now)
	id := gateID
	s.Host(id).KeyPath = "~/.ssh/acme"
	one := hostOf(s, "大连瑞昇达", "192.168.1.11", 22)
	one.KeyPath = "~/.ssh/one"
	changed, purged := s.RemoveATSi(now)
	if !changed || len(purged) != 0 {
		t.Fatalf("changed %v, purged %q", changed, purged)
	}
	if got := atsiNames(s); !slices.Equal(got, []string{"vps"}) || s.HasATSi() || len(s.Deleted()) != 0 {
		t.Fatalf("tree %q, deleted %v", got, s.Deleted())
	}
	if changed, _ := s.RemoveATSi(now.Add(time.Hour)); changed {
		t.Fatal("changed twice")
	}
	s.MergeATSi(m, now.Add(2*time.Hour))
	if h := s.Host(id); h.Deleted() || h.KeyPath != "~/.ssh/acme" {
		t.Fatalf("back as %+v", h)
	}
	// One known by its company, address and port only comes back as it
	// was too: the directory turned off and on is the same directory.
	if h := hostOf(s, "大连瑞昇达", "192.168.1.11", 22); h != one || h.Deleted() || h.KeyPath != "~/.ssh/one" {
		t.Fatalf("back as %+v", h)
	}
}

// A device that leaves the manifest comes back as it was when it is
// listed again: its key, tunnels, terminal options, the choice not to
// remember its password, and its ID, by which its sessions, history and
// saved password are found. Only ATSiRetention after it left is it
// removed for good, in purged for the app to forget its secrets.
func TestMergeATSiSoftDelete(t *testing.T) {
	s := NewStore()
	m, _ := ParseATSiManifest([]byte(atsiSample))
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	s.MergeATSi(m, t0)
	id := gateID
	h := s.Host(id)
	h.Auth, h.KeyPath, h.NoRememberPassword, h.TermType = AuthKey, "~/.ssh/acme", true, "vt220"
	h.Tunnels = []Tunnel{{Kind: TunnelDynamic, ListenPort: 1080}}
	h.Proxy = &ProxyConfig{Kind: ProxySOCKS5, Addr: "127.0.0.1", Port: 1080}

	// The PM platform answers with an empty list, valid but wrong.
	empty := &ATSiManifest{Version: 1}
	if _, purged := s.MergeATSi(empty, t0.Add(time.Hour)); len(purged) != 0 {
		t.Fatalf("purged %q", purged)
	}
	if s.Host(id) != h || !h.Deleted() || !h.DeletedAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("host %+v", h)
	}
	if got := atsiNames(s); !slices.Equal(got, []string{"ATSi/"}) || len(s.Deleted()) != 0 || len(s.Live()) != 0 {
		t.Fatalf("shown %q, deleted %v", got, s.Deleted())
	}
	// Still gone a day later: it keeps the time it left.
	s.MergeATSi(empty, t0.Add(25*time.Hour))
	if !h.DeletedAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("deleted at %v", h.DeletedAt)
	}

	// Back: as it was, in its folder.
	s.MergeATSi(m, t0.Add(48*time.Hour))
	if s.Host(id) != h || h.Deleted() || h.Auth != AuthKey || h.KeyPath != "~/.ssh/acme" || !h.NoRememberPassword ||
		h.TermType != "vt220" || len(h.Tunnels) != 1 || h.Proxy == nil || h.Folder != ATSiFolderID("Acme") {
		t.Fatalf("back as %+v", h)
	}
	if got := atsiNames(s); !slices.Contains(got, "ATSi/Acme/gate") {
		t.Fatalf("shown %q", got)
	}

	// Gone longer than ATSiRetention: removed for good.
	left := t0.Add(72 * time.Hour)
	s.MergeATSi(empty, left)
	if _, purged := s.MergeATSi(empty, left.Add(ATSiRetention)); len(purged) != 0 {
		t.Fatalf("purged at the limit %q", purged)
	}
	_, purged := s.MergeATSi(empty, left.Add(ATSiRetention+time.Second))
	if len(purged) != 3 || !slices.Contains(purged, id) || s.Host(id) != nil {
		t.Fatalf("purged %q", purged)
	}
}

// Devices, which the PM platform makes, are checked one by one: a bad
// entry is skipped and said why, and the rest are kept. A device without
// a port is skipped rather than given 22, the NPS server's own sshd.
func TestParseATSiDevicesSkipped(t *testing.T) {
	m, err := ParseATSiManifest([]byte(`{"version":1,"devices":[
		{"pid":"AT_0000_0001","host":"203.0.113.5","port":50001},
		{"pid":"AT_0000_0002","host":"203.0.113.5"},
		{"pid":"AT_0000_0003","port":50003},
		{"host":"203.0.113.5","port":50004,"remark":"no pid here"},
		{"pid":"AT_0000_0005","host":"203.0.113.5","port":"50005"},
		"not an object",
		{"pid":"AT_0000_0007","host":"203.0.113.5","port":70000},
		{"name":"a","host":"203.0.113.5","port":50008},
		{"name":"b","host":"203.0.113.5","port":50008},
		{"pid":"AT_0000_0010","proxyHost":"203.0.113.5","proxyPort":50010},
		{"pid":"AT_0000_0011","host":"203.0.113.5","port":50011},
		{"pid":"AT_0000_0012","host":"203.0.113.5","port":50012},
		{"pid":"AT_0000_0013","host":"203.0.113.5","port":50013},
		{"pid":"AT_0000_0014","host":"203.0.113.5","port":50014},
		{"pid":"AT_0000_0015","host":"203.0.113.5","port":50015}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, co := range m.Companies {
		for _, d := range co.Hosts {
			kept = append(kept, fmt.Sprintf("%s:%d", d.Name, d.Port))
		}
	}
	if want := []string{"AT_0000_0001:50001", "a:50008", "AT_0000_0010:50010", "AT_0000_0011:50011", "AT_0000_0012:50012",
		"AT_0000_0013:50013", "AT_0000_0014:50014", "AT_0000_0015:50015"}; !slices.Equal(kept, want) {
		t.Fatalf("kept %q, want %q", kept, want)
	}
	if len(m.Skipped) != 7 {
		t.Fatalf("skipped %d: %q", len(m.Skipped), m.Skipped)
	}
	for i, want := range []string{"device 2: AT_0000_0002 has no port", "device 3: AT_0000_0003 has no host"} {
		if m.Skipped[i] != want {
			t.Errorf("skipped[%d] = %q, want %q", i, m.Skipped[i], want)
		}
	}
	if !strings.HasPrefix(m.Skipped[6], "device 9: host 203.0.113.5:50008 is listed twice") {
		t.Errorf("duplicate: %q", m.Skipped[6])
	}
	// The PIDs of the entries skipped that have one, even one of the
	// wrong type, are kept.
	var keep []string
	for _, pid := range []string{"AT_0000_0002", "AT_0000_0003", "AT_0000_0005", "AT_0000_0007"} {
		keep = append(keep, ATSiHostID("", ATSiDevice{PID: pid}))
	}
	slices.Sort(keep)
	if !slices.Equal(m.Keep, keep) {
		t.Errorf("keep %q, want %q", m.Keep, keep)
	}

	// A device of a company still gets 22, and a bad one there refuses
	// the file, said by its place in its company.
	if _, err := ParseATSiManifest([]byte(`{"version":1,"companies":[
		{"name":"A","hosts":[{"name":"x","host":"h1"}]},
		{"name":"B","hosts":[{"name":"y","host":"h2"},{"name":"z"}]}]}`)); err == nil || !strings.Contains(err.Error(), "B: host 2: z has no host") {
		t.Fatalf("error %v", err)
	}
}

// The cache keeps the last manifest, where from and when; a missing one
// is not an error, a broken one is.
func TestATSiCache(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FINALLYSHELL_DIR", dir)
	if c, err := LoadATSiCache(); c != nil || err != nil {
		t.Fatalf("no file: %+v, %v", c, err)
	}
	m, _ := ParseATSiManifest([]byte(atsiSample))
	at := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	s := ATSiSettings{Source: ATSiURL, URL: "https://example.com/atsi.json"}
	// Keep is not in the manifest's JSON: the cache keeps it beside.
	keep := []string{ATSiHostID("", ATSiDevice{PID: "AT_0000_0002"})}
	if err := SaveATSiCache(&ATSiCache{Source: s.Origin(), SyncedAt: at, Manifest: m, Keep: keep}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ATSiCacheName)); err != nil {
		t.Fatal(err)
	}
	c, err := LoadATSiCache()
	if err != nil {
		t.Fatal(err)
	}
	if c.Source != s.Origin() || !c.SyncedAt.Equal(at) || len(c.Manifest.Companies) != 2 || c.Manifest.Companies[1].Hosts[0].Port != 22 ||
		!slices.Equal(c.Manifest.Keep, keep) {
		t.Fatalf("cache %+v", c)
	}

	os.WriteFile(filepath.Join(dir, ATSiCacheName), []byte(`{"source":"x","manifest":{"version":1,"companies":[{"name":""}]}}`), 0o600)
	if c, err := LoadATSiCache(); err == nil {
		t.Fatalf("broken cache loaded: %+v", c)
	}
	os.WriteFile(filepath.Join(dir, ATSiCacheName), []byte(`not json`), 0o600)
	if _, err := LoadATSiCache(); err == nil || !strings.Contains(err.Error(), ATSiCacheName) {
		t.Fatalf("error %v", err)
	}
}

// The settings name a manifest only with a source and its place.
func TestATSiSettings(t *testing.T) {
	for _, tc := range []struct {
		s    ATSiSettings
		want bool
	}{
		{ATSiSettings{}, false},
		{ATSiSettings{Source: ATSiURL}, false},
		{ATSiSettings{Source: ATSiURL, URL: " "}, false},
		{ATSiSettings{Source: ATSiURL, URL: "https://x"}, true},
		{ATSiSettings{Source: ATSiFile, URL: "https://x"}, false},
		{ATSiSettings{Source: ATSiFile, File: "/tmp/a.json"}, true},
	} {
		if got := tc.s.Enabled(); got != tc.want {
			t.Errorf("%+v: %v", tc.s, got)
		}
	}
	if d := (ATSiSettings{}).IntervalOrDefault(); d != 10*time.Minute {
		t.Fatalf("default %v", d)
	}
	if d := (ATSiSettings{Interval: 30}).IntervalOrDefault(); d != 30*time.Minute {
		t.Fatalf("interval %v", d)
	}
}

// A manifest whose devices are more often skipped than kept, or all, is
// refused: a change of format on the PM platform's side would otherwise
// delete every device. Half or fewer skipped is accepted.
func TestParseATSiTooManySkipped(t *testing.T) {
	good := `{"pid":"AT_0000_0001","host":"203.0.113.5","port":50001}`
	bad := `{"pid":"AT_0000_0002","host":"203.0.113.5","port":"50002"}`
	worse := `{"pid":"AT_0000_0003","host":"203.0.113.5"}`
	for name, tc := range map[string]struct {
		devices string
		refused bool
	}{
		"all invalid":         {bad + "," + worse, true},
		"most invalid":        {good + "," + bad + "," + worse, true},
		"half invalid":        {good + "," + bad, false},
		"none":                {"", false},
		"all turned off":      {`{"pid":"AT_0000_0004","host":"h","port":1,"enabled":false}`, false},
		"one invalid of four": {good + "," + bad + `,{"pid":"AT_0000_0005","host":"h","port":5},{"pid":"AT_0000_0006","host":"h","port":6}`, false},
	} {
		m, err := ParseATSiManifest([]byte(`{"version":1,"devices":[` + tc.devices + `]}`))
		var skip *ATSiSkipError
		switch {
		case tc.refused && !errors.As(err, &skip):
			t.Errorf("%s: %+v, %v; want refused", name, m, err)
		case !tc.refused && err != nil:
			t.Errorf("%s: %v", name, err)
		}
	}
	_, err := ParseATSiManifest([]byte(`{"version":1,"devices":[` + good + "," + bad + "," + worse + `]}`))
	var skip *ATSiSkipError
	if !errors.As(err, &skip) || skip.Valid != 1 || len(skip.Skipped) != 2 || !strings.Contains(err.Error(), "2 of 3") {
		t.Fatalf("error %v", err)
	}
}

// A device whose entry is skipped, but whose PID can be read, is still
// listed: its host stays as it is, in its folder, rather than deleted.
func TestMergeATSiKeepsSkipped(t *testing.T) {
	s := NewStore()
	first, err := ParseATSiManifest([]byte(`{"version":1,"devices":[
		{"pid":"AT_0000_0001","customer":"A","host":"203.0.113.5","port":50001},
		{"pid":"AT_0000_0002","customer":"B","host":"203.0.113.5","port":50002},
		{"pid":"AT_0000_0003","customer":"A","host":"203.0.113.5","port":50003}]}`))
	if err != nil {
		t.Fatal(err)
	}
	s.MergeATSi(first, time.Now())
	two := s.Host(ATSiHostID("", ATSiDevice{PID: "AT_0000_0002"}))
	two.KeyPath = "~/.ssh/two"
	next, err := ParseATSiManifest([]byte(`{"version":1,"devices":[
		{"pid":"AT_0000_0001","customer":"A","host":"203.0.113.5","port":50001},
		{"pid":"AT_0000_0002","customer":"B","host":"203.0.113.5","port":"50002"},
		{"pid":"AT_0000_0003","customer":"A","host":"203.0.113.5","port":50003}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Skipped) != 1 || !slices.Equal(next.Keep, []string{two.ID}) {
		t.Fatalf("skipped %q, keep %q", next.Skipped, next.Keep)
	}
	s.MergeATSi(next, time.Now())
	if two.Deleted() || two.KeyPath != "~/.ssh/two" || s.Folder(two.Folder) == nil {
		t.Fatalf("two %+v", two)
	}
	if got := atsiNames(s); !slices.Contains(got, "ATSi/B/AT_0000_0002") {
		t.Fatalf("shown %q", got)
	}
	// A skipped entry without a readable PID keeps nothing.
	if m, err := ParseATSiManifest([]byte(`{"version":1,"devices":[
		{"pid":"AT_0000_0001","host":"h","port":1},{"pid":"AT_0000_0003","host":"h","port":3},"x"]}`)); err != nil || len(m.Keep) != 0 {
		t.Fatalf("%+v, %v", m, err)
	}
}

// A host turned off in a company is left out too, and is not taken for
// a duplicate of the host that replaced it.
func TestParseATSiCompaniesDisabled(t *testing.T) {
	m, err := ParseATSiManifest([]byte(`{"version":1,"companies":[{"name":"A","hosts":[
		{"name":"old","host":"10.0.0.1","enabled":false},
		{"name":"new","host":"10.0.0.1"},
		{"name":"off","host":"10.0.0.2","enabled":false}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if hosts := m.Companies[0].Hosts; len(hosts) != 1 || hosts[0].Name != "new" {
		t.Fatalf("hosts %+v", hosts)
	}
}

// A device known by its company, address and port only is the same host
// whenever it is listed there: after it was missing from the manifest for
// a while, with its key and settings; only another company, address or
// port is another device, a new host. A device with an ID of the
// manifest's keeps its host as its port changes.
func TestMergeATSiAddressIdentity(t *testing.T) {
	s := NewStore()
	m1, _ := ParseATSiManifest([]byte(`{"version":1,"devices":[
		{"name":"pump","customer":"A","host":"203.0.113.5","port":50022},
		{"name":"line","id":"SN-0042","customer":"A","host":"203.0.113.5","port":50023}]}`))
	s.MergeATSi(m1, time.Now())
	pump := s.ATSiHostFor("A", ATSiDevice{Host: "203.0.113.5", Port: 50022})
	line := s.Host(ATSiHostID("A", ATSiDevice{ID: "SN-0042"}))
	if pump == nil || line == nil || pump.ID != ATSiHostID("A", ATSiDevice{Host: "203.0.113.5", Port: 50022}) {
		t.Fatalf("pump %+v, line %+v", pump, line)
	}
	pump.Auth, pump.KeyPath = AuthKey, "~/.ssh/pump"
	line.KeyPath = "~/.ssh/line"

	// Missing for a while, then back: the same hosts.
	s.MergeATSi(&ATSiManifest{Version: 1}, time.Now())
	if !pump.Deleted() || !line.Deleted() {
		t.Fatal("not deleted while missing")
	}
	s.MergeATSi(m1, time.Now())
	if s.ATSiHostFor("A", ATSiDevice{Host: "203.0.113.5", Port: 50022}) != pump || pump.Deleted() || pump.KeyPath != "~/.ssh/pump" || pump.Auth != AuthKey {
		t.Fatalf("pump back as %+v", pump)
	}

	// Moved: the one without an ID to another port is another device; the
	// one with an ID is still itself.
	m2, _ := ParseATSiManifest([]byte(`{"version":1,"devices":[
		{"name":"pump","customer":"A","host":"203.0.113.5","port":50030},
		{"name":"line","id":"SN-0042","customer":"A","host":"203.0.113.5","port":50099}]}`))
	s.MergeATSi(m2, time.Now())
	moved := s.ATSiHostFor("A", ATSiDevice{Host: "203.0.113.5", Port: 50030})
	if moved == nil || moved == pump || moved.KeyPath != "" || moved.Auth != AuthPassword || !pump.Deleted() {
		t.Fatalf("moved %+v, pump %+v", moved, pump)
	}
	if s.Host(line.ID) != line || line.Deleted() || line.KeyPath != "~/.ssh/line" || line.PortOr22() != 50099 {
		t.Fatalf("line %+v", line)
	}
	// Another company is another device too.
	if ATSiHostID("A", ATSiDevice{Host: "h", Port: 1}) == ATSiHostID("B", ATSiDevice{Host: "h", Port: 1}) {
		t.Fatal("two companies, one ID")
	}
}

// A host an earlier version made for a device known by its address and
// port, with an ID of its key without its namespace, and maybe a random
// part, is still that device's host: it keeps its ID and settings.
func TestMergeATSiLegacyIDs(t *testing.T) {
	s := NewStore()
	d := ATSiDevice{Name: "pump", Host: "203.0.113.5", Port: 50022}
	old := &Host{ID: atsiLegacyID("A", d) + "-0123456789ab", Name: "pump", Addr: "203.0.113.5", Port: 50022, KeyPath: "~/.ssh/pump",
		Folder: ATSiFolderID("A"), DeletedAt: time.Now()}
	s.Add(old)
	m, _ := ParseATSiManifest([]byte(`{"version":1,"devices":[{"name":"pump","customer":"A","host":"203.0.113.5","port":50022}]}`))
	s.MergeATSi(m, time.Now())
	if h := s.ATSiHostFor("A", d); h != old || old.Deleted() || old.KeyPath != "~/.ssh/pump" || len(s.Hosts) != 1 {
		t.Fatalf("host %+v of %d", h, len(s.Hosts))
	}
}

// An "id" is a string, or a number taken as written, trimmed; empty, or
// with control characters, it is refused. The keys of the kinds of
// identity have namespaces of their own, so no ID can be given to take
// the host of a device known by its address.
func TestATSiIDNormalized(t *testing.T) {
	m, err := ParseATSiManifest([]byte(`{"version":1,"devices":[
		{"name":"a","id":42,"host":"h","port":1},
		{"name":"b","id":" SN-7 ","host":"h","port":2},
		{"name":"c","id":"","host":"h","port":3},
		{"name":"d","id":"x\u0000y","host":"h","port":4},
		{"name":"e","id":4.5,"host":"h","port":5},
		{"name":"f","host":"h\u0000","port":6},
		{"name":"g","host":"h","port":7},
		{"name":"i","host":"h","port":8},
		{"name":"j","host":"h","port":9}]}`))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, d := range m.Companies[0].Hosts {
		ids = append(ids, d.Name+"="+string(d.ID))
	}
	if want := []string{"a=42", "b=SN-7", "e=4.5", "g=", "i=", "j="}; !slices.Equal(ids, want) {
		t.Fatalf("ids %q, want %q", ids, want)
	}
	if len(m.Skipped) != 3 {
		t.Fatalf("skipped %q", m.Skipped)
	}
	// An ID spelt as another kind's key is still an ID.
	if ATSiHostID("A", ATSiDevice{ID: ATSiID("A\x00h\x0022")}) == ATSiHostID("A", ATSiDevice{Host: "h", Port: 22}) {
		t.Fatal("an ID took an address's host")
	}
}

// A device whose entry is skipped keeps its host only while that host is
// shown: one deleted, as it left the manifest before, stays deleted and
// is removed for good in its time. The host kept takes the port the
// manifest gives it once its entry is right again.
func TestMergeATSiKeepNotTombstones(t *testing.T) {
	s := NewStore()
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	good := func(port int) string {
		return fmt.Sprintf(`{"pid":"AT_0000_0002","customer":"B","host":"203.0.113.5","port":%d}`, port)
	}
	others := `{"pid":"AT_0000_0001","customer":"A","host":"203.0.113.5","port":50001},
		{"pid":"AT_0000_0003","customer":"A","host":"203.0.113.5","port":50003}`
	bad := `{"pid":"AT_0000_0002","customer":"B","host":"203.0.113.5","port":"x"}`
	parse := func(devices string) *ATSiManifest {
		m, err := ParseATSiManifest([]byte(`{"version":1,"devices":[` + devices + `]}`))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	s.MergeATSi(parse(others+","+good(50002)), t0)
	two := s.Host(ATSiHostID("", ATSiDevice{PID: "AT_0000_0002"}))

	// Kept while its entry is wrong; updated once it is right again.
	s.MergeATSi(parse(others+","+bad), t0.Add(time.Hour))
	if two.Deleted() || two.PortOr22() != 50002 {
		t.Fatalf("kept as %+v", two)
	}
	s.MergeATSi(parse(others+","+good(50012)), t0.Add(2*time.Hour))
	if two.Deleted() || two.PortOr22() != 50012 {
		t.Fatalf("updated as %+v", two)
	}

	// Gone, then its entry wrong: it stays deleted, and goes in its time.
	s.MergeATSi(parse(others), t0.Add(3*time.Hour))
	if !two.Deleted() {
		t.Fatal("not deleted")
	}
	s.MergeATSi(parse(others+","+bad), t0.Add(4*time.Hour))
	if !two.Deleted() || s.Folder(ATSiFolderID("B")) != nil {
		t.Fatalf("a wrong entry brought it back: %+v", two)
	}
	_, purged := s.MergeATSi(parse(others+","+bad), t0.Add(3*time.Hour+ATSiRetention+time.Second))
	if !slices.Equal(purged, []string{two.ID}) || s.Host(two.ID) != nil {
		t.Fatalf("purged %q", purged)
	}
}

// A manifest without either list, or with both null, is refused, as a
// key renamed or a generator stopped halfway would leave it; an empty
// list is an empty manifest.
func TestParseATSiMissingLists(t *testing.T) {
	for _, data := range []string{`{"version":1}`, `{"version":1,"companies":null}`, `{"version":1,"devices":null,"companies":null}`} {
		if _, err := ParseATSiManifest([]byte(data)); err == nil || !strings.Contains(err.Error(), "neither") {
			t.Errorf("%s: %v", data, err)
		}
	}
	for _, data := range []string{`{"version":1,"companies":[]}`, `{"version":1,"devices":[]}`, `{"version":1,"companies":null,"devices":[]}`} {
		if m, err := ParseATSiManifest([]byte(data)); err != nil || len(m.Companies) != 0 {
			t.Errorf("%s: %+v, %v", data, m, err)
		}
	}
}
