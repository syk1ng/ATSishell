package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"finallyshell/internal/config"
	"finallyshell/locales"

	"github.com/egoist/mygo/ui"
)

// atsiManifest is the manifest the tests' directory syncs first.
const atsiManifest = `{"version":1,"companies":[
	{"name":"大连瑞昇达","hosts":[
		{"name":"1 号机","host":"192.168.1.11","port":22,"user":"syk","note":""},
		{"name":"2 号机","host":"192.168.1.12"}]},
	{"name":"Acme","hosts":[{"name":"gate","host":"gw.acme.example","port":2222,"pid":"AT_0000_ACE1"}]}]}`

// gateID is the ID of the host of atsiManifest's gate, known by its PID.
var gateID = config.ATSiHostID("", config.ATSiDevice{PID: "AT_0000_ACE1"})

// atsiID is what the ID of the host of the company's device at
// host:port, one without a PID, starts with.
func atsiID(company, host string, port int) string {
	return config.ATSiHostID(company, config.ATSiDevice{Host: host, Port: port})
}

// fakeManifest is what the tests' fetchATSi returns, set while syncs run
// on their goroutines.
type fakeManifest struct {
	mu    sync.Mutex
	data  string
	err   error
	calls int
}

func (f *fakeManifest) set(data string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data, f.err = data, err
}

func (f *fakeManifest) fetch(context.Context, config.ATSiSettings, string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return []byte(f.data), f.err
}

// atsiApp is the Connections page on the hosts of managerHosts, with the
// ATSi directory synced once from atsiManifest and every folder open.
func atsiApp(t *testing.T) (*App, *fakePlatform, *ui.Tester, *fakeManifest) {
	t.Helper()
	a, p, tt := connPageApp(t, "en")
	f := &fakeManifest{data: atsiManifest}
	a.fetchATSi = f.fetch
	a.settings.ATSi = config.ATSiSettings{Source: config.ATSiFile, File: "/srv/atsi/devices.json"}
	p.until(t, "the first sync", func() bool { return !a.atsi.lastOK.IsZero() && !a.atsi.running })
	openAll(a)
	tt.Frame()
	return a, p, tt, f
}

// openAll opens every folder of the Connections page.
func openAll(a *App) {
	for _, f := range a.hosts.Folders {
		a.connTree.tree.Open.Add(managerItem{folder: f.ID})
	}
}

// The directory is the tree's first row, its companies in it, each with
// its devices, before the user's own folders and hosts, which are as
// they were.
func TestATSiTreeFirst(t *testing.T) {
	a, _, tt, _ := atsiApp(t)
	want := []string{
		"ATSi", "  大连瑞昇达", "    1 号机", "    2 号机", "  Acme", "    gate",
		"Production", "  Databases", "    pg-main", "  web-1", "  web-2", "Lab", "  raspberry", "vps",
	}
	if got := connShown(a); !slices.Equal(got, want) {
		t.Fatalf("rows %q, want %q", got, want)
	}
	_, atsiY := connRow(t, tt, "ATSi")
	_, prodY := connRow(t, tt, "Production")
	_, gateY := connRow(t, tt, "gate")
	if !(atsiY < gateY && gateY < prodY) {
		t.Fatalf("ATSi at %v, gate at %v, Production at %v", atsiY, gateY, prodY)
	}
	h := a.hosts.Host(gateID)
	if h == nil || h.PortOr22() != 2222 || h.Auth != config.AuthPassword || h.Folder != config.ATSiFolderID("Acme") {
		t.Fatalf("gate %+v", h)
	}
	// The cache is written next to hosts.json.
	c, err := config.LoadATSiCache()
	if err != nil || c == nil || len(c.Manifest.Companies) != 2 || c.Source != a.settings.ATSi.Origin() {
		t.Fatalf("cache %+v, %v", c, err)
	}

	// Sorting by name leaves the root first.
	a.connTree.sort = ui.SortOrder{Column: "name", Descending: true}
	tt.Frame()
	if got := connShown(a); got[0] != "ATSi" {
		t.Fatalf("sorted rows %q", got)
	}
	saveShot(t, tt, "atsi-tree")
}

