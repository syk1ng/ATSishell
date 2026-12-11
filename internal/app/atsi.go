package app

// The ATSi device directory (config/atsi.go): a folder always first in
// the connection tree, with a folder per customer company and its
// devices in each, made from a manifest that this file syncs, at start
// and every few minutes, over HTTP(S) or from a file. Its folders and
// hosts are not renamed, moved or deleted by hand, as the next sync
// would undo it: their menus leave those out, and the tree refuses
// drops into or out of them. A sync that fails keeps the directory as it
// was, and says so under the Connections page's tree, with the time of
// the last one that worked. A device that leaves the manifest is
// deleted, hidden from every list, and comes back as it was when it is
// listed again (Store.MergeATSi).
//
// The directory is this device's: cloud sync (sync.go) leaves its
// folders and hosts out of what it uploads, and keeps them as they are
// when it applies what it downloads.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"finallyshell/internal/config"
	"finallyshell/locales"

	"github.com/egoist/mygo/ui"
)

// atsiTypingPause is how long the settings' fields rest before a sync
// with what was typed in them, so that typing a URL does not fetch each
// prefix of it, and before a token typed is saved.
const atsiTypingPause = 2 * time.Second

// atsiTokenKey is the key of the manifest URL's bearer token in the
// credential store.
const atsiTokenKey = "atsi/token"

// How long a sync of the directory may take, and the largest manifest it
// reads.
const (
	atsiTimeout     = 30 * time.Second
	atsiMaxManifest = 8 << 20
)

// atsiState is the app's side of the directory. Its fields belong to the
// UI thread.
type atsiState struct {
	running bool
	// next is when the next sync is due: zero for at once.
	next time.Time
	// lastOK is when the last sync of the current source that worked
	// synced, or the cache of that source was written; zero for never.
	lastOK time.Time
	// err is why the last sync failed, nil when it worked.
	err error
	// skipped is how many entries of the manifest the last sync that
	// worked left out (ATSiManifest.Skipped), and used how many devices
	// it listed.
	skipped, used int
	// shown is the origin (ATSiSettings.Origin) of the manifest the tree
	// shows: "" when not known, as for a directory read from hosts.json
	// without a cache. One other than the settings' is stale.
	shown string
	// gen counts the changes of the settings: a sync started before the
	// last one is dropped as it ends.
	gen int

	// The bearer token, read from the credential store once (loaded), or
	// typed this run. A token typed is saved (dirty until then) once its
	// field loses the keyboard or rests atsiTypingPause from typedAt, not
	// at each key.
	token   string
	loaded  bool
	loading bool
	dirty   bool
	typedAt time.Time

	// withUser are the IDs of the hosts whose user the manifest names:
	// the editor leaves the user of the others to the user.
	withUser map[string]bool
	// online is whether each host the manifest says it of is online, by
	// ID, as the NPS tunnel's client was connected when it was made.
	online map[string]bool
}

// The errors of a sync that atsiStatus says in the language shown.
var (
	// errATSiBadURL: the manifest URL is not HTTP(S).
	errATSiBadURL = errors.New("the manifest URL is not http:// or https://")
	// errATSiTokenHTTP: a bearer token is only sent over HTTPS.
	errATSiTokenHTTP = errors.New("a bearer token is only sent over https://")
	// errATSiDowngrade: an HTTPS manifest redirected to plain HTTP.
	errATSiDowngrade = errors.New("refused a redirect from https:// to http://")
	// errATSiTokenOrigin: the server wanted a token, and the one saved is
	// of another origin (ATSiSettings.TokenOrigin), so was not sent.
	errATSiTokenOrigin = errors.New("the token was saved for another address and was not sent")
)

// atsiHTTPError is a response other than 200 to the manifest's request.
type atsiHTTPError struct {
	code   int
	status string
}

func (e *atsiHTTPError) Error() string { return "HTTP " + e.status }

// atsiClient is how manifests are fetched: as http.DefaultClient, but for
// redirects from HTTPS to HTTP, which would carry the token in clear.
var atsiClient = &http.Client{CheckRedirect: atsiCheckRedirect}

// atsiCheckRedirect follows at most 10 redirects, as Go's default does,
// and none from HTTPS to plain HTTP. Go already drops the Authorization
// header on a redirect to another host; a downgrade to the same host
// would keep it.
func atsiCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
		return errATSiDowngrade
	}
	return nil
}

