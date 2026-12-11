package config

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// The ATSi device directory: a folder named ATSi, always the first at the
// top of the connection tree, holding a folder per customer company and,
// in each, the company's devices. It is not edited by hand: it is made
// from a manifest, a JSON file served over HTTP(S) or kept on disk
// (ATSiSettings), synced at start and every few minutes, and the last
// manifest that synced is kept in atsi-tree.json for starting offline.
//
// Its folders and hosts live in hosts.json with the user's, under IDs of
// their own (ATSiRootID, and the prefixes of ATSiFolderID and ATSiHostID)
// derived from the company's name and the host's address, so that a host
// keeps its ID, and with it its sessions, history and saved password,
// from one sync to the next.

// ATSiManifestVersion is the version of the manifest this build reads.
const ATSiManifestVersion = 1

// ATSiRootName is the name of the root folder of the directory.
const ATSiRootName = "ATSi"

// The IDs of the directory's folders and hosts. A folder or host the
// user makes has an ID of NewFolderID or NewHostID, "f" or "h" and a
// number, so these never name one of them.
const (
	// ATSiRootID is the root folder's ID.
	ATSiRootID = "atsi"
	// atsiFolderPrefix starts the IDs of the companies' folders.
	atsiFolderPrefix = "atsi-c-"
	// atsiHostPrefix starts the IDs of the devices' hosts.
	atsiHostPrefix = "atsi-h-"
)

// ATSiDefaultUser is the user of a device new to the directory whose
// manifest names none, as the connection editor's for a new host; the
// user can change it there.
const ATSiDefaultUser = "root"

// DefaultATSiInterval is the minutes between syncs of the directory when
// ATSiSettings.Interval is 0.
const DefaultATSiInterval = 10

// The kinds of manifest source (ATSiSettings.Source).
const (
	ATSiOff  = ""     // no directory
	ATSiURL  = "url"  // an HTTP(S) URL, with an optional bearer token
	ATSiFile = "file" // a file on this device
)

// ATSiSettings say where the directory's manifest is, in settings.json
// under "atsi". The bearer token of a URL is not here: the app keeps it
// in the system's credential store.
type ATSiSettings struct {
	// Source is ATSiURL, ATSiFile, or ATSiOff for no directory.
	Source string `json:"source,omitempty"`
	// URL is the manifest's address, for ATSiURL.
	URL string `json:"url,omitempty"`
	// File is the manifest's path, for ATSiFile.
	File string `json:"file,omitempty"`
	// Interval is the minutes between syncs: 0 for DefaultATSiInterval.
	Interval int `json:"interval,omitempty"`
	// TokenOrigin is the origin of URL (URLOrigin) when the bearer token
	// was saved: the token goes to that origin only, so that editing the
	// URL never sends it elsewhere.
	TokenOrigin string `json:"tokenOrigin,omitempty"`
}

// URLOrigin is the origin of a URL, as "https://pm.example.com:8443":
// its scheme and host in lower case, "" for one that is not http(s) or
// has no host. raw is trimmed first, as it is kept as typed.
func URLOrigin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	// Only the web's: a bearer token goes nowhere else.
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

// Enabled says whether the settings name a manifest to sync from.
func (s ATSiSettings) Enabled() bool {
	switch s.Source {
	case ATSiURL:
		return strings.TrimSpace(s.URL) != ""
	case ATSiFile:
		return strings.TrimSpace(s.File) != ""
	}
	return false
}

// IntervalOrDefault is the time between syncs: Interval minutes, or
// DefaultATSiInterval when it is not set.
func (s ATSiSettings) IntervalOrDefault() time.Duration {
	if s.Interval <= 0 {
		return DefaultATSiInterval * time.Minute
	}
	return time.Duration(s.Interval) * time.Minute
}

