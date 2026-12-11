package app

import (
	"finallyshell/internal/config"
	"finallyshell/internal/widgets"
	"finallyshell/locales"

	"github.com/egoist/mygo/ui"
)

// atsiSources are the ATSi page's choices of where the manifest is.
var atsiSources = []choice[string]{
	{config.ATSiOff, locales.AtsiSourceOff},
	{config.ATSiURL, locales.AtsiSourceURL},
	{config.ATSiFile, locales.AtsiSourceFile},
}

// atsiIntervals are the minutes the directory can wait between syncs.
var atsiIntervals = []int{5, 10, 15, 30, 60}

// atsiPage is Options › ATSi directory: where the manifest is, with the
// URL's token, how often to sync, and syncing now (atsi.go).
func (a *App) atsiPage(c *ui.Context) {
	s, st := a.settings.ATSi, &a.atsi
	widgets.Muted(c, locales.AtsiIntro()).FontSize(12)
	if s.Source == config.ATSiURL {
		a.loadATSiToken()
	}
	ui.Form(c, func() {
		ui.Field(c, locales.AtsiSource(), func() {
			source := s.Source
			if choiceSelect(c, locales.AtsiSource(), &source, atsiSources, nil) {
				a.setATSiSource(source)
			}
		})
		switch s.Source {
		case config.ATSiURL:
			ui.Field(c, locales.AtsiURL(), func() {
				v := s.URL
				// Kept as typed, spaces included: what reads it trims it.
				if ui.TextInput(c, &v).Placeholder("https://example.com/atsi/devices.json").Width(360).Label(locales.AtsiURL()).Changed() {
					a.setATSiField(func(s *config.ATSiSettings) { s.URL = v }, c.Now())
				}
			})
			token := ui.Field(c, locales.AtsiToken(), func() {
				v := st.token
				in := ui.TextInput(c, &v).Password().Width(360).Label(locales.AtsiToken())
				if in.Changed() {
					a.setATSiToken(v, c.Now())
				}
				// Saved as the field loses the keyboard, else once typing
				// rests (atsiTick), never at each key.
				if st.dirty && !in.Focused() {
					a.saveATSiToken(c, true)
				}
			})
			// A token saved for another address is not sent to this one.
			if _, withheld := a.atsiToken(s); withheld {
				token.Description(locales.AtsiTokenOtherOrigin())
			} else {
				token.Description(locales.AtsiTokenHint())
			}
		case config.ATSiFile:
			ui.Field(c, locales.AtsiFile(), func() {
				v := s.File
				// Kept as typed, spaces included, as in C:\Program Files.
				if ui.TextInput(c, &v).Placeholder("/path/to/atsi-devices.json").Width(360).Label(locales.AtsiFile()).Changed() {
					a.setATSiField(func(s *config.ATSiSettings) { s.File = v }, c.Now())
				}
			})
		}
		if s.Source == config.ATSiOff {
			return
		}
		ui.Field(c, locales.AtsiInterval(), func() {
			labels := make([]string, len(atsiIntervals))
			chosen := ""
			for i, m := range atsiIntervals {
				labels[i] = locales.SyncEveryMinutes(m)
				if m == int(s.IntervalOrDefault().Minutes()) {
					chosen = labels[i]
				}
			}
			if ui.Select(c, &chosen, labels).Width(160).Label(locales.AtsiInterval()).Changed() {
				for i, l := range labels {
					if l == chosen {
						m := atsiIntervals[i]
						a.changeSettings(func() { a.settings.ATSi.Interval = m })
						// The next sync is the new interval away; a sync
						// running sets it again as it starts.
						st.next = c.Now().Add(a.settings.ATSi.IntervalOrDefault())
					}
				}
			}
		})
	})
	if s.Source == config.ATSiOff {
		return
	}
	ui.Row(c).Gap(12).Padding(12, 0, 0, 0).AlignItems(ui.Center).Children(func() {
		if ui.PrimaryButton(c, locales.AtsiSyncNow()).Disabled(!s.Enabled() || st.running).Clicked() {
			a.syncATSiNow(c.Now())
		}
		color := theme.TextMuted
		if st.err != nil {
			color = theme.Danger
		}
		if text := a.atsiStatus(); text != "" {
			ui.Text(c, text).TextColor(color).FontSize(12).Grow(1).MinWidth(0)
		}
	})
}