// fetchATSiManifest reads the manifest the settings name: the file, or
// the URL with token, when not "", as a bearer token, which goes over
// HTTPS only. Tests replace App.fetchATSi.
func fetchATSiManifest(ctx context.Context, s config.ATSiSettings, token string) ([]byte, error) {
	switch s.Source {
	case config.ATSiFile:
		f, err := os.Open(strings.TrimSpace(s.File))
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return readManifest(f)
	case config.ATSiURL:
		u, err := url.Parse(strings.TrimSpace(s.URL))
		// Only the web's schemes: the token must not go anywhere else.
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, errATSiBadURL
		}
		// Over plain HTTP the token would travel in clear.
		if token != "" && u.Scheme != "https" {
			return nil, errATSiTokenHTTP
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := atsiClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		// Anything but 200 is not the manifest, an error page at best.
		if resp.StatusCode != http.StatusOK {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			return nil, &atsiHTTPError{code: resp.StatusCode, status: resp.Status}
		}
		return readManifest(resp.Body)
	}
	return nil, errors.New("no manifest")
}

// readManifest reads r to its end, refusing more than atsiMaxManifest.
func readManifest(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, atsiMaxManifest+1))
	if err != nil {
		return nil, err
	}
	if len(data) > atsiMaxManifest {
		return nil, fmt.Errorf("manifest larger than %d MB", atsiMaxManifest>>20)
	}
	return data, nil
}

// loadATSi shows the directory as New starts: the cache's, when it is of
// the settings' source; the directory hosts.json has, else, or an empty
// one. Without a source the directory is taken away, as when it was
// turned off.
func (a *App) loadATSi() {
	s := a.settings.ATSi
	if !s.Enabled() {
		a.removeATSi()
		return
	}
	cache, _ := config.LoadATSiCache() // without one, the next sync makes it
	switch {
	case cache != nil && cache.Source == s.Origin():
		a.atsi.lastOK = cache.SyncedAt
		a.mergeATSi(cache.Manifest, cache.Source, time.Now())
	case cache != nil && a.hosts.HasATSi():
		// The tree is the directory of the cache's source, stale until
		// this source syncs.
		a.atsi.shown = cache.Source
	case !a.hosts.HasATSi():
		a.mergeATSi(nil, s.Origin(), time.Now())
	}
}

// mergeATSi makes the directory what m lists (Store.MergeATSi), m read
// from origin, saving the hosts when they changed and forgetting what the
// app keeps of the hosts removed for good. Its callers draw the change.
func (a *App) mergeATSi(m *config.ATSiManifest, origin string, now time.Time) {
	changed, purged := a.hosts.MergeATSi(m, now)
	a.forgetATSiHosts(purged)
	if changed {
		a.saveHosts(a.hosts)
	}
	// By the hosts merged, as a device known only by where it is reached
	// has a host ID of its own (config.ATSiHostFor).
	a.atsi.withUser, a.atsi.online, a.atsi.shown = map[string]bool{}, map[string]bool{}, origin
	if m == nil {
		return
	}
	for _, co := range m.Companies {
		for _, d := range co.Hosts {
			h := a.hosts.ATSiHostFor(co.Name, d)
			if h == nil {
				continue
			}
			if d.User != "" {
				a.atsi.withUser[h.ID] = true
			}
			// Only what the manifest says: a device it says nothing of is
			// shown neither online nor offline.
			if d.Online != nil {
				a.atsi.online[h.ID] = *d.Online
			}
		}
	}
}

// removeATSi takes the directory away, as when it is turned off: its
// hosts stay, deleted, to come back with it (Store.RemoveATSi).
func (a *App) removeATSi() {
	a.atsi.shown = ""
	changed, purged := a.hosts.RemoveATSi(time.Now())
	a.forgetATSiHosts(purged)
	if changed {
		a.saveHosts(a.hosts)
	}
}

// forgetATSiHosts forgets what the app keeps of the hosts of the
// directory removed for good, ATSiRetention after they left the
// manifest: their passwords, in memory and in the credential store, and
// their command history, as deleteHostForever does. Sessions open to
// them keep their Host until they close.
func (a *App) forgetATSiHosts(ids []string) {
	for _, id := range ids {
		delete(a.passwords, id)
		delete(a.passwords, proxySecretKey(id))
		a.deleteHostSecrets(id)
		a.deleteHostHistory(id)
	}
}

// atsiTick runs the directory's syncs, from the main window's view: at
// start, then every interval of the settings. It asks for the frame of
// the next one, and saves a token typed once it has rested.
func (a *App) atsiTick(c *ui.Context) {
	s, st := a.settings.ATSi, &a.atsi
	a.saveATSiToken(c, false)
	if !s.Enabled() || st.running {
		return
	}
	// A URL's sync waits for its token, which may be in the store.
	if s.Source == config.ATSiURL && !st.loaded {
		a.loadATSiToken()
		return
	}
	now := c.Now()
	if wait := st.next.Sub(now); wait > 0 {
		c.After(wait)
		return
	}
	a.startATSiSync(now)
}