// The directory's rows have no Rename, Move or Delete; F2 and Delete do
// nothing on them; nothing is dropped into or dragged out of them; and
// new hosts and folders go to the top level rather than into them.
func TestATSiLocked(t *testing.T) {
	a, _, tt, _ := atsiApp(t)
	m := &a.connTree
	for _, row := range []string{"ATSi", "Acme", "gate"} {
		tt.RightClickAt(connRow(t, tt, row))
		tt.Frame()
		menu := tt.Menu()
		for _, banned := range []string{locales.Rename(), locales.Delete(), locales.MoveToFolder(), locales.NewSubfolder(), locales.NewConnection()} {
			if slices.Contains(menu, banned) {
				t.Errorf("%s: menu has %q: %q", row, banned, menu)
			}
		}
		if row == "ATSi" && !slices.Contains(menu, locales.AtsiSyncNow()) {
			t.Errorf("root menu %q", menu)
		}
		if row == "gate" && !slices.Contains(menu, locales.Connect()) {
			t.Errorf("host menu %q", menu)
		}
		tt.CloseMenu()
		tt.Frame()
	}
	// The menu of the user's own still has them.
	tt.RightClickAt(connRow(t, tt, "Production"))
	tt.Frame()
	if menu := tt.Menu(); !slices.Contains(menu, locales.Rename()) || !slices.Contains(menu, locales.Delete()) {
		t.Fatalf("Production menu %q", menu)
	}
	tt.CloseMenu()
	tt.Frame()

	gate := managerItem{host: gateID}
	acme := managerItem{folder: config.ATSiFolderID("Acme")}
	a.renameItem(m, gate)
	a.deleteItem(m, acme)
	a.deleteItem(m, managerItem{folder: config.ATSiRootID})
	if m.prompt != nil || m.question != nil {
		t.Fatal("asked to rename or delete the directory's")
	}
	a.moveItems(m, managerDrag{gate, acme}, "lab")
	a.moveItems(m, managerDrag{{host: "vps"}, {folder: "lab"}}, acme.folder)
	if h := a.hosts.Host(gate.host); h.Folder != acme.folder {
		t.Fatalf("gate moved to %q", h.Folder)
	}
	if a.hosts.Folder(acme.folder).Parent != config.ATSiRootID || a.hosts.Host("vps").Folder != "" || a.hosts.Folder("lab").Parent != "" {
		t.Fatal("moved into or out of the directory")
	}
	m.selected.Clear()
	m.row = m.rowOfItem(acme)
	if got := a.treeTarget(m); got != "" {
		t.Fatalf("new items go into %q", got)
	}
	a.newFolderIn(m, acme.folder)
	m.prompt.ok("Mine")
	for _, f := range a.hosts.Folders {
		if f.Name == "Mine" && f.Parent != "" {
			t.Fatalf("new folder in %q", f.Parent)
		}
	}

	// A duplicate of a device is the user's, at the top level.
	a.duplicateHost(m, a.hosts.Host(gate.host))
	var dup *config.Host
	for _, h := range a.hosts.Hosts {
		if h.Name == locales.CopyOfName("gate") {
			dup = h
		}
	}
	if dup == nil || config.IsATSiHost(dup.ID) || dup.Folder != "" {
		t.Fatalf("duplicate %+v", dup)
	}
}

// A sync that fails keeps the directory, and says so under the tree with
// the time of the last one that worked; the next that works updates it
// in place, keeping each device's ID.
func TestATSiSyncFailureKeepsTree(t *testing.T) {
	a, p, tt, f := atsiApp(t)
	before := connShown(a)
	gateID := gateID
	gate := a.hosts.Host(gateID)
	last := a.atsi.lastOK

	for _, fail := range []struct {
		data string
		err  error
	}{
		{"", errors.New("connection refused")},
		{`{"version":1,"companies":[{"name":"","hosts":[]}]}`, nil},
		{`<html>502</html>`, nil},
	} {
		f.set(fail.data, fail.err)
		a.syncATSiNow(time.Now())
		p.until(t, "the failed sync", func() bool { return !a.atsi.running && a.atsi.err != nil })
		if got := connShown(a); !slices.Equal(got, before) {
			t.Fatalf("rows %q after a failure, want %q", got, before)
		}
		status := locales.AtsiSyncFailed(a.atsi.err.Error(), last.Local().Format("2006-01-02 15:04"))
		if !tt.HasText(status) || !a.atsi.lastOK.Equal(last) {
			t.Fatalf("no %q; texts %q", status, tt.Texts())
		}
	}

	f.set(`{"version":1,"companies":[{"name":"Acme","hosts":[{"name":"gate-2","host":"gw.acme.example","port":2222,"pid":"AT_0000_ACE1"}]}]}`, nil)
	a.syncATSiNow(time.Now())
	p.until(t, "the sync", func() bool { return !a.atsi.running && a.atsi.err == nil })
	tt.Frame()
	if a.hosts.Host(gateID) != gate || gate.Name != "gate-2" {
		t.Fatalf("gate %+v", a.hosts.Host(gateID))
	}
	if !slices.Contains(connShown(a), "    gate-2") || slices.Contains(connShown(a), "  大连瑞昇达") {
		t.Fatalf("rows %q", connShown(a))
	}
	if tt.HasText(locales.AtsiSyncFailed(errors.New("connection refused").Error(), last.Local().Format("2006-01-02 15:04"))) {
		t.Fatal("the failure is still shown")
	}
}

// The directory syncs at start, and again once its interval has passed.
func TestATSiSyncInterval(t *testing.T) {
	a, p, tt, f := atsiApp(t)
	f.mu.Lock()
	calls := f.calls
	f.mu.Unlock()
	if calls != 1 {
		t.Fatalf("%d syncs at start", calls)
	}
	tt.Frame()
	if a.atsi.running || a.atsi.next.Sub(tt.Now()) != 10*time.Minute {
		t.Fatalf("next sync at %v, now %v", a.atsi.next, tt.Now())
	}
	tt.Advance(9 * time.Minute)
	f.mu.Lock()
	calls = f.calls
	f.mu.Unlock()
	if calls != 1 {
		t.Fatalf("%d syncs before the interval", calls)
	}
	tt.Advance(time.Minute + time.Second) // the interval has passed
	p.until(t, "the second sync", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.calls == 2 && !a.atsi.running
	})
}