// ATSiManifest is the directory's manifest, in either of two shapes, or
// both at once. Companies lists each company with its hosts:
//
//	{"version": 1, "companies": [{"name": "...", "hosts": [
//	  {"name": "...", "host": "192.0.2.1", "port": 22, "user": "...", "note": "..."}]}]}
//
// Devices is a flat list, as the PM platform's device list built from the
// NPS tunnels has them, each naming its customer:
//
//	{"version": 1, "devices": [{"pid": "AT_3590_040B", "customer": "...",
//	  "name": "...", "host": "203.0.113.5", "port": 50022, "user": "...",
//	  "online": true, "remark": "AT_3590_040B-..."}]}
//
// ParseATSiManifest gathers the devices into Companies, so that a parsed
// manifest has Companies only.
type ATSiManifest struct {
	Version   int           `json:"version"`
	Companies []ATSiCompany `json:"companies"`
	Devices   []ATSiDevice  `json:"devices,omitempty"`

	// Skipped says why each entry of Devices that ParseATSiManifest left
	// out was left out. It is not part of the file.
	Skipped []string `json:"-"`
	// Keep are the IDs of the hosts of entries skipped whose PID could be
	// read: the device is still listed, only its entry is wrong, so
	// MergeATSi keeps its host as it is rather than delete it. It is not
	// part of the file; the cache keeps it (ATSiCache.Keep).
	Keep []string `json:"-"`
}

// ATSiSkipError refuses a manifest of which more entries of Devices were
// skipped than kept, or all: a change of the format on the PM platform's
// side, say, rather than a few devices not yet set up. Taken as it is, it
// would empty the directory.
type ATSiSkipError struct {
	// Skipped says why each entry was skipped (ATSiManifest.Skipped).
	Skipped []string
	// Valid is how many entries were kept.
	Valid int
}

func (e *ATSiSkipError) Error() string {
	return fmt.Sprintf("manifest: %d of %d devices are invalid, as %s", len(e.Skipped), len(e.Skipped)+e.Valid, e.Skipped[0])
}

// ATSiCompany is a customer company: a folder of the directory.
type ATSiCompany struct {
	Name  string       `json:"name"`
	Hosts []ATSiDevice `json:"hosts"`
}

// ATSiDevice is one of a company's devices: a host of the directory.
// Host is required, and Name unless PID is set. Port is 22 when 0 in
// Companies; in Devices, where Host is an NPS server whose own port 22 is
// not the device's, it is required.
// Passwords are never in the manifest: the app asks for one at the first
// connection, and keeps it as it does any host's.
type ATSiDevice struct {
	// PID is the device's ID on the PM platform, as AT_3590_040B: when
	// set, it is what identifies the device across syncs, and its name
	// when it has none.
	PID string `json:"pid,omitempty"`
	// ID identifies a device without a PID across syncs, as its serial
	// number: whoever writes the manifest chooses it, unique across the
	// manifest, as a device given the ID another had inherits its host.
	// A device with neither is known by its company, address and port.
	ID ATSiID `json:"id,omitempty"`
	// Customer is the company of a device of Devices: "" for the one its
	// Remark names after the PID, else ATSiUnassigned.
	Customer string `json:"customer,omitempty"`
	Name     string `json:"name"`
	Host     string `json:"host"`
	Port     int    `json:"port,omitempty"`
	User     string `json:"user,omitempty"`
	Note     string `json:"note,omitempty"`
	// Remark is the NPS client's remark, as AT_3590_040B-湖南合创: the
	// PID, then the customer's name. It is the host's notes when Note is
	// empty.
	Remark string `json:"remark,omitempty"`
	// Online is whether the device's tunnel is connected, nil when the
	// manifest does not say.
	Online *bool `json:"online,omitempty"`

	// ProxyHost and ProxyPort are the names the PM platform's device list
	// gives Host and Port, read when those are not set.
	ProxyHost string `json:"proxyHost,omitempty"`
	ProxyPort int    `json:"proxyPort,omitempty"`
	// Enabled false leaves the device out, as the PM platform does.
	Enabled *bool `json:"enabled,omitempty"`
}