// loadATSiToken reads the bearer token from the credential store, once.
func (a *App) loadATSiToken() {
	st := &a.atsi
	if st.loaded || st.loading {
		return
	}
	st.loading = true
	a.secret(atsiTokenKey, func(v string, ok bool) {
		// A token typed while it was read is the one to keep.
		if ok && st.token == "" && !st.dirty {
			st.token = v
		}
		st.loading, st.loaded = false, true
		a.redraw()
	})
}

// setATSiToken keeps the bearer token as it is typed on the options'
// page, at now, the frame's time: in memory, until saveATSiToken saves
// it.
func (a *App) setATSiToken(v string, now time.Time) {
	st := &a.atsi
	st.token, st.loaded, st.dirty, st.typedAt = v, true, true, now
	a.atsiSettingsChanged(now.Add(atsiTypingPause))
}

// saveATSiToken saves a token typed, trimmed, in the credential store,
// with the origin of the URL it is for (ATSiSettings.TokenOrigin): once
// it has rested atsiTypingPause, or at once with now, as its field loses
// the keyboard. Until then it asks for the frame it is due.
func (a *App) saveATSiToken(c *ui.Context, now bool) {
	st := &a.atsi
	if !st.dirty {
		return
	}
	if wait := st.typedAt.Add(atsiTypingPause).Sub(c.Now()); wait > 0 && !now {
		c.After(wait)
		return
	}
	st.dirty = false
	token, origin := strings.TrimSpace(st.token), ""
	if token == "" {
		a.deleteSecret(atsiTokenKey)
	} else {
		a.setSecret(atsiTokenKey, token)
		origin = config.URLOrigin(a.settings.ATSi.URL)
	}
	a.changeSettings(func() { a.settings.ATSi.TokenOrigin = origin })
}

// atsiToken is the token to send with a sync of s: the one saved for its
// URL's origin. withheld says there is a token, of another origin, that
// is not sent.
func (a *App) atsiToken(s config.ATSiSettings) (token string, withheld bool) {
	token = strings.TrimSpace(a.atsi.token)
	if token == "" {
		return "", false
	}
	// A token typed and not yet saved is for the URL as it is now; one
	// saved is for the origin it was saved with only.
	if !a.atsi.dirty && config.URLOrigin(s.URL) != s.TokenOrigin {
		return "", true
	}
	return token, false
}

// setATSiField changes a field of the settings typed on the options'
// page, at now, the frame's time. The field is kept as typed, spaces
// included: what reads it trims it.
func (a *App) setATSiField(set func(*config.ATSiSettings), now time.Time) {
	before := a.settings.ATSi.Origin()
	a.changeSettings(func() { set(&a.settings.ATSi) })
	a.atsiSettingsChanged(now.Add(atsiTypingPause))
	a.atsiSourceChanged(before)
}

// atsiSettingsChanged syncs at next, zero for the next frame, with the
// settings as they are then, dropping what a sync still running brings
// back.
func (a *App) atsiSettingsChanged(next time.Time) {
	st := &a.atsi
	st.gen++
	st.next, st.err = next, nil
	a.redraw()
}

// atsiSourceChanged notes a change of where the manifest is, from the
// origin before: the last sync that worked was of another source, and
// the tree now shows a stale directory until this one syncs.
func (a *App) atsiSourceChanged(before string) {
	s := a.settings.ATSi
	if s.Origin() == before {
		return
	}
	a.atsi.lastOK, a.atsi.skipped = time.Time{}, 0
	if !a.hosts.HasATSi() && s.Enabled() {
		a.mergeATSi(nil, s.Origin(), time.Now())
	}
}

// setATSiSource changes where the manifest is. Turning the directory off
// takes it away from the tree at once.
func (a *App) setATSiSource(source string) {
	before := a.settings.ATSi.Origin()
	a.changeSettings(func() { a.settings.ATSi.Source = source })
	a.atsiSettingsChanged(time.Time{})
	if source == config.ATSiOff {
		a.atsi.lastOK, a.atsi.skipped = time.Time{}, 0
		a.removeATSi()
		return
	}
	a.atsiSourceChanged(before)
}

// syncATSiNow syncs the directory at once, unless a sync is running. A
// URL's sync waits for its token as atsiTick's does: it starts there
// once the token is read.
func (a *App) syncATSiNow(now time.Time) {
	st, s := &a.atsi, a.settings.ATSi
	if st.running || !s.Enabled() {
		return
	}
	if s.Source == config.ATSiURL && !st.loaded {
		st.next = time.Time{}
		a.loadATSiToken()
		return
	}
	a.startATSiSync(now)
}