// Started offline, the app shows the directory the cache keeps, with its
// time, before any sync; a cache of another source is not shown.
func TestATSiCacheAtStart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FINALLYSHELL_DIR", dir)
	s := config.ATSiSettings{Source: config.ATSiURL, URL: "https://example.com/atsi.json"}
	if err := config.SaveSettings(config.Settings{ATSi: s}); err != nil {
		t.Fatal(err)
	}
	m, err := config.ParseATSiManifest([]byte(atsiManifest))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 10, 8, 0, 0, 0, time.Local)
	if err := config.SaveATSiCache(&config.ATSiCache{Source: s.Origin(), SyncedAt: at, Manifest: m}); err != nil {
		t.Fatal(err)
	}
	a := New(newFakePlatform(t))
	if !a.atsi.lastOK.Equal(at) || a.hosts.ATSiHostFor("大连瑞昇达", config.ATSiDevice{Host: "192.168.1.11", Port: 22}) == nil {
		t.Fatalf("not loaded: %v %v", a.atsi.lastOK, a.hosts.Folders)
	}
	if a.hosts.Folders[0].ID != config.ATSiRootID {
		t.Fatalf("first folder %+v", a.hosts.Folders[0])
	}
	if got := a.atsiStatus(); got != locales.AtsiLastSynced(at.Format("2006-01-02 15:04")) {
		t.Fatalf("status %q", got)
	}
	// hosts.json has it too, and keeps it.
	saved, _ := config.LoadHosts()
	if !saved.HasATSi() {
		t.Fatal("hosts.json without the directory")
	}

	// Another source: the directory is the one hosts.json has, until it
	// syncs.
	config.SaveSettings(config.Settings{ATSi: config.ATSiSettings{Source: config.ATSiFile, File: "/other.json"}})
	b := New(newFakePlatform(t))
	if !b.atsi.lastOK.IsZero() || !b.hosts.HasATSi() || !b.atsiStale() || !strings.Contains(b.atsiStatus(), locales.AtsiStale()) {
		t.Fatalf("other source: %v %v %q", b.atsi.lastOK, b.hosts.HasATSi(), b.atsiStatus())
	}

	// Turned off: the directory goes at start, its hosts kept deleted to
	// come back with it, and its cache stays.
	config.SaveSettings(config.Settings{})
	c := New(newFakePlatform(t))
	if c.hosts.HasATSi() || len(c.hosts.Live()) != 0 || len(c.hosts.Deleted()) != 0 {
		t.Fatalf("off: %v", c.hosts.Folders)
	}
	deleted := 0
	for _, h := range c.hosts.Hosts {
		if config.IsATSiHost(h.ID) && h.Deleted() {
			deleted++
		}
	}
	if deleted != 3 {
		t.Fatalf("off: %d hosts kept deleted, want 3", deleted)
	}
	if _, err := os.Stat(filepath.Join(dir, config.ATSiCacheName)); err != nil {
		t.Fatal(err)
	}
}

// The manifest is read over HTTPS with the bearer token, and anything
// but 200 is an error; the token never goes over plain HTTP, nor through
// a redirect from HTTPS to HTTP; more than atsiMaxManifest is refused; a
// file is read as it is.
func TestFetchATSiManifest(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("the token went over HTTP: %q", r.Header.Get("Authorization"))
		}
		w.Write([]byte(atsiManifest))
	}))
	defer plain.Close()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/down":
			http.Redirect(w, r, plain.URL+"/atsi.json", http.StatusFound)
			return
		case "/big":
			w.Write(make([]byte, atsiMaxManifest+1))
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		w.Write([]byte(atsiManifest))
	}))
	defer srv.Close()
	// The test server's certificate, with the app's redirect rule.
	defer func(c *http.Client) { atsiClient = c }(atsiClient)
	atsiClient = &http.Client{Transport: srv.Client().Transport, CheckRedirect: atsiCheckRedirect}

	ctx := context.Background()
	s := config.ATSiSettings{Source: config.ATSiURL, URL: srv.URL + "/atsi.json"}
	data, err := fetchATSiManifest(ctx, s, "test-token")
	if err != nil || string(data) != atsiManifest {
		t.Fatalf("%q, %v", data, err)
	}
	var he *atsiHTTPError
	if _, err := fetchATSiManifest(ctx, s, ""); !errors.As(err, &he) || he.code != http.StatusUnauthorized {
		t.Fatalf("without the token: %v", err)
	}
	if _, err := fetchATSiManifest(ctx, config.ATSiSettings{Source: config.ATSiURL, URL: srv.URL + "/down"}, "test-token"); !errors.Is(err, errATSiDowngrade) {
		t.Fatalf("downgrade: %v", err)
	}
	if _, err := fetchATSiManifest(ctx, config.ATSiSettings{Source: config.ATSiURL, URL: srv.URL + "/big"}, ""); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Fatalf("big: %v", err)
	}
	httpURL := config.ATSiSettings{Source: config.ATSiURL, URL: plain.URL + "/atsi.json"}
	if _, err := fetchATSiManifest(ctx, httpURL, "test-token"); !errors.Is(err, errATSiTokenHTTP) {
		t.Fatalf("token over HTTP: %v", err)
	}
	if data, err := fetchATSiManifest(ctx, httpURL, ""); err != nil || string(data) != atsiManifest {
		t.Fatalf("HTTP without a token: %q, %v", data, err)
	}
	if _, err := fetchATSiManifest(ctx, config.ATSiSettings{Source: config.ATSiURL, URL: "file:///etc/passwd"}, "test-token"); !errors.Is(err, errATSiBadURL) {
		t.Fatalf("file URL: %v", err)
	}

	path := filepath.Join(t.TempDir(), "devices.json")
	os.WriteFile(path, []byte(atsiManifest), 0o600)
	data, err = fetchATSiManifest(ctx, config.ATSiSettings{Source: config.ATSiFile, File: "  " + path + " "}, "")
	if err != nil || string(data) != atsiManifest {
		t.Fatalf("file: %q, %v", data, err)
	}
	if _, err := fetchATSiManifest(ctx, config.ATSiSettings{Source: config.ATSiFile, File: path + ".missing"}, ""); err == nil {
		t.Fatal("a missing file read")
	}
}