// ATSiID is the "id" of a device: a string, or a number taken as the
// string it is written as (42 is "42"), trimmed. Empty, or with control
// characters, it is refused, as a device's identity must neither be
// missing when given nor run into the separators of another's key.
type ATSiID string

func (id *ATSiID) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*id = ""
		return nil
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return err
	}
	var s string
	switch v := v.(type) {
	case string:
		s = v
	case json.Number:
		s = v.String()
	default:
		return fmt.Errorf("id %s is not a string or a number", data)
	}
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return errors.New("id is empty")
	case hasControl(s):
		return fmt.Errorf("id %q has control characters", s)
	}
	*id = ATSiID(s)
	return nil
}

// hasControl says whether s has a control character, which no name,
// address or identifier of the manifest may have.
func hasControl(s string) bool {
	return strings.ContainsFunc(s, unicode.IsControl)
}

// ATSiUnassigned is the folder of the devices whose customer is known
// neither from the manifest nor from their remark.
const ATSiUnassigned = "未分配"

// atsiPIDRe finds the PID at the start of a remark, as the PM platform's
// sync (PID_RE of remote_access_sync.py) does: AT_3570_0406.
var atsiPIDRe = regexp.MustCompile(`^([A-Za-z]{2}_[0-9A-Za-z]{4}_[0-9A-Za-z]{4})`)

// atsiRemark splits a remark into the PID it starts with and the
// customer's name after it, as AT_3590_040B-湖南合创; both "" when it does
// not start with a PID.
func atsiRemark(remark string) (pid, customer string) {
	m := atsiPIDRe.FindString(strings.TrimSpace(remark))
	if m == "" {
		return "", ""
	}
	rest := strings.TrimSpace(strings.TrimSpace(remark)[len(m):])
	return strings.ToUpper(m), strings.TrimSpace(strings.TrimLeft(rest, "-_ "))
}

// atsiOnline is whether d is known to be online.
func atsiOnline(d ATSiDevice) bool { return d.Online != nil && *d.Online }