// startATSiSync reads the manifest on a goroutine, and applies it with
// atsiDone; now is the frame's time, from which the next sync is due.
func (a *App) startATSiSync(now time.Time) {
	st, s := &a.atsi, a.settings.ATSi
	if !a.hosts.HasATSi() {
		a.mergeATSi(nil, s.Origin(), time.Now()) // the root, while the first sync runs
	}
	st.running, st.next = true, now.Add(s.IntervalOrDefault())
	token, withheld := a.atsiToken(s)
	gen, fetch := st.gen, a.fetchATSi
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), atsiTimeout)
		defer cancel()
		data, err := fetch(ctx, s, token)
		// Turned away for want of the token not sent: say why.
		var he *atsiHTTPError
		if withheld && errors.As(err, &he) && (he.code == http.StatusUnauthorized || he.code == http.StatusForbidden) {
			err = fmt.Errorf("%w (%w)", errATSiTokenOrigin, err)
		}
		var m *config.ATSiManifest
		if err == nil {
			m, err = config.ParseATSiManifest(data)
		}
		a.post(func() { a.atsiDone(gen, s, m, err) })
	}()
	a.redraw()
}

// atsiDone applies the manifest a sync read, or notes why it failed,
// keeping the directory as it is, and the cache: a manifest refused as
// mostly invalid (config.ATSiSkipError) is such a failure.
func (a *App) atsiDone(gen int, s config.ATSiSettings, m *config.ATSiManifest, err error) {
	st := &a.atsi
	st.running = false
	defer a.redraw()
	// The settings changed while it ran: what it read is of the old ones,
	// and the next frame syncs with the new.
	if gen != st.gen || !a.settings.ATSi.Enabled() {
		return
	}
	if err != nil {
		st.err = err
		return
	}
	at := time.Now()
	st.err, st.lastOK, st.skipped, st.used = nil, at, len(m.Skipped), 0
	for _, co := range m.Companies {
		st.used += len(co.Hosts)
	}
	a.mergeATSi(m, s.Origin(), at)
	// Best effort: without the cache, the directory is in hosts.json
	// still, and the next start syncs again.
	config.SaveATSiCache(&config.ATSiCache{Source: s.Origin(), SyncedAt: at, Manifest: m, Keep: m.Keep})
}

// atsiStale says whether the tree shows the directory of another source
// than the settings', until this one syncs.
func (a *App) atsiStale() bool {
	return a.settings.ATSi.Enabled() && a.hosts.HasATSi() && a.atsi.shown != a.settings.ATSi.Origin()
}

// atsiStatus says what the directory's sync is doing, or did last, and
// whether the tree is stale.
func (a *App) atsiStatus() string {
	st := &a.atsi
	last := locales.AtsiNeverSynced()
	if !st.lastOK.IsZero() {
		last = st.lastOK.Local().Format("2006-01-02 15:04")
	}
	var parts []string
	switch {
	case st.running:
		parts = append(parts, locales.AtsiSyncing())
	case st.err != nil:
		parts = append(parts, locales.AtsiSyncFailed(atsiErrorText(st.err), last))
	case !st.lastOK.IsZero():
		parts = append(parts, locales.AtsiLastSynced(last))
		// Some entries skipped, the rest used: a sync that worked. Too many
		// skipped is a failure, said by its error (atsiErrorText).
		if st.skipped > 0 {
			parts = append(parts, locales.AtsiSkipped(st.skipped, st.used))
		}
	}
	if a.atsiStale() {
		parts = append(parts, locales.AtsiStale())
	}
	return strings.Join(parts, " · ")
}

// atsiErrorText says err, the error of a sync, in the language shown when
// it is one of the app's own.
func atsiErrorText(err error) string {
	// A manifest mostly of entries skipped, refused: how many, and why
	// the first was.
	var skip *config.ATSiSkipError
	if errors.As(err, &skip) {
		return locales.AtsiTooManyInvalid(len(skip.Skipped), len(skip.Skipped)+skip.Valid, skip.Skipped[0])
	}
	switch {
	case errors.Is(err, errATSiBadURL):
		return locales.AtsiBadURL()
	case errors.Is(err, errATSiTokenHTTP):
		return locales.AtsiTokenNeedsHTTPS()
	case errors.Is(err, errATSiDowngrade):
		return locales.AtsiDowngrade()
	case errors.Is(err, errATSiTokenOrigin):
		return locales.AtsiTokenOtherOrigin()
	}
	return err.Error()
}

// atsiOnline is whether the manifest says the ATSi host h is online;
// known is false when it says nothing, or h is not the directory's.
func (a *App) atsiOnline(h *config.Host) (online, known bool) {
	online, known = a.atsi.online[h.ID]
	return online, known
}

// atsiLocked says whether it is the directory's, a row the user does not
// rename, move or delete.
func atsiLocked(it managerItem) bool {
	if it.isHost() {
		return config.IsATSiHost(it.host)
	}
	return config.IsATSiFolder(it.folder)
}

// userFolder is folder, or the top level when it is the directory's,
// where the user's own hosts and folders do not go.
func userFolder(folder string) string {
	if config.IsATSiFolder(folder) {
		return ""
	}
	return folder
}