// Cloud sync leaves the directory out of what it uploads, and keeps it
// as it is when it applies what it downloads.
func TestATSiNotCloudSynced(t *testing.T) {
	a, _, tt, _ := atsiApp(t)
	p := a.localPayload()
	for _, raw := range append(slices.Clone(p.Folders), p.Hosts...) {
		var v struct{ ID string }
		json.Unmarshal(raw, &v)
		if config.IsATSiFolder(v.ID) || config.IsATSiHost(v.ID) {
			t.Fatalf("uploads %s", raw)
		}
	}
	// What another device sent: the user's hosts only, and a stray
	// device of its own directory, which is dropped.
	remote := p.Clone()
	stray, _ := json.Marshal(&config.Host{ID: atsiID("Other", "10.0.0.1", 22), Name: "stray", Addr: "10.0.0.1"})
	remote.Hosts = append(remote.Hosts[:len(remote.Hosts):len(remote.Hosts)], stray)
	rows := connShown(a)
	a.applyPayload(remote)
	if a.hosts.Folders[0].ID != config.ATSiRootID || a.hosts.Host(gateID) == nil {
		t.Fatalf("directory lost: %v", a.hosts.Folders)
	}
	if a.hosts.Host(atsiID("Other", "10.0.0.1", 22)) != nil {
		t.Fatal("a device of another directory kept")
	}
	tt.Frame()
	if !slices.Equal(connShown(a), rows) {
		t.Fatalf("rows %q, want %q", connShown(a), rows)
	}
}

// A manifest of the PM platform's devices groups them by customer, else
// the remark's, else 未分配, and the Connections page knows which are
// online, muting those that are not.
func TestATSiDevicesOnline(t *testing.T) {
	a, p, tt, f := atsiApp(t)
	f.set(`{"version":1,"devices":[
		{"pid":"AT_3590_040B","host":"203.0.113.5","port":50022,"online":true,"remark":"AT_3590_040B-湖南合创"},
		{"pid":"AT_3570_0406","customer":"大连瑞昇达","name":"炉前","host":"203.0.113.5","port":50030,"online":false},
		{"pid":"AT_1111_2222","host":"203.0.113.5","port":50040}]}`, nil)
	a.syncATSiNow(time.Now())
	p.until(t, "the sync", func() bool { return !a.atsi.running && a.atsi.err == nil && len(a.atsi.online) == 2 })
	openAll(a)
	tt.Frame()
	want := []string{"ATSi", "  湖南合创", "    AT_3590_040B", "  大连瑞昇达", "    炉前", "  " + config.ATSiUnassigned, "    AT_1111_2222"}
	if got := connShown(a); !slices.Equal(got[:len(want)], want) {
		t.Fatalf("rows %q, want %q", got, want)
	}
	pid := func(id string) *config.Host { return a.hosts.Host(config.ATSiHostID("", config.ATSiDevice{PID: id})) }
	for id, want := range map[string][2]bool{
		"AT_3590_040B": {true, true}, "AT_3570_0406": {false, true}, "AT_1111_2222": {false, false},
	} {
		h := pid(id)
		if h == nil {
			t.Fatalf("no %s", id)
		}
		if online, known := a.atsiOnline(h); online != want[0] || known != want[1] {
			t.Errorf("%s: online %v, known %v", id, online, known)
		}
	}
	if h := pid("AT_3590_040B"); h.Notes != "AT_3590_040B-湖南合创" || h.PortOr22() != 50022 {
		t.Fatalf("host %+v", h)
	}
}