// ParseATSiManifest reads and checks a manifest. Only data that is not
// JSON, a version other than ATSiManifestVersion, or a fault in
// Companies, which people write by hand, refuse it whole: there, every
// company needs a name, every device a name (or a PID), an address and a
// port 1 to 65535, 22 when missing, and no device without a PID may be
// listed twice. Devices, which the PM platform makes by the hundred, are
// checked one by one: an entry that is not an object of the format,
// lacks its address, its port (22 there is the NPS server's own), or a
// name, or repeats another without a PID, is left out and said why in
// Skipped, and the rest are kept; the hosts of those whose PID can still
// be read are kept as they are (Keep). More entries skipped than kept, or
// all of them, refuse the whole manifest with an ATSiSkipError, as a
// change of format would: the directory is not emptied by it. Entries
// with "enabled": false, in Devices or Companies, are left out, neither
// kept nor skipped.
//
// Names and addresses are trimmed, and companies with the same name are
// joined into one. Devices are gathered by customer: their own, else the
// one in their remark, else ATSiUnassigned, after the companies and in
// the order first met. A PID listed more than once is the one entry that
// is online, else the first, as the PM platform picks among an NPS
// client's tunnels.
func ParseATSiManifest(data []byte) (*ATSiManifest, error) {
	// Devices as raw JSON, so that one entry of the wrong shape is
	// skipped rather than failing the whole file. Both lists as pointers,
	// to tell a list missing, or null, from one that is empty.
	var m struct {
		Version   int                `json:"version"`
		Companies *[]ATSiCompany     `json:"companies"`
		Devices   *[]json.RawMessage `json:"devices"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	// Anything after the object is a file cut or joined by mistake.
	if dec.More() {
		return nil, errors.New("manifest: data after the JSON object")
	}
	if m.Version != ATSiManifestVersion {
		return nil, fmt.Errorf("manifest: version %d, want %d", m.Version, ATSiManifestVersion)
	}
	// Neither list, or both null, is a manifest broken on its way, as a
	// key renamed or a generator stopped halfway: taken for an empty one,
	// it would delete every device. An empty list, [], is an empty
	// manifest, said so on purpose.
	if m.Companies == nil && m.Devices == nil {
		return nil, errors.New(`manifest: neither "companies" nor "devices" is a list`)
	}
	companies, devices := deref(m.Companies), deref(m.Devices)

	// The devices kept, with their companies, in the manifest's order.
	type entry struct {
		company string
		d       ATSiDevice
		// empty marks a company without devices, kept for its folder.
		empty bool
	}
	out := &ATSiManifest{Version: m.Version, Companies: []ATSiCompany{}}
	var kept []entry
	byPID := map[string]int{} // the place in kept of a PID's entry
	seen := map[string]bool{} // the devices without a PID met, by key
	// add keeps d of company, or says why it is not kept: "" when it is,
	// or is a PID's other tunnel.
	add := func(company string, d ATSiDevice) string {
		if d.PID != "" {
			// The PM platform's rule for a PID with several tunnels: the
			// one online, else the first.
			if at, ok := byPID[d.PID]; ok {
				if atsiOnline(d) && !atsiOnline(kept[at].d) {
					kept[at] = entry{company: company, d: d}
				}
				return ""
			}
			byPID[d.PID] = len(kept)
		} else {
			// Without a PID, the company, address and port are the
			// device's identity: a second device with all three would
			// take the first one's ID.
			key := atsiKey(company, d)
			if seen[key] {
				return fmt.Sprintf("host %s:%d is listed twice", d.Host, d.Port)
			}
			seen[key] = true
		}
		kept = append(kept, entry{company: company, d: d})
		return ""
	}

	for i, co := range companies {
		name := strings.TrimSpace(co.Name)
		switch {
		case name == "":
			return nil, fmt.Errorf("manifest: company %d has no name", i+1)
		case hasControl(name):
			return nil, fmt.Errorf("manifest: company %d has control characters in its name", i+1)
		}
		if len(co.Hosts) == 0 {
			kept = append(kept, entry{company: name, empty: true}) // its folder still shows
		}
		// j counts within the company, as whoever writes the file does.
		for j, d := range co.Hosts {
			// A host turned off is left out here too, before it could be
			// taken for a duplicate of the one that replaced it.
			if d.Enabled != nil && !*d.Enabled {
				continue
			}
			d, why := cleanATSiDevice(d, false)
			if why == "" {
				why = add(name, d)
			}
			if why != "" {
				return nil, fmt.Errorf("manifest: %s: host %d: %s", name, j+1, why)
			}
		}
	}
	valid := 0                // the entries of Devices kept
	keep := map[string]bool{} // the PIDs of those skipped
	for k, raw := range devices {
		skip := func(why, pid string) {
			out.Skipped = append(out.Skipped, fmt.Sprintf("device %d: %s", k+1, why))
			if pid != "" {
				keep[pid] = true
			}
		}
		var d ATSiDevice
		if err := json.Unmarshal(raw, &d); err != nil {
			skip(err.Error(), atsiRawPID(raw))
			continue
		}
		// A device the PM platform turned off is left out, not skipped.
		if d.Enabled != nil && !*d.Enabled {
			continue
		}
		d, why := cleanATSiDevice(d, true)
		if why != "" {
			skip(why, d.PID)
			continue
		}
		_, remarkCustomer := atsiRemark(d.Remark)
		// A device of the flat list goes to its customer, else the
		// remark's, else the unassigned ones'.
		company := cmp.Or(d.Customer, remarkCustomer, ATSiUnassigned)
		d.Customer = ""
		if why := add(company, d); why != "" {
			skip(why, "") // a device without a PID listed twice: none to keep
			continue
		}
		valid++
	}
	// Mostly wrong is a wrong manifest: kept, it would delete the devices
	// of every entry skipped.
	if n := len(out.Skipped); n > 0 && n > valid {
		return nil, &ATSiSkipError{Skipped: out.Skipped, Valid: valid}
	}
	for pid := range keep {
		// A PID listed by another entry, kept, is there already.
		if _, ok := byPID[pid]; !ok {
			out.Keep = append(out.Keep, ATSiHostID("", ATSiDevice{PID: pid}))
		}
	}
	slices.Sort(out.Keep)

	index := map[string]int{} // a company's place in out, by name
	for _, e := range kept {
		at, ok := index[e.company]
		if !ok {
			at = len(out.Companies)
			index[e.company] = at
			out.Companies = append(out.Companies, ATSiCompany{Name: e.company, Hosts: []ATSiDevice{}})
		}
		if !e.empty {
			out.Companies[at].Hosts = append(out.Companies[at].Hosts, e.d)
		}
	}
	return out, nil
}

// deref is *p, nil for nil.
func deref[T any](p *[]T) []T {
	if p == nil {
		return nil
	}
	return *p
}

// cleanATSiDevice trims d and fills it in: its address and port from
// ProxyHost and ProxyPort when missing, its PID from its remark, its name
// from its PID. why says what it lacks, "" for nothing. A device of the
// flat list (flat) must have a port; one of a company has 22 by default.
func cleanATSiDevice(d ATSiDevice, flat bool) (_ ATSiDevice, why string) {
	d.PID, d.Customer = strings.ToUpper(strings.TrimSpace(d.PID)), strings.TrimSpace(d.Customer)
	d.Name, d.Host = strings.TrimSpace(d.Name), strings.TrimSpace(d.Host)
	d.User, d.Note, d.Remark = strings.TrimSpace(d.User), strings.TrimSpace(d.Note), strings.TrimSpace(d.Remark)
	if d.Host == "" {
		d.Host = strings.TrimSpace(d.ProxyHost)
	}
	if d.Port == 0 {
		d.Port = d.ProxyPort
	}
	d.ProxyHost, d.ProxyPort, d.Enabled = "", 0, nil
	if d.PID == "" {
		d.PID, _ = atsiRemark(d.Remark)
	}
	if d.Name == "" {
		d.Name = d.PID
	}
	switch {
	// The parts of a device's identity are never to run into the
	// separators of its key (atsiKey).
	case hasControl(d.PID) || hasControl(d.Host) || hasControl(d.Customer):
		return d, "control characters in pid, host or customer"
	case d.Name == "":
		return d, "no name or pid"
	case d.Host == "":
		return d, d.Name + " has no host"
	case d.Port < 0 || d.Port > 65535:
		return d, fmt.Sprintf("%s has port %d", d.Name, d.Port)
	// A device of the flat list is behind an NPS server: without its
	// port, 22 would reach the server's own sshd, not the device.
	case d.Port == 0 && flat:
		return d, d.Name + " has no port"
	}
	if d.Port == 0 {
		d.Port = 22
	}
	return d, ""
}

// atsiRawPID is the PID of an entry of Devices that is not of the
// format, read as far as it can be: its "pid", else the PID its "remark"
// starts with; "" when neither is a string with one.
func atsiRawPID(raw json.RawMessage) string {
	var v struct {
		PID    any `json:"pid"`
		Remark any `json:"remark"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	if pid, ok := v.PID.(string); ok && strings.TrimSpace(pid) != "" {
		return strings.ToUpper(strings.TrimSpace(pid))
	}
	remark, _ := v.Remark.(string)
	pid, _ := atsiRemark(remark)
	return pid
}

// atsiKey is what identifies a device across syncs: its PID, which stays
// as the device moves to another company or tunnel; else the ID the
// manifest gives it; else its company's name, its address, in lower case
// as DNS names are, and its port, as the devices behind one NPS server
// share its address: all three, so that a device moved to another
// company, address or port is another device. Each kind has a namespace
// of its own, and no part has a control character (hasControl), so that
// no two keys of different devices are the same.
func atsiKey(company string, d ATSiDevice) string {
	switch {
	case d.PID != "":
		return "pid\x00" + strings.ToUpper(d.PID)
	case d.ID != "":
		return "id\x00" + string(d.ID)
	}
	return "addr\x00" + atsiAddrKey(company, d)
}

// atsiAddrKey is the company, address and port of d, as atsiKey has them
// without their namespace. The hosts of the previous versions of this
// directory had IDs of this alone (atsiLegacyID).
func atsiAddrKey(company string, d ATSiDevice) string {
	port := d.Port
	if port == 0 {
		port = 22
	}
	return company + "\x00" + strings.ToLower(d.Host) + "\x00" + strconv.Itoa(port)
}

// atsiKnown says whether d is known for itself, by its PID or the ID the
// manifest gives it, rather than by where it is reached.
func atsiKnown(d ATSiDevice) bool { return d.PID != "" || d.ID != "" }

// atsiHash is a short, stable digest of s, for an ID.
func atsiHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// ATSiFolderID is the ID of the folder of the company named name.
func ATSiFolderID(name string) string { return atsiFolderPrefix + atsiHash(name) }

// ATSiHostID is the ID of the host of the company's device d: a digest
// of its key (atsiKey). It is the same whenever the device is listed,
// across restarts, the directory turned off and on, and the device
// missing from the manifest for a while, so that it comes back as the
// same host, with the same settings and saved password. Only a change of
// what the key is made of, as a device without a PID or ID moved to
// another company, address or port, makes another host.
func ATSiHostID(company string, d ATSiDevice) string {
	return atsiHostPrefix + atsiHash(atsiKey(company, d))
}

// atsiLegacyID is the ID, or what the ID starts with, of the host of a
// device known by its company, address and port only, as earlier
// versions of the directory made them: a digest of the key without its
// namespace, followed by "-" and a random part, or not.
func atsiLegacyID(company string, d ATSiDevice) string {
	return atsiHostPrefix + atsiHash(atsiAddrKey(company, d))
}

// ATSiHostFor is the host of the company's device d in s, deleted or
// not: the one of ATSiHostID; else, for a device known by its company,
// address and port only, one an earlier version made for it
// (atsiLegacyID), not deleted first, which keeps its ID. nil for none.
func (s *Store) ATSiHostFor(company string, d ATSiDevice) *Host {
	if h := s.Host(ATSiHostID(company, d)); h != nil || atsiKnown(d) {
		return h
	}
	legacy := atsiLegacyID(company, d)
	var found *Host
	for _, h := range s.Hosts {
		if h.ID != legacy && !strings.HasPrefix(h.ID, legacy+"-") {
			continue
		}
		if !h.Deleted() {
			return h
		}
		if found == nil {
			found = h
		}
	}
	return found
}

// IsATSiFolder says whether the folder with the ID is the directory's
// root or one of its companies.
func IsATSiFolder(id string) bool { return id == ATSiRootID || strings.HasPrefix(id, atsiFolderPrefix) }

// IsATSiHost says whether the host with the ID is one of the directory's.
func IsATSiHost(id string) bool { return strings.HasPrefix(id, atsiHostPrefix) }

// HasATSi says whether s has the directory's root folder.
func (s *Store) HasATSi() bool { return s.Folder(ATSiRootID) != nil }

// ATSiRetention is how long a host that left the manifest is kept,
// deleted, for when it comes back: after that it is removed for good.
const ATSiRetention = 90 * 24 * time.Hour

// MergeATSi makes the directory in s what m lists, m nil for an empty
// directory: the root first of the folders, then the companies' folders
// and their hosts in the manifest's order. Each host keeps what the
// manifest does not say (how it logs in, its proxy, tunnels, terminal
// options, the time it last connected, its user when the manifest names
// none), and its ID; a host new to the directory logs in with a
// password, as ATSiDefaultUser when the manifest names no user.
//
// A host that left the manifest is not removed but deleted (DeletedAt),
// with everything the user set on it: no list shows it, not even the
// deleted hosts' (Store.Deleted), and it comes back as it was when the
// manifest lists it again (ATSiHostID). The hosts of m.Keep not deleted
// stay as they are. One deleted longer than ATSiRetention before
// now is removed for good, and its ID is in purged, for the app to
// forget its secrets. Folders that left the manifest are removed; the
// user's own hosts and folders stay as they are, but for any found
// inside a folder removed, which go to the top level. now is also the
// time a new host was added, or one deleted. It reports whether s
// changed.
func (s *Store) MergeATSi(m *ATSiManifest, now time.Time) (changed bool, purged []string) {
	before, _ := json.Marshal(s)

	root := s.Folder(ATSiRootID)
	if root == nil {
		root = &Folder{ID: ATSiRootID}
	}
	root.Name, root.Parent = ATSiRootName, ""
	folders := []*Folder{root}
	var hosts []*Host
	wantFolder := map[string]bool{ATSiRootID: true}
	wantHost := map[string]bool{}
	if m != nil {
		for _, co := range m.Companies {
			fid := ATSiFolderID(co.Name)
			f := s.Folder(fid)
			if f == nil {
				f = &Folder{ID: fid}
			}
			f.Name, f.Parent = co.Name, ATSiRootID
			folders = append(folders, f)
			wantFolder[fid] = true
			for _, d := range co.Hosts {
				// A host deleted as it left the manifest is found too, and
				// comes back with what the user set on it.
				h := s.ATSiHostFor(co.Name, d)
				if h == nil {
					// The connection editor's defaults for a new host.
					h = &Host{ID: ATSiHostID(co.Name, d), User: ATSiDefaultUser, Auth: AuthPassword, CreatedAt: now}
				}
				// What the manifest says replaces what the host had; the
				// rest is the user's and stays.
				h.Name, h.Addr, h.Notes = d.Name, d.Host, cmp.Or(d.Note, d.Remark)
				// Without a user in the manifest, the user is the one set
				// in the connection editor.
				if d.User != "" {
					h.User = d.User
				}
				h.Port = d.Port
				if h.Port == 22 {
					h.Port = 0 // as hosts.json keeps the default port
				}
				h.Folder, h.DeletedAt = fid, time.Time{}
				hosts = append(hosts, h)
				wantHost[h.ID] = true
			}
		}
	}
	// The hosts of entries skipped, by PID: still listed, they stay as
	// they are, in their folders. Only those shown: one deleted already
	// stays deleted, to be removed for good in its time, and an entry
	// skipped does not bring it back.
	var kept []*Host
	if m != nil {
		for _, id := range m.Keep {
			h := s.Host(id)
			if h == nil || h.Deleted() || wantHost[id] {
				continue
			}
			kept, wantHost[id] = append(kept, h), true
			if f := s.Folder(h.Folder); f != nil && IsATSiFolder(f.ID) && !wantFolder[f.ID] {
				folders, wantFolder[f.ID] = append(folders, f), true
			}
		}
	}

	// The user's folders, after the directory's, in their order; and
	// what of theirs was put in a folder that goes now moves to the top.
	for _, f := range s.Folders {
		switch {
		case wantFolder[f.ID]:
		case IsATSiFolder(f.ID):
		default:
			if IsATSiFolder(f.Parent) && !wantFolder[f.Parent] {
				f.Parent = ""
			}
			folders = append(folders, f)
		}
	}
	// The directory's hosts first, in the manifest's order, then those
	// that left it, deleted, then the user's in theirs.
	var gone, mine []*Host
	for _, h := range s.Hosts {
		switch {
		case wantHost[h.ID]:
		case IsATSiHost(h.ID):
			if h, ok := deleteATSiHost(h, now); ok {
				gone = append(gone, h)
			} else {
				purged = append(purged, h.ID)
			}
		default:
			if IsATSiFolder(h.Folder) && !wantFolder[h.Folder] {
				h.Folder = ""
			}
			mine = append(mine, h)
		}
	}
	s.Folders, s.Hosts = folders, slices.Concat(hosts, kept, gone, mine)
	after, _ := json.Marshal(s)
	return !bytes.Equal(before, after), purged
}

// deleteATSiHost deletes h, a host of the directory no longer listed, as
// of now, unless it was already; ok is false when it was deleted longer
// than ATSiRetention ago, to be removed for good.
func deleteATSiHost(h *Host, now time.Time) (_ *Host, ok bool) {
	if h.DeletedAt.IsZero() {
		h.DeletedAt = now
	}
	return h, now.Sub(h.DeletedAt) <= ATSiRetention
}

// RemoveATSi takes the directory away from s, as when it is turned off:
// its folders go, and its hosts are deleted as MergeATSi deletes those
// that leave the manifest, to come back as they were when it is turned
// on again; purged are those removed for good. The user's own hosts and
// folders inside them, if any, go to the top level. It reports whether s
// changed.
func (s *Store) RemoveATSi(now time.Time) (changed bool, purged []string) {
	before, _ := json.Marshal(s)
	s.Folders = slices.DeleteFunc(s.Folders, func(f *Folder) bool { return IsATSiFolder(f.ID) })
	for _, f := range s.Folders {
		if IsATSiFolder(f.Parent) {
			f.Parent = ""
		}
	}
	s.Hosts = slices.DeleteFunc(s.Hosts, func(h *Host) bool {
		if IsATSiHost(h.ID) {
			if _, ok := deleteATSiHost(h, now); !ok {
				purged = append(purged, h.ID)
				return true
			}
			return false
		}
		if IsATSiFolder(h.Folder) {
			h.Folder = ""
		}
		return false
	})
	after, _ := json.Marshal(s)
	return !bytes.Equal(before, after), purged
}

// ATSiCache is atsi-tree.json: the last manifest that synced, from
// where, and when, so that the directory shows at start before it syncs,
// and offline.
type ATSiCache struct {
	// Source names where the manifest came from (ATSiSettings.Origin).
	Source   string        `json:"source"`
	SyncedAt time.Time     `json:"syncedAt"`
	Manifest *ATSiManifest `json:"manifest"`
	// Keep is the manifest's Keep, which its JSON leaves out.
	Keep []string `json:"keep,omitempty"`
}

// ATSiCacheName is the file of ATSiCache, next to hosts.json.
const ATSiCacheName = "atsi-tree.json"

// Origin names where the settings' manifest is, for ATSiCache.Source: a
// cache from another source is not shown.
func (s ATSiSettings) Origin() string {
	switch s.Source {
	case ATSiURL:
		return "url " + strings.TrimSpace(s.URL)
	case ATSiFile:
		return "file " + strings.TrimSpace(s.File)
	}
	return ""
}

func atsiCachePath() string { return filepath.Join(Dir(), ATSiCacheName) }

// LoadATSiCache reads atsi-tree.json: nil, with no error, when there is
// none. A cache whose manifest does not pass ParseATSiManifest's checks
// is an error, as one edited by hand could be.
func LoadATSiCache() (*ATSiCache, error) {
	data, err := os.ReadFile(atsiCachePath())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var raw struct {
		Source   string          `json:"source"`
		SyncedAt time.Time       `json:"syncedAt"`
		Manifest json.RawMessage `json:"manifest"`
		Keep     []string        `json:"keep"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("%s: %w", atsiCachePath(), err)
	}
	m, err := ParseATSiManifest(raw.Manifest)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", atsiCachePath(), err)
	}
	m.Keep = raw.Keep
	return &ATSiCache{Source: raw.Source, SyncedAt: raw.SyncedAt, Manifest: m, Keep: raw.Keep}, nil
}

// SaveATSiCache writes c as atsi-tree.json, replacing the file at once.
func SaveATSiCache(c *ATSiCache) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(atsiCachePath(), append(data, '\n'))
}
