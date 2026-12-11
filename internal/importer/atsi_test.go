package importer

import (
	"testing"
	"time"

	"finallyshell/internal/config"
)

// A folder of an import named as a folder of the ATSi directory is a
// folder of the user's own: the directory takes nothing in.
func TestImportNotIntoATSi(t *testing.T) {
	s := config.NewStore()
	m, err := config.ParseATSiManifest([]byte(`{"version":1,"companies":[{"name":"Acme","hosts":[{"name":"gate","host":"gw.acme.example"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	s.MergeATSi(m, time.Now())
	added := Import(s, []*Entry{
		{Host: &config.Host{Name: "a", Addr: "10.0.0.1", User: "root"}, Folder: []string{config.ATSiRootName}},
		{Host: &config.Host{Name: "b", Addr: "10.0.0.2", User: "root"}, Folder: []string{config.ATSiRootName, "Acme"}},
	}, time.Now())
	if len(added) != 2 {
		t.Fatalf("added %d", len(added))
	}
	for _, h := range added {
		for _, f := range s.FolderPath(h.Folder) {
			if config.IsATSiFolder(f.ID) {
				t.Errorf("%s imported into %s", h.Name, f.ID)
			}
		}
	}
}