// A device that leaves the manifest is hidden from the page and from the
// manager, "Show deleted" included, keeping its settings, saved password
// and ID; it comes back as it was, and the session open to it keeps its
// host meanwhile.
func TestATSiSoftDelete(t *testing.T) {
	a, p, tt, f := atsiApp(t)
	id := gateID
	h := a.hosts.Host(id)
	h.Auth, h.KeyPath, h.TermType = config.AuthKey, "~/.ssh/acme", "vt220"
	h.Tunnels = []config.Tunnel{{Kind: config.TunnelDynamic, ListenPort: 1080}}
	a.setSecret(hostSecretKey(id, secretPassphrase), "test-passphrase")
	p.until(t, "the store", storeSettled(a, p))
	s := demoSession(a, "gate", "gw.acme.example")
	s.Host = h

	f.set(`{"version":1,"companies":[{"name":"大连瑞昇达","hosts":[{"name":"1 号机","host":"192.168.1.11"}]}]}`, nil)
	a.syncATSiNow(time.Now())
	p.until(t, "the sync", func() bool { return !a.atsi.running && h.Deleted() })
	openAll(a)
	tt.Frame()
	if slices.Contains(connShown(a), "    gate") || slices.Contains(connShown(a), "  Acme") {
		t.Fatalf("rows %q", connShown(a))
	}
	a.manager.showDeleted = true
	if slices.ContainsFunc(flatItems(a.newManagerTree(&a.manager)), func(it managerItem) bool { return it.host == id }) {
		t.Fatal("the manager lists it as deleted")
	}
	p.until(t, "the store", storeSettled(a, p))
	p.fakeSecrets.mu.Lock()
	kept := p.stored[hostSecretKey(id, secretPassphrase)]
	p.fakeSecrets.mu.Unlock()
	if kept != "test-passphrase" || s.Host != h {
		t.Fatalf("passphrase %q, session host %p", kept, s.Host)
	}

	f.set(atsiManifest, nil)
	a.syncATSiNow(time.Now())
	p.until(t, "the sync", func() bool { return !a.atsi.running && !h.Deleted() })
	tt.Frame()
	if a.hosts.Host(id) != h || h.KeyPath != "~/.ssh/acme" || h.TermType != "vt220" || len(h.Tunnels) != 1 || h.Auth != config.AuthKey {
		t.Fatalf("back as %+v", h)
	}
	openAll(a)
	tt.Frame()
	if !slices.Contains(connShown(a), "    gate") {
		t.Fatalf("rows %q", connShown(a))
	}
}

// A manifest of devices with bad entries keeps the good ones, and says
// how many it skipped under the tree and on the options' page.
func TestATSiSkippedEntries(t *testing.T) {
	a, p, tt, f := atsiApp(t)
	f.set(`{"version":1,"devices":[
		{"pid":"AT_3590_040B","host":"203.0.113.5","port":50022,"remark":"AT_3590_040B-湖南合创"},
		{"pid":"AT_3590_040E","host":"203.0.113.5","port":50025,"remark":"AT_3590_040E-湖南合创"},
		{"pid":"AT_3590_040F","host":"203.0.113.5","port":50026,"remark":"AT_3590_040F-湖南合创"},
		{"pid":"AT_3590_040C","host":"203.0.113.5"},
		{"pid":"AT_3590_040D","port":"x"}]}`, nil)
	a.syncATSiNow(time.Now())
	p.until(t, "the sync", func() bool { return !a.atsi.running && a.atsi.skipped == 2 })
	openAll(a)
	tt.Frame()
	if !slices.Contains(connShown(a), "    AT_3590_040B") {
		t.Fatalf("rows %q", connShown(a))
	}
	// Some skipped, the rest used: a sync that worked, said so.
	want := locales.AtsiLastSynced(a.atsi.lastOK.Local().Format("2006-01-02 15:04")) + " · " + locales.AtsiSkipped(2, 3)
	if a.atsiStatus() != want || !tt.HasText(want) {
		t.Fatalf("status %q, want %q; texts %q", a.atsiStatus(), want, tt.Texts())
	}
}

// The editor saves what is the user's on an ATSi host by what the host is
// as it saves, not as it opened: a device that left the manifest
// meanwhile is not saved, nor made a host of the user's.
func TestATSiEditorAfterSync(t *testing.T) {
	a, p, _, f := atsiApp(t)
	id := gateID
	a.editConnection(a.hosts.Host(id))
	ed := a.editor
	if ed == nil || !ed.atsi || ed.atsiUser {
		t.Fatalf("editor %+v", ed)
	}
	ed.name, ed.user, ed.keyPath, ed.auth = "renamed", "ops", "~/.ssh/acme", config.AuthKey
	a.saveEditor()
	h := a.hosts.Host(id)
	if h.Name != "gate" || h.User != "ops" || h.KeyPath != "~/.ssh/acme" {
		t.Fatalf("saved %+v", h)
	}

	a.editConnection(h)
	ed = a.editor
	ed.keyPath = "~/.ssh/other"
	f.set(`{"version":1,"companies":[]}`, nil)
	a.syncATSiNow(time.Now())
	p.until(t, "the sync", func() bool { return !a.atsi.running && h.Deleted() })
	n := len(a.hosts.Hosts)
	a.saveEditor()
	if ed.saveErr == nil || ed.saveErr() != locales.AtsiHostGone() || len(a.hosts.Hosts) != n || h.KeyPath != "~/.ssh/acme" {
		t.Fatalf("saved after it left: err set %v, hosts %d → %d, key %q", ed.saveErr != nil, n, len(a.hosts.Hosts), h.KeyPath)
	}
}

// The page's fields keep what is typed as it is, spaces included, as in
// C:\Program Files.
func TestATSiOptionsSpaces(t *testing.T) {
	a, p, _, _ := atsiApp(t)
	a.openOptions()
	a.optionsNav.Page = pageATSi
	tt := p.show(t, WindowOptions)
	tt.Frame()
	typeInto(t, tt, locales.AtsiFile(), "C:\\Program ")
	tt.Frame()
	tt.Type("Files\\atsi devices.json")
	tt.Frame()
	if got := a.settings.ATSi.File; got != "C:\\Program Files\\atsi devices.json" {
		t.Fatalf("file %q", got)
	}
}

// A token typed is kept in memory and saved once typing rests, not at
// each key, with the origin of the URL it is for; it is sent to that
// origin only, and a server that wants it elsewhere is told why it got
// none.
func TestATSiTokenOrigin(t *testing.T) {
	a, p, tt := connPageApp(t, "en")
	var mu sync.Mutex
	var sent []string
	a.fetchATSi = func(_ context.Context, s config.ATSiSettings, token string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, token)
		if token == "" {
			return nil, &atsiHTTPError{code: http.StatusUnauthorized, status: "401 Unauthorized"}
		}
		return []byte(atsiManifest), nil
	}
	a.settings.ATSi = config.ATSiSettings{Source: config.ATSiURL, URL: "https://pm.example.com/atsi.json"}
	p.until(t, "the token's read", func() bool { return a.atsi.loaded && !a.atsi.running })
	calls := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(sent)
	}
	n := len(calls())

	for _, prefix := range []string{"t", "te", "tes", "test-token"} {
		a.setATSiToken(prefix, tt.Now())
		tt.Frame()
	}
	p.until(t, "the store", storeSettled(a, p))
	p.fakeSecrets.mu.Lock()
	_, early := p.stored[atsiTokenKey]
	p.fakeSecrets.mu.Unlock()
	if early || !a.atsi.dirty {
		t.Fatal("the token was saved while typed")
	}
	tt.Advance(atsiTypingPause)
	p.until(t, "the sync with the token", func() bool { return len(calls()) > n && !a.atsi.running })
	p.until(t, "the store", storeSettled(a, p))
	p.fakeSecrets.mu.Lock()
	stored := p.stored[atsiTokenKey]
	p.fakeSecrets.mu.Unlock()
	if stored != "test-token" || a.settings.ATSi.TokenOrigin != "https://pm.example.com" || calls()[len(calls())-1] != "test-token" {
		t.Fatalf("stored %q, origin %q, sent %q", stored, a.settings.ATSi.TokenOrigin, calls())
	}

	// The URL now names another server: the token is not sent there.
	a.setATSiField(func(s *config.ATSiSettings) { s.URL = "https://other.example.com/atsi.json" }, tt.Now())
	if !a.atsi.lastOK.IsZero() || !a.atsiStale() {
		t.Fatalf("lastOK %v, stale %v after the source changed", a.atsi.lastOK, a.atsiStale())
	}
	n = len(calls())
	tt.Advance(atsiTypingPause)
	p.until(t, "the sync without the token", func() bool { return len(calls()) > n && !a.atsi.running })
	if got := calls()[len(calls())-1]; got != "" || !errors.Is(a.atsi.err, errATSiTokenOrigin) {
		t.Fatalf("sent %q, err %v", got, a.atsi.err)
	}
	tt.Frame()
	if !strings.Contains(a.atsiStatus(), locales.AtsiTokenOtherOrigin()) || !strings.Contains(a.atsiStatus(), locales.AtsiNeverSynced()) {
		t.Fatalf("status %q", a.atsiStatus())
	}
}

// Sync now waits for a URL's token to be read from the store, as the
// syncs at start do, rather than ask without it.
func TestATSiSyncNowWaitsForToken(t *testing.T) {
	a, p := testApp(t)
	var mu sync.Mutex
	var sent []string
	a.fetchATSi = func(_ context.Context, _ config.ATSiSettings, token string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, token)
		return []byte(atsiManifest), nil
	}
	p.fakeSecrets.mu.Lock()
	p.stored[atsiTokenKey] = "test-token"
	p.fakeSecrets.mu.Unlock()
	a.settings.ATSi = config.ATSiSettings{Source: config.ATSiURL, URL: "https://pm.example.com/atsi.json", TokenOrigin: "https://pm.example.com"}
	a.syncATSiNow(time.Now())
	if a.atsi.running || !a.atsi.loading {
		t.Fatalf("running %v, loading %v", a.atsi.running, a.atsi.loading)
	}
	tt := ui.NewTester(a.View, 1280, 820)
	p.tt = tt
	p.until(t, "the sync", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sent) == 1 && !a.atsi.running
	})
	if sent[0] != "test-token" {
		t.Fatalf("sent %q", sent)
	}
}

// Delete pressed on an ATSi row of the page does nothing, as its menu has
// no Delete: the key goes through the same deleteItem. The same steps on
// a folder of the user's ask to delete it, so that the key is seen to
// reach the tree.
func TestATSiDeleteKey(t *testing.T) {
	a, _, tt, _ := atsiApp(t)
	tt.ClickAt(connRow(t, tt, "gate"))
	tt.Key(0, ui.KeyDelete)
	tt.Frame()
	if a.connTree.question != nil || a.hosts.Host(gateID).Deleted() {
		t.Fatal("Delete asked, or deleted")
	}
	tt.ClickAt(connRow(t, tt, "Production"))
	tt.Key(0, ui.KeyDelete)
	tt.Frame()
	if a.connTree.question == nil || !tt.HasText(locales.DeleteFolderTitle("Production")) {
		t.Fatalf("Delete on the user's folder did not ask; texts %q", tt.Texts())
	}
}

// A manifest whose device entries are mostly invalid, as after a change
// of format on the PM platform, is a failed sync: no device is deleted,
// the cache is not replaced, and the status says why, with how many
// entries were skipped.
func TestATSiMostlyInvalidKeepsTree(t *testing.T) {
	a, p, tt, f := atsiApp(t)
	before, last := connShown(a), a.atsi.lastOK
	cache, err := os.ReadFile(filepath.Join(config.Dir(), config.ATSiCacheName))
	if err != nil {
		t.Fatal(err)
	}
	f.set(`{"version":1,"devices":[
		{"pid":"AT_3590_040B","host":"203.0.113.5","port":"50022"},
		{"pid":"AT_3590_040C","host":"203.0.113.5","port":"50023"},
		{"pid":"AT_3590_040D","host":"203.0.113.5","port":50024}]}`, nil)
	a.syncATSiNow(time.Now())
	p.until(t, "the sync", func() bool { return !a.atsi.running && a.atsi.err != nil })
	var skip *config.ATSiSkipError
	if !errors.As(a.atsi.err, &skip) || len(skip.Skipped) != 2 || skip.Valid != 1 {
		t.Fatalf("err %v", a.atsi.err)
	}
	tt.Frame()
	if got := connShown(a); !slices.Equal(got, before) || !a.atsi.lastOK.Equal(last) {
		t.Fatalf("rows %q, want %q", got, before)
	}
	for _, h := range a.hosts.Hosts {
		if config.IsATSiHost(h.ID) && h.Deleted() {
			t.Fatalf("%s deleted", h.Name)
		}
	}
	if now, _ := os.ReadFile(filepath.Join(config.Dir(), config.ATSiCacheName)); string(now) != string(cache) {
		t.Fatal("the cache was replaced")
	}
	// Too many skipped: a failure, said as one, not as a sync that used
	// the rest.
	why := locales.AtsiTooManyInvalid(2, 3, skip.Skipped[0])
	if !strings.Contains(a.atsiStatus(), why) || !tt.HasText(a.atsiStatus()) || strings.Contains(a.atsiStatus(), locales.AtsiSkipped(2, 1)) {
		t.Fatalf("status %q; texts %q", a.atsiStatus(), tt.Texts())
	}
	for _, lang := range []string{"en", "zh-Hans"} {
		if partial, failed := locales.In(lang).AtsiSkipped(2, 3), locales.In(lang).AtsiTooManyInvalid(2, 3, "x"); partial == failed || strings.Contains(failed, partial) {
			t.Errorf("%s: %q and %q", lang, partial, failed)
		}
	}
}

// A device that left the manifest ATSiRetention ago is removed for good,
// and the app forgets its saved secrets with it.
func TestATSiPurgeForgetsSecrets(t *testing.T) {
	a, p, _, _ := atsiApp(t)
	key := hostSecretKey(gateID, secretPassword)
	a.setSecret(key, "test-password")
	a.passwords[gateID] = "test-password"
	p.until(t, "the store", storeSettled(a, p))
	left := time.Now()
	origin := a.settings.ATSi.Origin()
	a.mergeATSi(&config.ATSiManifest{Version: 1}, origin, left)
	p.until(t, "the store", storeSettled(a, p))
	p.fakeSecrets.mu.Lock()
	_, kept := p.stored[key]
	p.fakeSecrets.mu.Unlock()
	if !kept || a.hosts.Host(gateID) == nil {
		t.Fatal("forgotten as it left")
	}
	a.mergeATSi(&config.ATSiManifest{Version: 1}, origin, left.Add(config.ATSiRetention+time.Second))
	p.until(t, "the store", storeSettled(a, p))
	p.fakeSecrets.mu.Lock()
	_, kept = p.stored[key]
	p.fakeSecrets.mu.Unlock()
	if kept || a.hosts.Host(gateID) != nil || a.passwords[gateID] != "" {
		t.Fatal("not forgotten after ATSiRetention")
	}
}

// A server that refuses with 403 for want of a token withheld, as one of
// another origin, says why too; and a token over plain HTTP is said.
func TestATSiTokenWithheld403(t *testing.T) {
	a, p, _ := connPageApp(t, "en")
	a.fetchATSi = func(_ context.Context, _ config.ATSiSettings, token string) ([]byte, error) {
		return nil, &atsiHTTPError{code: http.StatusForbidden, status: "403 Forbidden"}
	}
	a.atsi.token, a.atsi.loaded = "test-token", true
	a.settings.ATSi = config.ATSiSettings{Source: config.ATSiURL, URL: "https://pm.example.com/a.json", TokenOrigin: "https://old.example.com"}
	a.syncATSiNow(time.Now())
	p.until(t, "the sync", func() bool { return !a.atsi.running && a.atsi.err != nil })
	if !errors.Is(a.atsi.err, errATSiTokenOrigin) || !strings.Contains(a.atsiStatus(), locales.AtsiTokenOtherOrigin()) {
		t.Fatalf("err %v, status %q", a.atsi.err, a.atsiStatus())
	}
	if got := atsiErrorText(errATSiTokenHTTP); got != locales.AtsiTokenNeedsHTTPS() {
		t.Fatalf("%q", got)
	}
}

// A manifest without its lists, or with them null, is a failed sync: no
// device is deleted and the cache stays; an empty list, on purpose, is an
// empty manifest.
func TestATSiMissingListsKeepsTree(t *testing.T) {
	a, p, tt, f := atsiApp(t)
	before := connShown(a)
	cache, _ := os.ReadFile(filepath.Join(config.Dir(), config.ATSiCacheName))
	for _, data := range []string{`{"version":1}`, `{"version":1,"companies":null,"devices":null}`, `{"version":1,"company":[]}`} {
		f.set(data, nil)
		a.syncATSiNow(time.Now())
		p.until(t, "the sync", func() bool { return !a.atsi.running && a.atsi.err != nil })
		tt.Frame()
		if got := connShown(a); !slices.Equal(got, before) {
			t.Fatalf("%s: rows %q, want %q", data, got, before)
		}
		if now, _ := os.ReadFile(filepath.Join(config.Dir(), config.ATSiCacheName)); string(now) != string(cache) {
			t.Fatalf("%s: the cache was replaced", data)
		}
	}
	f.set(`{"version":1,"companies":[]}`, nil)
	a.syncATSiNow(time.Now())
	p.until(t, "the sync", func() bool { return !a.atsi.running && a.atsi.err == nil })
	if h := a.hosts.Host(gateID); h == nil || !h.Deleted() {
		t.Fatalf("an empty manifest left %+v", h)
	}
}

// A device known by its company, address and port only, as one written by
// hand, keeps its host, ID, settings and saved password across a restart,
// the directory turned off and on, and a while missing from the manifest.
func TestATSiAddressHostPersists(t *testing.T) {
	a, p, _, f := atsiApp(t)
	one := a.hosts.ATSiHostFor("大连瑞昇达", config.ATSiDevice{Host: "192.168.1.11", Port: 22})
	if one == nil {
		t.Fatal("no 1 号机")
	}
	id := one.ID
	one.Auth, one.KeyPath = config.AuthKey, "~/.ssh/one"
	key := hostSecretKey(id, secretPassphrase)
	a.setSecret(key, "test-passphrase")
	p.until(t, "the store", storeSettled(a, p))
	same := func(when string, h *config.Host) {
		t.Helper()
		if h == nil || h.ID != id || h.Deleted() || h.KeyPath != "~/.ssh/one" || h.Auth != config.AuthKey {
			t.Fatalf("%s: %+v", when, h)
		}
		p.fakeSecrets.mu.Lock()
		defer p.fakeSecrets.mu.Unlock()
		if p.stored[key] != "test-passphrase" {
			t.Fatalf("%s: passphrase %q", when, p.stored[key])
		}
	}

	// Missing for a while, then back.
	f.set(`{"version":1,"companies":[{"name":"Acme","hosts":[{"name":"gate","host":"gw.acme.example","port":2222,"pid":"AT_0000_ACE1"}]}]}`, nil)
	a.syncATSiNow(time.Now())
	p.until(t, "the sync", func() bool { return !a.atsi.running && one.Deleted() })
	f.set(atsiManifest, nil)
	a.syncATSiNow(time.Now())
	p.until(t, "the sync", func() bool { return !a.atsi.running && !one.Deleted() })
	same("back", a.hosts.Host(id))

	// Turned off and on.
	a.setATSiSource(config.ATSiOff)
	if !one.Deleted() {
		t.Fatal("not deleted while off")
	}
	a.setATSiSource(config.ATSiFile)
	a.syncATSiNow(time.Now())
	p.until(t, "the sync", func() bool { return !a.atsi.running && !one.Deleted() })
	same("on again", a.hosts.Host(id))

	// Restarted, with what is on disk.
	if err := config.SaveHosts(a.hosts); err != nil {
		t.Fatal(err)
	}
	if err := config.SaveSettings(a.settings); err != nil {
		t.Fatal(err)
	}
	b := New(p)
	same("restarted", b.hosts.ATSiHostFor("大连瑞昇达", config.ATSiDevice{Host: "192.168.1.11", Port: 22}))
}
